package embedder

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/madeindigio/remembrances-mcp/v2/internal/llama"
)

// windowedBag is a fake embedder: a bag of words over a shared vocabulary
// (one dimension per distinct word, so no hash collisions), with a window of
// maxChars bytes. Above the window it truncates, refuses with
// llama.ErrTooManyTokens, or fails with a plain error.
type windowedBag struct {
	dim      int
	maxChars int
	mode     string // "truncate", "toomany", "error"

	// Optional token counting: tokens are words; limit is tokenLimit.
	countTokens bool
	tokenLimit  int
	lieFits     bool // CountTokens always reports a fitting count

	mu    sync.Mutex
	vocab map[string]int
	seen  []string // texts passed to the model
}

func newWindowedBag(maxChars int, mode string) *windowedBag {
	return &windowedBag{dim: 4096, maxChars: maxChars, mode: mode, vocab: map[string]int{}}
}

func (b *windowedBag) index(word string) int {
	if i, ok := b.vocab[word]; ok {
		return i
	}
	i := len(b.vocab)
	b.vocab[word] = i
	return i
}

func (b *windowedBag) vec(text string) ([]float32, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(text) > b.maxChars {
		switch b.mode {
		case "truncate":
			text = text[:b.maxChars]
		case "toomany":
			return nil, fmt.Errorf("fake: %w", llama.ErrTooManyTokens)
		default:
			return nil, errors.New("fake: input too long")
		}
	}
	b.seen = append(b.seen, text)
	v := make([]float32, b.dim)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:")
		if w == "" {
			continue
		}
		v[b.index(w)%b.dim]++
	}
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n > 0 {
		inv := float32(1 / math.Sqrt(n))
		for i := range v {
			v[i] *= inv
		}
	}
	return v, nil
}

func (b *windowedBag) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	return b.vec(text)
}

func (b *windowedBag) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v, err := b.vec(t)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (b *windowedBag) Dimension() int { return b.dim }

// countingBag adds TokenCounter to windowedBag.
type countingBag struct{ *windowedBag }

func (c countingBag) CountTokens(text string) (int, error) {
	if c.lieFits {
		return 1, nil
	}
	return len(strings.Fields(text)), nil
}

func (c countingBag) TokenLimit() int { return c.tokenLimit }

func cosine(a, b []float32) float64 {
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

func l2(v []float32) float64 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	return math.Sqrt(n)
}

const tailFact = "The vault combination is quokka zebra marmalade."

// longTextWithTailFact returns ~3.1k bytes of filler sentences followed by
// tailFact, which starts well beyond byte 405.
func longTextWithTailFact() string {
	var sb strings.Builder
	for i := 0; sb.Len() < 3050; i++ {
		fmt.Fprintf(&sb, "Filler sentence number%d talks about weather%d and gardens%d. ", i, i%7, i%11)
	}
	sb.WriteString(tailFact)
	return sb.String()
}

func words(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(text)) {
		if w = strings.Trim(w, ".,;:"); w != "" {
			out[w] = true
		}
	}
	return out
}

func TestFullTextEmbedder_LongTextNoErrorAndCoversAllWords(t *testing.T) {
	text := longTextWithTailFact()
	if len(text) < 3100 {
		t.Fatalf("test text too short: %d", len(text))
	}
	inner := newWindowedBag(405, "error")
	fe := NewFullTextEmbedder(inner, 400)

	v, err := fe.EmbedQuery(context.Background(), text)
	if err != nil {
		t.Fatalf("EmbedQuery: %v", err)
	}
	if n := l2(v); math.Abs(n-1) > 1e-5 {
		t.Fatalf("vector norm = %f, want 1", n)
	}
	if len(inner.seen) < 2 {
		t.Fatalf("expected the text to be split, got %d calls", len(inner.seen))
	}
	covered := map[string]bool{}
	for _, p := range inner.seen {
		if len(p) > 405 {
			t.Fatalf("piece of %d bytes exceeds the window", len(p))
		}
		for w := range words(p) {
			covered[w] = true
		}
	}
	for w := range words(text) {
		if !covered[w] {
			t.Fatalf("word %q missing from every piece", w)
		}
	}
}

