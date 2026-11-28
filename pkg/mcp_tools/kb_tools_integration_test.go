//go:build integration

package mcp_tools

import (
	"context"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// Integration tests of the document-level kb_* tools (schema v17) against
// the real engine: embedded by default, remote with SURREALDB_URL set.
//
//	go test -tags integration -run KBTool ./pkg/mcp_tools/...

// bagEmbedder is a deterministic bag-of-words embedder at the schema width:
// texts sharing words are similar, so ranking is predictable.
type bagEmbedder struct{}

func (bagEmbedder) vector(text string) []float32 {
	out := make([]float32, storage.EmbeddingDimension())
	out[0] = 0.01
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		out[1+int(h.Sum32()%uint32(len(out)-1))]++
	}
	return out
}

func (e bagEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = e.vector(t)
	}
	return out, nil
}

func (e bagEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	return e.vector(text), nil
}

func (bagEmbedder) Dimension() int { return storage.EmbeddingDimension() }

type kbToolEnv struct {
	st    *storage.SurrealDBStorage
	tm    *ToolManager
	kbDir string

	alice *principal.Principal // org a, scope a1
	amy   *principal.Principal // org a, scope a2 (cannot read a1)
	carol *principal.Principal // org t, team scope t1
	dave  *principal.Principal // org t, team scope t1, another user
	bob   *principal.Principal // org b
}

func newKBToolEnv(t *testing.T, withKBDir bool) *kbToolEnv {
	t.Helper()
	st := newToolIntegrationStorage(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`UPSERT org:a SET name = 'a', status = 'active';`,
		`UPSERT org:b SET name = 'b', status = 'active';`,
		`UPSERT org:t SET name = 't', status = 'active';`,
		`UPSERT app_user:alice SET org = org:a, subject = 'alice', active = true;`,
		`UPSERT app_user:amy SET org = org:a, subject = 'amy', active = true;`,
		`UPSERT app_user:bob SET org = org:b, subject = 'bob', active = true;`,
		`UPSERT app_user:carol SET org = org:t, subject = 'carol', active = true;`,
		`UPSERT app_user:dave SET org = org:t, subject = 'dave', active = true;`,
		`UPSERT mem_scope:a1 SET org = org:a, kind = 'personal', owner_user = app_user:alice, label = 'a/alice';`,
		`UPSERT mem_scope:a2 SET org = org:a, kind = 'personal', owner_user = app_user:amy, label = 'a/amy';`,
		`UPSERT mem_scope:b1 SET org = org:b, kind = 'personal', owner_user = app_user:bob, label = 'b/bob';`,
		`UPSERT mem_scope:t1 SET org = org:t, kind = 'team', label = 't/team';`,
	} {
		if _, err := st.Query(ctx, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, stmt)
		}
	}
	env := &kbToolEnv{
		st:    st,
		alice: &principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1"},
		amy:   &principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a2"},
		carol: &principal.Principal{Org: "org:t", User: "app_user:carol", WriteScope: "mem_scope:t1"},
		dave:  &principal.Principal{Org: "org:t", User: "app_user:dave", WriteScope: "mem_scope:t1"},
		bob:   &principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b1"},
	}
	if withKBDir {
		env.kbDir = t.TempDir()
		// The KB directory belongs to the service scope (the watcher's):
		// here alice's, so alice's tool calls touch the files and the other
		// principals' do not.
		storage.SetServicePrincipalProvider(func() *principal.Principal {
			sp := env.alice.Clone()
			sp.User, sp.IsService = "", true
			return sp
		})
		t.Cleanup(func() { storage.SetServicePrincipalProvider(nil) })
	}
	env.tm = NewToolManager(st, bagEmbedder{}, env.kbDir)
	return env
}

type kbHandler = func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)

