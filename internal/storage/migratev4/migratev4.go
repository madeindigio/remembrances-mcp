// Package migratev4 implements `remembrances-mcp migrate-v4`: the supported
// path from a SurrealDB 3.x datastore (embedded RocksDB or SurrealKV, or a
// remote 3.x server) to SurrealDB 4.x.
//
// SurrealDB 4 has no RocksDB engine, and its SurrealKV 1.4 migrates a store
// in place on open, before SurrealDB's own 3.x refusal runs: RocksDB files
// are moved to _rocksdb_backup/ and a 3.x SurrealKV store is rewritten one
// way. So this command never lets a 4.x binary open the source, except under
// --in-place-experimental after a verified backup. The supported path is
// export with a 3.x binary, import with a 4.x binary, both driven as
// subprocesses (Decision 001: never link two crate majors into one binary):
//
//  1. detect what the source is, before anything opens it;
//  2. copy it to <source>.backup-<UTC timestamp> and verify every file's
//     sha256, refusing when free disk is under 2.2x the source size;
//  3. start `surreal` 3.x on a working copy of the backup (opening a RocksDB
//     store writes to it, so neither the source nor the backup is opened),
//     on a random loopback port with random root credentials passed through
//     the environment, and `surreal export` every namespace and database to
//     0600 dumps;
//  4. start `surreal` 4.x on surrealkv://<target> and `surreal import`;
//  5. compare per-table row counts, one KNN and one FULLTEXT query on both
//     sides, and write a JSON report.
//
// The source is never modified and the target must not exist.
package migratev4

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
)

// Minimum binary versions.
const (
	MinSurreal3 = "3.2.0"
	MinSurreal4 = "4.0.0"
)

// Free disk.
//
// With S the source size, D the dumps and T the new target, the run writes in
// two phases: the backup (S), the working copy (S) and the dumps (D); then the
// working copy is deleted and the target (T) is written. The peak is
//
//	S + D + max(S, T)    (backup + dumps + the larger of working copy and target)
//
// plus a 10% margin. When the backup and the work/target directories sit on
// different filesystems, the backup's needs 1.1 x S and the other
// 1.1 x (D + max(S, T)). Before the export D and T are unknown and estimated
// as S, so the first check asks for 3.3 x S on one filesystem. After the
// export D is measured and the target's filesystem is checked again for
// 1.1 x max(S, D) before the import starts.
const FreeSpaceMargin = 1.1

// Options configures a run.
type Options struct {
	// Source is a datastore directory (plain path, rocksdb://, surrealkv://,
	// file://) or a remote endpoint (ws://, wss://, http://, https://).
	Source string
	// Target is a directory that must not exist, or a remote endpoint.
	Target string

	Surreal3Binary string
	Surreal4Binary string

	// Remote credentials. Passwords come from the environment (see the CLI),
	// never from argv.
	SourceUser, SourcePass string
	TargetUser, TargetPass string
	// IHaveABackup confirms a server-side backup of a remote source.
	IHaveABackup bool

	// WorkDir holds the dumps and the working copy. Empty means next to the
	// target (or the system temp dir for remote targets).
	WorkDir string
	// ReportPath is where the JSON report is written. Empty means
	// <target>.migrate-v4-report.json, or ./migrate-v4-report.json remotely.
	ReportPath string

	DryRun              bool
	InPlaceExperimental bool

	// Now and the free-space probe are injectable for tests.
	Now       func() time.Time
	DiskFree  func(path string) (uint64, error)
	ReadyWait time.Duration
}

// Runner runs the `surreal` binaries.
type Runner interface {
	// Run executes a command to completion. env is added to the process
	// environment; it is how credentials travel, never argv.
	Run(ctx context.Context, env []string, name string, args ...string) (output string, err error)
	// Start launches a long-running server and returns a handle to stop it.
	Start(ctx context.Context, env []string, name string, args ...string) (Process, error)
}

// Process is a started server.
type Process interface {
	Stop() error
}

// SQL runs SurrealQL against a running endpoint and returns each
// statement's result. It is HTTP /sql with JSON, which every 3.x and 4.x
// server speaks, so it does not depend on the Go SDK's supported versions.
type SQL interface {
	Query(ctx context.Context, ep Endpoint, ns, db, sql string) ([]interface{}, error)
	Ready(ctx context.Context, ep Endpoint) error
}

// Endpoint is a server and its credentials.
type Endpoint struct {
	URL, User, Pass string
	// Generated marks credentials migrate-v4 made up for a server it started
	// on a store with no root user; only those are removed afterwards.
	Generated bool
}

// Deps are the external effects of a run.
type Deps struct {
	Runner Runner
	SQL    SQL
}

// TableCount is one table's row count on both sides.
type TableCount struct {
	Namespace string `json:"namespace"`
	Database  string `json:"database"`
	Table     string `json:"table"`
	Source    int    `json:"source"`
	Target    int    `json:"target"`
}

// Parity is the outcome of one search compared on both sides.
type Parity struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Database  string   `json:"database"`
	Query     string   `json:"query"`
	Source    []string `json:"source"`
	Target    []string `json:"target"`
	Match     bool     `json:"match"`
}

