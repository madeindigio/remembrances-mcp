//go:build integration

package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// strictEmbed refuses an empty text, as the GGUF embedder does.
func strictEmbed(dim int) migrations.ReembedFunc {
	inner := bagEmbed(dim)
	return func(ctx context.Context, table string, texts []string) ([][]float32, error) {
		for _, t := range texts {
			if strings.TrimSpace(t) == "" {
				return nil, errors.New("text cannot be empty")
			}
		}
		return inner(ctx, table, texts)
	}
}

// TestReembedSkipsRowsWithoutText: a memory or event without text cannot be
// embedded by a model that refuses empty input. Reembed skips it with a
// count, the run completes, and it is not pending afterwards.
func TestReembedSkipsRowsWithoutText(t *testing.T) {
	withDimension(t, 768)
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)

	for _, c := range []string{"zebra note", "", "quokka note"} {
		if err := st.IndexVector(ctx, "", c, bagVec(c, 768), nil); err != nil {
			t.Fatalf("IndexVector: %v", err)
		}
	}
	for _, c := range []string{"okapi event", ""} {
		if _, _, err := st.SaveEvent(ctx, "", "journal", c, bagVec(c, 768), nil); err != nil {
			t.Fatalf("SaveEvent: %v", err)
		}
	}

	SetEmbeddingDimension(384)
	opts := migrations.ReembedOptions{Dimension: 384, BatchSize: 2, Embed: strictEmbed(384)}
	report, err := st.Reembed(context.Background(), opts)
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if report.SkippedEmpty["vector_memories"] != 1 || report.SkippedEmpty["events"] != 1 {
		t.Errorf("skipped %+v, want one memory and one event", report.SkippedEmpty)
	}
	if report.Reembedded["vector_memories"] != 2 || report.Reembedded["events"] != 1 {
		t.Errorf("reembedded %+v", report.Reembedded)
	}
	if err := st.CheckEmbeddingDimension(context.Background()); err != nil {
		t.Fatalf("after reembed: %v", err)
	}
	plan, err := st.PlanReembed(context.Background(), 384, 0)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Pending() {
		t.Fatalf("rows without text stay pending: %+v", plan.Tables)
	}
	again, err := st.Reembed(context.Background(), opts)
	if err != nil || again.SkippedEmpty["vector_memories"] != 0 {
		t.Fatalf("second run: %+v, %v", again, err)
	}

	got, err := st.SearchSimilar(ctx, "", bagVec("zebra note", 384), 3)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(got) == 0 || got[0].Content != "zebra note" {
		t.Fatalf("search after reembed: %v", vectorContents(got))
	}
	evs, err := st.SearchEvents(ctx, EventSearchParams{Embedding: bagVec("okapi event", 384), Limit: 2})
	if err != nil || len(evs) == 0 || evs[0].Event.Content != "okapi event" {
		t.Fatalf("event search after reembed: %v, %v", eventContents(evs), err)
	}
}

// TestReembedRebuildsPiecesCutAtAnotherSize: with a piece counter, rows whose
// stored piece count differs from the current cut (the piece size changed)
// are pending and rebuilt; without one they count as done.
func TestReembedRebuildsPiecesCutAtAnotherSize(t *testing.T) {
	tn := newTenants(t)
	st, ctx := tn.st, as(tn.amy)
	dim := EmbeddingDimension()

	long := longWithTailFact()
	if err := st.IndexVectorPieces(ctx, "", long, bagVec(long, dim), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveEventPieces(ctx, "", "journal", long, bagVec(long, dim), bagPieces(long, piecesTestSize), nil); err != nil {
		t.Fatal(err)
	}

	const newSize = 2 * piecesTestSize
	count := func(_ string, text string) int { return len(bagPieces(text, newSize)) }
	if plain, err := st.PlanReembed(context.Background(), dim, newSize); err != nil || plain.Pending() {
		t.Fatalf("without a counter nothing is pending: %+v, %v", plain, err)
	}
	plan, err := st.PlanReembedCounted(context.Background(), dim, newSize, count)
	if err != nil {
		t.Fatal(err)
	}
	for _, pp := range plan.Pieces {
		if pp.Pending != 1 {
			t.Errorf("%s: %d pending, want 1", pp.Table, pp.Pending)
		}
	}

	opts := migrations.ReembedOptions{Dimension: dim, Embed: bagEmbed(dim),
		Pieces: bagPiecesFunc(newSize), PieceSize: newSize, PieceCount: count}
	report, err := st.Reembed(context.Background(), opts)
	if err != nil {
		t.Fatalf("reembed: %v", err)
	}
	if report.Pieced["vector_memories"] != 1 || report.Pieced["events"] != 1 {
		t.Errorf("pieced %+v", report.Pieced)
	}
	want := len(bagPieces(long, newSize))
	if want == len(bagPieces(long, piecesTestSize)) {
		t.Fatal("the fixture must change the piece count")
	}
	id := memoryIDByContent(t, st, ctx, long[:40])
	if n := livePieces(t, st, id); n != want {
		t.Errorf("memory has %d live pieces, want %d", n, want)
	}
	if n := countRowsWhere(t, st, `SELECT count() AS n FROM events WHERE array::len(piece_embeddings ?? []) = $n GROUP ALL`,
		map[string]interface{}{"n": want}); n != 1 {
		t.Errorf("%d events with %d pieces, want 1", n, want)
	}
	after, err := st.PlanReembedCounted(context.Background(), dim, newSize, count)
	if err != nil || after.Pending() {
		t.Fatalf("after the rebuild: %+v, %v", after, err)
	}
}