func (e *kbToolEnv) handlers() map[string]kbHandler {
	return map[string]kbHandler{
		"add":     e.tm.addDocumentHandler,
		"search":  e.tm.searchDocumentsHandler,
		"get":     e.tm.getDocumentHandler,
		"delete":  e.tm.deleteDocumentHandler,
		"update":  e.tm.updateDocumentMetadataHandler,
		"outdate": e.tm.markOutdatedHandler,
		"related": e.tm.relatedDocumentsHandler,
		"list":    e.tm.listDocumentsHandler,
	}
}

// do calls a tool and fails the test on a handler error.
func (e *kbToolEnv) do(t *testing.T, p *principal.Principal, tool string, args map[string]interface{}) string {
	t.Helper()
	out, err := call(t, e.handlers()[tool], asP(p), args)
	if err != nil {
		t.Fatalf("%s %v: %v", tool, args, err)
	}
	return out
}

func mustContain(t *testing.T, out string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if !strings.Contains(out, n) {
			t.Errorf("output lacks %q:\n%s", n, out)
		}
	}
}

func mustNotContain(t *testing.T, out string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if strings.Contains(out, n) {
			t.Errorf("output contains %q:\n%s", n, out)
		}
	}
}

// results is the results section of a search output (TOON sorts keys, so
// related_to_top_result comes first).
func results(out string) string {
	if i := strings.Index(out, "results["); i >= 0 {
		rest := out[i:]
		if j := strings.Index(rest, "\nsort:"); j >= 0 {
			return rest[:j]
		}
		return rest
	}
	return ""
}

// withoutMessage drops the message and query lines, which echo the request.
func withoutMessage(out string) string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "message:") && !strings.HasPrefix(l, "query:") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// order checks that the needles appear in out in this order.
func order(t *testing.T, out string, needles ...string) {
	t.Helper()
	last := -1
	for _, n := range needles {
		i := strings.Index(out, n)
		if i < 0 || i < last {
			t.Errorf("%q out of order (want %v):\n%s", n, needles, out)
			return
		}
		last = i
	}
}

const (
	deployDoc = "---\ntitle: Deploy Guide\ntags: [Ops/Deploy, k8s]\naliases: [Deploying]\ncreated: 2026-01-02\n" +
		"updated: 2026-03-04\nowner: ops\n---\n# Deploy\n\nalpha deployment steps. See [[k8s-basics]] and [[missing-doc]].\n"
	k8sDoc = "---\ntags: [k8s]\ncreated: 2026-02-01\nupdated: 2026-02-10\n---\n# K8s basics\n\n" +
		"alpha kubernetes basics. Back to [[Deploying]].\n"
	otherDoc = "---\ntags: [food]\ncreated: 2025-01-01\nupdated: 2025-06-01\n---\nbeta cooking recipes\n"
)

