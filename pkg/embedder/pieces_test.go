package embedder

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// docOnlyBag fails EmbedQuery, so a test can tell which path embedded.
type docOnlyBag struct{ *windowedBag }

func (d docOnlyBag) EmbedQuery(context.Context, string) ([]float32, error) {
	return nil, errors.New("query path used")
}

func TestEmbedPieces_ShortTextHasNoPieces(t *testing.T) {
	inner := newWindowedBag(4000, "error")
	fe := NewFullTextEmbedder(inner, 4000).(*FullTextEmbedder)
	pieces, err := fe.EmbedPieces(context.Background(), tailFact, true)
	if err != nil || pieces != nil {
		t.Fatalf("short text: %v, %v; want nil, nil", pieces, err)
	}
	if len(inner.seen) != 0 {
		t.Fatalf("a short text was embedded %d times for pieces", len(inner.seen))
	}
}

// TestEmbedPieces_TailFactDominatesItsPiece is the point of pieces: the
// whole-text vector of a long text is diluted, the piece that holds the fact
// is not.
func TestEmbedPieces_TailFactDominatesItsPiece(t *testing.T) {
	ctx := context.Background()
	text := longTextWithTailFact()
	// A model whose window holds the whole text: the wrapper embeds it once.
	fe := NewFullTextEmbedder(newWindowedBag(8000, "error"), 8000).(*FullTextEmbedder)

	pieces, err := fe.EmbedPieces(ctx, text, true)
	if err != nil {
		t.Fatal(err)
	}
	want := ChunkText(text, DefaultPieceSize, DefaultPieceOverlap)
	if len(pieces) != len(want) || len(pieces) < 5 {
		t.Fatalf("%d pieces, want %d (ChunkText at %d)", len(pieces), len(want), DefaultPieceSize)
	}
	whole, err := fe.EmbedQuery(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	fact, err := fe.EmbedQuery(ctx, "vault combination quokka zebra marmalade")
	if err != nil {
		t.Fatal(err)
	}
	best, bestIdx := 0.0, -1
	for i, p := range pieces {
		if c := cosine(p, fact); c > best {
			best, bestIdx = c, i
		}
	}
	wholeC := cosine(whole, fact)
	if bestIdx != len(pieces)-1 {
		t.Errorf("the best piece is %d, want the last one %d", bestIdx, len(pieces)-1)
	}
	if best < 2*wholeC {
		t.Errorf("best piece cosine %.3f is not clearly above the whole-text %.3f", best, wholeC)
	}
	t.Logf("tail fact cosine: whole text %.3f, best piece %.3f", wholeC, best)
}

func TestEmbedPieces_PieceSizeAndPaths(t *testing.T) {
	ctx := context.Background()
	text := longTextWithTailFact()

	inner := newWindowedBag(8000, "error")
	fe := NewFullTextEmbedder(docOnlyBag{inner}, 8000).(*FullTextEmbedder)
	fe.SetPieceSize(800, 100)
	if fe.PieceSize() != 800 || PieceSizeOf(fe) != 800 {
		t.Fatalf("piece size %d / %d, want 800", fe.PieceSize(), PieceSizeOf(fe))
	}
	pieces, err := fe.EmbedPieces(ctx, text, false)
	if err != nil {
		t.Fatalf("document path: %v", err)
	}
	if want := len(ChunkText(text, 800, 100)); len(pieces) != want {
		t.Fatalf("%d pieces at 800, want %d", len(pieces), want)
	}
	for _, s := range inner.seen {
		if len(s) > 800 {
			t.Fatalf("a piece of %d bytes is above the piece size", len(s))
		}
	}
	if _, err := fe.EmbedPieces(ctx, text, true); err == nil {
		t.Fatal("asQuery must embed through EmbedQuery")
	}

	// The helpers wrap an embedder that is not a FullTextEmbedder.
	plain := newWindowedBag(8000, "error")
	if PieceSizeOf(plain) != DefaultPieceSize {
		t.Fatalf("PieceSizeOf a plain embedder = %d", PieceSizeOf(plain))
	}
	ConfigurePieces(plain, 100, 10) // no-op, must not panic
	got, err := EmbedPieces(ctx, plain, text, true)
	if err != nil || len(got) != len(ChunkText(text, DefaultPieceSize, DefaultPieceOverlap)) {
		t.Fatalf("EmbedPieces on a plain embedder: %d pieces, %v", len(got), err)
	}
}

// TestEmbedPieces_NeverExceedsTheModel: pieces are cut below what the model
// accepts, and a piece the model still refuses is split, never cut.
func TestEmbedPieces_NeverExceedsTheModel(t *testing.T) {
	ctx := context.Background()
	text := longTextWithTailFact()
	inner := newWindowedBag(150, "toomany")
	fe := NewFullTextEmbedder(inner, 150).(*FullTextEmbedder)
	pieces, err := fe.EmbedPieces(ctx, text, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) == 0 {
		t.Fatal("no pieces")
	}
	covered := map[string]bool{}
	for _, s := range inner.seen {
		if len(s) > 150 {
			t.Fatalf("the model was sent %d bytes, above its window", len(s))
		}
		for w := range words(s) {
			covered[w] = true
		}
	}
	for w := range words(text) {
		if !covered[w] {
			t.Fatalf("word %q never reached the model", w)
		}
	}
}

func TestEmbedPieces_AFailingPieceFailsTheCall(t *testing.T) {
	fe := NewFullTextEmbedder(newWindowedBag(100, "error"), 4000).(*FullTextEmbedder)
	pieces, err := fe.EmbedPieces(context.Background(), strings.Repeat("word ", 200), true)
	if err == nil || pieces != nil {
		t.Fatalf("want an error and no pieces, got %d pieces, %v", len(pieces), err)
	}
}