func TestFullTextEmbedder_TailFactSurvives(t *testing.T) {
	text := longTextWithTailFact()
	if idx := strings.Index(text, tailFact); idx < 405 {
		t.Fatalf("tail fact starts at %d, want > 405", idx)
	}
	ctx := context.Background()

	// Old behaviour: a model that silently truncates at 405 bytes.
	trunc := newWindowedBag(405, "truncate")
	truncVec, err := trunc.EmbedQuery(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	truncFact, _ := trunc.EmbedQuery(ctx, tailFact)
	if c := cosine(truncVec, truncFact); c != 0 {
		t.Fatalf("truncating embedder: cosine = %f, want 0 (fact cut off)", c)
	}

	// Through the wrapper, the same window keeps the fact.
	inner := newWindowedBag(405, "truncate")
	fe := NewFullTextEmbedder(inner, 400)
	fullVec, err := fe.EmbedQuery(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	factVec, err := fe.EmbedQuery(ctx, tailFact)
	if err != nil {
		t.Fatal(err)
	}
	c := cosine(fullVec, factVec)
	if c <= 0 {
		t.Fatalf("wrapper: cosine = %f, want > 0", c)
	}
	t.Logf("tail fact cosine: truncating=0, full text=%.3f", c)
}

func TestFullTextEmbedder_ShortTextIsOneCall(t *testing.T) {
	inner := newWindowedBag(405, "error")
	fe := NewFullTextEmbedder(inner, 400)
	direct, _ := newWindowedBag(405, "error").EmbedQuery(context.Background(), tailFact)
	v, err := fe.EmbedQuery(context.Background(), tailFact)
	if err != nil {
		t.Fatal(err)
	}
	if len(inner.seen) != 1 {
		t.Fatalf("calls = %d, want 1", len(inner.seen))
	}
	if c := cosine(v, direct); math.Abs(c-1) > 1e-6 {
		t.Fatalf("short text vector differs from a direct embed: cosine %f", c)
	}
}

func TestFullTextEmbedder_TooManyTokensResplits(t *testing.T) {
	// The counter claims everything fits, the model refuses above 300 bytes:
	// the wrapper must halve until each piece fits.
	bag := newWindowedBag(300, "toomany")
	bag.countTokens, bag.tokenLimit, bag.lieFits = true, 1000, true
	fe := NewFullTextEmbedder(countingBag{bag}, 0)

	text := longTextWithTailFact()
	v, err := fe.EmbedQuery(context.Background(), text)
	if err != nil {
		t.Fatalf("EmbedQuery: %v", err)
	}
	if n := l2(v); math.Abs(n-1) > 1e-5 {
		t.Fatalf("norm = %f", n)
	}
	covered := map[string]bool{}
	for _, p := range bag.seen {
		for w := range words(p) {
			covered[w] = true
		}
	}
	for w := range words(text) {
		if !covered[w] {
			t.Fatalf("word %q lost while re-splitting", w)
		}
	}

	// Same through EmbedDocuments, mixed with a short text.
	vecs, err := fe.EmbedDocuments(context.Background(), []string{"short text", text})
	if err != nil {
		t.Fatalf("EmbedDocuments: %v", err)
	}
	if len(vecs) != 2 || len(vecs[0]) == 0 || len(vecs[1]) == 0 {
		t.Fatalf("unexpected vectors: %d", len(vecs))
	}
	if c := cosine(vecs[1], v); math.Abs(c-1) > 1e-6 {
		t.Fatalf("document vector differs from query vector: cosine %f", c)
	}
}

func TestFullTextEmbedder_TokenCountSizesPieces(t *testing.T) {
	bag := newWindowedBag(1<<20, "error")
	bag.countTokens, bag.tokenLimit = true, 50
	fe := NewFullTextEmbedder(countingBag{bag}, 0)

	text := longTextWithTailFact()
	if _, err := fe.EmbedQuery(context.Background(), text); err != nil {
		t.Fatal(err)
	}
	if len(bag.seen) < 2 {
		t.Fatalf("expected a split, got %d calls", len(bag.seen))
	}
	for _, p := range bag.seen {
		if n := len(strings.Fields(p)); n > 50 {
			t.Fatalf("piece has %d tokens, limit 50", n)
		}
	}
}

func TestFullTextEmbedder_PieceThatNeverFitsFails(t *testing.T) {
	// A single 40-byte word: halving stops at 16 bytes, still above the 5-byte window.
	bag := newWindowedBag(5, "toomany")
	bag.countTokens, bag.tokenLimit, bag.lieFits = true, 1000, true
	fe := NewFullTextEmbedder(countingBag{bag}, 0)
	v, err := fe.EmbedQuery(context.Background(), strings.Repeat("x", 40))
	if err == nil {
		t.Fatalf("expected an error, got a vector of %d", len(v))
	}
	if v != nil {
		t.Fatal("a failed embed must not return a vector")
	}
	if !errors.Is(err, llama.ErrTooManyTokens) {
		t.Fatalf("error should wrap ErrTooManyTokens: %v", err)
	}
}

func TestFullTextEmbedder_ProviderErrorPropagates(t *testing.T) {
	// A provider that errors on long input (no token counting) and a budget
	// larger than its window: the error surfaces, no partial vector.
	inner := newWindowedBag(100, "error")
	fe := NewFullTextEmbedder(inner, 1000)
	if v, err := fe.EmbedQuery(context.Background(), longTextWithTailFact()); err == nil || v != nil {
		t.Fatalf("expected error and nil vector, got err=%v len=%d", err, len(v))
	}
	if _, err := fe.EmbedDocuments(context.Background(), []string{longTextWithTailFact()}); err == nil {
		t.Fatal("EmbedDocuments: expected error")
	}
}

func TestFullTextEmbedder_WrapIsIdempotent(t *testing.T) {
	fe := NewFullTextEmbedder(newWindowedBag(10, "error"), 5)
	if again := NewFullTextEmbedder(fe, 9); again != fe {
		t.Fatal("wrapping twice must return the same wrapper")
	}
	if _, ok := Unwrap(fe).(*windowedBag); !ok {
		t.Fatalf("Unwrap returned %T", Unwrap(fe))
	}
}

func TestChunkText_NoOverlapKeepsRunesWhole(t *testing.T) {
	// CJK without spaces or ASCII punctuation forces hard cuts.
	text := strings.Repeat("记忆系统嵌入向量", 200)
	pieces := ChunkText(text, 100, 0)
	if len(pieces) < 2 {
		t.Fatalf("expected a split")
	}
	if got := strings.Join(pieces, ""); got != text {
		t.Fatal("pieces do not reassemble the text")
	}
	for _, p := range pieces {
		if !utf8.ValidString(p) || len(p) > 100 {
			t.Fatalf("bad piece: valid=%v len=%d", utf8.ValidString(p), len(p))
		}
	}
	// With overlap too.
	for _, p := range ChunkText(text, 100, 30) {
		if !utf8.ValidString(p) {
			t.Fatal("overlapping piece is not valid UTF-8")
		}
	}
}