// Report is what a run did; it is also written as JSON.
type Report struct {
	Source        string       `json:"source"`
	Target        string       `json:"target"`
	SourceKind    string       `json:"source_kind"`
	Mode          string       `json:"mode"`
	Surreal3      string       `json:"surreal3_version,omitempty"`
	Surreal4      string       `json:"surreal4_version,omitempty"`
	BackupPath    string       `json:"backup_path,omitempty"`
	BackupFiles   int          `json:"backup_files,omitempty"`
	SourceBytes   int64        `json:"source_bytes,omitempty"`
	Dumps         []string     `json:"dumps,omitempty"`
	DumpRewrites  []string     `json:"dump_rewrites,omitempty"`
	Tables        []TableCount `json:"tables"`
	Parity        []Parity     `json:"parity"`
	Plan          []string     `json:"plan"`
	DryRun        bool         `json:"dry_run"`
	StartedAt     time.Time    `json:"started_at"`
	FinishedAt    time.Time    `json:"finished_at"`
	OK            bool         `json:"ok"`
	ReportPath    string       `json:"-"`
	CountMismatch []string     `json:"count_mismatch,omitempty"`
}

// Errors a caller may want to tell apart.
var (
	ErrTargetExists     = errors.New("the target already exists; migrate-v4 only writes a new datastore")
	ErrNotA3xStore      = errors.New("the source is not a SurrealDB 3.x store")
	ErrLowDisk          = errors.New("not enough free disk")
	ErrBackupMismatch   = errors.New("the backup does not match the source")
	ErrCountMismatch    = errors.New("row counts differ between source and target")
	ErrNeedsBackupFlag  = errors.New("a remote source needs --i-have-a-backup")
	ErrBinaryTooOld     = errors.New("surreal binary too old")
	ErrInPlaceForRemote = errors.New("--in-place-experimental applies to a local datastore only")
	ErrSourceAuth       = errors.New("authentication with the source store failed")
)

// IsRemote reports whether s is a server endpoint rather than a local store.
func IsRemote(s string) bool {
	for _, p := range []string{"ws://", "wss://", "http://", "https://"} {
		if strings.HasPrefix(strings.TrimSpace(s), p) {
			return true
		}
	}
	return false
}

// Migrate runs migrate-v4.
func Migrate(ctx context.Context, deps Deps, opts Options, out io.Writer) (*Report, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.DiskFree == nil {
		opts.DiskFree = diskFree
	}
	if opts.ReadyWait == 0 {
		opts.ReadyWait = 60 * time.Second
	}
	if opts.Surreal3Binary == "" {
		opts.Surreal3Binary = "surreal"
	}
	if opts.Surreal4Binary == "" {
		opts.Surreal4Binary = "surreal"
	}
	rep := &Report{Source: opts.Source, Target: opts.Target, DryRun: opts.DryRun, StartedAt: opts.Now().UTC()}

	if strings.TrimSpace(opts.Source) == "" {
		return rep, errors.New("migrate-v4 needs --source")
	}
	if !opts.InPlaceExperimental && strings.TrimSpace(opts.Target) == "" {
		return rep, errors.New("migrate-v4 needs --target (or --in-place-experimental)")
	}

	if IsRemote(opts.Source) {
		return migrateRemote(ctx, deps, opts, rep, out)
	}
	return migrateLocal(ctx, deps, opts, rep, out)
}

