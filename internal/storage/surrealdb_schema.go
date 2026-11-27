// Package storage provides schema management for SurrealDB.
// This file contains the main schema initialization and migration logic.
// Embedded mode migrations are in surrealdb_schema_embedded.go
package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// TargetSchemaVersion is the schema version a current binary migrates to.
// v13 adds the tenant, scope, principal and validity model and is one-way:
// there is no v13 to v12 path and none will be written. v14 adds the change
// feed sequence RM-9 orders the feed by.
const TargetSchemaVersion = migrations.TargetVersion

// InitializeSchema creates all required tables and indexes
func (s *SurrealDBStorage) InitializeSchema(ctx context.Context) error {
	slog.Info("Initializing SurrealDB schema...")

	// First, ensure schema_version table exists to track migrations
	err := s.ensureSchemaVersionTable(ctx)
	if err != nil {
		return fmt.Errorf("failed to create schema version table: %w", err)
	}

	// Get current schema version
	currentVersion, err := s.getCurrentSchemaVersion(ctx)
	if err != nil {
		return fmt.Errorf("failed to get current schema version: %w", err)
	}

	// Run migrations if needed
	targetVersion := TargetSchemaVersion
	if currentVersion < targetVersion {
		slog.Info("Running schema migrations", "from", currentVersion, "to", targetVersion)
		err = s.runMigrations(ctx, currentVersion, targetVersion)
		if err != nil {
			return fmt.Errorf("failed to run migrations: %w", err)
		}
	} else {
		slog.Info("Schema is up to date", "version", currentVersion)
	}

	// Once the store is at v13 or later the v13 data model is in force, and a
	// store migrated by the defective v2.4.0 data phase needs the repair.
	if max(currentVersion, targetVersion) >= 13 {
		s.repairV13AtStartup(ctx)
	}
	if max(currentVersion, targetVersion) >= 14 {
		s.repairFactIndexAtStartup(ctx)
	}

	slog.Info("Schema initialization completed")
	return nil
}

// Degraded codes are the only thing /health says about a failed startup
// repair. /health is unauthenticated, and a repair error can carry another
// tenant's org id, record ids or legacy user subjects, so the details go to
// the ERROR log and the endpoint gets a fixed code.
const (
	DegradedV13Repair       = "v13-repair"
	DegradedFactIndexRepair = "fact-index-repair"
)

var (
	degradedMu    sync.Mutex
	degradedCodes = map[string]bool{}
)

