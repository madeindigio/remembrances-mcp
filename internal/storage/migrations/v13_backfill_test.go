package migrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

// fakeExecutor records every statement and answers the queries the backfill
// asks, so the whole data phase can be exercised without a database.
type fakeExecutor struct {
	statements []string
	// userIDs is what the legacy user_id discovery query returns.
	userIDs []string
	// rawUserIDs, when set, is returned instead, with any value type.
	rawUserIDs []interface{}
	// pending is the per-table count of rows still lacking an org_id. Each
	// batch removes up to its LIMIT from the count its guard matches.
	pending map[string]int
	// unlabelled is the part of pending that carries no user_id, so the
	// per-user guard does not match it.
	unlabelled map[string]int
	// stuck makes every batch on the table a no-op, as a SET clause that
	// does not satisfy its own guard would.
	stuck map[string]bool
	// stranded is what the post-condition count reports per table,
	// independently of pending.
	stranded map[string]int
	// indexes is what INFO FOR TABLE reports per table.
	indexes map[string][]string
	// batches counts the batch statements issued per table.
	batches map[string]int
	// cutoff is the recorded v13 repair cutoff; empty until recorded.
	cutoff string
	// mark, supersedePending and dedupPending are the rest of the state.
	mark             int
	supersedePending bool
	kbPending        bool
	dedupPending     bool
	// stateWrites counts the progress writes.
	stateWrites int
	// lockOwner is the repair lock's holder; set it to simulate another
	// process. lockTakes and lockReleases count this run's.
	lockOwner    string
	lockTakes    int
	lockReleases int
	// stealLockOnBatch makes another owner take the lock at that batch.
	stealLockOnBatch int
	// stateFields are the schema_version fields defined so far.
	stateFields map[string]bool
	// quarantineHidesAll makes every count that excludes quarantined labels
	// read 0, as when every stranded row belongs to one.
	quarantineHidesAll bool
	// clusterIDs is what the dedup pass's per-cluster id query returns.
	clusterIDs []map[string]interface{}
	// records is what reading an existing principal or scope record returns.
	records map[string]map[string]interface{}
	// duplicates is what the dedup grouping query returns per table.
	duplicates map[string][]map[string]interface{}
	// failOn makes a statement containing this substring return an error.
	failOn string
	// failWith is that error's text; "injected failure" when empty.
	failWith string
	// countValue, when set, replaces every progress count's value.
	countValue interface{}
	// strandedValue, when set, replaces the post-condition count's value.
	strandedValue interface{}
}

func newFakeExecutor() *fakeExecutor {
	return &fakeExecutor{
		pending:     map[string]int{},
		unlabelled:  map[string]int{},
		stuck:       map[string]bool{},
		stranded:    map[string]int{},
		indexes:     map[string][]string{},
		batches:     map[string]int{},
		records:     map[string]map[string]interface{}{},
		stateFields: map[string]bool{},
		duplicates:  map[string][]map[string]interface{}{},
	}
}

func (f *fakeExecutor) Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error) {
	f.statements = append(f.statements, query)
	if f.failOn != "" && strings.Contains(query, f.failOn) {
		if f.failWith != "" {
			return nil, errors.New(f.failWith)
		}
		return nil, errors.New("injected failure")
	}

	switch {
	case strings.Contains(query, "SELECT user_id FROM") && f.rawUserIDs != nil:
		var out []map[string]interface{}
		for _, id := range f.rawUserIDs {
			out = append(out, map[string]interface{}{"user_id": id})
		}
		return out, nil

	case strings.Contains(query, "SELECT user_id FROM"):
		var out []map[string]interface{}
		for _, id := range f.userIDs {
			out = append(out, map[string]interface{}{"user_id": id})
		}
		return out, nil

	case strings.Contains(query, "AS cutoff") && strings.Contains(query, "FROM "+RepairStateRecord):
		if f.cutoff == "" {
			return nil, nil
		}
		return []map[string]interface{}{{"cutoff": f.cutoff, "mark": uint64(f.mark),
			"supersede": f.supersedePending, "kb": f.kbPending, "dedup": f.dedupPending}}, nil

	case strings.HasPrefix(query, "CREATE "+RepairStateRecord):
		if f.cutoff != "" {
			return nil, fmt.Errorf("Database record `%s` already exists", RepairStateRecord)
		}
		f.cutoff = "2026-11-27T00:00:00Z"
		if owner, ok := params["owner"].(string); ok {
			f.lockOwner = owner
			f.lockTakes++
		}
		return nil, nil

	case strings.HasPrefix(strings.TrimSpace(query), "UPDATE "+RepairStateRecord+" SET lock_owner = $owner"):
		owner, _ := params["owner"].(string)
		if f.lockOwner == "" || f.lockOwner == owner {
			f.lockOwner = owner
			f.lockTakes++
		}
		return nil, nil

	case strings.Contains(query, "AS live FROM "+RepairStateRecord):
		if f.cutoff == "" {
			return nil, nil
		}
		return []map[string]interface{}{{"owner": f.lockOwner, "live": f.lockOwner != ""}}, nil

	case strings.Contains(query, "(INFO FOR TABLE schema_version).fields"):
		var names []interface{}
		for n := range f.stateFields {
			names = append(names, n)
		}
		return []map[string]interface{}{{"names": names}}, nil

	case strings.HasPrefix(query, "DEFINE FIELD IF NOT EXISTS") && strings.Contains(query, "ON schema_version"):
		f.stateFields[strings.Fields(query)[5]] = true
		return nil, nil

	case strings.HasPrefix(query, "UPDATE "+RepairStateRecord+" SET lock_owner = NONE"):
		if owner, _ := params["owner"].(string); owner == f.lockOwner {
			f.lockOwner = ""
			f.lockReleases++
		}
		return nil, nil

	case strings.HasPrefix(query, "UPDATE "+RepairStateRecord+" SET recovery_mark"):
		f.mark, _ = params["mark"].(int)
		f.supersedePending, _ = params["supersede"].(bool)
		f.kbPending, _ = params["kb"].(bool)
		f.dedupPending, _ = params["dedup"].(bool)
		f.stateWrites++
		return nil, nil

	case strings.HasPrefix(query, "RETURN [{ v: sequence::nextval"):
		return []map[string]interface{}{{"v": uint64(1000)}}, nil

	case strings.HasPrefix(query, "CREATE "):
		id := strings.Fields(query)[1]
		if _, ok := f.records[id]; ok {
			return nil, fmt.Errorf("Database record `%s` already exists", id)
		}
		return nil, nil

	case strings.HasPrefix(query, "SELECT <string> (org ?? '')"):
		if rec, ok := f.records[strings.TrimSuffix(tableFromQuery(query, "FROM "), ";")]; ok {
			return []map[string]interface{}{rec}, nil
		}
		return nil, nil

	case strings.Contains(query, "count() AS stranded FROM"):
		table := tableFromQuery(query, "FROM ")
		if f.strandedValue != nil {
			return []map[string]interface{}{{"stranded": f.strandedValue}}, nil
		}
		return []map[string]interface{}{{"stranded": uint64(f.stranded[table])}}, nil

	case strings.Contains(query, "count() AS n FROM") && strings.Contains(query, "GROUP ALL"):
		// uint64, as the remote client decodes it.
		table := tableFromQuery(query, "FROM ")
		if f.countValue != nil {
			return []map[string]interface{}{{"n": f.countValue}}, nil
		}
		return []map[string]interface{}{{"n": uint64(f.guardCount(table, query))}}, nil

	case strings.Contains(query, "WHERE org_id = NONE LIMIT 1;"):
		if table := tableFromQuery(query, "FROM "); f.pending[table] > 0 {
			return []map[string]interface{}{{"id": table + ":stranded"}}, nil
		}
		return nil, nil

	case strings.Contains(query, "INFO FOR TABLE"):
		table := tableFromQuery(query, "INFO FOR TABLE ")
		if i := strings.Index(table, ")"); i >= 0 {
			table = table[:i]
		}
		var names []interface{}
		for _, n := range f.indexes[table] {
			names = append(names, n)
		}
		return []map[string]interface{}{{"names": names}}, nil

	case strings.Contains(query, "GROUP BY org_id, scope, content_hash, visibility, created_by"):
		return f.duplicates[tableFromQuery(query, "FROM ")], nil

	case strings.Contains(query, "SELECT <string> id AS id, updated_at FROM"):
		return f.clusterIDs, nil

	case strings.Contains(query, "LET $batch") && f.stealLockOnBatch > 0 && f.batches[tableFromQuery(query, "FROM ")]+1 >= f.stealLockOnBatch:
		f.lockOwner = "repair-thief"
		f.batches[tableFromQuery(query, "FROM ")]++
		f.pending[tableFromQuery(query, "FROM ")]--
		return nil, nil

	case strings.Contains(query, "LET $batch"):
		// Returns nothing, as the embedded wrapper does for this statement:
		// the loop must not depend on the rows a batch hands back.
		table := tableFromQuery(query, "FROM ")
		f.batches[table]++
		if f.stuck[table] {
			return nil, nil
		}
		var limit int
		fmt.Sscanf(query[strings.Index(query, "LIMIT ")+len("LIMIT "):], "%d", &limit)
		n := f.guardCount(table, query)
		if n > limit {
			n = limit
		}
		f.pending[table] -= n
		if !strings.Contains(query, "user_id = $uid") {
			f.unlabelled[table] -= n
			if f.unlabelled[table] < 0 {
				f.unlabelled[table] = 0
			}
		}
		return nil, nil
	}
	return nil, nil
}

