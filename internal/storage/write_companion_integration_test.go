//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// companionLog is what a module would commit with a write: one row of its own
// table naming the rows written.
const companionLog = `CREATE companion_log SET label = $log_label, rows = $__written.map(|$r| <string> $r.id), versions = $__written.map(|$r| $r.version)`

type companionCase struct {
	name  string
	table string
	// want is how many rows the companion is told about.
	want int
	// live is the number of live rows in table after the write; a refused
	// write must leave liveBefore.
	live, liveBefore int
	setup            func(ctx context.Context, st *SurrealDBStorage) error
	write            func(ctx context.Context, st *SurrealDBStorage) error
}

func companionCases() []companionCase {
	none := func(context.Context, *SurrealDBStorage) error { return nil }
	fact := func(ctx context.Context, st *SurrealDBStorage) error { return st.SaveFact(ctx, "", "k", "v1") }
	vector := func(ctx context.Context, st *SurrealDBStorage) error {
		return st.IndexVectorPieces(ctx, "", "old text", vec(1), [][]float32{vec(2), vec(3)}, nil)
	}
	vectorID := func(ctx context.Context, st *SurrealDBStorage) string {
		rows, err := st.Query(ctx, "SELECT id FROM vector_memories WHERE valid_to = NONE LIMIT 1", nil)
		if err != nil || len(rows) == 0 {
			return ""
		}
		id, _ := RecordIDString(rows[0]["id"])
		return id
	}
	entities := func(ctx context.Context, st *SurrealDBStorage) error {
		if err := st.CreateEntity(ctx, "person", "ann", nil); err != nil {
			return err
		}
		return st.CreateEntity(ctx, "person", "ben", nil)
	}
	chunks := func(texts ...string) func(context.Context, *SurrealDBStorage) error {
		return func(ctx context.Context, st *SurrealDBStorage) error {
			vecs := make([][]float32, len(texts))
			for i := range vecs {
				vecs[i] = vec(i + 1)
			}
			return st.SaveDocumentChunks(ctx, "doc.md", texts, vecs, map[string]interface{}{"m": "x"})
		}
	}
	document := func(ctx context.Context, st *SurrealDBStorage) error {
		return st.SaveDocument(ctx, "doc.md", "text", vec(1), nil)
	}
	return []companionCase{
		{"save_fact_new", "kv_memories", 1, 1, 0, none, fact},
		{"save_fact_replacing", "kv_memories", 1, 1, 1, fact, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.SaveFact(ctx, "", "k", "v2")
		}},
		{"update_fact", "kv_memories", 1, 1, 1, fact, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.UpdateFact(ctx, "", "k", "v2")
		}},
		{"delete_fact", "kv_memories", 1, 0, 1, fact, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.DeleteFact(ctx, "", "k")
		}},
		{"delete_fact_missing", "kv_memories", 0, 0, 0, none, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.DeleteFact(ctx, "", "k")
		}},
		{"index_vector", "vector_memories", 1, 1, 0, none, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.IndexVector(ctx, "", "text", vec(1), nil)
		}},
		{"index_vector_pieces", "vector_pieces", 1, 2, 0, none, vector},
		{"update_vector", "vector_memories", 1, 1, 1, vector, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.UpdateVector(ctx, vectorID(ctx, st), "", "new text", vec(4), nil)
		}},
		{"update_vector_pieces", "vector_pieces", 1, 3, 2, vector, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.UpdateVectorPieces(ctx, vectorID(ctx, st), "", "new text", vec(4), [][]float32{vec(5), vec(6), vec(7)}, nil)
		}},
		{"delete_vector", "vector_pieces", 1, 0, 2, vector, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.DeleteVector(ctx, vectorID(ctx, st), "")
		}},
		{"save_event", "events", 1, 1, 0, none, func(ctx context.Context, st *SurrealDBStorage) error {
			id, at, err := st.SaveEvent(ctx, "", "s", "c", vec(1), nil)
			if err == nil && (id == "" || at.IsZero()) {
				return fmt.Errorf("SaveEvent returned id %q at %v", id, at)
			}
			return err
		}},
		{"delete_event", "events", 1, 0, 1, func(ctx context.Context, st *SurrealDBStorage) error {
			_, _, err := st.SaveEvent(ctx, "", "s", "c", vec(1), nil)
			return err
		}, func(ctx context.Context, st *SurrealDBStorage) error {
			rows, err := st.Query(ctx, "SELECT id FROM events LIMIT 1", nil)
			if err != nil || len(rows) == 0 {
				return fmt.Errorf("no event to delete: %v", err)
			}
			id, _ := RecordIDString(rows[0]["id"])
			return st.DeleteEvent(ctx, id, "")
		}},
		{"create_entity", "entities", 1, 1, 0, none, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.CreateEntity(ctx, "person", "ann", nil)
		}},
		{"delete_entity", "entities", 1, 1, 2, entities, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.DeleteEntity(ctx, "ann")
		}},
		{"create_relationship", "companion_knows", 1, 1, 0, entities, func(ctx context.Context, st *SurrealDBStorage) error {
			return st.CreateRelationship(ctx, "ann", "ben", "companion_knows", nil)
		}},
		{"save_document", "knowledge_base", 1, 1, 1, document, document},
		{"save_document_chunks", "knowledge_base", 3, 3, 2, chunks("a", "b"), chunks("c", "d", "e")},
		{"delete_document", "knowledge_base", 2, 0, 2, chunks("a", "b"), func(ctx context.Context, st *SurrealDBStorage) error {
			return st.DeleteDocument(ctx, "doc.md")
		}},
	}
}

