//go:build integration

package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// TestNoWriteCanLeaveAMemoryRowWithoutOrg is the evidence the startup sweep's
// cutoff rests on. On a migrated store every memory table defines org_id as
// a required record<org>, so the engine refuses any write that would leave
// it NONE; the SCHEMALESS edge tables enforce the defined field too, on
// RELATE and on UPDATE. Every storage write path also sets org_id through
// tenancy contentFields, so a row without org_id can only predate v13 or
// come from the v2.4.0 defect.
func TestNoWriteCanLeaveAMemoryRowWithoutOrg(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}

	for _, table := range migrations.MemoryTables {
		rows, err := st.Query(ctx, fmt.Sprintf(
			"RETURN [{ def: (INFO FOR TABLE %s).fields.org_id }];", table), nil)
		if err != nil || len(rows) == 0 {
			t.Fatalf("INFO FOR TABLE %s failed: %v", table, err)
		}
		def := fmt.Sprint(rows[0]["def"])
		if !strings.Contains(def, "TYPE record<org>") || strings.Contains(def, "option<") {
			t.Errorf("%s: org_id is not a required record<org>: %s", table, def)
		}
	}

	for _, table := range migrations.EdgeTables {
		if _, err := st.query(ctx, fmt.Sprintf(
			"RELATE org:legacy->%s->org:legacy SET from_entity = 'x';", table), nil); err == nil {
			t.Errorf("%s accepted an edge without org_id", table)
		}
		if _, err := st.query(ctx, fmt.Sprintf(
			"RELATE org:legacy->%s:probe->org:legacy SET org_id = org:legacy, scope = mem_scope:legacy_unassigned;", table), nil); err != nil {
			t.Fatalf("%s refused a valid edge: %v", table, err)
		}
		if _, err := st.query(ctx, fmt.Sprintf("UPDATE %s:probe SET org_id = NONE;", table), nil); err == nil {
			t.Errorf("%s let an update remove org_id", table)
		}
		rows, err := st.Query(ctx, fmt.Sprintf("SELECT count() AS n FROM %s WHERE org_id = NONE GROUP ALL;", table), nil)
		if err != nil {
			t.Fatalf("count on %s failed: %v", table, err)
		}
		if len(rows) > 0 && toIntValue(rows[0]["n"]) != 0 {
			t.Errorf("%s holds a row without org_id", table)
		}
	}
}

// TestV13TightenRefusesWritesWithoutOrg answers the cutoff question at the
// point v13 itself leaves the store, before v14: once tightenColumns has run,
// a write that omits org_id, sets it to NONE, or unsets it on an existing row
// is refused. That is the state a v2.4.0 binary leaves too (its v13 ran
// tightenColumns), so neither it nor this release can write an org-less
// memory row; nor can an older binary, whose writes carry no org_id and are
// refused the same way.
func TestV13TightenRefusesWritesWithoutOrg(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	for version := 1; version <= 13; version++ {
		if err := st.applyMigrationWithData(ctx, version, migrations.V13Options{}); err != nil {
			t.Fatalf("v%d failed: %v", version, err)
		}
	}
	if _, err := st.query(ctx, `
CREATE kv_memories:ok SET user_id = 'u', key = 'k', value = 'v', org_id = org:legacy,
	scope = mem_scope:legacy_unassigned, content_hash = 'h';`, nil); err != nil {
		t.Fatalf("a write with an org was refused: %v", err)
	}

	for name, stmt := range map[string]string{
		"pre-v13 style write, no org_id": "CREATE kv_memories SET user_id = 'u', key = 'old', value = 'v', content_hash = 'h';",
		"explicit org_id NONE":           "CREATE kv_memories SET user_id = 'u', key = 'none', value = 'v', org_id = NONE, scope = mem_scope:legacy_unassigned, content_hash = 'h';",
		"update to NONE":                 "UPDATE kv_memories:ok SET org_id = NONE;",
		"unset":                          "UPDATE kv_memories:ok UNSET org_id;",
	} {
		_, err := st.query(ctx, stmt, nil)
		if err == nil || !strings.Contains(err.Error(), "org_id") {
			t.Errorf("%s: expected a refusal naming org_id, got %v", name, err)
		}
	}
	// An org without a scope is refused too, so no row can have org_id set
	// and scope NONE (the v2.4.0 backfill also set both in one UPDATE).
	for name, stmt := range map[string]string{
		"org without scope": "CREATE kv_memories SET user_id = 'u', key = 'noscope', value = 'v', org_id = org:legacy, content_hash = 'h';",
		"scope to NONE":     "UPDATE kv_memories:ok SET scope = NONE;",
	} {
		_, err := st.query(ctx, stmt, nil)
		if err == nil || !strings.Contains(err.Error(), "scope") {
			t.Errorf("%s: expected a refusal naming scope, got %v", name, err)
		}
	}
	rows, err := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if err != nil {
		t.Fatalf("count failed: %v", err)
	}
	if len(rows) > 0 && toIntValue(rows[0]["n"]) != 0 {
		t.Errorf("a row without org_id was stored: %v", rows)
	}
}