// DegradedReason returns the degraded codes, sorted and comma separated, or
// "" when the process is not degraded.
func DegradedReason() string {
	degradedMu.Lock()
	defer degradedMu.Unlock()
	codes := make([]string, 0, len(degradedCodes))
	for c := range degradedCodes {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	return strings.Join(codes, ", ")
}

// MarkDegraded adds a degraded code; codes accumulate, a repeat is a no-op.
func MarkDegraded(code string) {
	degradedMu.Lock()
	defer degradedMu.Unlock()
	degradedCodes[code] = true
}

// ClearDegraded removes every degraded code. It exists for tests.
func ClearDegraded() {
	degradedMu.Lock()
	defer degradedMu.Unlock()
	degradedCodes = map[string]bool{}
}

// repairV13AtStartup heals the rows and indexes the defective v13 data phase of
// v2.4.0 left behind (see migrations.RepairV13). A failure is logged and does
// not stop the server: the store was serving before the repair existed, and
// the repair is idempotent, so the next start retries it.
func (s *SurrealDBStorage) repairV13AtStartup(ctx context.Context) {
	report, err := s.RepairV13(ctx)
	if err != nil {
		// Name exactly what is still wrong: the rows that stay hidden, per
		// table, and the constraints that are still missing.
		args := []any{"error", err}
		if report != nil {
			args = append(args,
				"rows_without_org_id", report.StrandedRows,
				"missing_constraints", report.MissingConstraints(ctx, s))
		}
		slog.Error("v13 startup repair failed; rows without org_id stay hidden by every tenancy filter and the listed constraints stay missing until a start succeeds", args...)
		MarkDegraded(DegradedV13Repair)
		return
	}
	if report.Busy {
		slog.Info("v13 startup repair skipped: another process holds the repair lock and is doing the work")
		return
	}
	if !report.NeedsRepair() {
		return
	}
	total := 0
	for _, n := range report.StrandedRows {
		total += n
	}
	slog.Info("v13 startup repair applied",
		"recovered_rows", total,
		"rows_per_table", report.StrandedRows,
		"principals_created", report.PrincipalsCreated,
		"duplicate_clusters", report.DuplicateClusters,
		"indexes_rebuilt", report.IndexesRebuilt)
}

// repairFactIndexAtStartup gives a store that reached v14 before the fact
// index was re-cut the scoped index fresh stores get (see
// migrations.RepairFactIndex). Like the v13 repair, a failure is logged and the
// next start retries it.
func (s *SurrealDBStorage) repairFactIndexAtStartup(ctx context.Context) {
	report, err := migrations.RepairFactIndex(ctx, s)
	if err != nil {
		slog.Error("fact index startup repair failed; until a start succeeds a second save of a fact key may be refused by the old index",
			"missing_constraint", migrations.FactIndexStatement,
			"legacy_constraint", migrations.LegacyFactIndex+" ON kv_memories FIELDS user_id, key UNIQUE",
			"error", err)
		MarkDegraded(DegradedFactIndexRepair)
		return
	}
	if report.Defined || report.LegacyRemoved {
		slog.Info("fact index startup repair applied",
			"defined", migrations.FactIndex, "defined_now", report.Defined,
			"removed", migrations.LegacyFactIndex, "removed_now", report.LegacyRemoved)
	}
}

// RepairV13 runs the v13 startup repair and returns what it did. It is exposed
// so tests and operators can run it and inspect the result directly.
func (s *SurrealDBStorage) RepairV13(ctx context.Context) (*migrations.V13RepairReport, error) {
	return migrations.RepairV13(ctx, s, migrations.V13Options{})
}

// ensureSchemaVersionTable creates the schema_version table if it doesn't exist
func (s *SurrealDBStorage) ensureSchemaVersionTable(ctx context.Context) error {
	// First check if the table exists
	exists, err := s.checkTableExists(ctx, "schema_version")
	if err != nil {
		// If we can't check, try to create anyway
		slog.Warn("Could not check if schema_version table exists", "error", err)
	}

	if !exists {
		// Create the schema version table
		_, err := s.query(ctx, `
			DEFINE TABLE schema_version SCHEMAFULL;
			DEFINE FIELD version ON schema_version TYPE int;
			DEFINE FIELD applied_at ON schema_version TYPE datetime VALUE time::now();
		`, nil)

		if err != nil {
			// Check if it's an "already exists" error
			if s.isAlreadyExistsError(err) {
				slog.Debug("Schema version table already exists, continuing...")
				return nil
			}
			return fmt.Errorf("failed to create schema_version table: %w", err)
		}
		slog.Info("Created schema_version table")
	} else {
		slog.Debug("Schema version table already exists")
	}

	return nil
}

// getCurrentSchemaVersion returns the current schema version, 0 if no version is set
func (s *SurrealDBStorage) getCurrentSchemaVersion(ctx context.Context) (int, error) {
	// Query the single version record with fixed ID
	result, err := s.query(ctx, `
		SELECT * FROM schema_version:current;
	`, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to query schema version: %w", err)
	}

	if result == nil || len(*result) == 0 {
		return 0, nil // No version set, start from 0
	}

	queryResult := (*result)[0]
	if queryResult.Status != "OK" || queryResult.Result == nil || len(queryResult.Result) == 0 {
		return 0, nil // No version set, start from 0
	}

	raw := queryResult.Result[0]["version"]
	switch v := raw.(type) {
	case float64:
		return int(v), nil
	case float32:
		return int(v), nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case uint64:
		return int(v), nil
	case string:
		// Try to parse numeric string
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed, nil
		}
		return 0, fmt.Errorf("invalid version format in schema_version table: non-numeric string")
	default:
		return 0, fmt.Errorf("invalid version format in schema_version table")
	}
}

// setSchemaVersion updates the schema version
func (s *SurrealDBStorage) setSchemaVersion(ctx context.Context, version int) error {
	// Use UPSERT with a fixed ID to ensure only one version record exists
	_, err := s.query(ctx, `
		UPSERT schema_version:current SET version = $version;
	`, map[string]interface{}{
		"version": version,
	})
	return err
}

