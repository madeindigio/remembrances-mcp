package embedder

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Real-model checks for full-text embedding. Opt-in: set
// REMEMBRANCES_TEST_GGUF_MODEL to a GGUF embedding model (measured with
// nomic-embed-text-v1.5.Q4_K_M.gguf). The llama libraries, including a
// libllama_shim built from internal/llama_shim, must sit next to the test
// binary (go test -c -o <libdir>/embedder.test), or be found by the loader.

func ggufFullTextModel(t *testing.T) string {
	t.Helper()
	path := os.Getenv("REMEMBRANCES_TEST_GGUF_MODEL")
	if path == "" {
		t.Skip("set REMEMBRANCES_TEST_GGUF_MODEL to run real GGUF full-text tests")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("model not found: %v", err)
	}
	return path
}

var realFillerSentences = []string{
	"The quarterly planning meeting covered hiring, the office move and the new onboarding checklist.",
	"Our team agreed to rotate the on-call schedule every two weeks starting next month.",
	"The marketing budget was reviewed and the conference sponsorship was postponed until spring.",
	"Several customers asked for better export options, so the product group opened a discovery track.",
	"The database cluster was upgraded overnight and the maintenance window finished early.",
	"Documentation for the billing service still needs examples for refunds and partial credits.",
	"A retrospective found that release notes were often written too late in the cycle.",
	"The design review suggested simplifying the settings page and removing two rarely used toggles.",
}

const realTailFact = "Finally, José's favourite fruit is the persimmon, which he buys every Saturday at the market."
const realTailQuery = "What is José's favourite fruit?"

func realLongText(minBytes int) string {
	var sb strings.Builder
	for i := 0; sb.Len() < minBytes; i++ {
		sb.WriteString(realFillerSentences[i%len(realFillerSentences)])
		sb.WriteByte(' ')
	}
	return sb.String()
}

func TestGGUFFullText_RealModel(t *testing.T) {
	path := ggufFullTextModel(t)
	ctx := context.Background()

	emb, err := NewEmbedderFromConfig(&Config{GGUFModelPath: path, GGUFThreads: 4})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	g := Unwrap(emb).(*GGUFEmbedder)
	defer g.Close()

	if _, err := g.CountTokens("probe"); err != nil {
		t.Fatalf("shim cannot count tokens (old libllama_shim?): %v", err)
	}
	t.Logf("context tokens=%d train context=%d", g.MaxTokens(), g.model.NCtxTrain())

	text := realLongText(3000) + realTailFact
	if len(text) < 3100 {
		t.Fatalf("text too short: %d", len(text))
	}
	n, _ := g.CountTokens(text)
	t.Logf("3.1k text: %d bytes, %d tokens", len(text), n)

	query, err := emb.EmbedQuery(ctx, realTailQuery)
	if err != nil {
		t.Fatal(err)
	}
	full, err := emb.EmbedQuery(ctx, text)
	if err != nil {
		t.Fatalf("3.1k text must embed: %v", err)
	}
	alone, err := emb.EmbedQuery(ctx, realTailFact)
	if err != nil {
		t.Fatal(err)
	}
	// What the old 405-byte cap embedded.
	truncated, err := emb.EmbedQuery(ctx, text[:405])
	if err != nil {
		t.Fatal(err)
	}

	sFull, sAlone, sTrunc := cosine(query, full), cosine(query, alone), cosine(query, truncated)
	t.Logf("query similarity: fact alone=%.3f, full 3.1k text=%.3f, first 405 bytes (old cap)=%.3f", sAlone, sFull, sTrunc)
	// The fact now reaches the vector, so the full text must score above the
	// truncated prefix. With mean pooling over one 550-token sequence the gain
	// is small (measured 0.382 vs 0.376): a single vector dilutes one sentence.
	if sFull <= sTrunc {
		t.Fatalf("full-text similarity %.3f is not above the truncated one %.3f", sFull, sTrunc)
	}

	// For the record: what one vector per 400-byte piece would give
	// (best piece), the follow-up option for memories with a buried fact.
	best := -1.0
	for _, p := range ChunkText(text, 400, 0) {
		v, err := g.EmbedQuery(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if c := cosine(query, v); c > best {
			best = c
		}
	}
	t.Logf("best 400-byte piece similarity (multi-vector reference)=%.3f", best)

	// A ~3k-token text is above the 2048-token context: split, not aborted.
	big := realLongText(14000) + realTailFact
	nb, _ := g.CountTokens(big)
	if nb <= g.MaxTokens() {
		t.Fatalf("big text has %d tokens, want > %d", nb, g.MaxTokens())
	}
	bigVec, err := emb.EmbedQuery(ctx, big)
	if err != nil {
		t.Fatalf("~3k-token text must be split and embedded: %v", err)
	}
	t.Logf("big text: %d bytes, %d tokens, query similarity %.3f", len(big), nb, cosine(query, bigVec))

	// The provider alone refuses it cleanly instead of aborting the process.
	if _, err := g.EmbedQuery(ctx, big); err == nil {
		t.Fatal("raw GGUF embedder accepted a text above its context")
	} else {
		t.Logf("raw GGUF over-long text error: %s", fmt.Sprint(err))
	}

	vecs, err := emb.EmbedDocuments(ctx, []string{"short note", big})
	if err != nil || len(vecs) != 2 || len(vecs[1]) == 0 {
		t.Fatalf("EmbedDocuments with a long text: err=%v", err)
	}
}