func migrateLocal(ctx context.Context, deps Deps, opts Options, rep *Report, out io.Writer) (*Report, error) {
	src, _ := storedetect.PathOf(opts.Source)
	src = filepath.Clean(src)
	kind, err := storedetect.Detect(src)
	if err != nil {
		return rep, fmt.Errorf("cannot inspect the source: %w", err)
	}
	rep.SourceKind = kind.String()
	if !kind.NeedsMigrateV4() {
		switch kind {
		case storedetect.SurrealKV4:
			return rep, fmt.Errorf("%w: %s is already a SurrealDB 4 SurrealKV store; nothing to migrate", ErrNotA3xStore, src)
		case storedetect.Missing:
			return rep, fmt.Errorf("%w: %s does not exist", ErrNotA3xStore, src)
		default:
			return rep, fmt.Errorf("%w: %s is %s", ErrNotA3xStore, src, kind)
		}
	}
	size, err := treeSize(src)
	if err != nil {
		return rep, fmt.Errorf("cannot size the source: %w", err)
	}
	rep.SourceBytes = size

	stamp := opts.Now().UTC().Format("20060102T150405Z")
	backup := src + ".backup-" + stamp
	rep.BackupPath = backup

	if opts.InPlaceExperimental {
		return migrateInPlace(ctx, deps, opts, rep, src, backup, out)
	}
	rep.Mode = "export-import"

	tgt, ok := storedetect.PathOf(opts.Target)
	if !ok || IsRemote(opts.Target) {
		return rep, fmt.Errorf("a local source needs a local --target directory, got %q", opts.Target)
	}
	tgt = filepath.Clean(tgt)
	if _, err := os.Stat(tgt); err == nil {
		return rep, fmt.Errorf("%w: %s", ErrTargetExists, tgt)
	}
	work := opts.WorkDir
	if work == "" {
		work = filepath.Join(filepath.Dir(tgt), "."+filepath.Base(tgt)+".migrate-v4-"+stamp)
	}
	if opts.ReportPath == "" {
		opts.ReportPath = tgt + ".migrate-v4-report.json"
	}
	rep.ReportPath = opts.ReportPath

	v3, err := checkBinary(ctx, deps.Runner, opts.Surreal3Binary, 3, MinSurreal3)
	if err != nil {
		return rep, err
	}
	rep.Surreal3 = v3
	v4, err := checkBinary(ctx, deps.Runner, opts.Surreal4Binary, 4, MinSurreal4)
	if err != nil {
		return rep, err
	}
	rep.Surreal4 = v4

	if err := checkDiskBeforeBackup(opts, backup, tgt, size); err != nil {
		return rep, err
	}

	engine3 := "rocksdb"
	if kind == storedetect.SurrealKV3 {
		engine3 = "surrealkv"
	}
	copyDir := filepath.Join(work, "source-copy")
	rep.Plan = []string{
		fmt.Sprintf("source %s is a %s store (%d bytes); it is never opened or written", src, kind, size),
		fmt.Sprintf("back up %s to %s and verify every file's sha256", src, backup),
		fmt.Sprintf("copy the backup to %s, start %s (%s) on %s://%s on a random loopback port", copyDir, opts.Surreal3Binary, v3, engine3, copyDir),
		"export every namespace and database to 0600 dumps in " + work + ", count rows, sample one KNN and one FULLTEXT query",
		"stop the 3.x server and delete the working copy, then check the free disk again for the target",
		fmt.Sprintf("start %s (%s) on surrealkv://%s and import every dump", opts.Surreal4Binary, v4, tgt),
		"compare counts and searches; write the report to " + opts.ReportPath,
	}
	printPlan(out, rep)
	if opts.DryRun {
		fmt.Fprintln(out, "dry run: nothing was written.")
		rep.OK = true
		rep.FinishedAt = opts.Now().UTC()
		return rep, nil
	}

	files, err := backupAndVerify(src, backup)
	if err != nil {
		return rep, err
	}
	rep.BackupFiles = files
	fmt.Fprintf(out, "backup verified: %s (%d files)\n", backup, files)

	if err := os.MkdirAll(work, 0o700); err != nil {
		return rep, fmt.Errorf("cannot create the work directory: %w", err)
	}
	if err := copyTree(backup, copyDir); err != nil {
		return rep, fmt.Errorf("cannot copy the backup for the export: %w", err)
	}

	srcSnap, err := exportFrom3x(ctx, deps, opts, rep, engine3+"://"+copyDir, work, out)
	if err != nil {
		return rep, err
	}
	if err := os.RemoveAll(copyDir); err != nil {
		return rep, fmt.Errorf("cannot remove the working copy: %w", err)
	}
	dumpBytes, err := treeSize(work)
	if err != nil {
		return rep, fmt.Errorf("cannot size the dumps: %w", err)
	}
	if err := checkDiskBeforeImport(opts, tgt, size, dumpBytes); err != nil {
		return rep, fmt.Errorf("%w; nothing was imported, the backup and the dumps in %s are kept", err, work)
	}

	tgtSnap, err := importInto4x(ctx, deps, opts, rep, "surrealkv://"+tgt, nil, srcSnap, out)
	if err != nil {
		return rep, err
	}
	return finish(opts, rep, srcSnap, tgtSnap, out)
}

func migrateInPlace(ctx context.Context, deps Deps, opts Options, rep *Report, src, backup string, out io.Writer) (*Report, error) {
	rep.Mode = "in-place-experimental"
	rep.Target = src
	if opts.ReportPath == "" {
		opts.ReportPath = src + ".migrate-v4-report.json"
	}
	rep.ReportPath = opts.ReportPath
	v4, err := checkBinary(ctx, deps.Runner, opts.Surreal4Binary, 4, MinSurreal4)
	if err != nil {
		return rep, err
	}
	rep.Surreal4 = v4
	// The backup is the only rollback; it alone needs space here.
	if err := checkFree(opts, filepath.Dir(backup), FreeSpaceMargin*float64(rep.SourceBytes), "the backup"); err != nil {
		return rep, err
	}
	rep.Plan = []string{
		fmt.Sprintf("source %s is a %s store (%d bytes)", src, rep.SourceKind, rep.SourceBytes),
		fmt.Sprintf("back up %s to %s and verify every file's sha256", src, backup),
		fmt.Sprintf("start %s (%s) on surrealkv://%s with SURREAL_EXPERIMENTAL_UPGRADE_FROM_3X=true: SurrealKV rewrites the store in place, one way", opts.Surreal4Binary, v4, src),
		"count rows on the upgraded store; write the report to " + opts.ReportPath,
	}
	printPlan(out, rep)
	fmt.Fprintln(out, "WARNING: the in-place upgrade is experimental and one way. The verified backup is your only rollback.")
	if opts.DryRun {
		fmt.Fprintln(out, "dry run: nothing was written.")
		rep.OK = true
		rep.FinishedAt = opts.Now().UTC()
		return rep, nil
	}
	files, err := backupAndVerify(src, backup)
	if err != nil {
		return rep, err
	}
	rep.BackupFiles = files
	fmt.Fprintf(out, "backup verified: %s (%d files)\n", backup, files)

	tgtSnap, err := importInto4x(ctx, deps, opts, rep, "surrealkv://"+src,
		[]string{"SURREAL_EXPERIMENTAL_UPGRADE_FROM_3X=true"}, nil, out)
	if err != nil {
		return rep, fmt.Errorf("%w; restore the backup at %s", err, backup)
	}
	for _, t := range tgtSnap.tables {
		rep.Tables = append(rep.Tables, TableCount{Namespace: t.ns, Database: t.db, Table: t.table, Source: -1, Target: t.count})
	}
	rep.OK = true
	rep.FinishedAt = opts.Now().UTC()
	if err := writeReport(rep); err != nil {
		return rep, err
	}
	fmt.Fprintf(out, "in-place upgrade complete; backup kept at %s; report at %s\n", backup, rep.ReportPath)
	return rep, nil
}

