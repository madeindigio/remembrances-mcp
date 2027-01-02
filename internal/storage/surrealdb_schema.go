// Package storage provides schema management for SurrealDB.
// This file contains the main schema initialization and migration logic.
// Embedded mode migrations are in surrealdb_schema_embedded.go
package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// TargetSchemaVersion is the schema version a current binary migrates to.
// v13 adds the tenant, scope, principal and validity model and is one-way:
// there is no v13 to v12 path and none will be written. v14 adds the change
// feed sequence RM-9 orders the feed by. v15 adds the OSS team mode tables,
// v16 records the engine and v17 adds the kb_doc document table.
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
	if currentVersion > TargetSchemaVersion {
		slog.Warn(NewerSchemaWarning, "reason", DegradedNewerSchema, "version", currentVersion, "known", TargetSchemaVersion)
		MarkDegraded(DegradedNewerSchema)
	}

	// Refuse a store built at another embedding width before anything is
	// written to it: a migration would render the configured width into new
	// field types next to indexes at the old one, and every write would be
	// padded or truncated into the wrong space. Re-embedding is the
	// operator-run `remembrances-mcp reembed`.
	vectorColumns, err := s.checkEmbeddingDimension(ctx, currentVersion)
	if err != nil {
		return err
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
		// v16 ran on an earlier start, possibly on another engine major (an
		// in-place upgrade from 3.x): recordEngine rebuilds the full-text
		// indexes the first time it sees a 4.x engine.
		if currentVersion >= 16 {
			if err := s.recordEngine(ctx); err != nil {
				return fmt.Errorf("failed to record the engine version: %w", err)
			}
		}
	}

	// They only make writes slow, so the server starts all the same.
	if failed := migrations.RedefineTypedVectorColumns(ctx, s, vectorColumns); len(failed) > 0 {
		slog.Warn("typed vector columns stay, and updates are slow", "reason", "typed-vector-columns", "tables", failed)
	}

	// Once the store is at v13 or later the v13 data model is in force, and a
	// store migrated by the defective v2.4.0 data phase needs the repair. The
	// repair is run by the operator (`remembrances-mcp repair-v13`); startup
	// only detects the need, and writes nothing.
	if max(currentVersion, targetVersion) >= 13 {
		s.detectV13RepairAtStartup(ctx)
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
	DegradedV13RepairNeeded = "v13-repair-needed"
	// DegradedV13RepairCheckFailed: startup could not tell whether memories
	// are hidden.
	DegradedV13RepairCheckFailed = "v13-repair-check-failed"
	DegradedFactIndexRepair      = "fact-index-repair"
	// DegradedNewerSchema: a later release migrated the store. The server
	// works with it, because going back a version can be on purpose.
	DegradedNewerSchema = "newer-schema"
)

// NewerSchemaWarning is what a program says when it opens such a store.
const NewerSchemaWarning = "the datastore has a newer schema than this release knows; use the release that migrated it, or a later one"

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
	v13HiddenCount.Store(0)
	v13QuarantinedCount.Store(0)
}

// v13HiddenCount is what startup's detection counted: the rows the repair
// would recover plus the quarantined rows it would leave for an operator;
// v13QuarantinedCount is the quarantined part.
var v13HiddenCount, v13QuarantinedCount atomic.Int64

// StartupNotice is the one line an operator sees when startup found the v13
// repair owed, or could not check: on stderr and at the end of the MCP server
// instructions. It carries a count and the command, never an identifier.
// It is "" when there is nothing to say.
func StartupNotice() string {
	degradedMu.Lock()
	failed, needed := degradedCodes[DegradedV13RepairCheckFailed], degradedCodes[DegradedV13RepairNeeded]
	degradedMu.Unlock()
	switch {
	case failed:
		return "Could not check for hidden memories; see the log"
	case needed && v13HiddenCount.Load() > 0:
		notice := fmt.Sprintf("%d hidden rows found from an older version: run remembrances-mcp repair-v13 --dry-run", v13HiddenCount.Load())
		if q := v13QuarantinedCount.Load(); q > 0 {
			notice += fmt.Sprintf(" (%d need manual attention)", q)
		}
		return notice
	case needed:
		return "The v13 memory repair has unfinished steps: run remembrances-mcp repair-v13 --dry-run"
	}
	return ""
}

