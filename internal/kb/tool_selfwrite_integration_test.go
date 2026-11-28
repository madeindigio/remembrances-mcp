//go:build integration

package kb

import (
	"context"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// countedHashEmbedder is hashEmbedder with a call counter.
type countedHashEmbedder struct {
	hashEmbedder
	mu    sync.Mutex
	calls int
}

func (e *countedHashEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	return e.hashEmbedder.EmbedQuery(ctx, text)
}

func (e *countedHashEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	e.mu.Lock()
	e.calls += len(texts)
	e.mu.Unlock()
	return e.hashEmbedder.EmbedDocuments(ctx, texts)
}

func (e *countedHashEmbedder) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// A team member changes the metadata of a file-backed document through the
// real tool handler against the real store; the watcher pass over the
// rewritten file that follows is a no-op: no write, no embedding, and the
// audit keeps the member as updated_by.
func TestToolMetadataWriteIsNotReindexedByTheWatcher(t *testing.T) {
	st := newIntegrationStore(t)
	for _, stmt := range []string{
		`UPSERT org:t SET name = 't', status = 'active';`,
		`UPSERT app_user:dave SET org = org:t, subject = 'dave', active = true;`,
		`UPSERT mem_scope:t1 SET org = org:t, kind = 'team', label = 't/team';`,
	} {
		if _, err := st.Query(storage.ServiceContext(context.Background()), stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, stmt)
		}
	}
	// Team mode: the watcher runs as the team's service principal, members
	// write to the same scope.
	storage.SetServicePrincipalProvider(func() *principal.Principal {
		return &principal.Principal{Org: "org:t", WriteScope: "mem_scope:t1", IsService: true}
	})
	t.Cleanup(func() { storage.SetServicePrincipalProvider(nil) })
	dave := &principal.Principal{Org: "org:t", User: "app_user:dave", WriteScope: "mem_scope:t1"}

	dir := t.TempDir()
	full := writeFile(t, dir, "guides/doc.md", "---\nowner: ops # kept\n---\n# Doc\n\nalpha body\n")
	w, ctx := newTestWatcher(t, dir, st)
	emb := &countedHashEmbedder{}
	w.embedder = emb
	w.initialScan(ctx)
	if got := st.takeSaves(); !reflect.DeepEqual(got, []string{"guides/doc.md"}) {
		t.Fatalf("initial scan saved %v", got)
	}

	tools := kbToolHandlers(t, st, hashEmbedder{}, dir)
	out := callTool(t, tools["kb_update_document_metadata"], principal.NewContext(context.Background(), dave),
		map[string]interface{}{"file_path": "guides/doc", "tags": []string{"Ops"}, "review_by": "2027-01-01"})
	if !strings.Contains(out, "file_updated: true") {
		t.Fatalf("the tool did not rewrite the file:\n%s", out)
	}
	callTool(t, tools["kb_mark_outdated"], principal.NewContext(context.Background(), dave),
		map[string]interface{}{"file_path": "guides/doc.md", "reason": "replaced"})
	raw, _ := os.ReadFile(full)
	p := kbmeta.Parse(string(raw))
	if !reflect.DeepEqual(p.Tags, []string{"ops"}) || p.Status != kbmeta.StatusOutdated || p.ReviewBy == nil ||
		!strings.Contains(string(raw), "owner: ops # kept") {
		t.Fatalf("front matter not rewritten as expected:\n%s", raw)
	}

	stored, err := st.GetKBDocument(ctx, "guides/doc.md")
	if err != nil || stored == nil {
		t.Fatalf("get: %v %v", stored, err)
	}
	if stored.ContentHash != kbindex.ContentHash(string(raw)) {
		t.Fatal("the stored content hash is not the hash of the rewritten file")
	}

	embeds := emb.count()
	if got := w.processFile(ctx, full, nil); got != outcomeUnchanged {
		t.Fatalf("event after the tool's write: outcome %v; want unchanged", got)
	}
	known, err := st.ListKBFileDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.processFile(ctx, full, known); got != outcomeUnchanged {
		t.Fatalf("scan after the tool's write: outcome %v; want unchanged", got)
	}
	if got := st.takeSaves(); len(got) != 0 || emb.count() != embeds {
		t.Fatalf("the watcher re-indexed the file: saves %v, %d embeddings", got, emb.count()-embeds)
	}
	after, err := st.GetKBDocument(ctx, "guides/doc.md")
	if err != nil || after == nil {
		t.Fatalf("get: %v %v", after, err)
	}
	if after.UpdatedBy != dave.User || after.Status != kbmeta.StatusOutdated || !reflect.DeepEqual(after.Tags, []string{"ops"}) {
		t.Errorf("after the watcher pass: updated_by %q status %q tags %v; want the member's update", after.UpdatedBy, after.Status, after.Tags)
	}
}