func migrateRemote(ctx context.Context, deps Deps, opts Options, rep *Report, out io.Writer) (*Report, error) {
	rep.SourceKind = "remote"
	rep.Mode = "remote-export-import"
	if opts.InPlaceExperimental {
		return rep, ErrInPlaceForRemote
	}
	if !IsRemote(opts.Target) {
		return rep, fmt.Errorf("a remote source needs a remote --target endpoint, got %q", opts.Target)
	}
	fmt.Fprintln(out, "RUNBOOK: migrate-v4 does not back up a remote server. Take a server-side backup "+
		"(`surreal export` of every namespace and database, or a snapshot of the server's storage) before running it.")
	if !opts.IHaveABackup {
		return rep, ErrNeedsBackupFlag
	}
	if opts.ReportPath == "" {
		opts.ReportPath = "migrate-v4-report.json"
	}
	rep.ReportPath = opts.ReportPath
	v3, err := checkBinary(ctx, deps.Runner, opts.Surreal3Binary, 3, MinSurreal3)
	if err != nil {
		return rep, err
	}
	rep.Surreal3 = v3
	v4, err := checkBinary(ctx, deps.Runner, opts.Surreal4Binary, 4, MinSurreal4)
	if err != nil {
		return rep, err
	}
	rep.Surreal4 = v4
	work := opts.WorkDir
	if work == "" {
		work = filepath.Join(os.TempDir(), "remembrances-migrate-v4-"+opts.Now().UTC().Format("20060102T150405Z"))
	}
	rep.Plan = []string{
		fmt.Sprintf("export every namespace and database of %s with %s (%s) to 0600 dumps in %s", opts.Source, opts.Surreal3Binary, v3, work),
		fmt.Sprintf("import them into %s with %s (%s)", opts.Target, opts.Surreal4Binary, v4),
		"compare counts and searches; write the report to " + opts.ReportPath,
	}
	printPlan(out, rep)
	if opts.DryRun {
		fmt.Fprintln(out, "dry run: nothing was written.")
		rep.OK = true
		rep.FinishedAt = opts.Now().UTC()
		return rep, nil
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return rep, err
	}
	srcEp := Endpoint{URL: httpURL(opts.Source), User: opts.SourceUser, Pass: opts.SourcePass}
	srcSnap, err := exportEndpoint(ctx, deps, opts.Surreal3Binary, srcEp, work, rep, out)
	if err != nil {
		return rep, err
	}
	tgtEp := Endpoint{URL: httpURL(opts.Target), User: opts.TargetUser, Pass: opts.TargetPass}
	tgtSnap, err := importEndpoint(ctx, deps, opts.Surreal4Binary, tgtEp, srcSnap, rep, out)
	if err != nil {
		return rep, err
	}
	return finish(opts, rep, srcSnap, tgtSnap, out)
}

// snapshot is what one side holds: per-table counts and the search samples.
type snapshot struct {
	tables []tableRows
	dumps  map[[2]string]string // (ns, db) -> dump path
	parity []Parity
}

type tableRows struct {
	ns, db, table string
	count         int
}

func exportFrom3x(ctx context.Context, deps Deps, opts Options, rep *Report, storeURL, work string, out io.Writer) (*snapshot, error) {
	ep, proc, err := startServer(ctx, deps, opts, opts.Surreal3Binary, storeURL, nil, sourceCreds(opts))
	if err != nil {
		return nil, fmt.Errorf("failed to start the 3.x server: %w", err)
	}
	defer func() { _ = proc.Stop() }()
	fmt.Fprintf(out, "3.x server up on %s\n", ep.URL)
	snap, err := exportEndpoint(ctx, deps, opts.Surreal3Binary, ep, work, rep, out)
	if err != nil {
		return nil, err
	}
	if err := proc.Stop(); err != nil {
		return nil, fmt.Errorf("failed to stop the 3.x server: %w", err)
	}
	return snap, nil
}