// guardCount is the number of rows the guard of a query matches.
func (f *fakeExecutor) guardCount(table, query string) int {
	if f.quarantineHidesAll && strings.Contains(query, "$__quarantine") {
		return 0
	}
	if strings.Contains(query, "user_id = $uid") {
		return f.pending[table] - f.unlabelled[table]
	}
	return f.pending[table]
}

func tableFromQuery(query, after string) string {
	i := strings.Index(query, after)
	if i < 0 {
		return ""
	}
	rest := strings.TrimSpace(query[i+len(after):])
	if j := strings.IndexAny(rest, " \n\t;"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func TestSlugIsDeterministicAndSafe(t *testing.T) {
	cases := map[string]string{
		"alice":        "alice",
		"Alice":        "alice",
		"alice@x.com":  "alice_x_com",
		"jose garcia":  "jose_garcia",
		"  padded  ":   "padded",
		"":             "unknown",
		"señor":        "se_or",
		"user-123":     "user_123",
		"MiXeD_Case_9": "mixed_case_9",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
		if got := Slug(in); got != Slug(in) {
			t.Errorf("Slug(%q) is not deterministic", in)
		}
	}
}

// TestPreflightSlugCollisions is the guard against merging two people's memory.
// Two user_id values that slug to the same fragment must be named, not resolved.
func TestPreflightSlugCollisions(t *testing.T) {
	cases := []struct {
		name    string
		userIDs []string
		want    int
	}{
		{"no collision", []string{"alice", "bob", "carol"}, 0},
		{"case collision", []string{"Alice", "alice"}, 1},
		{"punctuation collision", []string{"a.b", "a-b", "a b"}, 1},
		{"two independent collisions", []string{"A", "a", "B", "b"}, 2},
		{"duplicates are not collisions", []string{"alice", "alice"}, 0},
		{"empty set", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PreflightSlugCollisions(tc.userIDs)
			if len(got) != tc.want {
				t.Fatalf("got %d collisions, want %d: %+v", len(got), tc.want, got)
			}
			for _, c := range got {
				if len(c.UserIDs) < 2 {
					t.Errorf("a reported collision must name at least two ids: %+v", c)
				}
			}
		})
	}
}

// TestContentHashMatchesTheSurrealExpression asserts the Go hash and the
// SurrealQL the migration runs describe the same normalisation. A drift here
// means the unique dedup index silently stops deduplicating.
func TestContentHashMatchesTheSurrealExpression(t *testing.T) {
	expr := ContentHashSurrealExpr("content")
	if expr != "crypto::sha256(string::trim(content))" {
		t.Fatalf("unexpected expression %q: the Go side trims then sha256s, so the SurrealQL must too", expr)
	}

	// The Go side must be trim-then-hash, and must be stable across the inputs
	// that historically differ between implementations.
	cases := []struct{ a, b string }{
		{"hello", "  hello  "},
		{"hello", "\thello\n"},
		{"señor", " señor "},
		{"", "   "},
	}
	for _, c := range cases {
		if ContentHash(c.a) != ContentHash(c.b) {
			t.Errorf("ContentHash(%q) != ContentHash(%q): trimming is not applied consistently", c.a, c.b)
		}
	}
	if ContentHash("a") == ContentHash("b") {
		t.Error("distinct content must hash differently")
	}
	if len(ContentHash("x")) != 64 {
		t.Errorf("expected a 64 character hex digest, got %d characters", len(ContentHash("x")))
	}
}

// TestApplyV13DataDryRunWritesNothing asserts the dry run reports the mapping
// and the row counts without issuing a single write.
func TestApplyV13DataDryRunWritesNothing(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = []string{"alice", "bob"}
	for _, table := range MemoryTables {
		f.pending[table] = 7
	}

	report, err := ApplyV13Data(context.Background(), f, V13Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	if len(report.LegacyUsers) != 2 {
		t.Errorf("expected 2 legacy users, got %d", len(report.LegacyUsers))
	}
	if report.LegacyUsers["alice"] != "alice" {
		t.Errorf("unexpected slug mapping: %+v", report.LegacyUsers)
	}
	if report.RowsPerTable["kv_memories"] != 7 {
		t.Errorf("expected 7 pending rows on kv_memories, got %d", report.RowsPerTable["kv_memories"])
	}
	for _, stmt := range f.statements {
		upper := strings.ToUpper(stmt)
		if strings.Contains(upper, "UPSERT") || strings.Contains(upper, "UPDATE ") || strings.Contains(upper, "CREATE ") ||
			strings.Contains(upper, "DEFINE ") || strings.Contains(upper, "DELETE ") {
			t.Errorf("dry run issued a write: %s", stmt)
		}
	}
}

// TestApplyV13DataQuarantinesASlugCollision asserts the migration never
// merges two people's memory: both colliding labels are quarantined, no
// principal is created for either, and the other labels are migrated.
func TestApplyV13DataQuarantinesASlugCollision(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = []string{"Alice", "alice", "bob"}
	f.pending["kv_memories"] = 3

	report, err := ApplyV13Data(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("a slug collision must not abort the migration: %v", err)
	}
	if len(report.Quarantined) != 2 || report.Quarantined["Alice"] == "" || report.Quarantined["alice"] == "" {
		t.Errorf("expected Alice and alice quarantined, got %+v", report.Quarantined)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "legacy_alice") || strings.Contains(stmt, "legacy_personal_alice") {
			t.Errorf("a quarantined label got a principal or a pass: %s", stmt)
		}
		if strings.Contains(stmt, "LET $batch") && strings.Contains(stmt, "legacy_unassigned") &&
			!strings.Contains(stmt, "!(user_id IN $__quarantine)") {
			t.Errorf("the unassigned pass would sweep the quarantined rows: %s", stmt)
		}
	}
	if !strings.Contains(strings.Join(f.statements, "\n"), "CREATE app_user:legacy_bob") {
		t.Error("bob was not migrated")
	}
}

// TestApplyV13DataQuarantinesAForeignPrincipal asserts the migration uses the
// repair's CREATE-then-verify: an app_user:legacy_<slug> that already exists
// in another org is neither overwritten nor reused.
func TestApplyV13DataQuarantinesAForeignPrincipal(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = []string{"alice", "bob"}
	f.pending["kv_memories"] = 2
	f.records["app_user:legacy_alice"] = map[string]interface{}{"org": "org:a", "subject": "alice"}

	report, err := ApplyV13Data(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("a foreign principal must not abort the migration: %v", err)
	}
	if report.Quarantined["alice"] == "" || len(report.Quarantined) != 1 {
		t.Errorf("expected alice quarantined, got %+v", report.Quarantined)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "UPSERT") {
			t.Errorf("the migration still upserts principals: %s", stmt)
		}
	}
}

