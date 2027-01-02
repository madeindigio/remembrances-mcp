//go:build integration

package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// One test per call site the decoding audit fixed. Each one reads a number or
// a record id back through the real engine, so it fails on the path (embedded
// JSON or remote CBOR) whose kind the site used to miss. Run it against both:
//
//	go test -tags integration ./internal/storage/ -run Decod
//	SURREALDB_URL=ws://... go test -tags integration ./internal/storage/ -run Decod

func TestDecodingStatsCountsAreNotZero(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	for _, key := range []string{"k1", "k2"} {
		if err := tn.st.SaveFact(alice, "decode-label", key, "v"); err != nil {
			t.Fatalf("SaveFact: %v", err)
		}
	}
	if err := tn.st.IndexVector(alice, "decode-label", "a note", vec(1), nil); err != nil {
		t.Fatalf("IndexVector: %v", err)
	}
	if err := tn.st.SaveDocument(alice, "d.md", "doc", vec(2), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}

	stats, err := tn.st.GetStats(alice, "")
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if stats.KeyValueCount != 2 || stats.VectorCount != 1 || stats.DocumentCount != 1 {
		t.Errorf("stats = %+v, want 2 facts, 1 vector, 1 document", stats)
	}

	counts, err := tn.st.CountByUserID(alice, "kv_memories")
	if err != nil {
		t.Fatalf("CountByUserID: %v", err)
	}
	// The label a principal's row carries is the tenancy layer's business;
	// what this site decodes is the count.
	total := 0
	for _, n := range counts {
		total += n
	}
	if total != 2 {
		t.Errorf("CountByUserID = %v, want 2 rows in all", counts)
	}
}