// emptyMemory removes the rows of every table the cases write, so that one
// migrated store serves them all.
func emptyMemory(t *testing.T, st *SurrealDBStorage) {
	t.Helper()
	for _, table := range []string{"kv_memories", "vector_memories", "vector_pieces", "events", "entities",
		"knowledge_base", "companion_knows", "companion_log"} {
		if _, err := st.query(context.Background(), "DELETE "+table, nil); err != nil && !isMissingTable(err) {
			t.Fatal(err)
		}
	}
}

func liveCount(t *testing.T, st *SurrealDBStorage, table string) int {
	t.Helper()
	rows, err := st.Query(context.Background(), "SELECT count() AS n FROM "+table+" WHERE valid_to = NONE GROUP ALL", nil)
	if err != nil && !isMissingTable(err) {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		return 0
	}
	return toIntValue(rows[0]["n"])
}

func companionRowCount(t *testing.T, st *SurrealDBStorage, table string) int {
	t.Helper()
	rows, err := st.Query(context.Background(), "SELECT count() AS n FROM "+table+" GROUP ALL", nil)
	if err != nil && !isMissingTable(err) {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		return 0
	}
	return toIntValue(rows[0]["n"])
}

// TestACompanionCommitsWithEveryTypedWrite runs each write twice, on empty
// tables: with a companion that logs it, and with one that refuses it.
func TestACompanionCommitsWithEveryTypedWrite(t *testing.T) {
	tn := newTenants(t)
	for _, tc := range companionCases() {
		t.Run(tc.name, func(t *testing.T) {
			emptyMemory(t, tn.st)
			ctx := as(tn.alice)
			if _, err := tn.st.query(ctx, "DEFINE TABLE IF NOT EXISTS companion_log SCHEMALESS", nil); err != nil {
				t.Fatal(err)
			}
			if err := tc.setup(ctx, tn.st); err != nil {
				t.Fatalf("setup: %v", err)
			}

			// Refused: nothing of the write survives, the previous state does.
			totalBefore := companionRowCount(t, tn.st, tc.table)
			refused := NewWriteCompanion(companionLog+`; THROW "refused by the companion"`, map[string]interface{}{"log_label": tc.name})
			if err := tc.write(WithWriteCompanion(ctx, refused), tn.st); err == nil {
				t.Error("a refused companion did not fail the write")
			}
			if refused.Committed() || refused.Written() != nil {
				t.Error("a refused companion reports itself committed")
			}
			if got := liveCount(t, tn.st, tc.table); got != tc.liveBefore {
				t.Errorf("after a refused write %s has %d live rows, want %d", tc.table, got, tc.liveBefore)
			}
			if got := companionRowCount(t, tn.st, tc.table); got != totalBefore {
				t.Errorf("a refused write left %d rows in %s, want %d", got, tc.table, totalBefore)
			}
			if got := companionRowCount(t, tn.st, "companion_log"); got != 0 {
				t.Errorf("a refused companion left %d rows", got)
			}

			// Accepted: both are there, and the log names the rows written.
			c := NewWriteCompanion(companionLog, map[string]interface{}{"log_label": tc.name})
			if err := tc.write(WithWriteCompanion(ctx, c), tn.st); err != nil {
				t.Fatalf("write: %v", err)
			}
			if !c.Committed() {
				t.Fatal("the companion was not committed")
			}
			if got := liveCount(t, tn.st, tc.table); got != tc.live {
				t.Errorf("%s has %d live rows, want %d", tc.table, got, tc.live)
			}
			written := c.Written()
			if len(written) != tc.want {
				t.Fatalf("Written() = %v, want %d rows", written, tc.want)
			}
			logs, err := tn.st.Query(ctx, "SELECT rows, versions FROM companion_log", nil)
			if err != nil || len(logs) != 1 {
				t.Fatalf("log rows = %v, %v", logs, err)
			}
			ids := []string{}
			for _, row := range written {
				ids = append(ids, row.ID)
				got, err := tn.st.Query(ctx, "SELECT version FROM type::record($rid)", map[string]interface{}{"rid": row.ID})
				if err != nil || len(got) != 1 || int64(toIntValue(got[0]["version"])) != row.Version || row.Version == 0 {
					t.Errorf("%s: stored %v (%v), Written says version %d", row.ID, got, err, row.Version)
				}
			}
			logged := []string{}
			for _, id := range logs[0]["rows"].([]interface{}) {
				logged = append(logged, fmt.Sprint(id))
			}
			if !reflect.DeepEqual(ids, logged) {
				t.Errorf("the log names %v, Written says %v", logged, ids)
			}
		})
	}
}