// TestApplyV13DataBackfillsEveryTable walks the full data phase and asserts the
// shape of what it emits: the legacy principals, one pass per table, the
// tightening, and the unique hash index on the tables that get one.
func TestApplyV13DataBackfillsEveryTable(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = []string{"alice"}
	for _, table := range MemoryTables {
		f.pending[table] = 3
		f.unlabelled[table] = 1
	}

	if _, err := ApplyV13Data(context.Background(), f, V13Options{BatchSize: 100}); err != nil {
		t.Fatalf("backfill failed: %v", err)
	}
	joined := strings.Join(f.statements, "\n")

	for _, needle := range []string{
		"CREATE org:legacy SET name = 'legacy'",
		"CREATE mem_scope:legacy_unassigned SET org = org:legacy",
		"CREATE app_user:legacy_alice SET org = org:legacy",
		"CREATE mem_scope:legacy_personal_alice SET org = org:legacy",
	} {
		if !strings.Contains(joined, needle) {
			t.Errorf("the backfill never issued: %s", needle)
		}
	}

	for _, table := range MemoryTables {
		if !strings.Contains(joined, fmt.Sprintf("SELECT VALUE id FROM %s WHERE org_id = NONE", table)) {
			t.Errorf("no unassigned pass for %s", table)
		}
		if !strings.Contains(joined, fmt.Sprintf("DEFINE FIELD OVERWRITE org_id ON %s TYPE record<org>;", table)) {
			t.Errorf("org_id was never tightened on %s", table)
		}
		if !strings.Contains(joined, fmt.Sprintf("DEFINE FIELD OVERWRITE scope ON %s TYPE record<mem_scope>;", table)) {
			t.Errorf("scope was never tightened on %s", table)
		}
	}

	for _, table := range HashUniqueTables {
		if !strings.Contains(joined, fmt.Sprintf("idx_%s_hash ON %s FIELDS org_id, scope, content_hash, valid_to UNIQUE",
			tableIndexPrefix[table], table)) {
			t.Errorf("no unique content hash index on %s", table)
		}
	}

	// The user pass must exist for the tables that carry a legacy label, and
	// must attribute the rows to the derived principal.
	for _, table := range userIDTables {
		if !strings.Contains(joined, fmt.Sprintf("SELECT VALUE id FROM %s WHERE org_id = NONE AND user_id = $uid", table)) {
			t.Errorf("no per-user pass for %s", table)
		}
	}
	if !strings.Contains(joined, "created_by = app_user:legacy_alice") {
		t.Error("the per-user pass does not set created_by")
	}
	if !strings.Contains(joined, "visibility = 'org'") {
		t.Error("the unassigned pass does not set org visibility")
	}
	if !strings.Contains(joined, ContentHashSurrealExpr("<string> value")) {
		t.Error("kv_memories rows are not given a content hash")
	}
}

// TestApplyV13DataIsIdempotentInShape asserts a second run over a converged
// datastore issues no UPDATE passes, which is what the WHERE org_id = NONE
// guard buys.
func TestApplyV13DataIsIdempotentInShape(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = nil // everything already attributed, nothing left to map

	if _, err := ApplyV13Data(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "UPDATE $batch") {
			t.Errorf("a converged datastore must not be updated again: %s", stmt)
		}
	}
}

// TestApplyV13DataSurfacesFailures asserts a failing statement aborts the run
// rather than being swallowed, so the version never bumps over a partial state.
func TestApplyV13DataSurfacesFailures(t *testing.T) {
	f := newFakeExecutor()
	f.failOn = "CREATE org:legacy"

	if _, err := ApplyV13Data(context.Background(), f, V13Options{}); err == nil {
		t.Fatal("expected the run to fail when the legacy org cannot be created")
	}
}