// detectV13RepairAtStartup runs the read-only part of the v13 repair plan.
// When rows are hidden (recoverable or quarantined), a repair step is
// pending or a hash index is missing, it marks the process degraded with
// DegradedV13RepairNeeded and logs the counts. A failure to detect marks
// DegradedV13RepairCheckFailed instead: no claim is made that memories are
// hidden, and the log, without the error text, points at the dry run.
func (s *SurrealDBStorage) detectV13RepairAtStartup(ctx context.Context) {
	plan, err := migrations.PlanV13Repair(ctx, s, false)
	if err != nil {
		// No error text: it can name a legacy label, an org or a record.
		// repair-v13 --dry-run --verbose shows it to the operator.
		slog.Error("could not check whether memories from v2.4.0 are hidden; run remembrances-mcp repair-v13 --dry-run --verbose",
			"reason", DegradedV13RepairCheckFailed)
		MarkDegraded(DegradedV13RepairCheckFailed)
		return
	}
	if !plan.Needed() {
		return
	}
	quarantined := 0
	for _, n := range plan.Quarantined {
		quarantined += n
	}
	hidden := plan.Total() + quarantined
	v13HiddenCount.Store(int64(hidden))
	v13QuarantinedCount.Store(int64(quarantined))
	MarkDegraded(DegradedV13RepairNeeded)
	slog.Warn("memories from an older version are hidden; run remembrances-mcp repair-v13 --dry-run",
		"hidden_rows", hidden, "recoverable_rows", plan.Total(), "quarantined_labels", len(plan.Quarantined),
		"pending_steps", len(plan.PendingSteps), "missing_indexes", len(plan.MissingIndexes))
}

// V13RepairNeeded reports whether startup found work for repair-v13.
func V13RepairNeeded() bool {
	degradedMu.Lock()
	defer degradedMu.Unlock()
	return degradedCodes[DegradedV13RepairNeeded]
}

// PlanV13Repair computes the full, read-only repair plan.
func (s *SurrealDBStorage) PlanV13Repair(ctx context.Context) (*migrations.V13RepairPlan, error) {
	return migrations.PlanV13Repair(ctx, s, true)
}

// repairFactIndexAtStartup gives a store that reached v14 before the fact
// index was re-cut the scoped index fresh stores get (see
// migrations.RepairFactIndex). Like the v13 repair, a failure is logged and the
// next start retries it.
func (s *SurrealDBStorage) repairFactIndexAtStartup(ctx context.Context) {
	report, err := migrations.RepairFactIndex(ctx, s)
	if err != nil {
		// No error text: an index build error can quote record ids.
		slog.Error("fact index startup repair failed; until a start succeeds a second save of a fact key may be refused by the old index",
			"reason", DegradedFactIndexRepair,
			"missing_constraint", migrations.FactIndex, "legacy_constraint", migrations.LegacyFactIndex)
		MarkDegraded(DegradedFactIndexRepair)
		return
	}
	if report.Defined || report.LegacyRemoved {
		slog.Info("fact index startup repair applied",
			"defined", migrations.FactIndex, "defined_now", report.Defined,
			"removed", migrations.LegacyFactIndex, "removed_now", report.LegacyRemoved)
	}
}

// RepairV13 runs the v13 data repair under its lease and returns what it did.
// The repair-v13 subcommand calls it; startup never does.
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

// SchemaVersion returns the datastore's schema version, 0 when none is set.
// It only reads: a store that was never initialised has no schema_version
// table, and that reads as 0.
func (s *SurrealDBStorage) SchemaVersion(ctx context.Context) (int, error) {
	v, err := s.getCurrentSchemaVersion(ctx)
	if err != nil && strings.Contains(err.Error(), "does not exist") {
		return 0, nil
	}
	return v, err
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

	version, err := ToInt(queryResult.Result[0]["version"])
	if err != nil {
		return 0, fmt.Errorf("invalid version format in schema_version table: %w", err)
	}
	return version, nil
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
	case 15:
		migration = migrations.NewV15TeamMode(s.db)
	case 16:
		migration = migrations.NewV16EngineVersion(s.db)
	case 17:
		migration = migrations.NewV17KBDoc(s.db)
	case 18:
		migration = migrations.NewV18MemoryPieces(s.db)
	case 19:
		migration = migrations.NewV19GrantPerms(s.db)
	case 20:
		migration = migrations.NewV20FeedLease(s.db)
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
	if version == 16 {
		return s.recordEngine(ctx)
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

// recordEngine runs migrations.ApplyEngineRecord against this connection.
func (s *SurrealDBStorage) recordEngine(ctx context.Context) error {
	version, err := s.EngineVersion(ctx)
	if err != nil {
		slog.Warn("could not read the engine version; it is not recorded", "error", err)
		version = ""
	}
	rec, err := migrations.ApplyEngineRecord(ctx, s, version)
	if err != nil {
		return err
	}
	if len(rec.Rebuilt) > 0 {
		slog.Info("Rebuilt full-text indexes for the SurrealDB 4 BM25 scoring",
			"engine", rec.Version, "previous_major", rec.PreviousMajor, "indexes", rec.Rebuilt)
	}
	return nil
}