func importInto4x(ctx context.Context, deps Deps, opts Options, rep *Report, storeURL string, env []string, src *snapshot, out io.Writer) (*snapshot, error) {
	creds := Endpoint{}
	if src == nil {
		// In place: the server opens the source store itself.
		creds = sourceCreds(opts)
	}
	ep, proc, err := startServer(ctx, deps, opts, opts.Surreal4Binary, storeURL, env, creds)
	if err != nil {
		return nil, fmt.Errorf("failed to start the 4.x server: %w", err)
	}
	defer func() { _ = proc.Stop() }()
	fmt.Fprintf(out, "4.x server up on %s\n", ep.URL)
	var snap *snapshot
	if src == nil {
		snap, err = inspect(ctx, deps.SQL, ep, nil)
		if err == nil {
			err = reapplyV8Value(ctx, deps.SQL, ep, snap, rep, out)
		}
	} else {
		snap, err = importEndpoint(ctx, deps, opts.Surreal4Binary, ep, src, rep, out)
	}
	if err != nil {
		return nil, err
	}
	// `surreal start` created ep.User as the store's root user (the store had
	// none). Leaving it would hand the operator a datastore with a root user
	// whose password nobody knows, so it is removed: the next server start
	// creates the operator's own.
	if ep.Generated {
		if _, err := deps.SQL.Query(ctx, ep, "", "", fmt.Sprintf("REMOVE USER IF EXISTS %s ON ROOT;", ep.User)); err != nil {
			return nil, fmt.Errorf("failed to remove the temporary migration user from the target: %w", err)
		}
	}
	if err := proc.Stop(); err != nil {
		return nil, fmt.Errorf("failed to stop the 4.x server: %w", err)
	}
	return snap, nil
}

// exportEndpoint lists every namespace and database, exports each to a 0600
// dump, and records counts and search samples.
func exportEndpoint(ctx context.Context, deps Deps, binary string, ep Endpoint, work string, rep *Report, out io.Writer) (*snapshot, error) {
	snap, err := inspect(ctx, deps.SQL, ep, nil)
	if err != nil {
		return nil, err
	}
	snap.dumps = map[[2]string]string{}
	for _, nd := range snap.namespaces() {
		dump := filepath.Join(work, fmt.Sprintf("%s.%s.surql", safeName(nd[0]), safeName(nd[1])))
		f, err := os.OpenFile(dump, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("cannot create the dump %s: %w", dump, err)
		}
		_ = f.Close()
		fmt.Fprintf(out, "exporting %s/%s -> %s\n", nd[0], nd[1], dump)
		if output, err := deps.Runner.Run(ctx, credEnv(ep), binary, "export",
			"--endpoint", ep.URL, "--namespace", nd[0], "--database", nd[1], dump); err != nil {
			return nil, fmt.Errorf("export of %s/%s failed: %w\n%s", nd[0], nd[1], err, redact(output, ep))
		}
		if err := os.Chmod(dump, 0o600); err != nil {
			return nil, err
		}
		snap.dumps[nd] = dump
		rep.Dumps = append(rep.Dumps, dump)
	}
	return snap, nil
}

func importEndpoint(ctx context.Context, deps Deps, binary string, ep Endpoint, src *snapshot, rep *Report, out io.Writer) (*snapshot, error) {
	for _, nd := range src.namespaces() {
		dump, ok := src.dumps[nd]
		if !ok {
			continue
		}
		dump, changes, err := rewriteDumpFile(dump)
		if err != nil {
			return nil, fmt.Errorf("cannot prepare %s for 4.x: %w", dump, err)
		}
		for _, c := range changes {
			fmt.Fprintf(out, "  dump rewrite: %s\n", c)
			rep.DumpRewrites = append(rep.DumpRewrites, c)
		}
		fmt.Fprintf(out, "importing %s -> %s/%s\n", dump, nd[0], nd[1])
		if output, err := deps.Runner.Run(ctx, credEnv(ep), binary, "import",
			"--endpoint", ep.URL, "--namespace", nd[0], "--database", nd[1], dump); err != nil {
			return nil, fmt.Errorf("import of %s/%s failed: %w\n%s", nd[0], nd[1], err, redact(output, ep))
		}
	}
	return inspect(ctx, deps.SQL, ep, src)
}

// inspect counts every table of every namespace and database. With a source
// snapshot it replays the source's search samples; without one it takes new
// samples.
func inspect(ctx context.Context, sql SQL, ep Endpoint, src *snapshot) (*snapshot, error) {
	snap := &snapshot{}
	var pairs [][2]string
	if src != nil {
		pairs = src.namespaces()
	} else {
		nss, err := infoKeys(ctx, sql, ep, "", "", "INFO FOR ROOT", "namespaces")
		if err != nil {
			return nil, fmt.Errorf("cannot list namespaces: %w", err)
		}
		for _, ns := range nss {
			dbs, err := infoKeys(ctx, sql, ep, ns, "", "INFO FOR NS", "databases")
			if err != nil {
				return nil, fmt.Errorf("cannot list the databases of %s: %w", ns, err)
			}
			for _, db := range dbs {
				pairs = append(pairs, [2]string{ns, db})
			}
		}
	}
	for _, nd := range pairs {
		tables, err := infoKeys(ctx, sql, ep, nd[0], nd[1], "INFO FOR DB", "tables")
		if err != nil {
			return nil, fmt.Errorf("cannot list the tables of %s/%s: %w", nd[0], nd[1], err)
		}
		if len(tables) == 0 {
			// Keep the pair so an empty database is still exported.
			snap.tables = append(snap.tables, tableRows{ns: nd[0], db: nd[1]})
		}
		for _, t := range tables {
			res, err := sql.Query(ctx, ep, nd[0], nd[1], fmt.Sprintf("SELECT count() AS n FROM `%s` GROUP ALL;", t))
			if err != nil {
				return nil, fmt.Errorf("cannot count %s/%s/%s: %w", nd[0], nd[1], t, err)
			}
			snap.tables = append(snap.tables, tableRows{ns: nd[0], db: nd[1], table: t, count: countOf(res)})
		}
		if src == nil {
			snap.parity = append(snap.parity, sampleSearches(ctx, sql, ep, nd[0], nd[1])...)
		}
	}
	if src != nil {
		for _, p := range src.parity {
			res, err := sql.Query(ctx, ep, p.Namespace, p.Database, p.Query)
			got := []string{}
			if err == nil {
				got = idsOf(res)
			}
			q := p
			q.Source, q.Target = p.Source, got
			q.Match = equalStrings(p.Source, got)
			snap.parity = append(snap.parity, q)
		}
	}
	return snap, nil
}

