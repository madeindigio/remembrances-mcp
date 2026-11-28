//go:build integration

package storage

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// TestGGUFPiecesTailFactThroughStorage measures, with a real GGUF model,
// the similarity search_vectors reports for a fact buried at the end of a
// 3.1k-byte memory, through the storage search path. Opt-in: set
// REMEMBRANCES_TEST_GGUF_MODEL (measured with nomic-embed-text-v1.5.Q4_K_M).
// The llama libraries, with a libllama_shim built from internal/llama_shim,
// must sit next to the test binary:
//
//	go test -c -tags integration -o <libdir>/storage.test ./internal/storage/
//	REMEMBRANCES_TEST_GGUF_MODEL=... <libdir>/storage.test -test.run GGUFPieces -test.v
//
// Before pieces the memory scored 0.382 (whole-text vector), below a short
// distractor sharing query words; its best 400-byte piece scores 0.727.
func TestGGUFPiecesTailFactThroughStorage(t *testing.T) {
	path := os.Getenv("REMEMBRANCES_TEST_GGUF_MODEL")
	if path == "" {
		t.Skip("set REMEMBRANCES_TEST_GGUF_MODEL to run the real GGUF pieces test")
	}
	emb, err := embedder.NewEmbedderFromConfig(&embedder.Config{GGUFModelPath: path, GGUFThreads: 4})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer func() { _ = emb.(interface{ Close() error }).Close() }()
	withDimension(t, emb.Dimension())

	filler := []string{
		"The quarterly planning meeting covered hiring, the office move and the new onboarding checklist.",
		"Our team agreed to rotate the on-call schedule every two weeks starting next month.",
		"The marketing budget was reviewed and the conference sponsorship was postponed until spring.",
		"Several customers asked for better export options, so the product group opened a discovery track.",
		"The database cluster was upgraded overnight and the maintenance window finished early.",
		"Documentation for the billing service still needs examples for refunds and partial credits.",
		"A retrospective found that release notes were often written too late in the cycle.",
		"The design review suggested simplifying the settings page and removing two rarely used toggles.",
	}
	var sb strings.Builder
	for i := 0; sb.Len() < 3000; i++ {
		sb.WriteString(filler[i%len(filler)])
		sb.WriteByte(' ')
	}
	long := sb.String() + "Finally, José's favourite fruit is the persimmon, which he buys every Saturday at the market."
	distractors := []string{
		"José's favourite colour is dark green.",
		"The office fruit bowl is refilled on Mondays.",
		"Saturday market opening hours changed to 8am.",
	}
	query := "What is José's favourite fruit?"

	for _, size := range []int{400, 800} {
		ctx := context.Background()
		tn := newTenants(t)
		st, actx := tn.st, as(tn.amy)
		embedder.ConfigurePieces(emb, size, -1)

		add := func(text string) {
			v, err := emb.EmbedQuery(ctx, text)
			if err != nil {
				t.Fatal(err)
			}
			pieces, err := embedder.EmbedPieces(ctx, emb, text, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.IndexVectorPieces(actx, "", text, v, pieces, nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range distractors {
			add(d)
		}
		add(long)

		q, err := emb.EmbedQuery(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := st.SearchSimilar(actx, "", q, 4)
		if err != nil {
			t.Fatalf("SearchSimilar: %v", err)
		}
		rank, sim := -1, 0.0
		for i, r := range got {
			if r.Content == long {
				rank, sim = i, r.Similarity
			}
		}
		lv, _ := emb.EmbedQuery(ctx, long)
		var all []string
		for _, r := range got {
			all = append(all, fmt.Sprintf("%.40q=%.3f", r.Content, r.Similarity))
		}
		t.Logf("piece size %d: tail-fact memory rank %d, similarity %.3f (whole-text vector %.3f); results %s",
			size, rank+1, sim, cosine32(q, lv), strings.Join(all, ", "))
		// The bar is the best-piece level measured before pieces (0.727 for
		// a 400-byte piece without overlap), far above the whole-text 0.382,
		// and above the distractors that share only words with the query.
		// "José's favourite colour" is a near paraphrase of the question and
		// may still lead; it is logged, not asserted.
		if sim < 0.6 {
			t.Errorf("piece size %d: similarity %.3f, want the best-piece level (> 0.6)", size, sim)
		}
		if rank < 0 || rank > 1 {
			t.Errorf("piece size %d: the long memory ranks %d, want first or behind the paraphrase only", size, rank+1)
		}
	}
}
