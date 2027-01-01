//go:build integration

package storage

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// legacyKV is one pre-v13 kv row: its user_id label ("" for none) and key.
type legacyKV struct{ uid, key string }

// seedLegacyKV brings a datastore to v12 and writes legacy kv rows with
// distinct values, so the dedup pass leaves them all live.
func seedLegacyKV(t *testing.T, st *SurrealDBStorage, rows []legacyKV) {
	t.Helper()
	ctx := context.Background()
	for version := 1; version <= 12; version++ {
		if err := st.applyMigration(ctx, version); err != nil {
			t.Fatalf("v%d failed: %v", version, err)
		}
	}
	// Record v12 the way a real store at v12 has it, so InitializeSchema
	// resumes at v13 instead of re-running v1..v12 over the seeded rows,
	// which a SurrealDB 4 database at compatibility level 4 refuses.
	if err := st.ensureSchemaVersionTable(ctx); err != nil {
		t.Fatalf("schema_version table: %v", err)
	}
	if err := st.setSchemaVersion(ctx, 12); err != nil {
		t.Fatalf("record v12: %v", err)
	}
	for _, r := range rows {
		stmt := "CREATE kv_memories SET user_id = $uid, key = $key, value = $key;"
		if r.uid == "" {
			stmt = "CREATE kv_memories SET key = $key, value = $key;"
		}
		if _, err := fixtureQuery(ctx, st, stmt, map[string]interface{}{"uid": r.uid, "key": r.key}); err != nil {
			t.Fatalf("failed to seed %s: %v", r.key, err)
		}
	}
}

// legacyRows is more than two rows per user plus several unlabelled ones, so a
// batch size of 2 needs several batches for every pass.
func legacyRows() []legacyKV {
	var out []legacyKV
	for i := 0; i < 5; i++ {
		out = append(out, legacyKV{"alice", fmt.Sprintf("alice-%d", i)})
	}
	for i := 0; i < 4; i++ {
		out = append(out, legacyKV{"bob", fmt.Sprintf("bob-%d", i)})
	}
	for i := 0; i < 3; i++ {
		out = append(out, legacyKV{"", fmt.Sprintf("orphan-%d", i)})
	}
	return out
}

// assertLegacyKVScoped asserts every seeded row carries the scope, visibility
// and version the v13 mapping specifies, and that no row lacks an org.
func assertLegacyKVScoped(t *testing.T, st *SurrealDBStorage, want []legacyKV) {
	t.Helper()
	assertLegacyKVScopedOnly(t, st, want)
	n, err := st.Query(context.Background(), "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if err != nil {
		t.Fatalf("failed to count stranded rows: %v", err)
	}
	if len(n) > 0 && toIntValue(n[0]["n"]) != 0 {
		t.Errorf("%v rows are still without org_id", n[0]["n"])
	}
}

// assertLegacyKVScopedOnly asserts the given rows carry the v13 mapping.
func assertLegacyKVScopedOnly(t *testing.T, st *SurrealDBStorage, want []legacyKV) {
	t.Helper()
	rows, err := st.Query(context.Background(),
		"SELECT key, <string> scope AS scope, <string> org_id AS org, visibility, version FROM kv_memories WHERE valid_to = NONE;", nil)
	if err != nil {
		t.Fatalf("failed to read back: %v", err)
	}
	got := map[string]map[string]interface{}{}
	for _, r := range rows {
		got[fmt.Sprint(r["key"])] = r
	}
	for _, w := range want {
		r, ok := got[w.key]
		if !ok {
			t.Errorf("row %s is missing or not live", w.key)
			continue
		}
		scope, wantScope, wantVis := fmt.Sprint(r["scope"]), migrations.LegacyUnassignedScopeID, "org"
		if w.uid != "" {
			wantScope, wantVis = "mem_scope:legacy_personal_"+w.uid, "private"
		}
		if scope != wantScope {
			t.Errorf("row %s landed in %s, expected %s", w.key, scope, wantScope)
		}
		if fmt.Sprint(r["org"]) != migrations.LegacyOrgID {
			t.Errorf("row %s has org_id %v", w.key, r["org"])
		}
		if fmt.Sprint(r["visibility"]) != wantVis {
			t.Errorf("row %s has visibility %v, expected %s", w.key, r["visibility"], wantVis)
		}
		if toIntValue(r["version"]) < 1 {
			t.Errorf("row %s has version %v", w.key, r["version"])
		}
	}
}

func indexNames(t *testing.T, st *SurrealDBStorage, table string) []string {
	t.Helper()
	rows, err := st.Query(context.Background(),
		fmt.Sprintf("RETURN [{ names: object::keys((INFO FOR TABLE %s).indexes) }];", table), nil)
	if err != nil {
		t.Fatalf("INFO FOR TABLE %s failed: %v", table, err)
	}
	var out []string
	for _, r := range rows {
		names, _ := r["names"].([]interface{})
		for _, n := range names {
			out = append(out, fmt.Sprint(n))
		}
	}
	return out
}

func hasIndexNamed(t *testing.T, st *SurrealDBStorage, table, index string) bool {
	for _, n := range indexNames(t, st, table) {
		if n == index {
			return true
		}
	}
	return false
}

// strandKV reproduces what the defective v2.4.0 backfill left behind: rows at
// org_id, scope and version NONE under the tightened schema. The columns are
// loosened only long enough to write NONE, as no current write path can.
func strandKV(t *testing.T, st *SurrealDBStorage, keys []string) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE option<record<org>>;",
		"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE option<record<mem_scope>>;",
		"DEFINE FIELD OVERWRITE version ON kv_memories TYPE option<int>;",
		"DEFINE FIELD OVERWRITE content_hash ON kv_memories TYPE option<string>;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("failed to loosen: %v", err)
		}
	}
	if _, err := st.query(ctx,
		"UPDATE kv_memories SET org_id = NONE, scope = NONE, version = NONE, content_hash = NONE WHERE key IN $keys;",
		map[string]interface{}{"keys": keys}); err != nil {
		t.Fatalf("failed to strand rows: %v", err)
	}
	// A 4.x database at compatibility level 4 checks every existing row when
	// a field is redefined, so it refuses to tighten the columns over the
	// stranded rows: there the columns stay optional, which is what a store
	// moved by migrate-v4 from a defective 3.x store holds. The repair reads
	// and writes the rows the same way either way.
	if migrations.CompatibilityLevel(ctx, st) < migrations.MigrateRowsLevel {
		retightenKV(t, st)
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if len(n) == 0 || toIntValue(n[0]["n"]) < len(keys) {
		t.Fatalf("expected at least %d stranded rows, got %v", len(keys), n)
	}
}

func retightenKV(t *testing.T, st *SurrealDBStorage) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE record<org>;",
		"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE record<mem_scope>;",
		"DEFINE FIELD OVERWRITE version ON kv_memories TYPE int DEFAULT 0;",
		"DEFINE FIELD OVERWRITE content_hash ON kv_memories TYPE string;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("failed to re-tighten: %v", err)
		}
	}
}

