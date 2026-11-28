//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Multi-piece embeddings (v18, docs/adr/multi-piece-embeddings.md) against
// the real engine: embedded by default, remote with SURREALDB_URL set.
//
// The fake model is bagVec, a bag of words: a vector over a whole long text
// is diluted by every word in it, while the vector of the piece that holds a
// fact is dominated by that fact's words. That is the effect a real model
// shows (a buried fact scores 0.38 whole-text and 0.73 in its piece with
// nomic-embed-text-v1.5), so the tests below exercise piece-level matching.

const piecesTestSize = 200

// pieceFiller is a long run of sentences that share no word with the query.
func pieceFiller(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "Weather report %d mentions clouds rain sunshine wind and mild temperatures over the hills. ", i)
	}
	return b.String()
}

// longWithTailFact is a long memory whose only relevant sentence is last.
func longWithTailFact() string {
	return pieceFiller(3000) + "The vault code is quokka seven."
}

// bagPieces cuts text the way the write path does and embeds each piece
// with bagVec.
func bagPieces(text string, size int) [][]float32 {
	if len(text) <= size {
		return nil
	}
	var out [][]float32
	for _, p := range embedder.ChunkText(text, size, 30) {
		out = append(out, bagVec(p, EmbeddingDimension()))
	}
	return out
}

func bagPiecesFunc(size int) migrations.ReembedPiecesFunc {
	return func(_ context.Context, _ string, text string) ([][]float32, error) {
		return bagPieces(text, size), nil
	}
}

