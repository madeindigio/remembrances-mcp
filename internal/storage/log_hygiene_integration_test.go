//go:build integration

package storage

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// TestRepairMigrationAndDetectionLogsNeverNameLabelsOrgsOrRecords is the log
// hygiene check for the paths this branch owns: the v13 migration, startup
// detection, the repair, reembed, and the remote result normaliser and decoder they
// read through. What those write (logs at every level, the startup notice
// on stderr, the MCP instructions line) carries counts and fixed codes only.
// A store with a quarantined label goes through the migration, startup, the
// repair, a typed remote-normaliser read, a detection that fails and a
// reembed to another width; no
// label, foreign subject, org id or name, or record id may appear. General
// storage logging elsewhere is a separate, documented follow-up.
func TestRepairMigrationAndDetectionLogsNeverNameLabelsOrgsOrRecords(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	t.Cleanup(ClearDegraded)

	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, []legacyKV{
		{"zelda-private-label", "z1"}, {"zelda-private-label", "z2"}, {"bob", "b1"}, {"", "o1"},
	})
	if err := st.applyMigration(ctx, 13); err != nil {
		t.Fatalf("v13 DDL failed: %v", err)
	}
	for _, q := range []string{
		"CREATE org:foreignorgx SET name = 'foreign-org-name', status = 'active';",
		"CREATE app_user:legacy_zelda_private_label SET org = org:foreignorgx, subject = 'secret-subject-x', active = true;",
	} {
		if _, err := st.query(ctx, q, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}

	// The migration quarantines the label.
	report, err := migrations.ApplyV13Data(ctx, st, migrations.V13Options{BatchSize: 1})
	if err != nil {
		t.Fatalf("v13 data phase failed: %v", err)
	}
	if report.Quarantined["zelda-private-label"] == "" {
		t.Fatalf("the scenario needs the label quarantined: %+v", report.Quarantined)
	}
	if err := st.setSchemaVersion(ctx, 13); err != nil {
		t.Fatalf("set version: %v", err)
	}

	// Startup: v14, the fact index re-cut and the detection.
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup failed: %v", err)
	}
	// What startup tells the operator: the stderr notice and the line
	// appended to the MCP instructions are the same string.
	notices := []string{StartupNotice()}
	if notices[0] == "" {
		t.Fatal("the scenario needs a startup notice")
	}
	// The repair, as repair-v13 runs it, quarantines the label again.
	if _, err := st.RepairV13(ctx); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	// Typed reads through the remote normaliser and decoder (record ids,
	// datetimes, decodeResult) with DEBUG on.
	bob := as(&principal.Principal{Org: migrations.LegacyOrgID, User: "app_user:legacy_bob",
		WriteScope: "mem_scope:legacy_personal_bob", LegacyUserID: "bob"})
	if _, _, err := st.ListChanges(bob, "", "", 50); err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	jobID, err := st.CreateIndexingJob(bob, &treesitter.IndexingJob{ProjectID: "p1", ProjectPath: "/tmp/p1", Status: treesitter.IndexingStatus("pending")})
	if err != nil {
		t.Fatalf("CreateIndexingJob: %v", err)
	}
	if _, err := st.GetIndexingJob(bob, jobID); err != nil {
		t.Fatalf("GetIndexingJob: %v", err)
	}
	if _, err := st.ListFacts(bob, ""); err != nil {
		t.Fatalf("ListFacts: %v", err)
	}
	// A detection that fails: the unassigned scope now belongs to the foreign org.
	if _, err := st.query(ctx, "UPDATE mem_scope:legacy_unassigned SET org = org:foreignorgx;", nil); err != nil {
		t.Fatalf("fixture failed: %v", err)
	}
	strandKV(t, st, []string{"o1"})
	ClearDegraded()
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup failed: %v", err)
	}
	if got := DegradedReason(); got != DegradedV13RepairCheckFailed {
		t.Errorf("the failing detection must set exactly %q, got %q", DegradedV13RepairCheckFailed, got)
	}
	if !strings.Contains(logs.String(), "reason="+DegradedV13RepairCheckFailed) {
		t.Error("the failing detection did not log its fixed reason")
	}
	notices = append(notices, StartupNotice())

	// reembed, as `remembrances-mcp reembed` runs it, over a store whose
	// vectors carry the label in their content.
	if err := st.IndexVector(bob, "", "zelda-private-label vector content", vec(3), nil); err != nil {
		t.Fatalf("IndexVector: %v", err)
	}
	// A long one, so the pieces pass (v18) runs over the label too.
	longLabel := strings.Repeat("zelda-private-label long vector content. ", 20)
	if err := st.IndexVector(bob, "", longLabel, vec(4), nil); err != nil {
		t.Fatalf("IndexVector: %v", err)
	}
	withDimension(t, 384)
	if _, err := st.PlanReembed(ctx, 384, piecesTestSize); err != nil {
		t.Fatalf("PlanReembed: %v", err)
	}
	if _, err := st.Reembed(ctx, migrations.ReembedOptions{Dimension: 384, Embed: bagEmbed(384),
		Pieces: bagPiecesFunc(piecesTestSize), PieceSize: piecesTestSize}); err != nil {
		t.Fatalf("Reembed: %v", err)
	}
	if !strings.Contains(logs.String(), "reembed: table done") || !strings.Contains(logs.String(), "reembed: pieces done") {
		t.Error("reembed did not log; the check would be vacuous")
	}
	if err := st.CheckEmbeddingDimension(ctx); err != nil {
		t.Fatalf("after reembed: %v", err)
	}

	out := logs.String()
	if !strings.Contains(out, "label-quarantined") {
		t.Errorf("the quarantine was not logged at all; the check would be vacuous:\n%s", out)
	}
	if !strings.Contains(out, "NORMALIZE") && !strings.Contains(out, "decodeResult") && os.Getenv("SURREALDB_URL") != "" {
		t.Error("the remote normaliser and decoder did not log at all; the check would be vacuous")
	}
	forbidden := []string{
		"zelda", "bob", "secret-subject-x", "foreignorgx", "foreign-org-name", "legacy_zelda",
		"kv_memories:", "app_user:", "mem_scope:", "org:", "code_indexing_jobs:",
		"vector_memories:", "vector_pieces:",
	}
	for _, secret := range forbidden {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, secret) {
				t.Errorf("a log line names %q: %s", secret, line)
			}
		}
		for _, notice := range notices {
			if strings.Contains(notice, secret) {
				t.Errorf("the startup notice (stderr and MCP instructions) names %q: %s", secret, notice)
			}
		}
	}
}