// TestMissingTableIsNotAFailure covers the 3.x behaviour change where selecting
// from a table that was never defined is an error rather than an empty result.
func TestMissingTableIsNotAFailure(t *testing.T) {
	if !isMissingTableError(errors.New("The table 'kv_memories' does not exist")) {
		t.Error("the 3.x missing-table error must be recognised")
	}
	if !isMissingTableError(errors.New("query error: The table 'nosuchtable' does not exist")) {
		t.Error("the wrapped 3.x missing-table error must be recognised")
	}
	for _, msg := range []string{
		"some other failure",
		"query error: The sequence 'mem_version' does not exist",
		"The record 'org:legacy' was not found",
		"namespace not found",
		"The index 'idx_kv_hash' does not exist",
	} {
		if isMissingTableError(errors.New(msg)) {
			t.Errorf("an unrelated error was treated as a missing table: %s", msg)
		}
	}
}

func TestValidFromExprUsesTheRightTimestampColumn(t *testing.T) {
	if got := validFromExpr("wrote"); !strings.HasPrefix(got, "timestamp") {
		t.Errorf("edge tables record their creation time as timestamp, got %q", got)
	}
	if got := validFromExpr("kv_memories"); !strings.HasPrefix(got, "created_at") {
		t.Errorf("memory tables record their creation time as created_at, got %q", got)
	}
}

// TestRunBatchesLoopsUntilTheGuardIsEmpty is the regression test for the
// v2.4.0 defect: the loop judged progress from the rows the batch statement
// returned, which are not the UPDATE's, and so stopped after one batch.
func TestRunBatchesLoopsUntilTheGuardIsEmpty(t *testing.T) {
	f := newFakeExecutor()
	f.userIDs = []string{"alice"}
	f.pending["kv_memories"] = 11
	f.unlabelled["kv_memories"] = 3

	if _, err := ApplyV13Data(context.Background(), f, V13Options{BatchSize: 2}); err != nil {
		t.Fatalf("backfill failed: %v", err)
	}
	if f.pending["kv_memories"] != 0 {
		t.Fatalf("%d rows left without org_id", f.pending["kv_memories"])
	}
	// 8 labelled rows in 4 batches, 3 unlabelled ones in 2.
	if got := f.batches["kv_memories"]; got != 6 {
		t.Errorf("expected 6 batches of 2, got %d", got)
	}
}

// TestRunBatchesRefusesToLoopForEver asserts a batch that leaves the guard
// count unchanged is an error naming the table and the guard.
func TestRunBatchesRefusesToLoopForEver(t *testing.T) {
	f := newFakeExecutor()
	f.pending["kv_memories"] = 5
	f.stuck["kv_memories"] = true

	err := runBatches(context.Background(), f, "kv_memories", "org_id = NONE", "org_id = org:legacy", nil, 2)
	if err == nil {
		t.Fatal("expected an error when a batch makes no progress")
	}
	if !strings.Contains(err.Error(), "kv_memories") || !strings.Contains(err.Error(), "org_id = NONE") {
		t.Errorf("the error must name the table and the guard, got: %v", err)
	}
	if f.batches["kv_memories"] != 1 {
		t.Errorf("expected exactly one batch before giving up, got %d", f.batches["kv_memories"])
	}
}

// TestApplyV13DataFailsWhenRowsStayStranded asserts the post-condition: a row
// still lacking an org_id after the passes fails the migration before the
// columns are tightened (and so before the version bumps).
func TestApplyV13DataFailsWhenRowsStayStranded(t *testing.T) {
	f := newFakeExecutor()
	f.pending["vector_memories"] = 2
	f.stranded["vector_memories"] = 2

	_, err := ApplyV13Data(context.Background(), f, V13Options{})
	if err == nil {
		t.Fatal("expected the migration to fail when rows stay without org_id")
	}
	if !strings.Contains(err.Error(), "vector_memories=2") {
		t.Errorf("the error must name the table and the count, got: %v", err)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "TYPE record<org>") {
			t.Errorf("the columns were tightened over stranded rows: %s", stmt)
		}
	}
}

// TestTightenColumnsIssuesOneStatementPerCall asserts no call carries two
// statements, since the embedded wrapper only reports the first one's error.
func TestTightenColumnsIssuesOneStatementPerCall(t *testing.T) {
	f := newFakeExecutor()
	if err := tightenColumns(context.Background(), f); err != nil {
		t.Fatalf("tighten failed: %v", err)
	}
	for _, stmt := range f.statements {
		if n := strings.Count(strings.TrimSpace(stmt), ";"); n != 1 {
			t.Errorf("expected one statement per call, got %d in: %s", n, stmt)
		}
	}
}

func TestToIntDecodesEveryIntegerShapeAndRefusesTheRest(t *testing.T) {
	if got, err := toInt(-float64(1 << 63)); err != nil || got != math.MinInt64 {
		t.Errorf("toInt(-2^63) = %d, %v; the lower bound is inclusive", got, err)
	}
	for _, v := range []interface{}{
		int(42), int8(42), int16(42), int32(42), int64(42),
		uint(42), uint8(42), uint16(42), uint32(42), uint64(42),
		float32(42), float64(42), json.Number("42"), "42", " 42 ",
	} {
		if got, err := toInt(v); err != nil || got != 42 {
			t.Errorf("toInt(%T %v) = %d, %v; want 42", v, v, got, err)
		}
	}
	for _, v := range []interface{}{
		nil, "forty-two", 42.5, json.Number("4.2"), map[string]interface{}{"n": 1}, true, uint64(1 << 63),
		float64(1 << 63), float64(1e19), -float64(1<<63) * 2, float32(1e20),
	} {
		if _, err := toInt(v); err == nil {
			t.Errorf("toInt(%T %v) must fail rather than read 0", v, v)
		}
	}
}

// TestAnUndecodableCountFailsTheMigration asserts a count the code cannot
// read stops the run instead of reading as "nothing to do".
func TestAnUndecodableCountFailsTheMigration(t *testing.T) {
	f := newFakeExecutor()
	f.pending["kv_memories"] = 3
	f.countValue = "three"
	if _, err := ApplyV13Data(context.Background(), f, V13Options{}); err == nil {
		t.Fatal("an undecodable count must fail the migration")
	}

	g := newFakeExecutor()
	g.strandedValue = map[string]interface{}{"odd": true}
	if _, err := ApplyV13Data(context.Background(), g, V13Options{}); err == nil {
		t.Fatal("an undecodable post-condition count must fail the migration")
	}
}

