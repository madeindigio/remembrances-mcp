//go:build integration

package mcp_tools

import (
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Multi-piece embeddings through the tools (docs/adr/multi-piece-embeddings.md):
// add_vector, update_vector and save_event store one vector per piece of a
// long text, so search_vectors and search_events find it by the piece that
// holds the fact, ahead of a short memory that shares query words.
//
//	go test -tags integration -run Pieces ./pkg/mcp_tools/...

const piecesQuery = "storage room access code quokka marmalade zeppelin"

// piecesDistractor shares two query words; by the whole-text vector alone
// it outranks the long memory (see topVectorResult).
const piecesDistractor = "The storage room is on the second floor, next to the printer."

// piecesEmbedder is the bag embedder behind the full-text wrapper, with
// pieces small enough for a bag of words: the fake has no attention, so one
// sentence in an 800-byte piece is still diluted where a real model is not
// (gguf_pieces_integration_test.go measures the real model at 800).
func piecesEmbedder() embedder.Embedder {
	e := embedder.NewFullTextEmbedder(bagEmbedder{}, 4000)
	embedder.ConfigurePieces(e, 200, 30)
	return e
}

func TestPiecesToolsFindTheTailFactAheadOfADistractor(t *testing.T) {
	env := newKBToolEnv(t, false)
	emb := piecesEmbedder()
	tm := NewToolManager(env.st, emb, "")
	ctx := asP(env.alice)

	long := fullTextLongMemory()
	// Control: the whole-text vectors rank the distractor first.
	q, _ := emb.EmbedQuery(ctx, piecesQuery)
	lv, _ := emb.EmbedQuery(ctx, long)
	dv, _ := emb.EmbedQuery(ctx, piecesDistractor)
	if cos32(q, lv) >= cos32(q, dv) {
		t.Fatalf("fixture: whole text %.3f must lose to the distractor %.3f", cos32(q, lv), cos32(q, dv))
	}

	for _, m := range []string{piecesDistractor, "Weekly yoga class moved to Thursday evenings.", long} {
		if _, err := call(t, tm.addVectorHandler, ctx, map[string]interface{}{"user_id": "alice", "content": m}); err != nil {
			t.Fatalf("add_vector: %v", err)
		}
	}
	out, err := call(t, tm.searchVectorsHandler, ctx, map[string]interface{}{"user_id": "alice", "query": piecesQuery, "limit": 1})
	if err != nil {
		t.Fatalf("search_vectors: %v", err)
	}
	if !strings.Contains(out, "Planning note 0 ") || strings.Contains(out, "second floor") {
		t.Fatalf("the top result is not the long memory:\n%s", out)
	}
	if !strings.Contains(out, fullTextTailFact) {
		t.Fatalf("the result does not carry the full memory text:\n%s", out)
	}

	// update_vector: the new text's fact is found, the old one no longer.
	hits, err := env.st.SearchSimilar(ctx, "", q, 1)
	if err != nil || len(hits) != 1 || hits[0].PieceIndex == nil {
		t.Fatalf("storage search: %+v, %v", hits, err)
	}
	updated := strings.Replace(long, fullTextTailFact, "The garage door opener code is wombat lantern.", 1)
	if _, err := call(t, tm.updateVectorHandler, ctx, map[string]interface{}{"user_id": "alice", "id": hits[0].ID, "content": updated}); err != nil {
		t.Fatalf("update_vector: %v", err)
	}
	out, err = call(t, tm.searchVectorsHandler, ctx, map[string]interface{}{"user_id": "alice", "query": "garage door opener code wombat lantern", "limit": 1})
	if err != nil || !strings.Contains(out, "wombat lantern") {
		t.Fatalf("search after update_vector: %v\n%s", err, out)
	}
	out, err = call(t, tm.searchVectorsHandler, ctx, map[string]interface{}{"user_id": "alice", "query": piecesQuery, "limit": 1})
	if err != nil || !strings.Contains(out, "second floor") {
		t.Fatalf("after the update the distractor must lead for the old fact: %v\n%s", err, out)
	}
}

func TestPiecesSaveEventFindsTheTailFact(t *testing.T) {
	env := newKBToolEnv(t, false)
	tm := NewToolManager(env.st, piecesEmbedder(), "")
	ctx := asP(env.alice)

	for _, c := range []string{piecesDistractor, fullTextLongMemory()} {
		if _, err := call(t, tm.saveEventHandler, ctx, map[string]interface{}{"user_id": "alice", "subject": "notes", "content": c}); err != nil {
			t.Fatalf("save_event: %v", err)
		}
	}
	q, _ := bagEmbedder{}.EmbedQuery(ctx, piecesQuery)
	got, err := env.st.SearchEvents(ctx, storage.EventSearchParams{Embedding: q, Limit: 2})
	if err != nil || len(got) != 2 {
		t.Fatalf("SearchEvents: %v, %v", got, err)
	}
	if !strings.HasPrefix(got[0].Event.Content, "Planning note 0 ") {
		t.Fatalf("the top event is %.40q (%.3f), want the long one", got[0].Event.Content, got[0].Relevance)
	}
	out, err := call(t, tm.searchEventsHandler, ctx, map[string]interface{}{"user_id": "alice", "query": piecesQuery, "limit": 1})
	if err != nil || !strings.Contains(out, "Planning note 0 ") {
		t.Fatalf("search_events: %v\n%s", err, out)
	}
}