// TestACompanionWriteStoresWhatThePlainWriteStores compares the rows of the two
// paths column by column, leaving out what differs between any two writes.
func TestACompanionWriteStoresWhatThePlainWriteStores(t *testing.T) {
	tn := newTenants(t)
	for _, tc := range companionCases() {
		t.Run(tc.name, func(t *testing.T) {
			dump := func(with bool) []map[string]interface{} {
				emptyMemory(t, tn.st)
				ctx := as(tn.alice)
				if err := tc.setup(ctx, tn.st); err != nil {
					t.Fatal(err)
				}
				if with {
					ctx = WithWriteCompanion(ctx, NewWriteCompanion("", nil))
				}
				if err := tc.write(ctx, tn.st); err != nil {
					t.Fatal(err)
				}
				rows, err := tn.st.Query(ctx, "SELECT *, valid_to != NONE AS invalidated OMIT id, version, valid_from, valid_to, created_at, updated_at, timestamp, memory, in, out, from_entity, to_entity FROM "+
					tc.table+" ORDER BY version", nil)
				if err != nil && !isMissingTable(err) {
					// A projection cannot order by a column it omits on 3.x.
					rows, err = tn.st.Query(ctx, "SELECT *, valid_to != NONE AS invalidated FROM "+tc.table+" ORDER BY version", nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, row := range rows {
					for _, k := range []string{"id", "version", "valid_from", "valid_to", "created_at", "updated_at", "timestamp", "memory", "in", "out", "from_entity", "to_entity"} {
						delete(row, k)
					}
				}
				// An UPDATE of several rows numbers them in no fixed order.
				sort.Slice(rows, func(i, j int) bool { return fmt.Sprint(rows[i]) < fmt.Sprint(rows[j]) })
				return rows
			}
			plain, companion := dump(false), dump(true)
			if fmt.Sprint(plain) != fmt.Sprint(companion) {
				t.Errorf("plain:     %.600v\ncompanion: %.600v", plain, companion)
			}
		})
	}
}

// What the companion's statements return must not matter: an ONLY statement
// yields an object and a bare expression a scalar, and neither is a row set.
func TestACompanionMayReturnAnything(t *testing.T) {
	tn := newTenants(t)
	for name, stmts := range map[string]string{
		"object":      "CREATE ONLY companion_any SET n = 1;",
		"conditional": "IF $__written[0] != NONE {\n LET $x = 1; CREATE ONLY companion_any SET n = $x;\n};",
		"scalar":      "CREATE companion_any SET n = 1; 42;",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := tn.st.Query(context.Background(), "DEFINE TABLE IF NOT EXISTS companion_any SCHEMALESS; DELETE companion_any", nil); err != nil {
				t.Fatal(err)
			}
			c := NewWriteCompanion(stmts, nil)
			if err := tn.st.SaveFact(WithWriteCompanion(as(tn.alice), c), "", "k", name); err != nil {
				t.Fatal(err)
			}
			if got := companionRowCount(t, tn.st, "companion_any"); got != 1 || !c.Committed() || len(c.Written()) != 1 {
				t.Errorf("%d rows, committed %v, written %v", got, c.Committed(), c.Written())
			}
		})
	}
}