func healthyIndexes(f *fakeExecutor) {
	for _, table := range HashUniqueTables {
		f.indexes[table] = []string{"idx_other", hashIndexName(table)}
	}
	f.indexes["kv_memories"] = append(f.indexes["kv_memories"], FactIndex)
}

// TestRepairV13IsReadOnlyOnAHealthyStore asserts the startup repair only
// probes when nothing needs fixing, and counts how many probes that is.
func TestRepairV13IsReadOnlyOnAHealthyStore(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)

	f.cutoff = "2026-11-27T00:00:00Z" // recorded by an earlier start

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.NeedsRepair() {
		t.Errorf("a healthy store reported a repair: %+v", report)
	}
	// The state read, one probe per memory table, the hash index check per
	// hash-unique table, and the fact index check.
	if want := 1 + len(MemoryTables) + len(HashUniqueTables) + 1; len(f.statements) != want {
		t.Errorf("expected %d probes, got %d", want, len(f.statements))
	}
	for _, stmt := range f.statements {
		upper := strings.ToUpper(stmt)
		for _, w := range []string{"UPSERT", "UPDATE", "DEFINE", "REMOVE", "DELETE", "CREATE"} {
			if strings.Contains(upper, w) {
				t.Errorf("a healthy store was written to: %s", stmt)
			}
		}
	}
}

// TestRepairV13RecoversStrandedRows asserts the repair attributes the rows
// with the hash index left in place, and reports counts.
func TestRepairV13RecoversStrandedRows(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.userIDs = []string{"alice"}
	f.pending["kv_memories"] = 5
	f.unlabelled["kv_memories"] = 1

	report, err := RepairV13(context.Background(), f, V13Options{BatchSize: 2})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if f.pending["kv_memories"] != 0 {
		t.Errorf("%d rows left without org_id", f.pending["kv_memories"])
	}
	if report.StrandedRows["kv_memories"] != 5 {
		t.Errorf("expected 5 stranded rows reported, got %+v", report.StrandedRows)
	}
	if len(report.IndexesRebuilt) != 0 {
		t.Errorf("no index was missing, none must be rebuilt: %v", report.IndexesRebuilt)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "REMOVE INDEX") || strings.Contains(stmt, "DEFINE INDEX") {
			t.Errorf("the repair touched an index that was in place: %s", stmt)
		}
	}
}

// TestRepairV13RebuildsAMissingIndex covers the embedded store that lost its
// hash index: dedup, then build, and no data pass.
func TestRepairV13RebuildsAMissingIndex(t *testing.T) {
	f := newFakeExecutor()
	f.indexes["kv_memories"] = []string{hashIndexName("kv_memories")}

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if len(report.IndexesRebuilt) != 1 || report.IndexesRebuilt[0] != "idx_vector_hash" {
		t.Errorf("expected idx_vector_hash rebuilt, got %v", report.IndexesRebuilt)
	}
	joined := strings.Join(f.statements, "\n")
	if !strings.Contains(joined, "GROUP BY org_id, scope, content_hash, visibility, created_by") {
		t.Error("the index was rebuilt without a dedup pass")
	}
	if strings.Contains(joined, "LET $batch") || strings.Contains(joined, "UPSERT") {
		t.Error("no data pass is due when only an index is missing")
	}
}

// TestRepairFactIndex covers the three states of the fact index: the v1 one
// alone, both, and the scoped one alone, which needs nothing.
func TestRepairFactIndex(t *testing.T) {
	cases := []struct {
		name            string
		have            []string
		define, removed bool
	}{
		{"old store", []string{LegacyFactIndex, "idx_kv_hash"}, true, true},
		{"half repaired", []string{LegacyFactIndex, FactIndex}, false, true},
		{"healthy", []string{FactIndex, "idx_kv_hash"}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeExecutor()
			f.indexes["kv_memories"] = c.have
			report, err := RepairFactIndex(context.Background(), f)
			if err != nil {
				t.Fatalf("repair failed: %v", err)
			}
			if report.Defined != c.define || report.LegacyRemoved != c.removed {
				t.Errorf("got %+v, want defined=%v removed=%v", report, c.define, c.removed)
			}
			if !c.define && !c.removed && len(f.statements) != 1 {
				t.Errorf("a healthy store must cost one probe, got %d statements", len(f.statements))
			}
		})
	}
	if !strings.Contains(strings.Join(StatementStrings(14, 768), "\n"), FactIndexStatement) {
		t.Error("v14 must define the scoped fact index, so fresh and repaired stores match")
	}
}

// TestFactsAreNeverDeduplicatedByValue asserts kv_memories is left out of the
// dedup pass: its hash covers the value only, so two different keys with the
// same value would otherwise lose one of the two facts.
func TestFactsAreNeverDeduplicatedByValue(t *testing.T) {
	f := newFakeExecutor()
	f.duplicates["kv_memories"] = []map[string]interface{}{
		{"org_id": LegacyOrgID, "scope": LegacyUnassignedScopeID, "content_hash": "h", "n": uint64(2)},
	}
	if _, err := ApplyV13Data(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("v13 failed: %v", err)
	}
	f.indexes["vector_memories"] = []string{hashIndexName("vector_memories")}
	if _, err := RepairV13(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "GROUP BY") && strings.Contains(stmt, "FROM kv_memories") && strings.Contains(stmt, "content_hash") {
			t.Errorf("kv_memories was deduplicated by value: %s", stmt)
		}
	}
}

// TestRepairV13FailureLeavesTheIndexAlone asserts a failing backfill
// returns the partial report and never removed an index on the way.
func TestRepairV13FailureLeavesTheIndexAlone(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.pending["kv_memories"] = 3
	f.failOn = "LET $batch"

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err == nil {
		t.Fatal("expected the injected backfill failure")
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "REMOVE INDEX") {
			t.Errorf("the repair removed an index: %s", stmt)
		}
	}
	if report == nil || report.StrandedRows["kv_memories"] != 3 {
		t.Errorf("a failed repair must still report the rows it left, got %+v", report)
	}
}