// runMigrations executes migrations from currentVersion to targetVersion
func (s *SurrealDBStorage) runMigrations(ctx context.Context, currentVersion, targetVersion int) error {
	for version := currentVersion; version < targetVersion; version++ {
		nextVersion := version + 1
		slog.Info("Applying migration", "version", nextVersion)

		err := s.applyMigrationWithData(ctx, nextVersion, migrations.V13Options{})
		if err != nil {
			return fmt.Errorf("failed to apply migration to version %d: %w", nextVersion, err)
		}

		err = s.setSchemaVersion(ctx, nextVersion)
		if err != nil {
			return fmt.Errorf("failed to update schema version to %d: %w", nextVersion, err)
		}
	}
	return nil
}

// applyMigration applies a specific migration version using the new migration structure
func (s *SurrealDBStorage) applyMigration(ctx context.Context, version int) error {
	// For embedded mode, we need to use a different approach
	// Migrations need to be executed through our query helper
	if s.useEmbedded {
		return s.applyMigrationEmbedded(ctx, version)
	}

	// Remote mode: use traditional migrations with s.db
	var migration migrations.Migration

	switch version {
	case 1:
		migration = migrations.NewMigrationV1(s.db)
	case 2:
		migration = migrations.NewMigrationV2(s.db)
	case 3:
		migration = migrations.NewMigrationV3(s.db)
	case 4:
		migration = migrations.NewMigrationV4(s.db)
	case 5:
		migration = migrations.NewMigrationV5(s.db)
	case 6:
		migration = migrations.NewV6DocumentChunks(s.db)
	case 7:
		migration = migrations.NewV7FlexibleMetadataFix(s.db)
	case 8:
		migration = migrations.NewV8FlexibleKVValue(s.db)
	case 9:
		migration = migrations.NewV9CodeIndexing(s.db)
	case 10:
		migration = migrations.NewV10CodeChunks(s.db)
	case 11:
		migration = migrations.NewV11Events(s.db)
	case 12:
		migration = migrations.NewV12CodeProjectsWatcher(s.db)
	case 13:
		migration = migrations.NewV13TenantScopePrincipal(s.db)
	case 14:
		migration = migrations.NewV14ChangeFeed(s.db)
	default:
		return fmt.Errorf("unknown migration version: %d", version)
	}

	return migration.Apply(ctx, s.db)
}

// applyMigration applies the DDL for a version and, for v13, the data half.
// The data half is executed identically by both paths through the Executor
// interface, which is what keeps one SurrealQL dialect in the code base.
func (s *SurrealDBStorage) applyMigrationWithData(ctx context.Context, version int, opts migrations.V13Options) error {
	if err := s.applyMigration(ctx, version); err != nil {
		return err
	}
	if version != 13 {
		return nil
	}

	report, err := migrations.ApplyV13Data(ctx, s, opts)
	if err != nil {
		return err
	}
	slog.Info("Migration v13 data phase complete",
		"legacy_principals", len(report.LegacyUsers),
		"tables", len(report.RowsPerTable),
		"deduplicated_tables", len(report.DuplicateClusters))
	return nil
}

// V13DryRun reports what the v13 data phase would do without writing anything:
// the legacy principals it would create, the per-table row counts it would
// touch and any slug collision that would abort the run.
func (s *SurrealDBStorage) V13DryRun(ctx context.Context) (*migrations.V13Report, error) {
	return migrations.ApplyV13Data(ctx, s, migrations.V13Options{DryRun: true})
}

// checkTableExists checks if a table exists
func (s *SurrealDBStorage) checkTableExists(ctx context.Context, tableName string) (bool, error) {
	if s.useEmbedded {
		// For embedded mode, try a simple query on the table
		result, err := s.query(ctx, fmt.Sprintf("SELECT * FROM %s LIMIT 1", tableName), nil)
		if err != nil {
			// If error contains "table" and "not found" or similar, table doesn't exist
			errStr := err.Error()
			if strings.Contains(errStr, "does not exist") || strings.Contains(errStr, "not found") {
				return false, nil
			}
			// Other error
			return false, err
		}
		// If query succeeded, table exists
		return result != nil, nil
	}

	// Remote mode: use migration base
	migrationBase := migrations.NewMigrationBase(s.db)
	return migrationBase.CheckTableExists(ctx, tableName)
}

// isAlreadyExistsError checks if an error is due to an element already existing
func (s *SurrealDBStorage) isAlreadyExistsError(err error) bool {
	if err == nil {
		return false
	}

	errStr := err.Error()
	// Check for common "already exists" error messages
	return strings.Contains(errStr, "already exists") ||
		strings.Contains(errStr, "already defined") ||
		strings.Contains(errStr, "duplicate")
}