// sampleSearches picks one KNN query (the first row of vector_memories,
// knowledge_base or events with an embedding, against itself, top 5) and one
// FULLTEXT query (the first word of the first event's content) and records
// the ids they return.
func sampleSearches(ctx context.Context, sql SQL, ep Endpoint, ns, db string) []Parity {
	var out []Parity
	for _, table := range []string{"vector_memories", "knowledge_base", "events"} {
		res, err := sql.Query(ctx, ep, ns, db, fmt.Sprintf("SELECT VALUE embedding FROM %s WHERE embedding != NONE LIMIT 1;", table))
		if err != nil {
			continue
		}
		rows := firstResult(res)
		if len(rows) == 0 {
			continue
		}
		emb, _ := json.Marshal(rows[0])
		q := fmt.Sprintf("SELECT VALUE id FROM %s WHERE embedding <|5,COSINE|> %s ORDER BY id;", table, emb)
		got, err := sql.Query(ctx, ep, ns, db, q)
		if err != nil {
			continue
		}
		out = append(out, Parity{Kind: "knn", Namespace: ns, Database: db, Query: q, Source: idsOf(got)})
		break
	}
	res, err := sql.Query(ctx, ep, ns, db, "SELECT VALUE content FROM events WHERE content != NONE LIMIT 1;")
	if err == nil {
		if rows := firstResult(res); len(rows) > 0 {
			if s, ok := rows[0].(string); ok {
				if word := firstWord(s); word != "" {
					q := fmt.Sprintf("SELECT VALUE id FROM events WHERE content @@ %s ORDER BY id;", quote(word))
					if got, err := sql.Query(ctx, ep, ns, db, q); err == nil {
						out = append(out, Parity{Kind: "fulltext", Namespace: ns, Database: db, Query: q, Source: idsOf(got)})
					}
				}
			}
		}
	}
	return out
}

func finish(opts Options, rep *Report, src, tgt *snapshot, out io.Writer) (*Report, error) {
	tcounts := map[[3]string]int{}
	for _, t := range tgt.tables {
		tcounts[[3]string{t.ns, t.db, t.table}] = t.count
	}
	for _, t := range src.tables {
		if t.table == "" {
			continue
		}
		got := tcounts[[3]string{t.ns, t.db, t.table}]
		rep.Tables = append(rep.Tables, TableCount{Namespace: t.ns, Database: t.db, Table: t.table, Source: t.count, Target: got})
		if got != t.count {
			rep.CountMismatch = append(rep.CountMismatch, fmt.Sprintf("%s/%s/%s: %d -> %d", t.ns, t.db, t.table, t.count, got))
		}
	}
	rep.Parity = tgt.parity
	parityOK := true
	for _, p := range rep.Parity {
		if !p.Match {
			parityOK = false
		}
	}
	rep.OK = len(rep.CountMismatch) == 0 && parityOK
	rep.FinishedAt = opts.Now().UTC()
	for _, t := range rep.Tables {
		fmt.Fprintf(out, "  %s/%s %-28s %8d -> %d\n", t.Namespace, t.Database, t.Table, t.Source, t.Target)
	}
	for _, p := range rep.Parity {
		fmt.Fprintf(out, "  %s search parity: %v (%d results)\n", p.Kind, p.Match, len(p.Target))
	}
	if err := writeReport(rep); err != nil {
		return rep, err
	}
	fmt.Fprintf(out, "report written to %s\n", rep.ReportPath)
	if len(rep.CountMismatch) > 0 {
		return rep, fmt.Errorf("%w: %s", ErrCountMismatch, strings.Join(rep.CountMismatch, "; "))
	}
	if !parityOK {
		return rep, errors.New("search parity failed; see the report")
	}
	if rep.BackupPath != "" {
		fmt.Fprintf(out, "migrate-v4 complete. The source %s is untouched; the verified backup is at %s.\n", opts.Source, rep.BackupPath)
	}
	return rep, nil
}

func writeReport(rep *Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(rep.ReportPath, b, 0o600); err != nil {
		return fmt.Errorf("cannot write the report: %w", err)
	}
	return nil
}