func countRowsWhere(t *testing.T, st *SurrealDBStorage, q string, params map[string]interface{}) int {
	t.Helper()
	res, err := st.query(context.Background(), q, params)
	if err != nil {
		t.Fatalf("count: %v\n  %s", err, q)
	}
	if res == nil || len(*res) == 0 || len((*res)[0].Result) == 0 {
		return 0
	}
	n, err := ToInt((*res)[0].Result[0]["n"])
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func memoryIDByContent(t *testing.T, st *SurrealDBStorage, ctx context.Context, prefix string) string {
	t.Helper()
	res, err := st.query(ctx, `SELECT <string> id AS id FROM vector_memories WHERE valid_to = NONE AND string::starts_with(content, $p) ORDER BY id`,
		map[string]interface{}{"p": prefix})
	if err != nil {
		t.Fatalf("find memory: %v", err)
	}
	if len((*res)[0].Result) != 1 {
		t.Fatalf("want one live memory starting %q, got %d", prefix, len((*res)[0].Result))
	}
	return getString((*res)[0].Result[0], "id")
}

func livePieces(t *testing.T, st *SurrealDBStorage, memoryID string) int {
	t.Helper()
	return countRowsWhere(t, st, `SELECT count() AS n FROM vector_pieces WHERE valid_to = NONE AND memory = type::record($m) GROUP ALL`,
		map[string]interface{}{"m": memoryID})
}

// TestLongMemoryIsFoundByItsTailFact: a fact buried at the end of a long
// memory makes it the top result, ahead of a short memory that shares a
// query word, and the result carries the full text and the matching piece.
func TestLongMemoryIsFoundByItsTailFact(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()

	long := longWithTailFact()
	pieces := bagPieces(long, piecesTestSize)
	if len(pieces) < 10 {
		t.Fatalf("the fixture needs many pieces, got %d", len(pieces))
	}
	if err := st.IndexVectorPieces(ctx, "", long, bagVec(long, dim), pieces, nil); err != nil {
		t.Fatalf("IndexVectorPieces: %v", err)
	}
	distractor := "The vault door is painted green."
	if err := st.IndexVector(ctx, "", distractor, bagVec(distractor, dim), nil); err != nil {
		t.Fatalf("IndexVector: %v", err)
	}
	for i := 0; i < 5; i++ {
		other := fmt.Sprintf("Shopping list %d: bread milk eggs.", i)
		if err := st.IndexVector(ctx, "", other, bagVec(other, dim), nil); err != nil {
			t.Fatalf("IndexVector: %v", err)
		}
	}

	id := memoryIDByContent(t, st, ctx, "Weather report 0")
	if n := livePieces(t, st, id); n != len(pieces) {
		t.Fatalf("the long memory has %d live pieces, want %d", n, len(pieces))
	}

	query := bagVec("vault code quokka", dim)
	// Control: by the whole-text vector alone the distractor wins, which is
	// the problem pieces solve.
	if whole, dis := cosine32(query, bagVec(long, dim)), cosine32(query, bagVec(distractor, dim)); whole >= dis {
		t.Fatalf("fixture: the whole-text vector (%.3f) must lose to the distractor (%.3f)", whole, dis)
	}

	got, err := st.SearchSimilar(ctx, "", query, 3)
	if err != nil {
		t.Fatalf("SearchSimilar: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d results, want 3", len(got))
	}
	if got[0].Content != long {
		t.Fatalf("top result is %.60q (%.3f), want the long memory; results %v", got[0].Content, got[0].Similarity, vectorContents(got))
	}
	if got[1].Content != distractor {
		t.Errorf("second result is %.60q, want the distractor", got[1].Content)
	}
	if got[0].PieceIndex == nil || *got[0].PieceIndex != len(pieces)-1 {
		t.Errorf("the top result's piece is %v, want the last piece %d", got[0].PieceIndex, len(pieces)-1)
	}
	if got[1].PieceIndex != nil {
		t.Errorf("a short memory reports a piece: %v", *got[1].PieceIndex)
	}
	want := cosine32(query, pieces[len(pieces)-1])
	if math.Abs(got[0].Similarity-want) > 1e-4 {
		t.Errorf("top similarity %.4f, want the best piece's %.4f", got[0].Similarity, want)
	}
	seen := map[string]bool{}
	for _, r := range got {
		if seen[r.ID] {
			t.Errorf("memory %s returned twice", r.ID)
		}
		seen[r.ID] = true
	}
}

// TestManyPiecesDoNotCrowdOutOtherMemories: a memory whose 20 pieces are
// all nearer the query than any other memory still counts once, and the
// limit is filled with the next memories in exact order.
func TestManyPiecesDoNotCrowdOutOtherMemories(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)

	var pieces [][]float32
	for i := 0; i < 20; i++ {
		pieces = append(pieces, knnEmb(0.01*float64(i+1)))
	}
	if err := st.IndexVectorPieces(ctx, "", "crowd memory", knnEmb(1.5), pieces, nil); err != nil {
		t.Fatalf("IndexVectorPieces: %v", err)
	}
	// A second pieced memory, farther, and short memories in between.
	if err := st.IndexVectorPieces(ctx, "", "second pieced memory", knnEmb(1.4), [][]float32{knnEmb(0.55), knnEmb(0.9)}, nil); err != nil {
		t.Fatalf("IndexVectorPieces: %v", err)
	}
	thetas := []float64{0.8, 0.3, 0.7, 0.4, 0.6, 0.5}
	for i, th := range thetas {
		if err := st.IndexVector(ctx, "", fmt.Sprintf("short %d", i), knnEmb(th), nil); err != nil {
			t.Fatalf("IndexVector: %v", err)
		}
	}

	got, err := st.SearchSimilar(ctx, "", knnQuery(), 5)
	if err != nil {
		t.Fatalf("SearchSimilar: %v", err)
	}
	// crowd (0.01), short 1 (0.3), short 3 (0.4), short 5 (0.5), second (0.55).
	want := []string{"crowd memory", "short 1", "short 3", "short 5", "second pieced memory"}
	if names := vectorContents(got); strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("results %v, want %v", names, want)
	}
	if math.Abs(got[0].Similarity-math.Cos(0.01)) > 1e-4 || math.Abs(got[4].Similarity-math.Cos(0.55)) > 1e-4 {
		t.Errorf("similarities %v", got)
	}

	// limit 1 and a limit above the memory count.
	if one, err := st.SearchSimilar(ctx, "", knnQuery(), 1); err != nil || len(one) != 1 || one[0].Content != "crowd memory" {
		t.Errorf("limit 1: %v, %v", vectorContents(one), err)
	}
	if all, err := st.SearchSimilar(ctx, "", knnQuery(), 50); err != nil || len(all) != 2+len(thetas) {
		t.Errorf("limit 50: %d results, %v; want %d", len(all), err, 2+len(thetas))
	}
}

