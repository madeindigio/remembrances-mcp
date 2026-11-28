//go:build integration

package kb

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// The watcher against the real engine (embedded by default, remote with
// SURREALDB_URL set): legacy migration, hash skip, reconciliation and
// idempotent self-writes, through the v17 document store.

// hashEmbedder is deterministic and has the schema dimension (768).
type hashEmbedder struct{}

func (hashEmbedder) vector(text string) []float32 {
	out := make([]float32, storage.EmbeddingDimension())
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	seed := h.Sum64()
	for i := range out {
		seed = seed*6364136223846793005 + 1442695040888963407
		out[i] = float32(seed>>40)/float32(1<<24) - 0.5
	}
	return out
}

func (e hashEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = e.vector(t)
	}
	return out, nil
}

func (e hashEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	return e.vector(text), nil
}

func (hashEmbedder) Dimension() int { return storage.EmbeddingDimension() }

// countingStore counts the document writes of the real store.
type countingStore struct {
	*storage.SurrealDBStorage
	mu    sync.Mutex
	saves []string
}

func (c *countingStore) SaveKBDocument(ctx context.Context, w storage.KBDocWrite) (*storage.KBDoc, error) {
	c.mu.Lock()
	c.saves = append(c.saves, w.Doc.FilePath)
	c.mu.Unlock()
	return c.SurrealDBStorage.SaveKBDocument(ctx, w)
}

func (c *countingStore) takeSaves() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.saves
	c.saves = nil
	return out
}

func newIntegrationStore(t *testing.T) *countingStore {
	t.Helper()
	cfg := &storage.ConnectionConfig{
		Namespace:       "itest",
		Database:        fmt.Sprintf("kb%d", time.Now().UnixNano()),
		UseEmbeddedLibs: true,
		Timeout:         60 * time.Second,
	}
	if url := os.Getenv("SURREALDB_URL"); url != "" {
		cfg.URL = url
		cfg.Username = envOr("SURREALDB_USER", "root")
		cfg.Password = envOr("SURREALDB_PASS", "root")
	} else {
		cfg.DBPath = "memory"
	}
	st := storage.NewSurrealDBStorage(cfg)
	ctx := storage.ServiceContext(context.Background())
	if err := st.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return &countingStore{SurrealDBStorage: st}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func TestWatcherAgainstTheRealDocumentStore(t *testing.T) {
	st := newIntegrationStore(t)
	dir := t.TempDir()
	writeFile(t, dir, "a.md", "---\ntitle: Alpha\ntags: [Team/Ops]\n---\nSee [[legacy]].\n")
	writeFile(t, dir, "legacy.md", "# Legacy\n\nwritten before v17\n")

	w, ctx := newTestWatcher(t, dir, st)
	w.embedder = hashEmbedder{}

	// Pre-v17 state: chunk rows only for legacy.md; a file document whose
	// file was deleted while the server was down; a virtual document.
	vec := hashEmbedder{}.vector("legacy")
	if err := st.SaveDocumentChunks(ctx, "legacy.md", []string{"written before v17"}, [][]float32{vec}, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ path, origin string }{{"gone.md", kbmeta.OriginFile}, {"virt.md", kbmeta.OriginVirtual}} {
		res, err := kbindex.Build(ctx, hashEmbedder{}, "# "+d.path+"\n\nbody\n", kbindex.Options{FilePath: d.path, Origin: d.origin})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SaveKBDocument(ctx, res.Write); err != nil {
			t.Fatal(err)
		}
	}
	st.takeSaves()

	w.initialScan(ctx)
	if got := len(st.takeSaves()); got != 2 {
		t.Fatalf("first scan saved %d documents; want a.md and legacy.md", got)
	}

	files, err := st.ListKBFileDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["a.md"] == "" || files["legacy.md"] == "" {
		t.Fatalf("file documents = %v; want a.md and legacy.md", files)
	}
	if virt, err := st.GetKBDocument(ctx, "virt.md"); err != nil || virt == nil {
		t.Fatalf("the virtual document was reconciled away: %v, %v", virt, err)
	}
	if gone, err := st.GetKBDocument(ctx, "gone.md"); err != nil || gone != nil {
		t.Fatalf("gone.md survived reconciliation: %v, %v", gone, err)
	}
	a, err := st.GetKBDocument(ctx, "a.md")
	if err != nil || a == nil {
		t.Fatalf("a.md: %v, %v", a, err)
	}
	if a.Title != "Alpha" || len(a.Tags) != 1 || a.Tags[0] != "team/ops" || a.Origin != kbmeta.OriginFile {
		t.Errorf("a.md stored as title %q tags %v origin %q", a.Title, a.Tags, a.Origin)
	}
	hits, err := st.SearchKBDocuments(ctx, storage.KBSearchQuery{Embedding: vec, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Legacy {
			t.Errorf("legacy chunk row of %s still live after the migration", h.FilePath)
		}
	}

	// Second start: nothing changed, nothing written.
	w.initialScan(ctx)
	if got := st.takeSaves(); len(got) != 0 {
		t.Fatalf("second scan saved %v; want nothing", got)
	}

	// A tool rewrites a.md's front matter and stores the document; the
	// watcher event that follows is a no-op.
	raw, _ := os.ReadFile(filepath.Join(dir, "a.md"))
	rewritten := kbmeta.SetFrontMatter(string(raw), kbmeta.FrontMatterFields{Title: "Alpha", Tags: []string{"team/ops", "new"}})
	writeFile(t, dir, "a.md", rewritten)
	res, err := kbindex.Build(ctx, hashEmbedder{}, rewritten, kbindex.Options{FilePath: "a.md", Origin: kbmeta.OriginFile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveKBDocument(ctx, res.Write); err != nil {
		t.Fatal(err)
	}
	st.takeSaves()
	if got := w.processFile(ctx, filepath.Join(dir, "a.md"), nil); got != outcomeUnchanged {
		t.Fatalf("event after the tool's write: outcome %v; want unchanged", got)
	}

	// Removal deletes the document.
	if err := os.Remove(filepath.Join(dir, "legacy.md")); err != nil {
		t.Fatal(err)
	}
	w.removeFile(ctx, filepath.Join(dir, "legacy.md"))
	if d, err := st.GetKBDocument(ctx, "legacy.md"); err != nil || d != nil {
		t.Fatalf("legacy.md still stored after removal: %v, %v", d, err)
	}
}
