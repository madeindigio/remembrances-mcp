package embedder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/llama"
)

// cappedBag behaves like GGUFEmbedder's batch handling: it refuses calls with
// more than maxBatch texts (a plain error), and an item it cannot embed is
// left nil while the rest of the batch succeeds. A text listed in failOnce
// fails the first time only; a text in tooLong fails with ErrTooManyTokens
// when it is embedded on its own.
type cappedBag struct {
	*windowedBag
	maxBatch  int
	calls     []int // batch sizes received
	failOnce  map[string]bool
	tooLong   map[string]bool
	zeroBatch bool // every vector is all zeros
}

func (c *cappedBag) MaxBatch() int { return c.maxBatch }

func (c *cappedBag) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	c.calls = append(c.calls, len(texts))
	if len(texts) > c.maxBatch {
		return nil, fmt.Errorf("batch size %d exceeds maximum allowed %d", len(texts), c.maxBatch)
	}
	out := make([][]float32, len(texts))
	failed := 0
	var lastErr error
	for i, t := range texts {
		if c.failOnce[t] {
			delete(c.failOnce, t)
			failed++
			continue
		}
		if c.tooLong[t] {
			failed++
			lastErr = fmt.Errorf("fake: %w", llama.ErrTooManyTokens)
			continue
		}
		if c.zeroBatch {
			out[i] = make([]float32, c.dim)
			continue
		}
		v, err := c.vec(t)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		out[i] = v
	}
	if failed == len(texts) {
		if lastErr == nil {
			lastErr = errors.New("fake: all failed")
		}
		return nil, fmt.Errorf("all %d embeddings failed: %w", failed, lastErr)
	}
	return out, nil
}

func newCappedBag(maxChars, maxBatch int) *cappedBag {
	return &cappedBag{windowedBag: newWindowedBag(maxChars, "toomany"), maxBatch: maxBatch,
		failOnce: map[string]bool{}, tooLong: map[string]bool{}}
}

// An event of ~9 KB has more than 10 pieces: EmbedPieces must not send them
// to a model that takes 10 texts per call in one batch.
func TestEmbedPieces_ManyPiecesRespectMaxBatch(t *testing.T) {
	inner := newCappedBag(100000, 10)
	fe := NewFullTextEmbedder(inner, 100000).(*FullTextEmbedder)
	var b strings.Builder
	for i := 0; b.Len() < 9000; i++ {
		fmt.Fprintf(&b, "sentence %d about topic%d. ", i, i)
	}
	pieces, err := fe.EmbedPieces(context.Background(), b.String(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) <= 10 {
		t.Fatalf("want more than 10 pieces, got %d", len(pieces))
	}
	for _, n := range inner.calls {
		if n > 10 {
			t.Fatalf("inner call with %d texts above the cap", n)
		}
	}
	for i, p := range pieces {
		if len(p) == 0 {
			t.Fatalf("piece %d has no vector", i)
		}
	}
}

// A reembed batch (32 texts by default) goes through in runs of MaxBatch.
func TestFullTextEmbedder_ReembedSizedBatchRespectsMaxBatch(t *testing.T) {
	inner := newCappedBag(100000, 10)
	fe := NewFullTextEmbedder(inner, 100000)
	texts := make([]string, 32)
	for i := range texts {
		texts[i] = fmt.Sprintf("memory number %d", i)
	}
	vecs, err := fe.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 32 {
		t.Fatalf("want 32 vectors, got %d", len(vecs))
	}
	for i, v := range vecs {
		want, _ := inner.vec(texts[i])
		if cosine(v, want) < 0.999 {
			t.Fatalf("vector %d does not belong to its text", i)
		}
	}
	if fmt.Sprint(inner.calls) != "[10 10 10 2]" {
		t.Fatalf("inner batch sizes = %v", inner.calls)
	}
}

// A nil entry from a partial batch failure is retried on its own, never
// passed through as a missing (later zero-padded) vector.
func TestFullTextEmbedder_PartialBatchFailureIsRetried(t *testing.T) {
	inner := newCappedBag(100000, 10)
	inner.failOnce["beta text"] = true
	fe := NewFullTextEmbedder(inner, 100000)
	vecs, err := fe.EmbedDocuments(context.Background(), []string{"alpha text", "beta text", "gamma text"})
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range vecs {
		if len(v) == 0 {
			t.Fatalf("vector %d is empty", i)
		}
	}
	if len(inner.calls) != 2 || inner.calls[1] != 1 {
		t.Fatalf("want one batch and one retry of the failed item, got %v", inner.calls)
	}
}

// An item that keeps failing with a plain error fails the call.
func TestFullTextEmbedder_PersistentItemFailureIsAnError(t *testing.T) {
	inner := newCappedBag(5, 10) // "error" below: windowedBag fails above 5 bytes
	inner.windowedBag.mode = "error"
	fe := NewFullTextEmbedder(inner, 100000)
	if _, err := fe.EmbedDocuments(context.Background(), []string{"ok", "too long for it"}); err == nil {
		t.Fatal("want an error for the item that cannot be embedded")
	}
}

// An item the inner embedder skipped because it was too long for the model
// goes through the split path.
func TestFullTextEmbedder_PartialTooManyTokensIsSplit(t *testing.T) {
	inner := newCappedBag(100000, 10)
	long := strings.Repeat("lorem ipsum ", 20)
	inner.tooLong[long] = true
	fe := NewFullTextEmbedder(inner, 100000)
	vecs, err := fe.EmbedDocuments(context.Background(), []string{"short one", long})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs[1]) == 0 {
		t.Fatal("the long item has no vector")
	}
	want, _ := inner.vec(long)
	if cosine(vecs[1], want) < 0.99 {
		t.Fatalf("split vector does not match the text: %.3f", cosine(vecs[1], want))
	}
}

// Pieces whose vectors are all zero average to no direction: an error, not
// a zero or NaN vector.
func TestFullTextEmbedder_ZeroMeanIsAnError(t *testing.T) {
	inner := newCappedBag(100000, 10)
	inner.zeroBatch = true
	fe := NewFullTextEmbedder(inner, 50)
	if _, err := fe.EmbedDocuments(context.Background(), []string{strings.Repeat("word ", 40)}); err == nil {
		t.Fatal("want an error for a zero mean vector")
	}
}

// PieceCount matches the number of pieces EmbedPieces builds, so reembed
// can tell a row cut at another piece size from one at the current cut.
func TestPieceCountMatchesEmbedPieces(t *testing.T) {
	text := longTextWithTailFact()
	for _, size := range []int{0, 200, 400, 100000} {
		fe := NewFullTextEmbedder(newWindowedBag(100000, "toomany"), 100000).(*FullTextEmbedder)
		if size > 0 {
			fe.SetPieceSize(size, 30)
		}
		pieces, err := fe.EmbedPieces(context.Background(), text, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := PieceCountOf(fe, text); got != len(pieces) {
			t.Fatalf("size %d: PieceCount %d, EmbedPieces %d", size, got, len(pieces))
		}
	}
}