func (s *snapshot) namespaces() [][2]string {
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, t := range s.tables {
		k := [2]string{t.ns, t.db}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// startServer launches binary on storeURL on a free loopback port with fresh
// random root credentials, and waits until it answers.
// startServer launches binary on storeURL. With empty creds it makes up a
// random root user, which `surreal start` creates only when the store has no
// root user yet; a store that already has one needs the operator's
// credentials (--source-user, --source-pass).
func startServer(ctx context.Context, deps Deps, opts Options, binary, storeURL string, extraEnv []string, creds Endpoint) (Endpoint, Process, error) {
	port, err := freePort()
	if err != nil {
		return Endpoint{}, nil, err
	}
	ep := Endpoint{URL: fmt.Sprintf("http://127.0.0.1:%d", port), User: creds.User, Pass: creds.Pass}
	if ep.User == "" {
		ep.User, ep.Pass, ep.Generated = "migrate_"+randomHex(6), randomHex(24), true
	}
	env := append([]string{
		"SURREAL_USER=" + ep.User,
		"SURREAL_PASS=" + ep.Pass,
		"SURREAL_BIND=127.0.0.1:" + strconv.Itoa(port),
		"SURREAL_LOG=warn",
	}, extraEnv...)
	proc, err := deps.Runner.Start(ctx, env, binary, "start", storeURL)
	if err != nil {
		return ep, nil, err
	}
	readyCtx, cancel := context.WithTimeout(ctx, opts.ReadyWait)
	defer cancel()
	if err := deps.SQL.Ready(readyCtx, ep); err != nil {
		_ = proc.Stop()
		return ep, nil, fmt.Errorf("the server on %s did not become ready: %w", storeURL, err)
	}
	// Prove the credentials before any work: a store with its own root
	// users ignores the ones passed to `surreal start`.
	if _, err := deps.SQL.Query(ctx, ep, "", "", "INFO FOR ROOT;"); err != nil {
		_ = proc.Stop()
		if isAuthError(err) {
			if ep.Generated {
				return ep, nil, fmt.Errorf("%w: the store already defines root users, so the temporary credentials were refused; "+
					"pass --source-user <user> and --source-pass env:<VAR> or file:<0600 file> with one of them", ErrSourceAuth)
			}
			return ep, nil, fmt.Errorf("%w: the store refused --source-user %q and the given --source-pass", ErrSourceAuth, ep.User)
		}
		return ep, nil, fmt.Errorf("the server on %s does not answer queries: %w", storeURL, err)
	}
	return ep, proc, nil
}

var semverRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// checkBinary runs `binary version` and requires the given major and at
// least min.
func checkBinary(ctx context.Context, r Runner, binary string, major int, min string) (string, error) {
	output, err := r.Run(ctx, nil, binary, "version")
	if err != nil {
		return "", fmt.Errorf("cannot run %s version: %w (pass --surreal%d-binary)", binary, err, major)
	}
	m := semverRe.FindStringSubmatch(output)
	if m == nil {
		return "", fmt.Errorf("cannot read the version of %s from %q", binary, strings.TrimSpace(output))
	}
	v := m[0]
	if got, _ := strconv.Atoi(m[1]); got != major {
		return v, fmt.Errorf("%w: %s is %s, migrate-v4 needs a %d.x binary here (>= %s)", ErrBinaryTooOld, binary, v, major, min)
	}
	if compareSemver(v, min) < 0 {
		return v, fmt.Errorf("%w: %s is %s, need >= %s", ErrBinaryTooOld, binary, v, min)
	}
	return v, nil
}

func compareSemver(a, b string) int {
	pa, pb := semverRe.FindStringSubmatch(a), semverRe.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// checkDiskBeforeBackup applies the peak formula (see FreeSpaceMargin) with
// the dumps and the target estimated at the source size.
func checkDiskBeforeBackup(opts Options, backup, target string, size int64) error {
	s := float64(size)
	if sameFilesystem(existingAncestor(filepath.Dir(backup)), existingAncestor(filepath.Dir(target))) {
		return checkFree(opts, filepath.Dir(backup), FreeSpaceMargin*(s+s+s),
			"backup + dumps + max(working copy, target), each estimated at the source size")
	}
	if err := checkFree(opts, filepath.Dir(backup), FreeSpaceMargin*s, "the backup"); err != nil {
		return err
	}
	return checkFree(opts, filepath.Dir(target), FreeSpaceMargin*(s+s),
		"dumps + max(working copy, target), each estimated at the source size")
}

// checkDiskBeforeImport re-checks the target's filesystem once the dumps
// exist and the working copy is gone: the target is estimated at the larger
// of the source and the measured dumps.
func checkDiskBeforeImport(opts Options, target string, size, dumps int64) error {
	t := size
	if dumps > t {
		t = dumps
	}
	return checkFree(opts, filepath.Dir(target), FreeSpaceMargin*float64(t),
		fmt.Sprintf("the target, estimated at max(source %d, dumps %d)", size, dumps))
}

func checkFree(opts Options, dir string, need float64, what string) error {
	at := existingAncestor(dir)
	free, err := opts.DiskFree(at)
	if err != nil {
		return fmt.Errorf("cannot read free disk at %s: %w", at, err)
	}
	if float64(free) < need {
		return fmt.Errorf("%w at %s: %d bytes free, need %.0f (1.1 x %s)", ErrLowDisk, at, free, need, what)
	}
	return nil
}

// existingAncestor returns dir or its nearest existing parent.
func existingAncestor(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || d == filepath.Dir(d) {
			return d
		}
	}
}

func printPlan(out io.Writer, rep *Report) {
	fmt.Fprintf(out, "migrate-v4 plan (%s):\n", rep.Mode)
	for i, step := range rep.Plan {
		fmt.Fprintf(out, "  %d. %s\n", i+1, step)
	}
}

func credEnv(ep Endpoint) []string {
	var env []string
	if ep.User != "" {
		env = append(env, "SURREAL_USER="+ep.User)
	}
	if ep.Pass != "" {
		env = append(env, "SURREAL_PASS="+ep.Pass)
	}
	return env
}

// redact removes the credentials from command output before it is shown.
func redact(s string, ep Endpoint) string {
	if ep.Pass != "" {
		s = strings.ReplaceAll(s, ep.Pass, "<redacted>")
	}
	return s
}

func httpURL(endpoint string) string {
	e := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	e = strings.TrimSuffix(e, "/rpc")
	switch {
	case strings.HasPrefix(e, "ws://"):
		return "http://" + strings.TrimPrefix(e, "ws://")
	case strings.HasPrefix(e, "wss://"):
		return "https://" + strings.TrimPrefix(e, "wss://")
	}
	return e
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func infoKeys(ctx context.Context, sql SQL, ep Endpoint, ns, db, stmt, key string) ([]string, error) {
	res, err := sql.Query(ctx, ep, ns, db, stmt+";")
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return nil, nil
	}
	m, _ := res[0].(map[string]interface{})
	inner, _ := m[key].(map[string]interface{})
	keys := make([]string, 0, len(inner))
	for k := range inner {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

func firstResult(res []interface{}) []interface{} {
	if len(res) == 0 {
		return nil
	}
	rows, _ := res[0].([]interface{})
	return rows
}

func countOf(res []interface{}) int {
	rows := firstResult(res)
	if len(rows) == 0 {
		return 0
	}
	m, _ := rows[0].(map[string]interface{})
	switch n := m["n"].(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

func idsOf(res []interface{}) []string {
	var out []string
	for _, v := range firstResult(res) {
		out = append(out, fmt.Sprint(v))
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func firstWord(s string) string {
	for _, w := range strings.Fields(s) {
		w = strings.Trim(w, ".,;:!?\"'()[]{}")
		if len(w) >= 4 {
			return strings.ToLower(w)
		}
	}
	return ""
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `'`, `\'`) + "'"
}

// reapplyV8Value re-applies v8's kv_memories.value definition after an
// in-place upgrade. 3.x keeps it in a form it prints as `TYPE any FLEXIBLE`,
// which 4.x refuses to parse (the export/import path rewrites the dump
// instead; see dumpRewrites). The statement is an idempotent OVERWRITE, and at
// compatibility level 4 it gets its MIGRATE EXISTING ROWS clause like any
// migration statement.
func reapplyV8Value(ctx context.Context, sql SQL, ep Endpoint, snap *snapshot, rep *Report, out io.Writer) error {
	for _, t := range snap.tables {
		if t.table != "kv_memories" {
			continue
		}
		exec := sqlExecutor{sql: sql, ep: ep, ns: t.ns, db: t.db}
		rw := migrations.NewRewriter(ctx, exec)
		for _, stmt := range rw.Rewrite(ctx, migrations.KVValueFieldStatement, 8) {
			if _, err := sql.Query(ctx, ep, t.ns, t.db, stmt); err != nil {
				return fmt.Errorf("failed to re-apply kv_memories.value on %s/%s: %w", t.ns, t.db, err)
			}
		}
		msg := fmt.Sprintf("re-applied the v8 kv_memories.value definition on %s/%s", t.ns, t.db)
		rep.DumpRewrites = append(rep.DumpRewrites, msg)
		fmt.Fprintln(out, "  "+msg)
	}
	return nil
}

// sqlExecutor adapts SQL to migrations.Executor for one namespace/database.
type sqlExecutor struct {
	sql    SQL
	ep     Endpoint
	ns, db string
}

func (e sqlExecutor) Query(ctx context.Context, query string, _ map[string]interface{}) ([]map[string]interface{}, error) {
	res, err := e.sql.Query(ctx, e.ep, e.ns, e.db, query)
	if err != nil {
		return nil, err
	}
	var rows []map[string]interface{}
	for _, r := range firstResult(res) {
		if m, ok := r.(map[string]interface{}); ok {
			rows = append(rows, m)
		}
	}
	return rows, nil
}

// sourceCreds returns the operator's credentials for a local source, or an
// empty Endpoint to have random ones made up.
func sourceCreds(opts Options) Endpoint {
	if opts.SourceUser == "" || IsRemote(opts.Source) {
		return Endpoint{}
	}
	return Endpoint{User: opts.SourceUser, Pass: opts.SourcePass}
}

// isAuthError reports whether err is the server refusing credentials.
func isAuthError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 401") || strings.Contains(msg, "http 403") ||
		strings.Contains(msg, "authentication") || strings.Contains(msg, "not allowed")
}