// A RETURN would end the write's block early: the rows would be stored and the
// write would report that they were not. It is refused before anything runs.
func TestACompanionWithReturnIsRefused(t *testing.T) {
	tn := newTenants(t)
	for _, stmts := range []string{
		"RETURN 1",
		"CREATE companion_any SET n = 1; IF true { return 5 }",
		"CREATE companion_any SET n = 1 RETURN NONE",
	} {
		c := NewWriteCompanion(stmts, nil)
		err := tn.st.SaveFact(WithWriteCompanion(as(tn.alice), c), "", "k", "v")
		if !errors.Is(err, ErrCompanionReturns) || c.Committed() {
			t.Errorf("%q: err %v, committed %v", stmts, err, c.Committed())
		}
	}
	if got := liveCount(t, tn.st, "kv_memories"); got != 0 {
		t.Errorf("refused writes stored %d facts", got)
	}
	c := NewWriteCompanion("LET $return = 1; LET $x = { return_code: $return }", nil)
	if err := tn.st.SaveFact(WithWriteCompanion(as(tn.alice), c), "", "k", "v"); err != nil {
		t.Errorf("a name that contains the word was refused: %v", err)
	}
}

func TestACompanionServesOneWrite(t *testing.T) {
	tn := newTenants(t)
	c := NewWriteCompanion("", nil)
	ctx := WithWriteCompanion(as(tn.alice), c)
	if err := tn.st.SaveFact(ctx, "", "k", "first"); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.SaveFact(ctx, "", "k", "second"); !errors.Is(err, ErrCompanionUsed) {
		t.Fatalf("a second write with the same companion: %v", err)
	}
	if v, err := tn.st.GetFact(ctx, "", "k"); err != nil || v != "first" {
		t.Fatalf("the refused write changed the fact to %v (%v)", v, err)
	}
}

func TestACompanionParameterMayNotShadowTheWrite(t *testing.T) {
	tn := newTenants(t)
	ctx := as(tn.alice)
	for _, name := range []string{"key", "__org"} {
		// No RETURN here: it is refused first, and would hide a parameter
		// that is not.
		c := NewWriteCompanion("LET $own = 1", map[string]interface{}{name: "x"})
		err := tn.st.SaveFact(WithWriteCompanion(ctx, c), "", "k", "v")
		if err == nil || !strings.Contains(err.Error(), "is reserved or already used") {
			t.Errorf("parameter %q: err = %v, want it refused as reserved", name, err)
		}
	}
	if got := liveCount(t, tn.st, "kv_memories"); got != 0 {
		t.Errorf("a refused parameter left %d facts", got)
	}
}

// The write binds variables of its own before the companion runs. A companion
// parameter must reach the companion with the value the caller gave it, so
// those variables use the "__" prefix that parameters may not.
func TestACompanionParameterKeepsItsValueNextToPieces(t *testing.T) {
	tn := newTenants(t)
	ctx := as(tn.alice)
	c := NewWriteCompanion("CREATE companion_log SET label = $mem", map[string]interface{}{"mem": "mine"})
	if err := tn.st.IndexVectorPieces(WithWriteCompanion(ctx, c), "", "a text", vec(1), [][]float32{vec(2), vec(3)}, nil); err != nil {
		t.Fatalf("IndexVectorPieces: %v", err)
	}
	logs, err := tn.st.Query(ctx, "SELECT label FROM companion_log", nil)
	if err != nil || len(logs) != 1 {
		t.Fatalf("log rows = %v, %v", logs, err)
	}
	if got := fmt.Sprint(logs[0]["label"]); got != "mine" {
		t.Errorf("$mem reached the companion as %q, want the caller's value", got)
	}
}