// TestRepairV13QuarantinesForeignPrincipals asserts a label whose principal
// or scope id exists but is not what v13 would have written is quarantined:
// its rows get no pass, everyone else is repaired, and the repair succeeds.
func TestRepairV13QuarantinesForeignPrincipals(t *testing.T) {
	cases := []struct {
		name, id string
		rec      map[string]interface{}
		want     string
	}{
		{"user in another org", "app_user:legacy_alice",
			map[string]interface{}{"org": "org:a", "subject": "alice"}, "org:a"},
		{"user with another subject", "app_user:legacy_alice",
			map[string]interface{}{"org": LegacyOrgID, "subject": "Alice"}, "Alice"},
		{"scope owned by someone else", "mem_scope:legacy_personal_alice",
			map[string]interface{}{"org": LegacyOrgID, "owner": "app_user:mallory"}, "app_user:mallory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeExecutor()
			healthyIndexes(f)
			f.userIDs = []string{"alice", "bob"}
			f.pending["kv_memories"] = 2
			f.records[c.id] = c.rec

			report, err := RepairV13(context.Background(), f, V13Options{})
			if err != nil {
				t.Fatalf("a foreign principal must not abort the repair: %v", err)
			}
			if _, ok := report.Quarantined["alice"]; !ok || len(report.Quarantined) != 1 {
				t.Errorf("expected alice and only alice quarantined, got %+v", report.Quarantined)
			}
			joined := strings.Join(f.statements, "\n")
			if !strings.Contains(joined, "legacy_personal_bob") {
				t.Error("bob was not repaired")
			}
			for _, stmt := range f.statements {
				if strings.Contains(stmt, "LET $batch") && strings.Contains(stmt, "legacy_personal_alice") {
					t.Errorf("a quarantined label got a pass: %s", stmt)
				}
				if strings.Contains(stmt, "LET $batch") && strings.Contains(stmt, "legacy_unassigned") &&
					!strings.Contains(stmt, "!(user_id IN $__quarantine)") {
					t.Errorf("the unassigned pass would sweep the quarantined rows: %s", stmt)
				}
			}
			_ = c.want
		})
	}
}

// TestRepairV13QuarantinesCollidingSlugs asserts two labels that slug alike
// are both quarantined and the rest repaired.
func TestRepairV13QuarantinesCollidingSlugs(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.userIDs = []string{"Alice", "alice", "bob"}
	f.pending["kv_memories"] = 3

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("a slug collision must not abort the repair: %v", err)
	}
	if len(report.Quarantined) != 2 {
		t.Errorf("expected Alice and alice quarantined, got %+v", report.Quarantined)
	}
	if !strings.Contains(strings.Join(f.statements, "\n"), "legacy_personal_bob") {
		t.Error("bob was not repaired")
	}
}

// TestRepairV13RefusesAForeignUnassignedScope asserts the one foreign record
// that still aborts: the scope every unlabelled row would land in.
func TestRepairV13RefusesAForeignUnassignedScope(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.pending["kv_memories"] = 2
	f.records[LegacyUnassignedScopeID] = map[string]interface{}{"org": "org:b"}

	if _, err := RepairV13(context.Background(), f, V13Options{}); err == nil || !strings.Contains(err.Error(), "org:b") {
		t.Fatalf("expected a refusal naming org:b, got %v", err)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "LET $batch") {
			t.Errorf("the repair wrote after refusing: %s", stmt)
		}
	}
}

// TestRepairV13ReusesItsOwnPrincipals asserts the records v13 wrote are
// reused without being rewritten.
func TestRepairV13ReusesItsOwnPrincipals(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.userIDs = []string{"alice"}
	f.pending["kv_memories"] = 2
	f.records[LegacyOrgID] = map[string]interface{}{"name": "legacy", "status": "active"}
	f.records[LegacyUnassignedScopeID] = map[string]interface{}{"org": LegacyOrgID, "owner": "", "subject": ""}
	f.records["app_user:legacy_alice"] = map[string]interface{}{"org": LegacyOrgID, "owner": "", "subject": "alice"}
	f.records["mem_scope:legacy_personal_alice"] = map[string]interface{}{"org": LegacyOrgID, "owner": "app_user:legacy_alice", "subject": ""}

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.PrincipalsCreated != 0 {
		t.Errorf("existing legacy principals must be reused, %d were created", report.PrincipalsCreated)
	}
	if len(report.Quarantined) != 0 {
		t.Errorf("v13's own records must not quarantine anyone: %+v", report.Quarantined)
	}
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "UPSERT") || strings.Contains(stmt, "UPDATE app_user") || strings.Contains(stmt, "UPDATE mem_scope") || strings.Contains(stmt, "UPDATE org") {
			t.Errorf("an existing principal was rewritten: %s", stmt)
		}
	}
}

// TestDedupTombstonesCarryAFeedVersion asserts a row the dedup pass
// invalidates gets updated_at and the version expression it was given, so the
// change feed reports the tombstone.
func TestDedupTombstonesCarryAFeedVersion(t *testing.T) {
	f := newFakeExecutor()
	f.duplicates["vector_memories"] = []map[string]interface{}{
		{"org_id": LegacyOrgID, "scope": LegacyUnassignedScopeID, "content_hash": "h", "n": uint64(2),
			"visibility": "org", "created_by": ""},
	}
	// Newest first, as the ORDER BY returns them: the first row survives.
	f.clusterIDs = []map[string]interface{}{{"id": "vector_memories:new"}, {"id": "vector_memories:old"}}
	if _, err := dedupTable(context.Background(), f, "vector_memories", sequenceVersionExpr); err != nil {
		t.Fatalf("dedup failed: %v", err)
	}
	var tombstone string
	for _, stmt := range f.statements {
		if strings.Contains(stmt, "superseded_by = type::record($keep)") {
			tombstone = stmt
		}
	}
	if !strings.Contains(tombstone, "version = "+sequenceVersionExpr) || !strings.Contains(tombstone, "updated_at = time::now()") {
		t.Errorf("the tombstone does not get a feed version and updated_at: %s", tombstone)
	}
}