// TestV13BackfillCompletesAcrossBatches is the regression test for the
// v2.4.0 defect: with more rows than the batch size, every row must be scoped.
func TestV13BackfillCompletesAcrossBatches(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	rows := legacyRows()
	seedLegacyKV(t, st, rows)

	if err := st.applyMigrationWithData(ctx, 13, migrations.V13Options{BatchSize: 2}); err != nil {
		t.Fatalf("v13 failed: %v", err)
	}
	assertLegacyKVScoped(t, st, rows)
}

// storeSnapshot captures every row and index a startup could write to.
func storeSnapshot(t *testing.T, st *SurrealDBStorage) []string {
	t.Helper()
	ctx := context.Background()
	var out []string
	for _, table := range append([]string{"org", "app_user", "mem_scope", "schema_version"}, migrations.MemoryTables...) {
		rows, err := st.Query(ctx, fmt.Sprintf(
			"SELECT <string> id AS id, <string> (org_id ?? '') AS o, <string> (scope ?? '') AS s, version, <string> (valid_to ?? '') AS v FROM %s ORDER BY id;", table), nil)
		if err != nil && !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("snapshot of %s failed: %v", table, err)
		}
		out = append(out, fmt.Sprint(table, rows))
		if table != "org" && table != "app_user" && table != "mem_scope" && table != "schema_version" {
			out = append(out, table+":"+strings.Join(indexNames(t, st, table), ","))
		}
	}
	return out
}

// TestStartupDetectsABuggyStoreAndRepairV13FixesIt simulates a store migrated
// by the defective v13: rows stranded at NONE and the kv hash index missing.
// Startup must write nothing and report v13-repair-needed; the operator's
// repair then puts every row back in its scope and rebuilds the index, after
// which startup is healthy.
func TestStartupDetectsABuggyStoreAndRepairV13FixesIt(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	rows := legacyRows()
	seedLegacyKV(t, st, rows)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"alice-0", "alice-3", "alice-4", "bob-1", "bob-2", "orphan-0", "orphan-2"})
	if _, err := st.query(ctx, "REMOVE INDEX idx_kv_hash ON kv_memories;", nil); err != nil {
		t.Fatalf("failed to drop the index: %v", err)
	}

	t.Cleanup(ClearDegraded)
	ClearDegraded()
	before := storeSnapshot(t, st)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup failed: %v", err)
	}
	if after := storeSnapshot(t, st); !reflect.DeepEqual(before, after) {
		t.Errorf("startup wrote to a store that needs the repair:\nbefore %v\nafter  %v", before, after)
	}
	if got := DegradedReason(); got != DegradedV13RepairNeeded {
		t.Errorf("expected exactly %q, got %q", DegradedV13RepairNeeded, got)
	}

	if _, err := st.RepairV13(ctx); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	assertLegacyKVScoped(t, st, rows)
	if !hasIndexNamed(t, st, "kv_memories", "idx_kv_hash") {
		t.Error("idx_kv_hash was not rebuilt")
	}

	ClearDegraded()
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup after the repair failed: %v", err)
	}
	if got := DegradedReason(); got != "" {
		t.Errorf("startup after the repair must be healthy, got %q", got)
	}
}

// legacyAlice is the principal the v13 mapping gives the legacy label alice.
func legacyAlice() *principal.Principal {
	return &principal.Principal{
		Org:          migrations.LegacyOrgID,
		User:         "app_user:legacy_alice",
		WriteScope:   "mem_scope:legacy_personal_alice",
		LegacyUserID: "alice",
	}
}

// assertFactsReadable asserts each key reads back its expected value as the
// legacy alice principal.
func assertFactsReadable(t *testing.T, st *SurrealDBStorage, want map[string]string) {
	t.Helper()
	for key, value := range want {
		got, err := st.GetFact(as(legacyAlice()), "", key)
		if err != nil || fmt.Sprint(got) != value {
			t.Errorf("GetFact(%s) = %v, %v; want %s", key, got, err, value)
		}
	}
}

// TestTwoFactsWithTheSameValueSurviveV13 is the regression test for value
// based dedup on kv_memories: two keys holding the same value in one scope
// are two facts and must both stay live through v13.
func TestTwoFactsWithTheSameValueSurviveV13(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, nil)
	for _, key := range []string{"home", "office"} {
		if _, err := st.query(ctx, "CREATE kv_memories SET user_id = 'alice', key = $key, value = 'Madrid';",
			map[string]interface{}{"key": key}); err != nil {
			t.Fatalf("failed to seed %s: %v", key, err)
		}
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	assertFactsReadable(t, st, map[string]string{"home": "Madrid", "office": "Madrid"})
}

// TestV13StartupRepairKeepsFactsThatShareAValue covers the likely real case:
// a fact looked lost, so the user stored the same value again under another
// key, and the live copy shares its content hash with the stranded one while
// the UNIQUE index is in place. The repair must land the stranded row without
// tripping the index and keep both facts readable.
func TestV13StartupRepairKeepsFactsThatShareAValue(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	rows := legacyRows()
	seedLegacyKV(t, st, rows)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"alice-1", "alice-2"})

	if err := st.SaveFact(as(legacyAlice()), "", "alice-1-again", "alice-1"); err != nil {
		t.Fatalf("failed to save the second fact: %v", err)
	}
	if !hasIndexNamed(t, st, "kv_memories", "idx_kv_hash") {
		t.Fatal("the scenario needs idx_kv_hash in place")
	}

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.StrandedRows["kv_memories"] != 2 {
		t.Errorf("expected 2 stranded kv rows reported, got %+v", report.StrandedRows)
	}
	if !hasIndexNamed(t, st, "kv_memories", "idx_kv_hash") {
		t.Error("idx_kv_hash was not rebuilt")
	}
	assertFactsReadable(t, st, map[string]string{
		"alice-1": "alice-1", "alice-2": "alice-2", "alice-1-again": "alice-1",
	})
	assertLegacyKVScoped(t, st, rows)
}

// TestV13StartupRepairIsANoOpOnAHealthyStore asserts the repair writes nothing
// to a correctly migrated store: every row's version and updated_at, and the
// index set, are the same before and after.
func TestV13StartupRepairIsANoOpOnAHealthyStore(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}

	snapshot := func() []string {
		var out []string
		for _, table := range []string{"kv_memories", "vector_memories", "org", "app_user", "mem_scope"} {
			rows, err := st.Query(ctx, fmt.Sprintf(
				"SELECT <string> id AS id, <string> updated_at AS u, version, <string> scope AS s FROM %s ORDER BY id;", table), nil)
			if err != nil {
				t.Fatalf("failed to snapshot %s: %v", table, err)
			}
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%v|%v|%v|%v", r["id"], r["u"], r["version"], r["s"]))
			}
			out = append(out, table+":"+strings.Join(indexNames(t, st, table), ","))
		}
		return out
	}

	before := snapshot()
	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.NeedsRepair() {
		t.Errorf("a healthy store reported a repair: %+v", report)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("a second startup failed: %v", err)
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("the repair changed a healthy store:\nbefore %v\nafter  %v", before, after)
	}
}

