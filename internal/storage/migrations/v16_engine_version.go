package migrations

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration v16: record the engine, rebuild full-text indexes on 4.x.
//
// It was written as v15 on feat/surrealdb-4; feat/team-mode landed first
// with v15 (the team tables), so this one is v16.
//
// It does two things, and both are idempotent:
//
//  1. DDL: schema_version gains engine_major and engine_version, so a
//     datastore says which SurrealDB major last migrated it.
//  2. Data (ApplyEngineRecord): on a 4.x engine, REBUILD INDEX on every
//     FULLTEXT index, then record the engine. SurrealDB 4 changed the BM25
//     term weighting and documents that full-text indexes carried over from
//     3.x should be rebuilt; a rebuild of an index created on 4.x is
//     harmless.
//
// On 3.x it records the engine and does not rebuild. The 3.x scores are what
// the index already holds, so a rebuild there costs a full pass over every
// event for nothing. Because the major is recorded, the first start on a
// 4.x engine sees "recorded 3, running 4" and rebuilds then: that is the case
// an in-place upgrade of a datastore already at v16 produces, and
// ApplyEngineRecord runs at every start for exactly that reason.

// FullTextIndexes lists every FULLTEXT index the migrations define. A test
// asserts that no FULLTEXT statement is missing from it.
var FullTextIndexes = []struct {
	Table string
	Index string
}{
	{Table: "events", Index: "idx_events_content"},
}

// V16EngineVersion applies schema version 16.
type V16EngineVersion struct {
	*MigrationBase
}

// NewV16EngineVersion creates the v16 migration.
func NewV16EngineVersion(db *surrealdb.DB) Migration {
	return &V16EngineVersion{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V16EngineVersion) Version() int { return 16 }

// Description returns the migration description.
func (m *V16EngineVersion) Description() string {
	return "Recording the engine version and rebuilding full-text indexes on SurrealDB 4 (v16)"
}

// Apply executes the DDL half; the storage layer runs ApplyEngineRecord.
func (m *V16EngineVersion) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", 16, "description", m.Description())
	return m.ApplyVersion(ctx, 16)
}

func v16Statements() []SchemaElement {
	return []SchemaElement{
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE engine_major ON schema_version TYPE option<int>;`, OnTable: "schema_version"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE engine_version ON schema_version TYPE option<string>;`, OnTable: "schema_version"},
	}
}

// EngineRecord is what ApplyEngineRecord found and did.
type EngineRecord struct {
	Version       string
	Major         int
	PreviousMajor int
	Rebuilt       []string
}

// ApplyEngineRecord rebuilds the FULLTEXT indexes when the running engine is
// 4.x and the datastore was not last recorded on 4.x, then records the
// running engine in schema_version:current. engineVersion is what the
// connection reports ("4.0.1", "3.3.5"); an empty one is recorded as unknown
// and never triggers a rebuild.
func ApplyEngineRecord(ctx context.Context, exec Executor, engineVersion string) (*EngineRecord, error) {
	rec := &EngineRecord{Version: strings.TrimSpace(engineVersion), Major: EngineMajor(engineVersion)}

	rows, err := exec.Query(ctx, "SELECT engine_major FROM schema_version:current;", nil)
	if err == nil && len(rows) > 0 && rows[0]["engine_major"] != nil {
		// A major that does not decode reads as 0, "never recorded", which
		// errs on the side of a rebuild on 4.x.
		if prev, err := toInt(rows[0]["engine_major"]); err == nil {
			rec.PreviousMajor = prev
		}
	}

	if rec.Major >= 4 && rec.PreviousMajor < 4 {
		for _, fi := range FullTextIndexes {
			stmt := fmt.Sprintf("REBUILD INDEX IF EXISTS %s ON %s;", fi.Index, fi.Table)
			if _, err := exec.Query(ctx, stmt, nil); err != nil {
				if isMissingTableError(err) {
					continue
				}
				return rec, fmt.Errorf("failed to rebuild %s on %s: %w", fi.Index, fi.Table, err)
			}
			rec.Rebuilt = append(rec.Rebuilt, fi.Table+"."+fi.Index)
		}
	}

	if rec.Major == 0 {
		return rec, nil
	}
	if rec.Major == rec.PreviousMajor && len(rec.Rebuilt) == 0 {
		// Same major as recorded: still refresh the version string.
		_, err = exec.Query(ctx, "UPDATE schema_version:current SET engine_version = $v;", map[string]interface{}{"v": rec.Version})
		return rec, err
	}
	_, err = exec.Query(ctx,
		"UPDATE schema_version:current SET engine_major = $m, engine_version = $v;",
		map[string]interface{}{"m": rec.Major, "v": rec.Version})
	return rec, err
}

// EngineMajor returns the major of a SurrealDB version string ("4.0.1",
// "surrealdb-3.3.5", "v4.1.0"), or 0 when there is none.
func EngineMajor(version string) int {
	v := strings.TrimSpace(version)
	v = strings.TrimPrefix(v, "surrealdb-")
	v = strings.TrimPrefix(v, "v")
	major, _, _ := strings.Cut(v, ".")
	if major == "" {
		return 0
	}
	n := 0
	for _, r := range major {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