// TestRepairV13SupersedesOnlyWhenFactsWereRecovered asserts the stale fact
// pass runs after a kv recovery, from a sequence mark, and not otherwise.
func TestRepairV13SupersedesOnlyWhenFactsWereRecovered(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.pending["kv_memories"] = 2
	if _, err := RepairV13(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if !strings.Contains(strings.Join(f.statements, "\n"), "source.origin = 'legacy' AND version > $__mark") {
		t.Error("recovered facts were not checked against newer saves")
	}

	g := newFakeExecutor()
	healthyIndexes(g)
	g.pending["events"] = 2
	if _, err := RepairV13(context.Background(), g, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if strings.Contains(strings.Join(g.statements, "\n"), "version > $__mark") {
		t.Error("the stale fact pass ran although no fact was recovered")
	}
}

// TestRepairV13RecordsItsCutoffOnceAndSweepsOnlyOlderRows asserts the first
// repair records the cutoff, a later one reuses it, and every backfill pass
// is limited to rows created before it.
func TestRepairV13RecordsItsCutoffOnceAndSweepsOnlyOlderRows(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.userIDs = []string{"alice"}
	f.pending["kv_memories"] = 2
	f.pending["wrote"] = 1

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.Cutoff == "" {
		t.Fatal("the first repair must record a cutoff")
	}
	for _, stmt := range f.statements {
		if !strings.Contains(stmt, "LET $batch") {
			continue
		}
		col := "created_at"
		if strings.Contains(stmt, "FROM wrote") {
			col = "timestamp"
		}
		if !strings.Contains(stmt, "("+col+" = NONE OR "+col+" < <datetime> $__cutoff)") {
			t.Errorf("a pass is not limited to rows before the cutoff: %s", stmt)
		}
	}

	g := newFakeExecutor()
	healthyIndexes(g)
	g.cutoff = report.Cutoff
	if _, err := RepairV13(context.Background(), g, V13Options{}); err != nil {
		t.Fatalf("second repair failed: %v", err)
	}
	for _, stmt := range g.statements {
		if strings.HasPrefix(stmt, "CREATE "+RepairCutoffRecord) {
			t.Error("a later repair recorded the cutoff again")
		}
	}
}

// TestAMissingSequenceFailsTheRepair asserts an error that only looks like a
// missing table, here the change feed sequence, aborts the repair instead of
// skipping work.
func TestAMissingSequenceFailsTheRepair(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.pending["kv_memories"] = 2
	f.failOn = "LET $batch"
	f.failWith = "The sequence 'mem_version' does not exist"

	if _, err := RepairV13(context.Background(), f, V13Options{}); err == nil || !strings.Contains(err.Error(), "sequence") {
		t.Fatalf("expected the missing sequence to fail the repair, got %v", err)
	}
}

// TestAnUndecodableLabelFailsInsteadOfGoingOrgWide asserts a user_id label
// that is not a string fails the run: skipping it would let the unassigned
// pass make that user's rows org-visible. A null label is no label.
func TestAnUndecodableLabelFailsInsteadOfGoingOrgWide(t *testing.T) {
	if _, ok, err := legacyLabel(map[string]interface{}{"user_id": nil}, "kv_memories"); ok || err != nil {
		t.Errorf("a null label is no label, got ok=%v err=%v", ok, err)
	}
	if v, ok, err := legacyLabel(map[string]interface{}{"user_id": "alice"}, "kv_memories"); v != "alice" || !ok || err != nil {
		t.Errorf("a string label must be read, got %q %v %v", v, ok, err)
	}
	f := newFakeExecutor()
	f.rawUserIDs = []interface{}{"alice", float64(42)}
	f.pending["kv_memories"] = 2
	if _, err := ApplyV13Data(context.Background(), f, V13Options{}); err == nil || !strings.Contains(err.Error(), "float64") {
		t.Fatalf("a numeric label must fail the migration, got %v", err)
	}
	g := newFakeExecutor()
	healthyIndexes(g)
	g.rawUserIDs = []interface{}{map[string]interface{}{"x": 1}}
	g.pending["kv_memories"] = 2
	if _, err := RepairV13(context.Background(), g, V13Options{}); err == nil {
		t.Fatal("an object label must fail the repair")
	}
	for _, stmt := range g.statements {
		if strings.Contains(stmt, "LET $batch") {
			t.Errorf("the repair swept rows after an undecodable label: %s", stmt)
		}
	}
}

// TestRepairV13DoesNoWorkWhenOnlyQuarantinedRowsRemain asserts the work is
// gated on the counts after the quarantine: no principal, no sequence value,
// no state write and no batch.
func TestRepairV13DoesNoWorkWhenOnlyQuarantinedRowsRemain(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.userIDs = []string{"Alice", "alice"}
	f.pending["kv_memories"] = 2
	f.quarantineHidesAll = true

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if report.NeedsRepair() || len(report.Quarantined) != 2 {
		t.Errorf("expected two quarantined labels and nothing repaired, got %+v", report)
	}
	for _, stmt := range f.statements {
		for _, w := range []string{"CREATE ", "UPSERT", "LET $batch", "sequence::nextval", "UPDATE "} {
			if strings.Contains(stmt, w) {
				t.Errorf("a store with only quarantined rows was written to: %s", stmt)
			}
		}
	}
}

// TestRepairV13ResumesPendingSteps asserts a start with no stranded rows
// left still finishes the stale-fact and dedup passes an earlier start owed,
// and clears them.
func TestRepairV13ResumesPendingSteps(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.mark = 500
	f.supersedePending = true
	f.dedupPending = true

	if _, err := RepairV13(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	joined := strings.Join(f.statements, "\n")
	if !strings.Contains(joined, "source.origin = 'legacy' AND version > $__mark") {
		t.Error("the pending stale-fact pass was not resumed")
	}
	if !strings.Contains(joined, "FROM vector_memories") || !strings.Contains(joined, "GROUP BY org_id, scope, content_hash") {
		t.Error("the pending vector dedup was not resumed")
	}
	if f.supersedePending || f.dedupPending {
		t.Errorf("the pending steps were not cleared: supersede=%v dedup=%v", f.supersedePending, f.dedupPending)
	}
}

// TestRepairV13RecordsPendingStepsBeforeWritingRows asserts the mark and the
// pending steps are stored before the first batch, so a start that dies
// mid-recovery leaves the next one something to resume.
func TestRepairV13RecordsPendingStepsBeforeWritingRows(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["kv_memories"] = 2
	f.pending["vector_memories"] = 1
	f.failOn = "LET $batch"

	if _, err := RepairV13(context.Background(), f, V13Options{}); err == nil {
		t.Fatal("expected the injected failure")
	}
	if !f.supersedePending || !f.dedupPending || f.mark != 1000 {
		t.Errorf("the owed steps were not recorded first: mark=%d supersede=%v dedup=%v", f.mark, f.supersedePending, f.dedupPending)
	}
}

// TestRepairV13OwesTheDocumentPassAfterAKBRecovery asserts a recovery that
// touches knowledge_base records the document keep-newest pass and runs it.
func TestRepairV13OwesTheDocumentPassAfterAKBRecovery(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["knowledge_base"] = 2
	if _, err := RepairV13(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if !strings.Contains(strings.Join(f.statements, "\n"), "FROM knowledge_base WHERE valid_to = NONE AND source.origin = 'legacy' AND version > $__mark") {
		t.Error("the document keep-newest pass did not run")
	}
	if f.kbPending {
		t.Error("the document pass was not cleared")
	}
}

// TestRepairV13SkipsWhileAnotherProcessHoldsTheLock asserts a repair that
// finds the lock held does no work, records nothing and reports Busy rather
// than an error.
func TestRepairV13SkipsWhileAnotherProcessHoldsTheLock(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["kv_memories"] = 3
	f.lockOwner = "repair-someone-else"

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil || !report.Busy {
		t.Fatalf("expected Busy and no error, got %+v, %v", report, err)
	}
	for _, stmt := range f.statements {
		for _, w := range []string{"LET $batch", "sequence::nextval", "SET recovery_mark", "CREATE app_user", "CREATE org:"} {
			if strings.Contains(stmt, w) {
				t.Errorf("a repair without the lock wrote: %s", stmt)
			}
		}
	}
	if f.lockOwner != "repair-someone-else" {
		t.Errorf("the other owner's lock was taken or cleared: %q", f.lockOwner)
	}
}

// TestRepairV13TakesRefreshesAndReleasesTheLock asserts the lock is taken
// before any write, refreshed per step and released at the end, and that a
// healthy store never touches it.
func TestRepairV13TakesRefreshesAndReleasesTheLock(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["kv_memories"] = 2
	f.pending["events"] = 1
	if _, err := RepairV13(context.Background(), f, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if f.lockTakes < 3 || f.lockReleases != 1 || f.lockOwner != "" {
		t.Errorf("expected the lock taken, refreshed per step and released once: takes=%d releases=%d owner=%q",
			f.lockTakes, f.lockReleases, f.lockOwner)
	}
	var firstLock, firstWrite = -1, -1
	for i, stmt := range f.statements {
		if firstLock < 0 && strings.Contains(stmt, "SET lock_owner = $owner") {
			firstLock = i
		}
		if firstWrite < 0 && (strings.Contains(stmt, "sequence::nextval") || strings.HasPrefix(stmt, "CREATE ")) {
			firstWrite = i
		}
	}
	if firstLock < 0 || firstWrite < firstLock {
		t.Errorf("a write came before the lock (lock at %d, first write at %d)", firstLock, firstWrite)
	}

	g := newFakeExecutor()
	healthyIndexes(g)
	g.cutoff = "2026-11-27T00:00:00Z"
	if _, err := RepairV13(context.Background(), g, V13Options{}); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	if g.lockTakes != 0 {
		t.Errorf("a healthy store took the lock %d times", g.lockTakes)
	}
}

// TestPlanV13RepairWritesNothing asserts the plan, cheap and detailed, only
// reads, even with no state recorded, and counts the rows per target scope.
func TestPlanV13RepairWritesNothing(t *testing.T) {
	for _, detailed := range []bool{false, true} {
		f := newFakeExecutor()
		healthyIndexes(f)
		f.userIDs = []string{"alice"}
		f.pending["kv_memories"] = 5
		f.unlabelled["kv_memories"] = 2
		f.pending["vector_memories"] = 1
		f.supersedePending = true
		f.cutoff = "" // no repair has run yet

		plan, err := PlanV13Repair(context.Background(), f, detailed)
		if err != nil {
			t.Fatalf("plan failed: %v", err)
		}
		if !plan.Needed() || plan.Total() == 0 {
			t.Errorf("detailed=%v: expected work, got %+v", detailed, plan)
		}
		if plan.Rows["kv_memories"]["mem_scope:legacy_personal_alice"] == 0 {
			t.Errorf("detailed=%v: no rows planned for alice's scope: %+v", detailed, plan.Rows)
		}
		for _, stmt := range f.statements {
			upper := strings.ToUpper(strings.TrimSpace(stmt))
			for _, w := range []string{"CREATE ", "UPSERT", "UPDATE ", "DEFINE ", "REMOVE ", "DELETE ", "SEQUENCE::NEXTVAL", "LET $BATCH"} {
				if strings.Contains(upper, w) {
					t.Errorf("detailed=%v: the plan wrote: %s", detailed, stmt)
				}
			}
		}
	}
}

// TestRepairV13RecutsTheFactIndexUnderTheLease asserts a store that only owes
// the fact index re-cut gets it inside the lease.
func TestRepairV13RecutsTheFactIndexUnderTheLease(t *testing.T) {
	f := newFakeExecutor()
	for _, table := range HashUniqueTables {
		f.indexes[table] = []string{hashIndexName(table)}
	}
	f.indexes["kv_memories"] = append(f.indexes["kv_memories"], LegacyFactIndex)

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil || !report.FactIndexRecut {
		t.Fatalf("expected the fact index re-cut, got %+v, %v", report, err)
	}
	lockAt, defineAt := -1, -1
	for i, stmt := range f.statements {
		if lockAt < 0 && strings.Contains(stmt, "lock_owner = $owner") {
			lockAt = i
		}
		if defineAt < 0 && strings.Contains(stmt, "DEFINE INDEX IF NOT EXISTS "+FactIndex) {
			defineAt = i
		}
	}
	if lockAt < 0 || defineAt < lockAt {
		t.Errorf("the fact index was re-cut outside the lease (lock at %d, define at %d)", lockAt, defineAt)
	}
}

// TestTheHeartbeatStopsARunThatLostTheLease asserts a lease taken over
// mid-run stops the loops and is reported as Busy, not as an error.
func TestTheHeartbeatStopsARunThatLostTheLease(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["kv_memories"] = 10
	f.stealLockOnBatch = 2
	prev := repairHeartbeatEvery
	repairHeartbeatEvery = 0
	t.Cleanup(func() { repairHeartbeatEvery = prev })

	report, err := RepairV13(context.Background(), f, V13Options{BatchSize: 1})
	if err != nil || !report.Busy {
		t.Fatalf("a lost lease must be Busy without an error, got %+v, %v", report, err)
	}
	if f.batches["kv_memories"] > 3 {
		t.Errorf("the loop kept writing after the lease was lost: %d batches", f.batches["kv_memories"])
	}
}

// TestABusyRepairWritesNothing asserts a repair that finds the lease held by
// a live owner issues no write of any kind: no field definition, no state
// record, no lock update, no row.
func TestABusyRepairWritesNothing(t *testing.T) {
	f := newFakeExecutor()
	healthyIndexes(f)
	f.cutoff = "2026-11-27T00:00:00Z"
	f.pending["kv_memories"] = 3
	f.lockOwner = "repair-someone-else"

	report, err := RepairV13(context.Background(), f, V13Options{})
	if err != nil || !report.Busy {
		t.Fatalf("expected Busy, got %+v, %v", report, err)
	}
	for _, stmt := range f.statements {
		upper := strings.ToUpper(strings.TrimSpace(stmt))
		for _, w := range []string{"DEFINE ", "CREATE ", "UPDATE ", "UPSERT", "REMOVE ", "DELETE ", "SEQUENCE::NEXTVAL", "LET $BATCH"} {
			if strings.Contains(upper, w) {
				t.Errorf("a Busy repair wrote: %s", stmt)
			}
		}
	}
}