// kvField reads one column, cast to a string, for the given keys.
func kvField(t *testing.T, st *SurrealDBStorage, field string, keys []string) map[string]string {
	t.Helper()
	rows, err := st.Query(context.Background(), fmt.Sprintf(
		"SELECT key, <string> %s AS f FROM kv_memories WHERE key IN $keys AND valid_to = NONE;", field),
		map[string]interface{}{"keys": keys})
	if err != nil {
		t.Fatalf("failed to read %s: %v", field, err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[fmt.Sprint(r["key"])] = fmt.Sprint(r["f"])
	}
	return out
}

// drainFeed pages the change feed to its end and returns the last cursor and
// the ids it saw.
func drainFeed(t *testing.T, st *SurrealDBStorage, ctx context.Context, cursor string) (string, []Change) {
	t.Helper()
	var all []Change
	for page := 0; page < 100; page++ {
		changes, next, err := st.ListChanges(ctx, "", cursor, 50)
		if err != nil {
			t.Fatalf("ListChanges: %v", err)
		}
		all = append(all, changes...)
		if len(changes) == 0 || next == cursor {
			return cursor, all
		}
		cursor = next
	}
	t.Fatal("the feed did not end")
	return cursor, all
}

// TestV13RepairedRowsReachTheChangeFeed asserts a row the startup repair
// recovers on a v14 store draws its version from the change feed sequence,
// so a consumer holding a cursor past every existing row still receives it,
// and that the repair keeps the row's own updated_at.
func TestV13RepairedRowsReachTheChangeFeed(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	alice := as(legacyAlice())

	stranded := []string{"alice-1", "alice-3"}
	before := kvField(t, st, "updated_at", stranded)
	ids := kvField(t, st, "id", stranded)
	strandKV(t, st, stranded)

	// A genuine write after the upgrade, then a consumer that has read it all.
	if err := st.SaveFact(alice, "", "fresh", "new"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}
	cursor, _ := drainFeed(t, st, alice, "")

	if _, err := st.RepairV13(ctx); err != nil {
		t.Fatalf("repair failed: %v", err)
	}

	_, changes := drainFeed(t, st, alice, cursor)
	got := map[string]bool{}
	for _, c := range changes {
		for key, id := range ids {
			if c.ID == id || strings.HasSuffix(id, ":"+c.ID) {
				got[key] = true
			}
		}
	}
	for _, key := range stranded {
		if !got[key] {
			t.Errorf("recovered row %s did not reach a consumer whose cursor was past every existing row (got %d changes)", key, len(changes))
		}
	}

	versions := kvField(t, st, "version", stranded)
	for _, key := range stranded {
		if versions[key] == "1" {
			t.Errorf("recovered row %s kept the migration's version 1 instead of a sequence value", key)
		}
	}
	if after := kvField(t, st, "updated_at", stranded); !reflect.DeepEqual(before, after) {
		t.Errorf("the repair rewrote updated_at:\nbefore %v\nafter  %v", before, after)
	}
}

// TestV13RepairQuarantinesAForeignPrincipal asserts the startup repair
// leaves a label alone, rows and all, when its legacy principal id now belongs
// to another org, repairs every other label, and keeps the indexes in place.
func TestV13RepairQuarantinesAForeignPrincipal(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	rows := legacyRows()
	seedLegacyKV(t, st, rows)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for _, stmt := range []string{
		"UPSERT org:a SET name = 'a', status = 'active';",
		"UPDATE app_user:legacy_alice SET org = org:a;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}
	strandKV(t, st, []string{"alice-0", "alice-1", "bob-0", "bob-3", "orphan-1"})

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("a foreign principal must not abort the repair: %v", err)
	}
	if report.Quarantined["alice"] != 2 || len(report.Quarantined) != 1 {
		t.Errorf("expected alice quarantined with 2 rows, got %+v", report.Quarantined)
	}
	left := kvField(t, st, "org_id", []string{"alice-0", "alice-1", "bob-0", "bob-3", "orphan-1"})
	for _, key := range []string{"alice-0", "alice-1"} {
		if _, ok := left[key]; ok && left[key] != "NONE" {
			t.Errorf("quarantined row %s was touched: org_id %s", key, left[key])
		}
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if len(n) == 0 || toIntValue(n[0]["n"]) != 2 {
		t.Errorf("exactly the two quarantined rows must stay without org_id, got %v", n)
	}
	var rest []legacyKV
	for _, r := range rows {
		if r.uid != "alice" {
			rest = append(rest, r)
		}
	}
	assertLegacyKVScopedOnly(t, st, rest)
	if !hasIndexNamed(t, st, "kv_memories", "idx_kv_hash") {
		t.Error("the repair left idx_kv_hash missing")
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup must still succeed: %v", err)
	}
}

// TestV14BootsOverLiveContentDuplicates covers a store at v13 that holds
// live content duplicates, as an embedded store whose v13 index build failed
// silently can. v14 removes and redefines the hash index; on 3.2 a NONE
// valid_to exempts live rows from UNIQUE, so the build must succeed and boot
// must not be left with the index removed.
func TestV14BootsOverLiveContentDuplicates(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	for version := 1; version <= 13; version++ {
		if err := st.applyMigrationWithData(ctx, version, migrations.V13Options{}); err != nil {
			t.Fatalf("v%d failed: %v", version, err)
		}
	}
	if err := st.setSchemaVersion(ctx, 13); err != nil {
		t.Fatalf("failed to set the version: %v", err)
	}
	if _, err := st.query(ctx, "REMOVE INDEX idx_vector_hash ON vector_memories;", nil); err != nil {
		t.Fatalf("failed to drop the index: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := st.query(ctx, `
CREATE vector_memories SET user_id = 'alice', content = 'same', embedding = $e, metadata = {},
	org_id = org:legacy, scope = mem_scope:legacy_unassigned, content_hash = crypto::sha256('same');`,
			map[string]interface{}{"e": make([]float64, EmbeddingDimension())}); err != nil {
			t.Fatalf("failed to seed duplicate %d: %v", i, err)
		}
	}

	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("v14 over live duplicates failed: %v", err)
	}
	if v, _ := st.getCurrentSchemaVersion(ctx); v != migrations.TargetVersion {
		t.Errorf("expected version %d, got %d", migrations.TargetVersion, v)
	}
	if !hasIndexNamed(t, st, "vector_memories", "idx_vector_hash") {
		t.Error("boot left idx_vector_hash removed")
	}
}

// TestV13RepairProbeCost measures the healthy-store probe over a large table.
// It seeds 100 000 rows, so it only runs on request:
//
//	REMEMBRANCES_PROBE_COST=1 go test -tags integration -run TestV13RepairProbeCost -v ./internal/storage/
func TestV13RepairProbeCost(t *testing.T) {
	if os.Getenv("REMEMBRANCES_PROBE_COST") == "" {
		t.Skip("set REMEMBRANCES_PROBE_COST=1 to measure the repair probe over 100 000 rows")
	}
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for b := 0; b < 20; b++ {
		if _, err := st.query(ctx, fmt.Sprintf(`FOR $i IN %d..%d {
	CREATE kv_memories SET key = <string> $i, value = 'v', org_id = org:legacy,
		scope = mem_scope:legacy_unassigned, content_hash = <string> $i, version = 1;
};`, b*5000, (b+1)*5000), nil); err != nil {
			t.Fatalf("seed failed: %v", err)
		}
	}
	for i := 0; i < 3; i++ {
		start := time.Now()
		report, err := st.RepairV13(ctx)
		if err != nil || report.NeedsRepair() {
			t.Fatalf("unexpected repair: %+v, %v", report, err)
		}
		t.Logf("healthy-store repair over 100 000 kv rows: %v", time.Since(start))
	}
}

// TestVectorDedupKeepsTheNewestPerCreatorAndVisibility covers the repair's
// vector dedup: within one (org, scope, hash) only rows with the same
// visibility and creator form a cluster, the newest survives, and the
// tombstone reaches a change feed consumer.
func TestVectorDedupKeepsTheNewestPerCreatorAndVisibility(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if _, err := st.query(ctx, "REMOVE INDEX idx_vector_hash ON vector_memories;", nil); err != nil {
		t.Fatalf("failed to drop the index: %v", err)
	}
	reader := &principal.Principal{
		Org: migrations.LegacyOrgID, User: "app_user:legacy_alice",
		WriteScope: "mem_scope:legacy_personal_alice", Scopes: []string{migrations.LegacyUnassignedScopeID},
	}
	if err := st.SaveFact(as(reader), "", "warm-up", "x"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}

	seed := []struct{ name, visibility, createdBy, updated string }{
		{"older", "org", "NONE", "2026-01-01T00:00:00Z"},
		{"newer", "org", "NONE", "2026-02-01T00:00:00Z"},
		{"private", "private", "app_user:legacy_alice", "2026-01-15T00:00:00Z"},
	}
	ids := map[string]string{}
	for _, r := range seed {
		rows, err := st.Query(ctx, fmt.Sprintf(`
CREATE vector_memories SET user_id = 'alice', content = 'same', embedding = $e, metadata = {},
	org_id = org:legacy, scope = mem_scope:legacy_unassigned, visibility = $vis, created_by = %s,
	content_hash = crypto::sha256(string::trim('same')), updated_at = <datetime> $at,
	version = sequence::nextval('mem_version')
RETURN <string> id AS id;`, r.createdBy),
			map[string]interface{}{"e": make([]float64, EmbeddingDimension()), "vis": r.visibility, "at": r.updated})
		if err != nil || len(rows) == 0 {
			t.Fatalf("failed to seed %s: %v", r.name, err)
		}
		ids[r.name] = fmt.Sprint(rows[0]["id"])
	}
	cursor, _ := drainFeed(t, st, as(reader), "")

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.DuplicateClusters["vector_memories"] != 1 {
		t.Errorf("expected exactly one cluster, got %+v", report.DuplicateClusters)
	}

	live, err := st.Query(ctx, "SELECT <string> id AS id FROM vector_memories WHERE valid_to = NONE;", nil)
	if err != nil {
		t.Fatalf("failed to read back: %v", err)
	}
	got := map[string]bool{}
	for _, r := range live {
		got[fmt.Sprint(r["id"])] = true
	}
	if !got[ids["newer"]] || !got[ids["private"]] || got[ids["older"]] {
		t.Errorf("expected newer and private live, older invalidated; live = %v, ids = %v", got, ids)
	}

	_, changes := drainFeed(t, st, as(reader), cursor)
	var sawTombstone bool
	for _, c := range changes {
		if c.Deleted && (c.ID == ids["older"] || strings.HasSuffix(ids["older"], ":"+c.ID)) {
			sawTombstone = true
		}
	}
	if !sawTombstone {
		t.Errorf("the dedup tombstone did not reach the change feed (%d changes after the cursor)", len(changes))
	}
}

// TestV13RepairDoesNotLetAStaleFactWin is the scenario the second review
// named: after v2.4.0 hid a fact, the user saved the same key again; the
// repair then recovers the old row with a newer version. GetFact orders by
// version, so the recovered row must be superseded by the newer save, and
// both the read and the change feed must agree on the new value.
func TestV13RepairDoesNotLetAStaleFactWin(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"alice-2", "alice-4"})

	// Saved again through the legacy path while the old row was hidden.
	if err := st.SaveFact(ctx, "alice", "alice-2", "re-saved"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.SupersededFacts != 1 {
		t.Errorf("expected exactly one recovered fact superseded, got %d", report.SupersededFacts)
	}
	for key, want := range map[string]string{"alice-2": "re-saved", "alice-4": "alice-4"} {
		got, err := st.GetFact(ctx, "alice", key)
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("GetFact(%s) = %v, %v; want %s", key, got, err, want)
		}
	}
	live, err := st.Query(ctx, "SELECT `value` FROM kv_memories WHERE key = 'alice-2' AND valid_to = NONE;", nil)
	if err != nil || len(live) != 1 {
		t.Errorf("expected exactly one live alice-2, got %v, %v", live, err)
	}
}

// TestV13RepairSweepsOnlyRowsBeforeItsCutoff asserts the cutoff the first
// start records: rows created before it are recovered, a row created after
// it (which only a future defect could produce) is left alone and reported.
func TestV13RepairSweepsOnlyRowsBeforeItsCutoff(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	// A repair with nothing to do writes nothing, not even its state.
	if _, err := st.RepairV13(ctx); err != nil {
		t.Fatalf("healthy repair failed: %v", err)
	}
	if rows, _ := st.Query(ctx, "SELECT id FROM "+migrations.RepairStateRecord+";", nil); len(rows) != 0 {
		t.Errorf("a repair with nothing to do recorded state: %v", rows)
	}

	for _, stmt := range []string{
		"DEFINE FIELD OVERWRITE created_at ON kv_memories TYPE datetime;",
		"UPDATE kv_memories SET created_at = d'2030-01-01T00:00:00Z' WHERE key = 'bob-0';",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}
	strandKV(t, st, []string{"alice-0", "bob-0"})

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.StrandedRows["kv_memories"] != 1 || report.LeftAfterCutoff["kv_memories"] != 1 {
		t.Errorf("expected one row swept and one left after the cutoff, got swept %+v left %+v",
			report.StrandedRows, report.LeftAfterCutoff)
	}
	cutoff, err := st.Query(ctx, "SELECT <string> cutoff AS at FROM "+migrations.RepairStateRecord+";", nil)
	if err != nil || len(cutoff) == 0 || cutoff[0]["at"] == "" {
		t.Errorf("the repair that had work did not record its cutoff: %v, %v", cutoff, err)
	}
	orgs := kvField(t, st, "org_id", []string{"alice-0"})
	if orgs["alice-0"] != migrations.LegacyOrgID {
		t.Errorf("the row before the cutoff was not recovered: %v", orgs)
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE AND key = 'bob-0' GROUP ALL;", nil)
	if len(n) == 0 || toIntValue(n[0]["n"]) != 1 {
		t.Errorf("the row after the cutoff must be left alone, got %v", n)
	}
}

// TestV13RepairSupersedesASingleRecoveredFact covers the one-row case: on
// 3.2 a SurrealQL FOR over a one-row subquery fails, which is why the stale
// fact pass joins in Go. One fact is hidden and saved again; the repair must
// succeed and leave the new value.
func TestV13RepairSupersedesASingleRecoveredFact(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"bob-1"})
	if err := st.SaveFact(ctx, "bob", "bob-1", "again"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}
	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.SupersededFacts != 1 {
		t.Errorf("expected one superseded fact, got %d", report.SupersededFacts)
	}
	if got, err := st.GetFact(ctx, "bob", "bob-1"); err != nil || fmt.Sprint(got) != "again" {
		t.Errorf("GetFact = %v, %v; want again", got, err)
	}
}

// TestV13HashesObjectAndArrayFactValues covers the kv content hash,
// crypto::sha256(string::trim(<string> value)), on values that are not
// strings: a legacy object and a legacy array must hash through v13 and
// through the repair, and SaveFact must store both, with the hash the same
// expression gives.
func TestV13HashesObjectAndArrayFactValues(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, nil)
	for _, stmt := range []string{
		"CREATE kv_memories SET user_id = 'alice', key = 'obj', value = { a: 1, b: 'x' };",
		"CREATE kv_memories SET user_id = 'alice', key = 'arr', value = [1, 'two', 3];",
		"CREATE kv_memories SET user_id = 'alice', key = 'obj2', value = { n: 2 };",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("seed failed: %v", err)
		}
	}
	if err := st.applyMigrationWithData(ctx, 13, migrations.V13Options{BatchSize: 1}); err != nil {
		t.Fatalf("v13 over object and array values failed: %v", err)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"obj", "arr"})
	if _, err := st.RepairV13(ctx); err != nil {
		t.Fatalf("repair over object and array values failed: %v", err)
	}

	rows, err := st.Query(ctx, `
SELECT key, content_hash, content_hash = crypto::sha256(string::trim(<string> value)) AS agrees
FROM kv_memories WHERE key IN ['obj', 'arr', 'obj2'];`, nil)
	if err != nil {
		t.Fatalf("read back failed: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	for _, r := range rows {
		if h, _ := r["content_hash"].(string); len(h) != 64 || r["agrees"] != true {
			t.Errorf("%v: content hash %v does not match its value (agrees=%v)", r["key"], r["content_hash"], r["agrees"])
		}
	}

	for key, value := range map[string]interface{}{
		"live-obj": map[string]interface{}{"a": 1},
		"live-arr": []interface{}{1, "two"},
	} {
		if err := st.SaveFact(as(legacyAlice()), "", key, value); err != nil {
			t.Errorf("SaveFact(%s) failed: %v", key, err)
		}
		if got, err := st.GetFact(as(legacyAlice()), "", key); err != nil || got == nil {
			t.Errorf("GetFact(%s) = %v, %v", key, got, err)
		}
	}
}

// TestAStoreTheRepairWouldRefuseIsReportedAtStartup asserts a store whose
// repair would abort (here: the unassigned scope id taken by another org)
// leaves startup succeeding and v13-repair-check-failed set for /health.
func TestAStoreTheRepairWouldRefuseIsReportedAtStartup(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	t.Cleanup(ClearDegraded)
	ClearDegraded()
	for _, stmt := range []string{
		"UPSERT org:b SET name = 'b', status = 'active';",
		"UPDATE " + migrations.LegacyUnassignedScopeID + " SET org = org:b;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}
	strandKV(t, st, []string{"orphan-0"})

	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("a failed repair must not stop startup: %v", err)
	}
	// Startup does not repair; it only reports, with a fixed code. The
	// detection fails here (the repair would refuse), and its error names
	// org:b, another tenant's id, so only the code is exposed.
	if got := DegradedReason(); got != DegradedV13RepairCheckFailed {
		t.Errorf("expected exactly the %q code, got %q", DegradedV13RepairCheckFailed, got)
	}
	if got := StartupNotice(); got != "Could not check for hidden memories; see the log" {
		t.Errorf("a failed check must not claim hidden memories, got %q", got)
	}
	if _, err := st.RepairV13(ctx); err == nil || !strings.Contains(err.Error(), "org:b") {
		t.Errorf("the repair itself must refuse, naming org:b in its error, got %v", err)
	}
}

// TestStringCastOfNoneIsTheWordNONE pins the engine behaviour every repair
// cast is written for: on 3.2 <string> NONE is the string "NONE", not ”,
// so an unguarded cast turns a missing org or scope into a plausible-looking
// value ("NONE") that type::record cannot parse and that groups rows that
// have nothing in common. The repair therefore casts (x ?? ”).
func TestStringCastOfNoneIsTheWordNONE(t *testing.T) {
	st := newIntegrationStorage(t)
	rows, err := st.Query(context.Background(),
		"RETURN [{ bare: <string> NONE, guarded: <string> (NONE ?? ''), rec: <string> org:legacy }];", nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("cast query failed: %v, %v", rows, err)
	}
	if v := rows[0]["bare"]; v != "NONE" {
		t.Errorf("<string> NONE = %#v; the engine changed and the (x ?? '') guards can be revisited", v)
	}
	if v, ok := rows[0]["guarded"].(string); !ok || v != "" {
		t.Errorf("<string> (NONE ?? '') = %#v, want ''", rows[0]["guarded"])
	}
	if v, _ := rows[0]["rec"].(string); v != "org:legacy" {
		t.Errorf("<string> org:legacy = %#v", rows[0]["rec"])
	}
}

// TestV13RepairKeepsTheNewestOfTwoRecoveredFacts covers the case with no
// non-recovered row: two hidden rows of one fact (possible where the v1
// fact index never held, as on embedded stores). The repair must keep the
// one with the newer updated_at and supersede the other.
func TestV13RepairKeepsTheNewestOfTwoRecoveredFacts(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, nil)
	if _, err := st.query(ctx, "REMOVE INDEX idx_kv_user_key ON kv_memories;", nil); err != nil {
		t.Fatalf("failed to drop the v1 fact index: %v", err)
	}
	for _, r := range []struct{ value, at string }{
		{"older", "2025-01-01T00:00:00Z"},
		{"newer", "2025-06-01T00:00:00Z"},
	} {
		if _, err := st.query(ctx,
			"CREATE kv_memories SET user_id = 'carol', key = 'city', value = $v, updated_at = <datetime> $at, created_at = <datetime> $at;",
			map[string]interface{}{"v": r.value, "at": r.at}); err != nil {
			t.Fatalf("seed failed: %v", err)
		}
	}
	// The store is at v12, so the chain resumes at v13 and does not rebuild
	// the v1 index over the two rows.
	if err := st.ensureSchemaVersionTable(ctx); err != nil {
		t.Fatalf("schema_version: %v", err)
	}
	if err := st.setSchemaVersion(ctx, 12); err != nil {
		t.Fatalf("set version: %v", err)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if _, err := st.query(ctx, "REMOVE INDEX IF EXISTS idx_kv_scope_user_key ON kv_memories;", nil); err != nil {
		t.Fatalf("fixture failed: %v", err)
	}
	strandKV(t, st, []string{"city"})

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.SupersededFacts != 1 {
		t.Errorf("expected one superseded fact, got %d", report.SupersededFacts)
	}
	if got, err := st.GetFact(ctx, "carol", "city"); err != nil || fmt.Sprint(got) != "newer" {
		t.Errorf("GetFact = %v, %v; want newer", got, err)
	}
	live, _ := st.Query(ctx, "SELECT `value` FROM kv_memories WHERE key = 'city' AND valid_to = NONE;", nil)
	if len(live) != 1 {
		t.Errorf("expected one live row, got %v", live)
	}
}

// failOnce is an Executor that fails the first query containing needle, the
// way a process killed at that point would leave the store.
type failOnce struct {
	st     *SurrealDBStorage
	needle string
	fired  bool
}

func (f *failOnce) Query(ctx context.Context, q string, p map[string]interface{}) ([]map[string]interface{}, error) {
	if !f.fired && strings.Contains(q, f.needle) {
		f.fired = true
		return nil, fmt.Errorf("killed before: %s", f.needle)
	}
	return f.st.Query(ctx, q, p)
}

// TestV13RepairResumesAfterAKilledStart stops a repair right after it has
// recovered the rows, before the stale-fact and dedup passes, and asserts
// the next start finishes both although no stranded row is left.
func TestV13RepairResumesAfterAKilledStart(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"alice-2", "alice-3"})
	if err := st.SaveFact(ctx, "alice", "alice-2", "re-saved"); err != nil {
		t.Fatalf("SaveFact: %v", err)
	}

	// A stranded vector whose content was indexed again while it was hidden.
	vec := make([]float64, EmbeddingDimension())
	for _, stmt := range []string{
		"DEFINE FIELD OVERWRITE org_id ON vector_memories TYPE option<record<org>>;",
		"DEFINE FIELD OVERWRITE scope ON vector_memories TYPE option<record<mem_scope>>;",
		"DEFINE FIELD OVERWRITE content_hash ON vector_memories TYPE option<string>;",
		"CREATE vector_memories SET user_id = 'alice', content = 'twice', embedding = $e, metadata = {}, created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';",
		"CREATE vector_memories SET user_id = 'alice', content = 'twice', embedding = $e, metadata = {}, org_id = org:legacy, scope = mem_scope:legacy_personal_alice, visibility = 'private', created_by = app_user:legacy_alice, content_hash = crypto::sha256(string::trim('twice')), version = sequence::nextval('mem_version');",
		"DEFINE FIELD OVERWRITE org_id ON vector_memories TYPE record<org>;",
		"DEFINE FIELD OVERWRITE scope ON vector_memories TYPE record<mem_scope>;",
		"DEFINE FIELD OVERWRITE content_hash ON vector_memories TYPE string;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, map[string]interface{}{"e": vec}); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, stmt)
		}
	}

	killed := &failOnce{st: st, needle: "FROM kv_memories WHERE valid_to = NONE AND source.origin = 'legacy'"}
	if _, err := migrations.RepairV13(ctx, killed, migrations.V13Options{}); err == nil || !killed.fired {
		t.Fatalf("the first start was meant to die after the recovery, got %v", err)
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if len(n) > 0 && toIntValue(n[0]["n"]) != 0 {
		t.Fatalf("the killed start should have recovered every row first, %v left", n)
	}

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("the next start failed: %v", err)
	}
	if report.SupersededFacts != 1 {
		t.Errorf("the stale-fact pass was not resumed: %+v", report)
	}
	if report.DuplicateClusters["vector_memories"] != 1 {
		t.Errorf("the vector dedup was not resumed: %+v", report.DuplicateClusters)
	}
	if got, err := st.GetFact(ctx, "alice", "alice-2"); err != nil || fmt.Sprint(got) != "re-saved" {
		t.Errorf("GetFact = %v, %v; want re-saved", got, err)
	}
	live, _ := st.Query(ctx, "SELECT id FROM vector_memories WHERE content = 'twice' AND valid_to = NONE;", nil)
	if len(live) != 1 {
		t.Errorf("expected one live 'twice' vector, got %d", len(live))
	}

	again, err := st.RepairV13(ctx)
	if err != nil || again.NeedsRepair() {
		t.Errorf("a third start must find nothing to do: %+v, %v", again, err)
	}
}

// TestV13RepairLeavesAQuarantineOnlyStoreUntouched asserts that a store
// whose only rows without org_id belong to a quarantined label gets no
// write at all from the repair, start after start.
func TestV13RepairLeavesAQuarantineOnlyStoreUntouched(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if _, err := st.RepairV13(ctx); err != nil { // records the repair state
		t.Fatalf("first repair failed: %v", err)
	}
	for _, stmt := range []string{
		"UPSERT org:a SET name = 'a', status = 'active';",
		"UPDATE app_user:legacy_alice SET org = org:a;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}
	strandKV(t, st, []string{"alice-0", "alice-1"})

	snapshot := func() []string {
		var out []string
		for _, q := range []string{
			"SELECT <string> id AS id, <string> (updated_at ?? '') AS u, version FROM kv_memories ORDER BY id;",
			"SELECT <string> id AS id FROM app_user ORDER BY id;",
			"SELECT <string> id AS id FROM mem_scope ORDER BY id;",
			"SELECT <string> id AS id, recovery_mark, supersede_pending, dedup_pending FROM " + migrations.RepairStateRecord + ";",
		} {
			rows, err := st.Query(ctx, q, nil)
			if err != nil {
				t.Fatalf("snapshot failed: %v", err)
			}
			out = append(out, fmt.Sprint(rows))
		}
		return out
	}
	before := snapshot()
	for i := 0; i < 2; i++ {
		report, err := st.RepairV13(ctx)
		if err != nil {
			t.Fatalf("repair %d failed: %v", i, err)
		}
		if report.NeedsRepair() || report.Quarantined["alice"] != 2 {
			t.Errorf("repair %d: expected alice quarantined and nothing repaired, got %+v", i, report)
		}
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("a quarantine-only store was written to:\nbefore %v\nafter  %v", before, after)
	}
}

// TestTheStrandedRowProbeIsAnIndexScan pins the claim the repair's cost rests
// on: on 3.2 the probe WHERE org_id = NONE LIMIT 1 is an IndexScan of
// idx_<prefix>_valid, not a table scan, on every memory table.
func TestTheStrandedRowProbeIsAnIndexScan(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for _, table := range migrations.MemoryTables {
		rows, err := st.Query(ctx, fmt.Sprintf(
			"RETURN [{ plan: (SELECT id FROM %s WHERE org_id = NONE LIMIT 1 EXPLAIN) }];", table), nil)
		if err != nil || len(rows) == 0 {
			t.Fatalf("EXPLAIN on %s failed: %v", table, err)
		}
		plan := fmt.Sprint(rows[0]["plan"])
		if !strings.Contains(plan, "operator:IndexScan") || strings.Contains(plan, "TableScan") {
			t.Errorf("%s: the probe is not an index scan: %s", table, plan)
		}
		t.Logf("%s: %s", table, plan)
	}
}

// TestV13MigrationQuarantinesAForeignPrincipal is the migration-path twin of
// the repair's quarantine: a legacy principal id that exists before v13's
// data phase, in another org, is neither overwritten nor reused, its label's
// rows are left untouched, and the other labels migrate.
func TestV13MigrationQuarantinesAForeignPrincipal(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	rows := legacyRows()
	seedLegacyKV(t, st, rows)
	if err := st.applyMigration(ctx, 13); err != nil {
		t.Fatalf("v13 DDL failed: %v", err)
	}
	for _, stmt := range []string{
		"CREATE org:a SET name = 'a', status = 'active';",
		"CREATE app_user:legacy_alice SET org = org:a, subject = 'someone-else', active = true;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}

	report, err := migrations.ApplyV13Data(ctx, st, migrations.V13Options{BatchSize: 2})
	if err != nil {
		t.Fatalf("a foreign principal must not abort the migration: %v", err)
	}
	if report.Quarantined["alice"] == "" || len(report.Quarantined) != 1 {
		t.Errorf("expected alice quarantined, got %+v", report.Quarantined)
	}
	owner, err := st.Query(ctx, "SELECT <string> org AS org, subject FROM app_user:legacy_alice;", nil)
	if err != nil || len(owner) != 1 || owner[0]["org"] != "org:a" || owner[0]["subject"] != "someone-else" {
		t.Errorf("the foreign record was changed: %v, %v", owner, err)
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if len(n) == 0 || toIntValue(n[0]["n"]) != 5 {
		t.Errorf("alice's five rows must be left untouched, got %v", n)
	}
	var rest []legacyKV
	for _, r := range rows {
		if r.uid != "alice" {
			rest = append(rest, r)
		}
	}
	assertLegacyKVScopedOnly(t, st, rest)
}

// TestV13RepairKeepsTheNewestDocument covers knowledge_base: a document hidden
// by v2.4.0 and saved again at the same path while it was hidden. After the
// repair exactly one live row of that path remains, the newer one.
func TestV13RepairKeepsTheNewestDocument(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	emb := make([]float64, EmbeddingDimension())
	for _, stmt := range []string{
		"DEFINE FIELD OVERWRITE org_id ON knowledge_base TYPE option<record<org>>;",
		"DEFINE FIELD OVERWRITE scope ON knowledge_base TYPE option<record<mem_scope>>;",
		"DEFINE FIELD OVERWRITE content_hash ON knowledge_base TYPE option<string>;",
		"CREATE knowledge_base SET file_path = 'notes.md', content = 'old', embedding = $e, metadata = {}, created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';",
		"CREATE knowledge_base SET file_path = 'other.md', content = 'kept', embedding = $e, metadata = {}, created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';",
		"CREATE knowledge_base SET file_path = 'notes.md', content = 'new', embedding = $e, metadata = {}, org_id = org:legacy, scope = mem_scope:legacy_unassigned, visibility = 'org', content_hash = crypto::sha256(string::trim('new')), version = sequence::nextval('mem_version');",
		"DEFINE FIELD OVERWRITE org_id ON knowledge_base TYPE record<org>;",
		"DEFINE FIELD OVERWRITE scope ON knowledge_base TYPE record<mem_scope>;",
	} {
		if _, err := fixtureQuery(ctx, st, stmt, map[string]interface{}{"e": emb}); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, stmt)
		}
	}

	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.StrandedRows["knowledge_base"] != 2 || report.SupersededDocuments != 1 {
		t.Errorf("expected 2 kb rows recovered and 1 superseded, got %+v", report)
	}
	for path, want := range map[string]string{"notes.md": "new", "other.md": "kept"} {
		live, err := st.Query(ctx, "SELECT content FROM knowledge_base WHERE file_path = $p AND valid_to = NONE;",
			map[string]interface{}{"p": path})
		if err != nil || len(live) != 1 || live[0]["content"] != want {
			t.Errorf("%s: expected one live row %q, got %v, %v", path, want, live, err)
		}
	}
	again, err := st.RepairV13(ctx)
	if err != nil || again.NeedsRepair() {
		t.Errorf("a second start must find nothing to do: %+v, %v", again, err)
	}
}

// slowExec holds its first batch for a while, so a second repair can start
// while the first one owns the lock.
type slowExec struct {
	st *SurrealDBStorage
	// reached is closed when the first batch is about to run, which then
	// waits for resume.
	reached, resume chan struct{}
	once            sync.Once
}

func (s *slowExec) Query(ctx context.Context, q string, p map[string]interface{}) ([]map[string]interface{}, error) {
	if strings.Contains(q, "LET $batch") {
		s.once.Do(func() {
			close(s.reached)
			<-s.resume
		})
	}
	return s.st.Query(ctx, q, p)
}

// TestTwoConcurrentRepairsDoTheWorkOnce runs a second repair while the first
// holds the lock mid-recovery. Exactly one does the work: the second reports
// Busy with no error and writes nothing, and the mark the first recorded is
// the one left in the state.
func TestTwoConcurrentRepairsDoTheWorkOnce(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	strandKV(t, st, []string{"alice-0", "alice-1", "bob-2", "orphan-0"})

	readState := func() (owner string, mark int) {
		rows, err := st.Query(ctx, "SELECT <string> (lock_owner ?? '') AS owner, recovery_mark ?? 0 AS mark FROM "+
			migrations.RepairStateRecord+";", nil)
		if err != nil {
			t.Fatalf("state read failed: %v", err)
		}
		if len(rows) == 0 {
			return "", 0
		}
		owner, _ = rows[0]["owner"].(string)
		return owner, toIntValue(rows[0]["mark"])
	}

	type result struct {
		report *migrations.V13RepairReport
		err    error
	}
	slow := &slowExec{st: st, reached: make(chan struct{}), resume: make(chan struct{})}
	first := make(chan result, 1)
	go func() {
		r, err := migrations.RepairV13(ctx, slow, migrations.V13Options{})
		first <- result{r, err}
	}()

	// The first repair refreshes its lease after it records the mark, so the
	// state is only still once it is stopped at its first batch.
	select {
	case <-slow.reached:
	case r := <-first:
		t.Fatalf("the first repair ended without a batch: %+v, %v", r.report, r.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the first repair never reached its first batch")
	}
	owner, markDuring := readState()
	if owner == "" || markDuring == 0 {
		t.Errorf("the first repair works without the lock or a mark: %q, %d", owner, markDuring)
	}

	stateRow := func() string {
		rows, err := st.Query(ctx, "SELECT *, <string> applied_at AS at FROM "+migrations.RepairStateRecord+";", nil)
		if err != nil {
			t.Fatalf("state read failed: %v", err)
		}
		return fmt.Sprint(rows)
	}
	stateBefore := stateRow()
	second, err := migrations.RepairV13(ctx, st, migrations.V13Options{})
	// applied_at moves on any write to the record, so an unchanged row
	// means the Busy run wrote nothing to it.
	if after := stateRow(); after != stateBefore {
		t.Errorf("the Busy repair wrote to the state record:\nbefore %s\nafter  %s", stateBefore, after)
	}
	if err != nil || !second.Busy || second.NeedsRepair() || second.PrincipalsCreated != 0 {
		t.Errorf("the second repair must skip as Busy and do nothing, got %+v, %v", second, err)
	}
	if _, mark := readState(); mark != markDuring {
		t.Errorf("the second repair overwrote the mark: %d -> %d", markDuring, mark)
	}

	close(slow.resume)
	r := <-first
	if r.err != nil || r.report.Busy || r.report.StrandedRows["kv_memories"] != 4 {
		t.Fatalf("the first repair must do the work, got %+v, %v", r.report, r.err)
	}
	owner, mark := readState()
	if owner != "" {
		t.Errorf("the lock was not released: %q", owner)
	}
	if mark != markDuring {
		t.Errorf("the mark changed after the run: %d -> %d", markDuring, mark)
	}
	n, _ := st.Query(ctx, "SELECT count() AS n FROM kv_memories WHERE org_id = NONE GROUP ALL;", nil)
	if len(n) > 0 && toIntValue(n[0]["n"]) != 0 {
		t.Errorf("rows are still stranded: %v", n)
	}
}

// TestRowsWithoutAKeyAreNeverOneIdentity asserts the keep-newest pass does
// not treat two recovered rows with no key as the same fact: with the cast
// unguarded both read as "NONE" and one would supersede the other.
func TestRowsWithoutAKeyAreNeverOneIdentity(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for _, q := range []string{
		"DEFINE FIELD OVERWRITE key ON kv_memories TYPE option<string>;",
		"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE option<record<org>>;",
		"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE option<record<mem_scope>>;",
		"DEFINE FIELD OVERWRITE content_hash ON kv_memories TYPE option<string>;",
		"DEFINE FIELD OVERWRITE version ON kv_memories TYPE option<int>;",
		"CREATE kv_memories SET user_id = 'alice', value = 'first', created_at = d'2025-01-01T00:00:00Z', updated_at = d'2025-01-01T00:00:00Z';",
		"CREATE kv_memories SET user_id = 'alice', value = 'second', created_at = d'2025-02-01T00:00:00Z', updated_at = d'2025-02-01T00:00:00Z';",
		"DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE record<org>;",
		"DEFINE FIELD OVERWRITE scope ON kv_memories TYPE record<mem_scope>;",
	} {
		if _, err := fixtureQuery(ctx, st, q, nil); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, q)
		}
	}
	report, err := st.RepairV13(ctx)
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.StrandedRows["kv_memories"] != 2 || report.SupersededFacts != 0 {
		t.Errorf("expected 2 rows recovered and none superseded, got %+v", report)
	}
	live, _ := st.Query(ctx, "SELECT id FROM kv_memories WHERE key = NONE AND valid_to = NONE;", nil)
	if len(live) != 2 {
		t.Errorf("both keyless rows must stay live, got %d", len(live))
	}
}

// TestAQuarantineOnlyStoreIsStillReported asserts startup raises
// v13-repair-needed when every hidden row belongs to a quarantined label,
// with the count in the notice and no label in it, and that the repair
// itself leaves those rows alone.
func TestAQuarantineOnlyStoreIsStillReported(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	seedLegacyKV(t, st, legacyRows())
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	for _, q := range []string{
		"UPSERT org:a SET name = 'a', status = 'active';",
		"UPDATE app_user:legacy_alice SET org = org:a;",
	} {
		if _, err := st.query(ctx, q, nil); err != nil {
			t.Fatalf("fixture failed: %v", err)
		}
	}
	strandKV(t, st, []string{"alice-0", "alice-1", "alice-2"})

	t.Cleanup(ClearDegraded)
	ClearDegraded()
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup failed: %v", err)
	}
	if got := DegradedReason(); got != DegradedV13RepairNeeded {
		t.Errorf("expected %q, got %q", DegradedV13RepairNeeded, got)
	}
	notice := StartupNotice()
	if notice != "3 hidden rows found from an older version: run remembrances-mcp repair-v13 --dry-run (3 need manual attention)" {
		t.Errorf("unexpected notice %q", notice)
	}
	if strings.Contains(notice, "alice") {
		t.Errorf("the notice names a label: %q", notice)
	}
}

// fixtureQuery runs one fixture statement. A fixture that simulates a store
// left by the defective v2.4.0 migration loosens a column, strands rows at
// NONE, then tightens the column again. A 4.x database at compatibility
// level 4 checks every existing row when a field is redefined and refuses
// that last step; there the column stays optional, which is what a store
// moved by migrate-v4 from a defective 3.x store holds, so the refusal is
// skipped. Any other error is returned.
func fixtureQuery(ctx context.Context, st *SurrealDBStorage, stmt string, params map[string]interface{}) (*[]QueryResult, error) {
	res, err := st.query(ctx, stmt, params)
	if err != nil && strings.HasPrefix(strings.TrimSpace(stmt), "DEFINE FIELD OVERWRITE") &&
		strings.Contains(err.Error(), "add MIGRATE EXISTING ROWS") &&
		migrations.CompatibilityLevel(ctx, st) >= migrations.MigrateRowsLevel {
		return res, nil
	}
	return res, err
}
