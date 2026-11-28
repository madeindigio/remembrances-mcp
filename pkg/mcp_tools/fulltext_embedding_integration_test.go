//go:build integration

package mcp_tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// A long add_vector memory must be findable by a fact at its end: the
// embedder sees the whole text, not the first ~405 bytes.
//
//	go test -tags integration -run FullText ./pkg/mcp_tools/...

// truncatingBag is bagEmbedder behind the old GGUF behaviour: it embeds only
// the first window bytes of a text.
type truncatingBag struct{ window int }

func (e truncatingBag) cut(s string) string {
	if len(s) > e.window {
		return s[:e.window]
	}
	return s
}

func (e truncatingBag) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	cut := make([]string, len(texts))
	for i, t := range texts {
		cut[i] = e.cut(t)
	}
	return bagEmbedder{}.EmbedDocuments(ctx, cut)
}

func (e truncatingBag) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return bagEmbedder{}.EmbedQuery(ctx, e.cut(text))
}

func (truncatingBag) Dimension() int { return bagEmbedder{}.Dimension() }

const fullTextTailFact = "The storage room access code is quokka marmalade zeppelin."

func fullTextLongMemory() string {
	var sb strings.Builder
	for i := 0; sb.Len() < 3050; i++ {
		fmt.Fprintf(&sb, "Planning note %d covers budget item%d and hiring round%d. ", i, i%9, i%5)
	}
	sb.WriteString(fullTextTailFact)
	return sb.String()
}

// topVectorResult adds the distractors and the long memory with emb, then
// returns the top search_vectors result for the tail-fact query.
func topVectorResult(t *testing.T, emb embedder.Embedder) string {
	t.Helper()
	env := newKBToolEnv(t, false)
	tm := NewToolManager(env.st, emb, "")
	ctx := asP(env.alice)

	long := fullTextLongMemory()
	if idx := strings.Index(long, fullTextTailFact); idx < 405 || len(long) < 3100 {
		t.Fatalf("fixture: fact at %d, length %d", idx, len(long))
	}
	// Distractors share no word with the query. A distractor that shares even
	// one query word outranks the long memory: one vector for 3.1k bytes
	// dilutes a single sentence (measured here 0.019 vs 0.143), the same
	// effect the real model shows. That needs one vector per piece, a
	// follow-up; this test covers "the tail is embedded at all".
	memories := []string{
		"Weekly yoga class moved to Thursday evenings.",
		"The printer on the second floor needs new toner.",
		"Lunch options near the office include ramen and tacos.",
		long,
	}
	for _, m := range memories {
		if _, err := call(t, tm.addVectorHandler, ctx, map[string]interface{}{"user_id": "alice", "content": m}); err != nil {
			t.Fatalf("add_vector (%d bytes): %v", len(m), err)
		}
	}
	out, err := call(t, tm.searchVectorsHandler, ctx, map[string]interface{}{
		"user_id": "alice", "query": "storage room access code quokka marmalade zeppelin", "limit": 1,
	})
	if err != nil {
		t.Fatalf("search_vectors: %v", err)
	}
	return out
}

func TestFullTextEmbeddingTailFactIsFound(t *testing.T) {
	out := topVectorResult(t, embedder.NewFullTextEmbedder(truncatingBag{window: 405}, 400))
	// The output echoes the query, so look for the long memory's own text.
	if !strings.Contains(out, "Planning note 0 ") {
		t.Fatalf("top result is not the long memory with the tail fact:\n%s", out)
	}
}

// Control: through the truncating embedder alone the long memory has no
// query word in its vector, so its similarity is near zero.
func TestFullTextEmbeddingControlTruncationLosesTailFact(t *testing.T) {
	ctx := context.Background()
	q, _ := truncatingBag{window: 405}.EmbedQuery(ctx, fullTextTailFact)
	v, _ := truncatingBag{window: 405}.EmbedQuery(ctx, fullTextLongMemory())
	w, err := embedder.NewFullTextEmbedder(truncatingBag{window: 405}, 400).EmbedQuery(ctx, fullTextLongMemory())
	if err != nil {
		t.Fatal(err)
	}
	if ct, cw := cos32(q, v), cos32(q, w); ct >= cw {
		t.Fatalf("truncated similarity %.4f should be below full-text %.4f", ct, cw)
	}
}

func cos32(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
