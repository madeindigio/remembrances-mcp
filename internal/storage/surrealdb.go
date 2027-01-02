package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	embeddedlibs "github.com/madeindigio/remembrances-mcp/v2/internal/embedded"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
	"github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/connection"
	"github.com/surrealdb/surrealdb.go/v2/pkg/connection/gorillaws"
	sdkhttp "github.com/surrealdb/surrealdb.go/v2/pkg/connection/http"
)

// SurrealDBStorage implements the Storage interface using SurrealDB
type SurrealDBStorage struct {
	db          *surrealdb.DB
	embeddedDB  *surrealembedded.DB
	config      *ConnectionConfig
	useEmbedded bool

	embeddedLoader *embeddedlibs.Loader
	embeddedLibs   *embeddedlibs.ExtractResult

	// legacyPrincipals remembers which derived legacy principals have already
	// been materialised, so the fallback path writes their records once per
	// process rather than on every call. See ensureLegacyPrincipal.
	legacyPrincipals sync.Map

	// feedSettle replaces feedSettleTime in tests, when it is not 0.
	feedSettle time.Duration
}

// NewSurrealDBStorage creates a new SurrealDB storage instance
func NewSurrealDBStorage(config *ConnectionConfig) *SurrealDBStorage {
	if config.Namespace == "" {
		config.Namespace = "test"
	}
	if config.Database == "" {
		config.Database = "test"
	}
	if config.Timeout == 0 {
		config.Timeout = 30 * time.Second
	}

	return &SurrealDBStorage{
		config: config,
	}
}

// NewSurrealDBStorageFromEnv creates a SurrealDB storage instance from environment variables
func NewSurrealDBStorageFromEnv(dbPath string) *SurrealDBStorage {
	namespace := os.Getenv("SURREALDB_NAMESPACE")
	if namespace == "" {
		namespace = "test"
	}

	database := os.Getenv("SURREALDB_DATABASE")
	if database == "" {
		database = "test"
	}

	config := &ConnectionConfig{
		URL:             os.Getenv("SURREALDB_URL"),
		Username:        os.Getenv("SURREALDB_USER"),
		Password:        os.Getenv("SURREALDB_PASS"),
		DBPath:          dbPath,
		Namespace:       namespace,
		Database:        database,
		UseEmbeddedLibs: true,
		Timeout:         30 * time.Second,
	}

	return NewSurrealDBStorage(config)
}