func TestKBToolDocumentLifecycle(t *testing.T) {
	e := newKBToolEnv(t, false)
	a := e.alice

	out := e.do(t, a, "add", map[string]interface{}{"file_path": "guides/deploy", "content": deployDoc})
	mustContain(t, out, "file_path: guides/deploy.md", "origin: virtual", "Deploy Guide", "ops/deploy", "unresolved: 2")
	out = e.do(t, a, "add", map[string]interface{}{"file_path": "k8s-basics.md", "content": k8sDoc})
	mustContain(t, out, "resolved: 1", "unresolved: 0")
	e.do(t, a, "add", map[string]interface{}{"file_path": "notes/other.md", "content": otherDoc, "metadata": map[string]interface{}{"author": "me"}})

	// kb_get_document: the whole body, dates, tags, front matter, links and
	// backlinks; the path without .md finds it.
	out = e.do(t, a, "get", map[string]interface{}{"file_path": "guides/deploy"})
	mustContain(t, out, "alpha deployment steps", "2026-01-02T00:00:00Z", "2026-03-04T00:00:00Z",
		"ops/deploy", "k8s", "Deploying", "owner: ops", "origin: virtual", "status: active",
		"file_path: k8s-basics.md", "missing-doc", "resolved: false", "created_by", "source: tool")
	mustNotContain(t, out, "updated: 2026-03-04\nowner") // no front matter in the content
	if !strings.Contains(out, "backlinks") || !strings.Contains(out[strings.Index(out, "backlinks"):], "k8s-basics.md") {
		t.Errorf("k8s-basics.md should be a backlink:\n%s", out)
	}

	// kb_search_documents with filters and sorts.
	out = e.do(t, a, "search", map[string]interface{}{"query": "alpha"})
	mustContain(t, out, "guides/deploy.md", "k8s-basics.md", "related_to_top_result", "similarity", "score")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha", "tags": []string{"ops"}}))
	mustContain(t, out, "guides/deploy.md")
	mustNotContain(t, out, "k8s-basics.md", "notes/other.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha", "tags": []string{"ops", "k8s"}, "tags_mode": "all"}))
	mustContain(t, out, "guides/deploy.md")
	mustNotContain(t, out, "notes/other.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha beta", "path_prefix": "notes/"}))
	mustContain(t, out, "notes/other.md")
	mustNotContain(t, out, "guides/deploy.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha beta", "since": "2026-01-01"}))
	mustNotContain(t, out, "notes/other.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha beta", "until": "2026-02-10"}))
	mustContain(t, out, "k8s-basics.md", "notes/other.md")
	mustNotContain(t, out, "file_path: guides/deploy.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha beta", "sort": "updated"}))
	order(t, out, "file_path: guides/deploy.md", "file_path: k8s-basics.md", "file_path: notes/other.md")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha beta", "sort": "created"}))
	order(t, out, "file_path: k8s-basics.md", "file_path: guides/deploy.md", "file_path: notes/other.md")
	if _, err := call(t, e.tm.searchDocumentsHandler, asP(a), map[string]interface{}{"query": "x", "sort": "newest"}); err == nil ||
		!strings.Contains(err.Error(), "relevance, updated, created") {
		t.Errorf("a bad sort was not refused with the valid values: %v", err)
	}
	out = e.do(t, a, "search", map[string]interface{}{"query": "alpha", "group_by_document": false})
	mustContain(t, out, "chunk_index")

	// kb_list_documents.
	out = e.do(t, a, "list", map[string]interface{}{"tags": []string{"k8s"}, "sort": "path"})
	order(t, out, "file_path: guides/deploy.md", "file_path: k8s-basics.md")
	mustNotContain(t, out, "notes/other.md", "alpha deployment")
	out = e.do(t, a, "list", map[string]interface{}{})
	mustContain(t, out, "count: 3")

	// kb_mark_outdated: hidden by default, flagged with include_outdated.
	out = e.do(t, a, "outdate", map[string]interface{}{"file_path": "guides/deploy", "superseded_by": "k8s-basics.md", "reason": "replaced"})
	mustContain(t, out, "status: superseded", "superseded_by: k8s-basics.md", "outdated: true", "file_updated: false")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha deployment"}))
	mustNotContain(t, out, "guides/deploy.md")
	out = e.do(t, a, "search", map[string]interface{}{"query": "alpha deployment", "include_outdated": true})
	mustContain(t, out, "guides/deploy.md", "outdated: true", "superseded_by: k8s-basics.md")
	out = e.do(t, a, "list", map[string]interface{}{})
	mustNotContain(t, out, "guides/deploy.md")
	out = e.do(t, a, "get", map[string]interface{}{"file_path": "guides/deploy.md"})
	mustContain(t, out, "status: superseded", "outdated_reason: replaced", "outdated_by", "outdated: true")

	// kb_update_document_metadata.
	out = e.do(t, a, "update", map[string]interface{}{"file_path": "guides/deploy.md", "status": "active", "tags": []string{"ops"},
		"review_by": "2020-01-01", "aliases": []string{"Rollout"}})
	mustContain(t, out, "status: active", "stale: true", "Rollout")
	out = e.do(t, a, "search", map[string]interface{}{"query": "alpha deployment", "tags": []string{"ops"}})
	mustContain(t, out, "guides/deploy.md", "stale: true")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "alpha", "tags": []string{"k8s"}}))
	mustNotContain(t, out, "guides/deploy.md")
	if _, err := call(t, e.tm.updateDocumentMetadataHandler, asP(a), map[string]interface{}{"file_path": "guides/deploy.md", "status": "archived"}); err == nil ||
		!strings.Contains(err.Error(), "active, draft, outdated, superseded") {
		t.Errorf("a bad status was not refused: %v", err)
	}
	// The alias changed: [[Deploying]] in k8s-basics no longer resolves.
	out = e.do(t, a, "related", map[string]interface{}{})
	mustContain(t, out, "missing-doc", "deploying")

	// kb_related_documents.
	out = e.do(t, a, "related", map[string]interface{}{"file_path": "guides/deploy"})
	mustContain(t, out, "file_path: guides/deploy.md", "k8s-basics.md", "reasons", "backlinks")

	// kb_delete_document.
	out = e.do(t, a, "delete", map[string]interface{}{"file_path": "guides/deploy"})
	mustContain(t, out, "database: true", "file_removed: false")
	out = e.do(t, a, "get", map[string]interface{}{"file_path": "guides/deploy.md"})
	mustContain(t, out, "No document found")
	out = e.do(t, a, "delete", map[string]interface{}{"file_path": "guides/deploy.md"})
	mustContain(t, out, "No document found")
	out = e.do(t, a, "search", map[string]interface{}{"query": "alpha deployment", "include_outdated": true})
	mustNotContain(t, out, "guides/deploy.md")
}

