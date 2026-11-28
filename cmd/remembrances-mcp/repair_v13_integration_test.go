//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// repairTarget is one datastore the subcommand and the test open in turn:
// an embedded store on disk, or a database on the remote SURREALDB_URL.
type repairTarget struct {
	flags []string
	cfg   *storage.ConnectionConfig
}

func newRepairTarget(t *testing.T) repairTarget {
	t.Helper()
	db := fmt.Sprintf("r%d", time.Now().UnixNano())
	if url := os.Getenv("SURREALDB_URL"); url != "" {
		user, pass := envOr("SURREALDB_USER", "root"), envOr("SURREALDB_PASS", "root")
		return repairTarget{
			flags: []string{"--surrealdb-url", url, "--surrealdb-user", user, "--surrealdb-pass", pass,
				"--surrealdb-namespace", "itest", "--surrealdb-database", db},
			cfg: &storage.ConnectionConfig{URL: url, Username: user, Password: pass, Namespace: "itest",
				Database: db, UseEmbeddedLibs: true, Timeout: 60 * time.Second},
		}
	}
	path := t.TempDir() + "/store.db"
	return repairTarget{
		flags: []string{"--db-path", path, "--surrealdb-namespace", "itest", "--surrealdb-database", db},
		cfg:   &storage.ConnectionConfig{DBPath: path, Namespace: "itest", Database: db, UseEmbeddedLibs: true, Timeout: 60 * time.Second},
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// with opens the datastore, runs fn and closes it, so the subcommand can
// open it next (the embedded store allows one process at a time).
func (r repairTarget) with(t *testing.T, fn func(st *storage.SurrealDBStorage)) {
	t.Helper()
	st := storage.NewSurrealDBStorage(r.cfg)
	if err := connectWithRetry(context.Background(), st, r.cfg.URL == ""); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	defer func() { _ = st.Close() }()
	fn(st)
}

func mustQuery(t *testing.T, st *storage.SurrealDBStorage, q string, p map[string]interface{}) []map[string]interface{} {
	t.Helper()
	rows, err := st.Query(context.Background(), q, p)
	if err != nil {
		t.Fatalf("query failed: %v\n  %s", err, q)
	}
	return rows
}

// seedHiddenMemories leaves the store the way v2.4.0 did: migrated, with
// rows that have no org or scope. alice has three, one of whose keys was
// saved again while hidden; bob has two; two have no label.
func seedHiddenMemories(t *testing.T, st *storage.SurrealDBStorage) {
	t.Helper()
	ctx := context.Background()
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for _, q := range []string{
		"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE option<record<org>>;",
		"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE option<record<mem_scope>>;",
		"DEFINE FIELD OVERWRITE content_hash ON kv_memories TYPE option<string>;",
		"DEFINE FIELD OVERWRITE version ON kv_memories TYPE option<int>;",
	} {
		mustQuery(t, st, q, nil)
	}
	for _, r := range []struct{ uid, key string }{
		{"alice", "a1"}, {"alice", "a2"}, {"alice", "a3"}, {"bob", "b1"}, {"bob", "b2"}, {"", "o1"}, {"", "o2"},
	} {
		q := "CREATE kv_memories SET user_id = $uid, key = $key, value = $key, created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';"
		if r.uid == "" {
			q = "CREATE kv_memories SET key = $key, value = $key, created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';"
		}
		mustQuery(t, st, q, map[string]interface{}{"uid": r.uid, "key": r.key})
	}
	// A 4.x database at compatibility level 4 checks every existing row when
	// a field is redefined and refuses to tighten the columns over the hidden
	// rows; there they stay optional, which is what a store moved by
	// migrate-v4 from a defective 3.x store holds.
	if migrations.CompatibilityLevel(ctx, st) < migrations.MigrateRowsLevel {
		for _, q := range []string{
			"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE record<org>;",
			"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE record<mem_scope>;",
			"DEFINE FIELD OVERWRITE content_hash ON kv_memories TYPE string;",
			"DEFINE FIELD OVERWRITE version ON kv_memories TYPE int DEFAULT 0;",
		} {
			mustQuery(t, st, q, nil)
		}
	}
	// a2 was saved again through the legacy path while the old row was hidden.
	if err := st.SaveFact(ctx, "alice", "a2", "a2-again"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}
}

func snapshotStore(t *testing.T, st *storage.SurrealDBStorage) []string {
	t.Helper()
	var out []string
	for _, table := range []string{"kv_memories", "org", "app_user", "mem_scope", "schema_version"} {
		rows := mustQuery(t, st, fmt.Sprintf(
			"SELECT <string> id AS id, <string> (org_id ?? '') AS o, <string> (scope ?? '') AS s, version, <string> (valid_to ?? '') AS v FROM %s ORDER BY id;", table), nil)
		out = append(out, fmt.Sprint(table, rows))
	}
	return out
}

func runRepair(t *testing.T, r repairTarget, stdin string, extra ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runRepairV13(context.Background(), append(append([]string{}, r.flags...), extra...),
		strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestRepairV13Subcommand walks the operator's path: startup reports and
// writes nothing, the dry run prints the right counts and writes nothing, a
// non-interactive run without --yes refuses, --yes repairs, and the next
// startup is healthy.
func TestRepairV13Subcommand(t *testing.T) {
	t.Cleanup(storage.ClearDegraded)
	target := newRepairTarget(t)
	var before []string
	target.with(t, func(st *storage.SurrealDBStorage) {
		seedHiddenMemories(t, st)
		before = snapshotStore(t, st)

		storage.ClearDegraded()
		if err := st.InitializeSchema(context.Background()); err != nil {
			t.Fatalf("startup failed: %v", err)
		}
		if !storage.V13RepairNeeded() || storage.DegradedReason() != storage.DegradedV13RepairNeeded {
			t.Errorf("startup must report v13-repair-needed, got %q", storage.DegradedReason())
		}
		const notice = "7 hidden rows found from an older version: run remembrances-mcp repair-v13 --dry-run"
		if got := storage.StartupNotice(); got != notice {
			t.Errorf("startup notice = %q, want %q", got, notice)
		}
		if !strings.HasSuffix(withStartupNotices("base"), "\n\n"+notice) {
			t.Error("the MCP instructions do not carry the notice")
		}
		if after := snapshotStore(t, st); !reflect.DeepEqual(before, after) {
			t.Errorf("startup wrote to the store:\nbefore %v\nafter  %v", before, after)
		}
	})

	code, out, errOut := runRepair(t, target, "", "--dry-run")
	t.Logf("dry run output:\n%s", out)
	if code != 0 {
		t.Fatalf("dry run exited %d: %s", code, errOut)
	}
	for _, want := range []string{
		"hidden rows to recover: 7",
		"kv_memories          -> mem_scope:legacy_personal_alice          3",
		"kv_memories          -> mem_scope:legacy_personal_bob            2",
		"kv_memories          -> mem_scope:legacy_unassigned              2",
		"facts superseded by a newer save of the same key: 1",
		"fact index: up to date",
		"Nothing was written.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not print %q", want)
		}
	}
	target.with(t, func(st *storage.SurrealDBStorage) {
		if after := snapshotStore(t, st); !reflect.DeepEqual(before, after) {
			t.Errorf("the dry run wrote to the store:\nbefore %v\nafter  %v", before, after)
		}
	})

	code, _, errOut = runRepair(t, target, "")
	if code != 1 || !strings.Contains(errOut, "--yes") {
		t.Errorf("a non-interactive run without --yes must refuse with exit 1, got %d %q", code, errOut)
	}
	target.with(t, func(st *storage.SurrealDBStorage) {
		if after := snapshotStore(t, st); !reflect.DeepEqual(before, after) {
			t.Error("a refused run wrote to the store")
		}
	})

	code, out, errOut = runRepair(t, target, "", "--yes")
	if code != 0 {
		t.Fatalf("--yes exited %d: %s", code, errOut)
	}
	if !strings.Contains(out, "Repaired: 7 rows recovered") || !strings.Contains(out, "1 facts") {
		t.Errorf("unexpected repair summary:\n%s", out)
	}

	target.with(t, func(st *storage.SurrealDBStorage) {
		storage.ClearDegraded()
		if err := st.InitializeSchema(context.Background()); err != nil {
			t.Fatalf("startup after the repair failed: %v", err)
		}
		if storage.DegradedReason() != "" {
			t.Errorf("startup after the repair must be healthy, got %q", storage.DegradedReason())
		}
		if got, err := st.GetFact(context.Background(), "alice", "a2"); err != nil || fmt.Sprint(got) != "a2-again" {
			t.Errorf("GetFact(a2) = %v, %v; want the newer save", got, err)
		}
		n := mustQuery(t, st, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
		if len(n) > 0 && fmt.Sprint(n[0]["n"]) != "0" {
			t.Errorf("rows are still hidden: %v", n)
		}
	})

	code, out, _ = runRepair(t, target, "", "--yes")
	if code != 0 || !strings.Contains(out, "Nothing to repair.") {
		t.Errorf("a second run must find nothing to do, got %d:\n%s", code, out)
	}
}

// TestRepairV13ReportsAStoreInUse holds an embedded store open, as a running
// server does, and asserts the subcommand exits 3 saying it is in use.
func TestRepairV13ReportsAStoreInUse(t *testing.T) {
	if os.Getenv("SURREALDB_URL") != "" {
		t.Skip("the one-process lock is a property of the embedded store")
	}
	target := newRepairTarget(t)
	target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(context.Background()); err != nil {
			t.Fatalf("migration failed: %v", err)
		}
		code, _, errOut := runRepair(t, target, "", "--dry-run")
		if code != 3 || !strings.Contains(errOut, "is in use (is the server running?)") {
			t.Errorf("expected exit 3 and the in-use message, got %d %q", code, errOut)
		}
	})
}