// Connect establishes connection to SurrealDB (embedded or remote)
func (s *SurrealDBStorage) Connect(ctx context.Context) error {
	var err error

	if s.config.UseEmbeddedLibs && s.embeddedLoader == nil {
		libs, loader, loadErr := embeddedlibs.ExtractAndLoad(ctx, s.config.EmbeddedLibsDir)
		if loadErr != nil {
			if errors.Is(loadErr, embeddedlibs.ErrPlatformUnsupported) {
				slog.Warn("Embedded libraries not available for this platform; falling back to system lookup", "platform", fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH))
			} else {
				return fmt.Errorf("prepare embedded libraries: %w", loadErr)
			}
		} else {
			s.embeddedLibs = libs
			s.embeddedLoader = loader
			slog.Info("Embedded libraries loaded", "platform", libs.Platform, "variant", libs.Variant, "portable", libs.Portable, "dir", libs.Directory)
		}
	}

	// Priority: if DBPath is set, use embedded; otherwise use remote URL
	if s.config.DBPath != "" && s.config.URL == "" {
		// Use embedded SurrealDB with configurable backend (memory, rocksdb, surrealkv)
		slog.Info("Connecting to embedded SurrealDB", "url", s.config.DBPath)
		// A 4.x engine must never open a 3.x or RocksDB store, even to refuse
		// it: SurrealKV rewrites such a store on open. Classify it first.
		if err := refuseStoreFor4x(ctx, s.config.DBPath); err != nil {
			return fmt.Errorf("failed to connect to embedded SurrealDB: %w", err)
		}
		s.embeddedDB, err = surrealembedded.NewFromURL(ctx, s.config.DBPath)
		if err != nil {
			s.embeddedDB = nil
			// A 2.x datastore is refused by the 3.x engine with an opaque
			// storage-version code. Turn it into the message that names the
			// migration command, so an operator is not left guessing.
			return fmt.Errorf("failed to connect to embedded SurrealDB: %w", wrapOutdatedStorageError(err))
		}

		if err = s.embeddedDB.Use(s.config.Namespace, s.config.Database); err != nil {
			// Close the half-open store so a retry starts clean and does not
			// hold the embedded lock against itself.
			_ = s.embeddedDB.Close()
			s.embeddedDB = nil
			return fmt.Errorf("failed to use namespace/database: %w", wrapOutdatedStorageError(err))
		}

		s.useEmbedded = true
		slog.Info("Successfully connected to embedded SurrealDB")
	} else if s.config.URL != "" {
		// Use remote SurrealDB
		slog.Info("Connecting to remote SurrealDB", "url", s.config.URL)
		s.db, err = ConnectRemoteSurrealDB(ctx, s.config.URL)
		if err != nil {
			return fmt.Errorf("failed to connect to remote SurrealDB: %w", err)
		}

		if s.config.Username != "" && s.config.Password != "" {
			_, err = s.db.SignIn(ctx, map[string]interface{}{
				"user": s.config.Username,
				"pass": s.config.Password,
			})
			if err != nil {
				return fmt.Errorf("failed to authenticate with SurrealDB: %w", err)
			}
		}

		if err = s.db.Use(ctx, s.config.Namespace, s.config.Database); err != nil {
			return fmt.Errorf("failed to use namespace/database: %w", err)
		}

		s.useEmbedded = false
		if err := s.checkRemoteMajor(ctx); err != nil {
			_ = s.db.Close(ctx)
			s.db = nil
			return err
		}
		slog.Info("Successfully connected to remote SurrealDB")
	} else {
		return fmt.Errorf("either DBPath or URL must be configured")
	}

	return nil
}