// TestUpdateReplacesPiecesAndDeleteInvalidatesThem: an update invalidates
// the previous text's pieces and writes the new ones; an update to a short
// text leaves none; a delete invalidates the pieces with the row. Pieces are
// invalidated, not removed.
func TestUpdateReplacesPiecesAndDeleteInvalidatesThem(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()

	long := longWithTailFact()
	if err := st.IndexVectorPieces(ctx, "", long, bagVec(long, dim), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}
	id := memoryIDByContent(t, st, ctx, "Weather report 0")

	updated := pieceFiller(1500) + "The locker code is wombat nine."
	upPieces := bagPieces(updated, piecesTestSize)
	if err := st.UpdateVectorPieces(ctx, id, "", updated, bagVec(updated, dim), upPieces, nil); err != nil {
		t.Fatalf("UpdateVectorPieces: %v", err)
	}
	if n := livePieces(t, st, id); n != 0 {
		t.Errorf("the replaced memory keeps %d live pieces", n)
	}
	newID := memoryIDByContent(t, st, ctx, "Weather report 0")
	if newID == id {
		t.Fatal("the update did not create a new row")
	}
	if n := livePieces(t, st, newID); n != len(upPieces) {
		t.Errorf("the new memory has %d live pieces, want %d", n, len(upPieces))
	}
	old, err := st.SearchSimilar(ctx, "", bagVec("vault code quokka", dim), 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range old {
		if r.Similarity > 0.5 {
			t.Errorf("the old text's fact still matches at %.3f", r.Similarity)
		}
	}
	got, err := st.SearchSimilar(ctx, "", bagVec("locker code wombat", dim), 1)
	if err != nil || len(got) != 1 || got[0].Content != updated || got[0].PieceIndex == nil {
		t.Fatalf("search for the new fact: %v, %v", vectorContents(got), err)
	}

	// A plain UpdateVector (short text, no pieces) also drops the pieces.
	if err := st.UpdateVector(ctx, newID, "", "short now", bagVec("short now", dim), nil); err != nil {
		t.Fatal(err)
	}
	if n := livePieces(t, st, newID); n != 0 {
		t.Errorf("a plain update keeps %d live pieces", n)
	}
	shortID := memoryIDByContent(t, st, ctx, "short now")

	// Delete: row and pieces invalidated together.
	if err := st.IndexVectorPieces(ctx, "", long, bagVec(long, dim), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}
	againID := memoryIDByContent(t, st, ctx, "Weather report 0")
	if err := st.DeleteVector(ctx, againID, ""); err != nil {
		t.Fatalf("DeleteVector: %v", err)
	}
	if n := livePieces(t, st, againID); n != 0 {
		t.Errorf("the deleted memory keeps %d live pieces", n)
	}
	all := countRowsWhere(t, st, `SELECT count() AS n FROM vector_pieces GROUP ALL`, nil)
	if all == 0 {
		t.Error("pieces were removed instead of invalidated")
	}
	got, err = st.SearchSimilar(ctx, "", bagVec("vault code quokka", dim), 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got {
		if r.ID != shortID {
			t.Errorf("search returns a replaced or deleted memory: %s", r.ID)
		}
	}
}

// TestPiecesOfUnreadableScopesAreNeverReturned: pieces carry their memory's
// tenancy. A caller who cannot read the scope or the org never gets the
// memory, however near its pieces are; a caller who can read it does.
func TestPiecesOfUnreadableScopesAreNeverReturned(t *testing.T) {
	tn := newTenants(t)
	st := tn.st

	var near [][]float32
	for i := 0; i < 30; i++ {
		near = append(near, knnEmb(0.001*float64(i+1)))
	}
	if err := st.IndexVectorPieces(as(tn.alice), "", "alice secret long memory", knnEmb(1.5), near, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.IndexVectorPieces(as(tn.bob), "", "bob secret long memory", knnEmb(1.5), near, nil); err != nil {
		t.Fatal(err)
	}
	for i, th := range []float64{0.9, 0.7, 1.1} {
		if err := st.IndexVector(as(tn.amy), "", fmt.Sprintf("amy %d", i), knnEmb(th), nil); err != nil {
			t.Fatal(err)
		}
	}

	got, err := st.SearchSimilar(as(tn.amy), "", knnQuery(), 5)
	if err != nil {
		t.Fatalf("SearchSimilar: %v", err)
	}
	if names := strings.Join(vectorContents(got), "|"); names != "amy 1|amy 0|amy 2" {
		t.Fatalf("amy sees %v", vectorContents(got))
	}

	got, err = st.SearchSimilar(as(tn.nosy), "", knnQuery(), 2)
	if err != nil {
		t.Fatalf("SearchSimilar as nosy: %v", err)
	}
	if names := strings.Join(vectorContents(got), "|"); names != "alice secret long memory|amy 1" {
		t.Fatalf("a reader of scope a1 sees %v", vectorContents(got))
	}

	ev := tn.st
	if _, _, err := ev.SaveEventPieces(as(tn.alice), "", "notes", "alice secret long event", knnEmb(1.5), near, nil); err != nil {
		t.Fatal(err)
	}
	events, err := ev.SearchEvents(as(tn.amy), EventSearchParams{Embedding: knnQuery(), Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("amy sees %d of alice's events", len(events))
	}
}

// TestLongEventIsFoundByItsTailFact: the same for events, whose pieces live
// on the row (piece_embeddings), in vector-only and hybrid search.
func TestLongEventIsFoundByItsTailFact(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()

	long := longWithTailFact()
	pieces := bagPieces(long, piecesTestSize)
	if _, _, err := st.SaveEventPieces(ctx, "", "journal", long, bagVec(long, dim), pieces, nil); err != nil {
		t.Fatalf("SaveEventPieces: %v", err)
	}
	distractor := "The vault door is painted green."
	if _, _, err := st.SaveEvent(ctx, "", "journal", distractor, bagVec(distractor, dim), nil); err != nil {
		t.Fatal(err)
	}
	plain := pieceFiller(3000) + "Nothing else happened today."
	if _, _, err := st.SaveEvent(ctx, "", "journal", plain, bagVec(plain, dim), nil); err != nil {
		t.Fatal(err)
	}
	if n := countRowsWhere(t, st, `SELECT count() AS n FROM events WHERE piece_embeddings = NONE GROUP ALL`, nil); n != 2 {
		t.Errorf("%d events without pieces, want the 2 saved without", n)
	}

	query := bagVec("vault code quokka", dim)
	got, err := st.SearchEvents(ctx, EventSearchParams{Embedding: query, Limit: 3})
	if err != nil {
		t.Fatalf("SearchEvents: %v", err)
	}
	if len(got) != 3 || got[0].Event.Content != long || got[1].Event.Content != distractor {
		t.Fatalf("vector-only order: %v", eventContents(got))
	}
	if want := cosine32(query, pieces[len(pieces)-1]); math.Abs(got[0].Relevance-want) > 1e-4 {
		t.Errorf("relevance %.4f, want the best piece's %.4f", got[0].Relevance, want)
	}
	// An event without pieces scores its whole-text cosine, as before v18.
	if want := cosine32(query, bagVec(distractor, dim)); math.Abs(got[1].Relevance-want) > 1e-4 {
		t.Errorf("distractor relevance %.4f, want %.4f", got[1].Relevance, want)
	}

	hy, err := st.SearchEvents(ctx, EventSearchParams{Embedding: query, Query: "quokka", Limit: 3})
	if err != nil {
		t.Fatalf("hybrid SearchEvents: %v", err)
	}
	if len(hy) == 0 || hy[0].Event.Content != long {
		t.Fatalf("hybrid order: %v", eventContents(hy))
	}
}

// TestReembedBuildsPiecesForExistingLongMemories: memories and events saved
// without pieces (before v18) get them from reembed at the same width; an
// interrupted run resumes, and a finished store has nothing left to do.
func TestReembedBuildsPiecesForExistingLongMemories(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()

	var longs []string
	animals := []string{"quokka", "wombat", "numbat"}
	for i := 0; i < 3; i++ {
		text := fmt.Sprintf("Memory %d. ", i) + pieceFiller(1200) + fmt.Sprintf("The vault code is %s today", animals[i])
		longs = append(longs, text)
		if err := st.IndexVector(ctx, "", text, bagVec(text, dim), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.IndexVector(ctx, "", "a short memory", bagVec("a short memory", dim), nil); err != nil {
		t.Fatal(err)
	}
	ev := pieceFiller(1200) + "The vault code is quokka event."
	if _, _, err := st.SaveEvent(ctx, "", "journal", ev, bagVec(ev, dim), nil); err != nil {
		t.Fatal(err)
	}

	plan, err := st.PlanReembed(context.Background(), dim, piecesTestSize)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	pending := map[string]int{}
	for _, pp := range plan.Pieces {
		pending[pp.Table] = pp.Pending
	}
	if pending["vector_memories"] != 3 || pending["events"] != 1 || !plan.Pending() {
		t.Fatalf("pieces plan %+v, want 3 memories and 1 event", plan.Pieces)
	}
	for _, tp := range plan.Tables {
		if !tp.Done {
			t.Errorf("table %s is not done at the same width: %+v", tp.Table, tp)
		}
	}

	// First run: the embedder fails on the second memory.
	calls := 0
	failing := func(c context.Context, table, text string) ([][]float32, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("embedder down")
		}
		return bagPiecesFunc(piecesTestSize)(c, table, text)
	}
	_, err = st.Reembed(context.Background(), migrations.ReembedOptions{Dimension: dim, BatchSize: 2, Embed: bagEmbed(dim),
		Pieces: failing, PieceSize: piecesTestSize})
	if !errors.Is(err, migrations.ErrReembedEmbedFailed) {
		t.Fatalf("first run: want ErrReembedEmbedFailed, got %v", err)
	}
	mid, err := st.PlanReembed(context.Background(), dim, piecesTestSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, pp := range mid.Pieces {
		if pp.Table == "vector_memories" && pp.Pending != 2 {
			t.Errorf("after the interrupted run %d memories are pending, want 2", pp.Pending)
		}
	}

	report, err := st.Reembed(context.Background(), migrations.ReembedOptions{Dimension: dim, BatchSize: 2, Embed: bagEmbed(dim),
		Pieces: bagPiecesFunc(piecesTestSize), PieceSize: piecesTestSize})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if report.Pieced["vector_memories"] != 2 || report.Pieced["events"] != 1 {
		t.Errorf("second run pieced %+v, want 2 memories and 1 event", report.Pieced)
	}
	again, err := st.PlanReembed(context.Background(), dim, piecesTestSize)
	if err != nil {
		t.Fatal(err)
	}
	if again.Pending() {
		t.Errorf("a finished store still has work: %+v %+v", again.Tables, again.Pieces)
	}

	// Every long memory now has its pieces, with the memory's tenancy.
	for i := range longs {
		id := memoryIDByContent(t, st, ctx, fmt.Sprintf("Memory %d. ", i))
		if n := livePieces(t, st, id); n != len(bagPieces(longs[i], piecesTestSize)) {
			t.Errorf("memory %d has %d pieces", i, n)
		}
	}
	if n := countRowsWhere(t, st, `SELECT count() AS n FROM vector_pieces WHERE org_id != org:a OR scope != mem_scope:a2 GROUP ALL`, nil); n != 0 {
		t.Errorf("%d pieces do not carry their memory's tenancy", n)
	}
	got, err := st.SearchSimilar(ctx, "", bagVec("vault code wombat", dim), 1)
	if err != nil || len(got) != 1 || got[0].Content != longs[1] || got[0].PieceIndex == nil {
		t.Fatalf("search after reembed: %v, %v", vectorContents(got), err)
	}
	eq := bagVec("vault code quokka event", dim)
	evs, err := st.SearchEvents(ctx, EventSearchParams{Embedding: eq, Limit: 1})
	if err != nil || len(evs) != 1 {
		t.Fatalf("event search after reembed: %v, %v", eventContents(evs), err)
	}
	best := 0.0
	for _, p := range bagPieces(ev, piecesTestSize) {
		best = math.Max(best, cosine32(eq, p))
	}
	if whole := cosine32(eq, bagVec(ev, dim)); best <= whole || math.Abs(evs[0].Relevance-best) > 1e-4 {
		t.Errorf("event relevance %.4f, want the best piece's %.4f (whole text %.4f)", evs[0].Relevance, best, whole)
	}
}

// TestReembedToAnotherWidthRebuildsPieces: a width change drops the pieces
// at the old width and rebuilds them at the new one.
func TestReembedToAnotherWidthRebuildsPieces(t *testing.T) {
	withDimension(t, 768)
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)

	long := longWithTailFact()
	if err := st.IndexVectorPieces(ctx, "", long, bagVec(long, 768), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveEventPieces(ctx, "", "journal", long, bagVec(long, 768), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}

	SetEmbeddingDimension(384)
	report, err := st.Reembed(context.Background(), migrations.ReembedOptions{Dimension: 384, Embed: bagEmbed(384),
		Pieces: bagPiecesFunc(piecesTestSize), PieceSize: piecesTestSize})
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if report.Pieced["vector_memories"] != 1 || report.Pieced["events"] != 1 {
		t.Errorf("pieced %+v", report.Pieced)
	}
	if err := st.CheckEmbeddingDimension(context.Background()); err != nil {
		t.Fatalf("after reembed: %v", err)
	}
	if n := countRowsWhere(t, st, `SELECT count() AS n FROM vector_pieces WHERE array::len(embedding) != 384 GROUP ALL`, nil); n != 0 {
		t.Errorf("%d pieces at the old width", n)
	}
	q := bagVec("vault code quokka", 384)
	got, err := st.SearchSimilar(ctx, "", q, 1)
	if err != nil || len(got) != 1 || got[0].PieceIndex == nil {
		t.Fatalf("search at 384: %v, %v", vectorContents(got), err)
	}
	evs, err := st.SearchEvents(ctx, EventSearchParams{Embedding: q, Limit: 1})
	if err != nil || len(evs) != 1 {
		t.Fatalf("event search at 384: %v, %v", eventContents(evs), err)
	}
	best := 0.0
	for _, p := range bagPieces(long, piecesTestSize) {
		best = math.Max(best, cosine32(q, p))
	}
	if math.Abs(evs[0].Relevance-best) > 1e-4 {
		t.Errorf("event relevance at 384 is %.4f, want the best piece's %.4f", evs[0].Relevance, best)
	}
}

// TestV18MigrationIsAdditive: a v17 store with memories and events moves to
// v18 without any row being rewritten, and gains the pieces table, its
// indexes and the events field.
func TestV18MigrationIsAdditive(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()
	long := longWithTailFact()
	if err := st.IndexVector(ctx, "", long, bagVec(long, dim), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveEvent(ctx, "", "journal", long, bagVec(long, dim), nil); err != nil {
		t.Fatal(err)
	}
	// Back to v17: no pieces table, no events field.
	for _, q := range []string{
		`REMOVE TABLE vector_pieces;`,
		`REMOVE FIELD piece_embeddings ON events;`,
		`UPSERT schema_version:current SET version = 17;`,
	} {
		if _, err := st.query(context.Background(), q, nil); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	snapshot := func() string {
		var out []string
		for _, table := range []string{"vector_memories", "events"} {
			res, err := st.query(context.Background(), fmt.Sprintf(
				`SELECT <string> id AS id, version, <string> updated_at AS u FROM %s ORDER BY id`, table), nil)
			if err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			out = append(out, fmt.Sprint((*res)[0].Result))
		}
		return strings.Join(out, "\n")
	}
	before := snapshot()

	if err := st.InitializeSchema(context.Background()); err != nil {
		t.Fatalf("v17 -> v18: %v", err)
	}
	if v, err := st.getCurrentSchemaVersion(context.Background()); err != nil || v != migrations.TargetVersion {
		t.Fatalf("version %d, %v", v, err)
	}
	if after := snapshot(); after != before {
		t.Errorf("the migration rewrote rows:\n before %s\n after  %s", before, after)
	}
	cols, err := migrations.StoredVectorColumns(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cols {
		if c.Table == migrations.VectorPiecesTable {
			found = c.IndexDim == dim && c.FieldDim == dim && !c.FieldOptional
		}
	}
	if !found {
		t.Errorf("vector_pieces is not defined at %d: %+v", dim, cols)
	}
	if n := countRowsWhere(t, st, `SELECT count() AS n FROM events WHERE piece_embeddings != NONE GROUP ALL`, nil); n != 0 {
		t.Errorf("%d events gained pieces at startup", n)
	}
	// The old long memory is still found by its whole-text vector, and a
	// re-save gives it pieces.
	if got, err := st.SearchSimilar(ctx, "", bagVec(long, dim), 1); err != nil || len(got) != 1 {
		t.Fatalf("search after v18: %v, %v", vectorContents(got), err)
	}
}

func cosine32(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

func vectorContents(rs []VectorResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		c := r.Content
		if len(c) > 40 {
			c = c[:40] + "..."
		}
		out[i] = c
	}
	return out
}

func eventContents(rs []EventSearchResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		c := r.Event.Content
		if len(c) > 40 {
			c = c[:40] + "..."
		}
		out[i] = fmt.Sprintf("%s (%.3f)", c, r.Relevance)
	}
	return out
}