func TestKBToolFileAndVirtualOrigins(t *testing.T) {
	e := newKBToolEnv(t, true)
	a := e.alice
	content := "---\ntags: [a]\nowner: ops\n---\n# Filed\n\ngamma body\n"

	out := e.do(t, a, "add", map[string]interface{}{"file_path": "notes/filed", "content": content})
	mustContain(t, out, "origin: file", "file_path: notes/filed.md")
	file := filepath.Join(e.kbDir, "notes", "filed.md")
	got, err := os.ReadFile(file)
	if err != nil || string(got) != content {
		t.Fatalf("the file was not written as given at the canonical path: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(e.kbDir, "notes", "filed")); err == nil {
		t.Error("a file without .md was written")
	}

	out = e.do(t, a, "add", map[string]interface{}{"file_path": "notes/virt", "content": "delta body", "virtual": true})
	mustContain(t, out, "origin: virtual")
	if _, err := os.Stat(filepath.Join(e.kbDir, "notes", "virt.md")); err == nil {
		t.Error("a virtual document wrote a file")
	}

	// The tags argument replaces the front matter tags, in the file too.
	out = e.do(t, a, "add", map[string]interface{}{"file_path": "tagged.md", "content": content, "tags": []string{"Override"}})
	mustContain(t, out, "override")
	mustNotContain(t, out, "tags[1]: a")
	got, _ = os.ReadFile(filepath.Join(e.kbDir, "tagged.md"))
	if p := kbmeta.Parse(string(got)); strings.Join(p.Tags, ",") != "override" || p.Extra["owner"] != "ops" {
		t.Errorf("the tags argument was not written to the file:\n%s", got)
	}

	// A path with a dot but no markdown extension is a file document now.
	out = e.do(t, a, "add", map[string]interface{}{"file_path": "notes/v1.2", "content": "version notes"})
	mustContain(t, out, "origin: file", "file_path: notes/v1.2.md")
	if _, err := os.Stat(filepath.Join(e.kbDir, "notes", "v1.2.md")); err != nil {
		t.Errorf("notes/v1.2.md not written: %v", err)
	}

	// A reason without a status change is refused with a clear error.
	e.do(t, a, "outdate", map[string]interface{}{"file_path": "notes/v1.2"})
	if _, err := call(t, e.tm.markOutdatedHandler, asP(a), map[string]interface{}{"file_path": "notes/v1.2", "reason": "again"}); err == nil ||
		!strings.Contains(err.Error(), "status change") {
		t.Errorf("a reason without a status change: %v", err)
	}

	// A metadata update rewrites the front matter of a file-backed document.
	out = e.do(t, a, "update", map[string]interface{}{"file_path": "notes/filed.md", "tags": []string{"b", "c/d"}, "review_by": "2027-01-01"})
	mustContain(t, out, "file_updated: true")
	got, _ = os.ReadFile(file)
	p := kbmeta.Parse(string(got))
	if strings.Join(p.Tags, ",") != "b,c/d" || p.ReviewBy == nil || p.Extra["owner"] != "ops" || !strings.HasSuffix(string(got), "# Filed\n\ngamma body\n") {
		t.Errorf("front matter not rewritten as expected:\n%s", got)
	}
	out = e.do(t, a, "outdate", map[string]interface{}{"file_path": "notes/filed.md", "reason": "old"})
	mustContain(t, out, "file_updated: true", "status: outdated")
	got, _ = os.ReadFile(file)
	if kbmeta.Parse(string(got)).Status != "outdated" {
		t.Errorf("status not written to the file:\n%s", got)
	}

	// Virtual documents have no file to rewrite.
	out = e.do(t, a, "update", map[string]interface{}{"file_path": "notes/virt", "tags": []string{"v"}})
	mustContain(t, out, "file_updated: false")

	// A path escaping the KB root is refused and writes nothing.
	if _, err := call(t, e.tm.addDocumentHandler, asP(a), map[string]interface{}{"file_path": "../escape", "content": "x"}); err == nil {
		t.Error("a traversal path was accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.kbDir), "escape.md")); err == nil {
		t.Error("a file was written outside the KB directory")
	}

	// Delete removes the file of a file-backed document only.
	out = e.do(t, a, "delete", map[string]interface{}{"file_path": "notes/filed"})
	mustContain(t, out, "file_removed: true")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the file survived the delete: %v", err)
	}
	out = e.do(t, a, "delete", map[string]interface{}{"file_path": "notes/virt.md"})
	mustContain(t, out, "database: true", "file_removed: false")
}

func TestKBToolLegacyKeyIsReachable(t *testing.T) {
	e := newKBToolEnv(t, false)
	a := e.alice
	ctx := asP(a)

	// A document stored before v17, under the key without .md.
	emb, _ := bagEmbedder{}.EmbedQuery(ctx, "epsilon legacy body")
	if err := e.st.SaveDocumentChunks(ctx, "notes/x", []string{"epsilon legacy body"}, [][]float32{emb}, map[string]interface{}{"source": "old"}); err != nil {
		t.Fatal(err)
	}
	out := e.do(t, a, "get", map[string]interface{}{"file_path": "notes/x.md"})
	mustContain(t, out, "legacy: true", "epsilon legacy body")
	out = e.do(t, a, "search", map[string]interface{}{"query": "epsilon legacy"})
	mustContain(t, out, "legacy", "epsilon legacy body,notes/x,true")
	mustNotContain(t, out, "related_to_top_result")

	// Re-adding it under the old key stores the canonical document and
	// retires the legacy rows.
	out = e.do(t, a, "add", map[string]interface{}{"file_path": "notes/x", "content": "epsilon new body"})
	mustContain(t, out, "file_path: notes/x.md")
	out = e.do(t, a, "get", map[string]interface{}{"file_path": "notes/x"})
	mustContain(t, out, "epsilon new body", "path: notes/x.md")
	mustNotContain(t, out, "legacy: true")
	out = results(e.do(t, a, "search", map[string]interface{}{"query": "epsilon legacy"}))
	mustNotContain(t, out, "legacy body", "legacy")

	// A legacy document is deleted through its old key too.
	if err := e.st.SaveDocumentChunks(ctx, "notes/y", []string{"zeta"}, [][]float32{emb}, nil); err != nil {
		t.Fatal(err)
	}
	out = e.do(t, a, "delete", map[string]interface{}{"file_path": "notes/y.md"})
	mustContain(t, out, "database: true")
	out = e.do(t, a, "get", map[string]interface{}{"file_path": "notes/y"})
	mustContain(t, out, "No document found")
}

func TestKBToolScopeIsolation(t *testing.T) {
	e := newKBToolEnv(t, false)
	secret := "---\ntags: [shared]\n---\nomega secret plan. See [[amy-doc]].\n"
	e.do(t, e.alice, "add", map[string]interface{}{"file_path": "secret/plan.md", "content": secret})
	e.do(t, e.amy, "add", map[string]interface{}{"file_path": "amy-doc.md", "content": "---\ntags: [shared]\n---\nomega amy notes, see [[plan]].\n"})
	e.do(t, e.carol, "add", map[string]interface{}{"file_path": "team/runbook.md", "content": "---\ntags: [shared]\n---\nomega team runbook\n"})

	outsiders := map[string]*principal.Principal{"amy": e.amy, "bob": e.bob, "carol": e.carol}
	for name, p := range outsiders {
		for _, c := range []struct {
			tool string
			args map[string]interface{}
		}{
			{"search", map[string]interface{}{"query": "omega secret plan", "include_outdated": true}},
			{"search", map[string]interface{}{"query": "omega", "tags": []string{"shared"}, "include_outdated": true}},
			{"get", map[string]interface{}{"file_path": "secret/plan.md"}},
			{"list", map[string]interface{}{"include_outdated": true}},
			{"list", map[string]interface{}{"tags": []string{"shared"}, "include_outdated": true}},
			{"related", map[string]interface{}{"file_path": "secret/plan.md"}},
			{"related", map[string]interface{}{}}, // wanted targets
			{"update", map[string]interface{}{"file_path": "secret/plan.md", "title": "pwned"}},
			{"outdate", map[string]interface{}{"file_path": "secret/plan.md"}},
			{"delete", map[string]interface{}{"file_path": "secret/plan.md"}},
		} {
			tool, args := c.tool, c.args
			out, err := call(t, e.handlers()[tool], asP(p), args)
			if err != nil {
				t.Errorf("%s %s: %v", name, tool, err)
				continue
			}
			if out = withoutMessage(out); strings.Contains(out, "secret/plan") || strings.Contains(out, "omega secret") {
				t.Errorf("%s sees alice's document through %s:\n%s", name, tool, out)
			}
		}
	}

	// amy's link to [[plan]] does not resolve into alice's scope, and the
	// related list of amy's document is empty.
	out := e.do(t, e.amy, "related", map[string]interface{}{"file_path": "amy-doc.md"})
	mustContain(t, out, "links[#1]{resolved,slug,target}", "false,plan,plan")
	mustNotContain(t, out, "secret")
	out = e.do(t, e.amy, "search", map[string]interface{}{"query": "omega amy notes"})
	mustNotContain(t, out, "secret", "team/runbook")

	// Alice's document is intact after the attempts.
	out = e.do(t, e.alice, "get", map[string]interface{}{"file_path": "secret/plan.md"})
	mustContain(t, out, "omega secret plan", "status: active")
	mustNotContain(t, out, "pwned", "backlinks[1]")

	// Team mode: dave shares carol's scope, sees her document, and can mark
	// it outdated; the audit names dave.
	out = e.do(t, e.dave, "get", map[string]interface{}{"file_path": "team/runbook.md"})
	mustContain(t, out, "omega team runbook", `created_by: "app_user:carol"`)
	out = e.do(t, e.dave, "outdate", map[string]interface{}{"file_path": "team/runbook.md", "reason": "stale"})
	mustContain(t, out, "status: outdated", `outdated_by: "app_user:dave"`)
	out = e.do(t, e.carol, "get", map[string]interface{}{"file_path": "team/runbook.md"})
	mustContain(t, out, `updated_by: "app_user:dave"`, "outdated_reason: stale")
	out = e.do(t, e.bob, "list", map[string]interface{}{"include_outdated": true})
	mustContain(t, out, "count: 0")
}

// Delete finds the file a pre-v17 kb_add_document("notes/v1.2") wrote
// (notes/v1.2.md) next to its legacy chunk rows (notes/v1.2).
func TestKBToolDeleteFindsTheLegacyFile(t *testing.T) {
	e := newKBToolEnv(t, true)
	a := e.alice
	ctx := asP(a)
	emb, _ := bagEmbedder{}.EmbedQuery(ctx, "legacy version notes")
	if err := e.st.SaveDocumentChunks(ctx, "notes/v1.2", []string{"legacy version notes"}, [][]float32{emb}, nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(e.kbDir, "notes", "v1.2.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("legacy version notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := e.do(t, a, "delete", map[string]interface{}{"file_path": "notes/v1.2"})
	mustContain(t, out, "database: true", "file_removed: true")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the legacy file survived the delete: %v", err)
	}
}

// The KB files belong to the service scope: a caller writing to another
// scope never touches them. add stores a virtual document with a warning,
// get does not fall back to a file, delete does not remove one, and a
// metadata update does not rewrite one.
func TestKBToolFilesystemIsTheServiceScopes(t *testing.T) {
	e := newKBToolEnv(t, true) // service scope: alice's (a1)
	amy := e.amy               // same org, write scope a2

	out := e.do(t, amy, "add", map[string]interface{}{"file_path": "amy/notes", "content": "# Amy\n\namy body\n", "tags": []string{"x"}})
	mustContain(t, out, "origin: virtual", "warnings", "service scope")
	if _, err := os.Stat(filepath.Join(e.kbDir, "amy", "notes.md")); !os.IsNotExist(err) {
		t.Errorf("a caller of another scope wrote a KB file: %v", err)
	}

	// A file the watcher has not indexed yet.
	file := filepath.Join(e.kbDir, "service", "only.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("service file body"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = e.do(t, amy, "get", map[string]interface{}{"file_path": "service/only.md"})
	mustContain(t, out, "No document found")
	mustNotContain(t, out, "service file body", "filesystem")
	out = e.do(t, amy, "delete", map[string]interface{}{"file_path": "service/only.md"})
	mustContain(t, out, "No document found")
	if _, err := os.Stat(file); err != nil {
		t.Errorf("a caller of another scope removed a KB file: %v", err)
	}

	// The service scope's caller does get the file fallback and the removal.
	out = e.do(t, e.alice, "get", map[string]interface{}{"file_path": "service/only.md"})
	mustContain(t, out, "source: filesystem", "service file body")
	out = e.do(t, e.alice, "delete", map[string]interface{}{"file_path": "service/only.md"})
	mustContain(t, out, "file_removed: true")

	// A file-backed document in amy's scope (stored before the rule) keeps
	// its file on update and delete.
	other := filepath.Join(e.kbDir, "amy", "old.md")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	const oldRaw = "# Old\n\nold body\n"
	if err := os.WriteFile(other, []byte(oldRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := kbindex.Build(asP(amy), bagEmbedder{}, oldRaw, kbindex.Options{FilePath: "amy/old.md", Origin: kbmeta.OriginFile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SaveKBDocument(asP(amy), res.Write); err != nil {
		t.Fatal(err)
	}
	out = e.do(t, amy, "update", map[string]interface{}{"file_path": "amy/old.md", "tags": []string{"t"}})
	mustContain(t, out, "file_updated: false", "service scope")
	out = e.do(t, amy, "delete", map[string]interface{}{"file_path": "amy/old.md"})
	mustContain(t, out, "database: true", "file_removed: false", "file was kept")
	if got, _ := os.ReadFile(other); string(got) != oldRaw {
		t.Errorf("a caller of another scope changed a KB file: %q", got)
	}
}