// Close closes the database connection
func (s *SurrealDBStorage) Close() error {
	var errs []error

	if s.useEmbedded {
		if s.embeddedDB != nil {
			if err := s.embeddedDB.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	} else {
		if s.db != nil {
			if err := s.db.Close(context.Background()); err != nil {
				errs = append(errs, err)
			}
		}
	}

	if s.embeddedLoader != nil {
		if err := s.embeddedLoader.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// MinRemoteMajor is the oldest SurrealDB major a remote server may run.
// Remembrances runs on SurrealDB 4 for the embedded engine and for remote
// servers alike; a 3.x server is moved with migrate-v4 first.
const MinRemoteMajor = 4

// ErrOutdatedRemote is returned by Connect for a remote server older than
// MinRemoteMajor.
var ErrOutdatedRemote = errors.New("the remote SurrealDB server runs 3.x; Remembrances needs SurrealDB 4")

// checkRemoteMajor refuses a remote server older than MinRemoteMajor. A
// version it cannot read is logged and allowed: the SDK itself refuses
// servers it cannot talk to.
func (s *SurrealDBStorage) checkRemoteMajor(ctx context.Context) error {
	v, err := s.db.Version(ctx)
	if err != nil {
		slog.Warn("Could not read the remote SurrealDB version", "error", err)
		return nil
	}
	major := migrations.EngineMajor(v.Version)
	if major == 0 || major >= MinRemoteMajor {
		return nil
	}
	return fmt.Errorf("%w (server version %s). Move its data to a SurrealDB 4 server first: "+
		"`remembrances-mcp migrate-v4 --source ws://<3.x host>:8000 --target ws://<4.x host>:8000 --i-have-a-backup` "+
		"(passwords in REMEMBRANCES_MIGRATE_SOURCE_PASS and REMEMBRANCES_MIGRATE_TARGET_PASS), "+
		"or export on 3.x and import on 4.x; see \"Upgrading to SurrealDB 4\" in the README. "+
		"Run any pending repair-v13 with v2.5.1 before moving", ErrOutdatedRemote, v.Version)
}

// ConnectRemoteSurrealDB creates a SurrealDB connection that preserves URL path prefixes.
// The standard SDK (v1.0.0) strips the path from the URL and always connects to {scheme}://{host}/rpc.
// This breaks reverse proxy setups where SurrealDB is behind a path prefix
// (e.g., wss://host/surreal/ should connect to wss://host/surreal/rpc).
func ConnectRemoteSurrealDB(ctx context.Context, connectionURL string) (*surrealdb.DB, error) {
	u, err := url.ParseRequestURI(connectionURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	conf := connection.NewConfig(u)

	// Preserve path prefix for reverse proxy setups.
	// The SDK sets BaseURL to just scheme://host, discarding any path.
	// We restore it so that gorillaws.Connect dials {BaseURL}/rpc correctly.
	if u.Path != "" && u.Path != "/" && u.Path != "/rpc" {
		path := strings.TrimSuffix(u.Path, "/")
		path = strings.TrimSuffix(path, "/rpc")
		if path != "" {
			conf.BaseURL = fmt.Sprintf("%s://%s%s", u.Scheme, u.Host, path)
		}
	}

	if confErr := conf.Validate(); confErr != nil {
		return nil, fmt.Errorf("invalid connection config: %w", confErr)
	}

	var con connection.Connection
	switch u.Scheme {
	case "http", "https":
		con = sdkhttp.New(conf)
	case "ws", "wss":
		con = gorillaws.New(conf)
	default:
		return nil, fmt.Errorf("unsupported URL scheme: %s", u.Scheme)
	}

	return surrealdb.FromConnection(ctx, con)
}

// Ping checks if the database connection is alive
func (s *SurrealDBStorage) Ping(ctx context.Context) error {
	if s.useEmbedded {
		if s.embeddedDB == nil {
			return fmt.Errorf("database connection not established")
		}
		// Execute a simple query to check connection
		_, err := s.embeddedDB.Query("SELECT 1", nil)
		return err
	} else {
		if s.db == nil {
			return fmt.Errorf("database connection not established")
		}
		_, err := surrealdb.Query[[]map[string]interface{}](ctx, s.db, "SELECT 1", nil)
		return err
	}
}

// refuseStoreFor4x returns ErrRocksDBStore or ErrOutdated3xStore when the
// loaded embedded engine is SurrealDB 4.x and url names a store 4.x must not
// open, without opening it. With the 3.x library (no surreal_engine_version)
// it returns nil: 3.x opens both kinds.
func refuseStoreFor4x(ctx context.Context, url string) error {
	path, ok := storedetect.PathOf(url)
	if !ok {
		return nil
	}
	version, known, err := surrealembedded.EngineVersion(ctx)
	if err != nil || !known || engineMajor(version) < 4 {
		return nil
	}
	kind, err := storedetect.Detect(expandHome(path))
	if err != nil {
		return nil
	}
	switch kind {
	case storedetect.RocksDB:
		return fmt.Errorf("%w (path %s, engine %s)", ErrRocksDBStore, path, version)
	case storedetect.SurrealKV3:
		return fmt.Errorf("%w (path %s, engine %s)", ErrOutdated3xStore, path, version)
	}
	return nil
}

// engineMajor returns the major of a SurrealDB version string.
func engineMajor(version string) int { return migrations.EngineMajor(version) }

// EngineVersion reports the SurrealDB version behind this connection: the
// server's on the remote path, the linked engine's on the embedded one.
func (s *SurrealDBStorage) EngineVersion(ctx context.Context) (string, error) {
	if s.useEmbedded {
		if v, ok, err := surrealembedded.EngineVersion(ctx); err == nil && ok {
			return v, nil
		}
		if s.embeddedDB == nil {
			return "", fmt.Errorf("embedded database not initialized")
		}
		return s.embeddedDB.Version()
	}
	if s.db == nil {
		return "", fmt.Errorf("remote database not initialized")
	}
	v, err := s.db.Version(ctx)
	if err != nil {
		return "", err
	}
	return v.Version, nil
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return home + strings.TrimPrefix(p, "~")
		}
	}
	return p
}