func TestDecodingEventIDAndRelevance(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	id, createdAt, err := tn.st.SaveEvent(alice, "", "standup", "we shipped the decoder", vec(4), nil)
	if err != nil {
		t.Fatalf("SaveEvent: %v", err)
	}
	if _, ok := keyOfTable(id, "events"); !ok {
		t.Errorf("SaveEvent id = %q, want an events record id", id)
	}
	if createdAt.IsZero() {
		t.Error("SaveEvent returned a zero created_at")
	}

	got, err := tn.st.SearchEvents(alice, EventSearchParams{Embedding: vec(4), Limit: 5})
	if err != nil {
		t.Fatalf("SearchEvents: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("SearchEvents = %+v, want the one event", got)
	}
	if got[0].Event.ID != id {
		t.Errorf("SearchEvents id = %q, want %q", got[0].Event.ID, id)
	}
	if got[0].Relevance <= 0 {
		t.Errorf("relevance = %v, want a positive score", got[0].Relevance)
	}
	if got[0].Event.CreatedAt.IsZero() {
		t.Error("SearchEvents returned a zero created_at")
	}
}

func TestDecodingDocumentEmbeddingAndSimilarity(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	embedding := vec(5)
	if err := tn.st.SaveDocument(alice, "e.md", "doc", embedding, nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	doc, err := tn.st.GetDocument(alice, "e.md")
	if err != nil || doc == nil {
		t.Fatalf("GetDocument = %v, %v", doc, err)
	}
	if len(doc.Embedding) != len(embedding) {
		t.Fatalf("embedding has %d elements, want %d", len(doc.Embedding), len(embedding))
	}
	for i := range embedding {
		if doc.Embedding[i] != embedding[i] {
			t.Fatalf("embedding[%d] = %v, want %v", i, doc.Embedding[i], embedding[i])
		}
	}

	hits, err := tn.st.SearchDocuments(alice, embedding, 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchDocuments = %+v, %v", hits, err)
	}
	if hits[0].Similarity < 0.99 {
		t.Errorf("similarity of an identical vector = %v, want ~1", hits[0].Similarity)
	}
}

func TestDecodingVectorSimilarity(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	if err := tn.st.IndexVector(alice, "", "a note", vec(6), nil); err != nil {
		t.Fatalf("IndexVector: %v", err)
	}
	hits, err := tn.st.SearchSimilar(alice, "", vec(6), 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchSimilar = %+v, %v", hits, err)
	}
	if hits[0].Similarity < 0.99 {
		t.Errorf("similarity of an identical vector = %v, want ~1", hits[0].Similarity)
	}
	if _, ok := keyOfTable(hits[0].ID, "vector_memories"); !ok {
		t.Errorf("id = %q, want a vector_memories record id", hits[0].ID)
	}
}

// TestDecodingSymbolPositions covers what the code-manipulation tools read
// through Query: a position that decoded as 0 made an edit start at byte 0.
func TestDecodingSymbolPositions(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	if err := tn.st.CreateCodeProject(alice, codeProjectFixture()); err != nil {
		t.Fatalf("CreateCodeProject: %v", err)
	}
	sym := &treesitter.CodeSymbol{
		ProjectID:  "proj",
		FilePath:   "main.go",
		Language:   treesitter.Language("go"),
		SymbolType: treesitter.SymbolType("function"),
		Name:       "Run",
		NamePath:   "Run",
		StartLine:  3,
		EndLine:    9,
		StartByte:  120,
		EndByte:    480,
		SourceCode: "func Run() {}",
	}
	if err := tn.st.SaveCodeSymbol(alice, sym); err != nil {
		t.Fatalf("SaveCodeSymbol: %v", err)
	}

	rows, err := tn.st.Query(alice,
		`SELECT * FROM code_symbols WHERE project_id = $project_id AND name_path = $name_path LIMIT 1;`,
		map[string]interface{}{"project_id": "proj", "name_path": "Run"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("Query = %+v, %v", rows, err)
	}
	for field, want := range map[string]int{"start_line": 3, "end_line": 9, "start_byte": 120, "end_byte": 480} {
		got, err := ToInt(rows[0][field])
		if err != nil {
			t.Fatalf("%s: %v", field, err)
		}
		if got != want {
			t.Errorf("%s = %d, want %d", field, got, want)
		}
	}
	if _, err := RecordIDString(rows[0]["id"]); err != nil {
		t.Errorf("id: %v", err)
	}
}

// Nothing keeps a running count: the statistics follow every write and delete,
// and a write does not recount the table into user_stats, which an older
// store can still hold rows in.
func TestStatsFollowWritesAndDeletes(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	want := func(when string, facts, docs int) {
		t.Helper()
		stats, err := tn.st.GetStats(alice, "")
		if err != nil {
			t.Fatalf("GetStats: %v", err)
		}
		if stats.KeyValueCount != facts || stats.DocumentCount != docs {
			t.Errorf("%s: %d facts and %d documents, want %d and %d", when, stats.KeyValueCount, stats.DocumentCount, facts, docs)
		}
	}
	want("empty", 0, 0)
	label := tn.alice.LegacyUserID
	if _, err := tn.st.Query(context.Background(), "CREATE user_stats SET user_id = $u, key_value_count = 99, document_count = 99;", map[string]interface{}{"u": label}); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.SaveFact(alice, "label", "k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.SaveDocument(alice, "d.md", "doc", vec(2), nil); err != nil {
		t.Fatal(err)
	}
	want("after writing", 1, 1)
	if err := tn.st.DeleteFact(alice, "label", "k"); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.DeleteDocument(alice, "d.md"); err != nil {
		t.Fatal(err)
	}
	want("after deleting", 0, 0)
	rows, err := tn.st.Query(context.Background(), "SELECT key_value_count, document_count FROM user_stats;", nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("user_stats = %v, %v, want the one seeded row", rows, err)
	}
	for _, f := range []string{"key_value_count", "document_count"} {
		if fmt.Sprint(rows[0][f]) != "99" {
			t.Errorf("a write refreshed user_stats.%s: %v", f, rows[0][f])
		}
	}
}
