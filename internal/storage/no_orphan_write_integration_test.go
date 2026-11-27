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
