package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/fsnotify/fsnotify"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/mcp_tools"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// docStorage is a storage with the v17 document store, in memory. It refuses
// calls without a principal (like a scoped store with require_principal on)
// and records the writes. The embedded storage.StorageWithStats is nil: any
// legacy call other than GetDocument (the lookup of pre-v17 chunk rows)
// panics, which proves the watcher does not use the legacy write path.
type docStorage struct {
	storage.StorageWithStats

	mu       sync.Mutex
	docs     map[string]storage.KBDoc
	legacy   map[string]bool // paths with pre-v17 chunk rows
	saves    []storage.KBDocWrite
	deletes  [][]string
	gets     int
	lists    int
	saverPri *principal.Principal
	listErr  error
}

func newDocStorage() *docStorage {
	return &docStorage{docs: map[string]storage.KBDoc{}, legacy: map[string]bool{}}
}

// GetDocument reports the pre-v17 chunk rows of a path.
func (s *docStorage) GetDocument(ctx context.Context, filePath string) (*storage.Document, error) {
	if _, err := needPrincipal(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.legacy[filePath] {
		return &storage.Document{FilePath: filePath}, nil
	}
	return nil, nil
}

func needPrincipal(ctx context.Context) (*principal.Principal, error) {
	p, ok := principal.FromContext(ctx)
	if !ok {
		return nil, storage.ErrNoPrincipal
	}
	return p, nil
}

func (s *docStorage) put(doc storage.KBDoc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docs[doc.FilePath] = doc
}

func (s *docStorage) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.saves)
}

func (s *docStorage) SaveKBDocument(ctx context.Context, w storage.KBDocWrite) (*storage.KBDoc, error) {
	p, err := needPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saverPri = p
	s.saves = append(s.saves, w)
	for _, l := range w.LegacyPaths {
		delete(s.docs, l)
	}
	doc := w.Doc
	if prev, ok := s.docs[doc.FilePath]; ok && doc.DocCreatedAt.IsZero() {
		doc.DocCreatedAt = prev.DocCreatedAt
	}
	s.docs[doc.FilePath] = doc
	return &doc, nil
}

func (s *docStorage) GetKBDocument(ctx context.Context, filePath string, altPaths ...string) (*storage.KBDoc, error) {
	if _, err := needPrincipal(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	for _, p := range append([]string{filePath}, altPaths...) {
		if d, ok := s.docs[p]; ok {
			return &d, nil
		}
	}
	return nil, nil
}

func (s *docStorage) DeleteKBDocument(ctx context.Context, filePath string, altPaths ...string) (bool, error) {
	if _, err := needPrincipal(ctx); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, append([]string{filePath}, altPaths...))
	deleted := false
	for _, p := range append([]string{filePath}, altPaths...) {
		if _, ok := s.docs[p]; ok {
			delete(s.docs, p)
			deleted = true
		}
	}
	return deleted, nil
}

func (s *docStorage) ListKBFileDocuments(ctx context.Context) (map[string]string, error) {
	if _, err := needPrincipal(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists++
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := map[string]string{}
	for p, d := range s.docs {
		if d.Origin == kbmeta.OriginFile {
			out[p] = d.ContentHash
		}
	}
	return out, nil
}

func (s *docStorage) deletedPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, d := range s.deletes {
		out = append(out, d[0])
	}
	sort.Strings(out)
	return out
}

// The rest of the interface is not used by the watcher.
func (s *docStorage) SearchKBDocuments(context.Context, storage.KBSearchQuery) ([]storage.KBSearchHit, error) {
	panic("unused")
}
func (s *docStorage) ListKBDocuments(context.Context, storage.KBListQuery) ([]storage.KBDoc, error) {
	panic("unused")
}

// UpdateKBDocumentMetadata applies the fields the tool tests use, the
// content hash and the audit, like the real store.
func (s *docStorage) UpdateKBDocumentMetadata(ctx context.Context, filePath string, p storage.KBMetadataPatch) (*storage.KBDoc, error) {
	pr, err := needPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.docs[filePath]
	if !ok {
		return nil, nil
	}
	if p.Tags != nil {
		d.Tags = *p.Tags
	}
	if p.Status != nil {
		d.Status = *p.Status
	}
	if p.Title != nil {
		d.Title = *p.Title
	}
	if p.ContentHash != nil {
		d.ContentHash = *p.ContentHash
	}
	d.UpdatedBy = pr.User
	s.docs[filePath] = d
	return &d, nil
}
func (s *docStorage) ResolveKBLinks(context.Context, *storage.KBDoc) ([]storage.KBLinkView, error) {
	return nil, nil
}
func (s *docStorage) KBBacklinks(context.Context, *storage.KBDoc) ([]storage.KBBacklink, error) {
	panic("unused")
}
func (s *docStorage) RelatedKBDocuments(context.Context, *storage.KBDoc, int) ([]storage.KBRelated, error) {
	panic("unused")
}
func (s *docStorage) WantedKBTargets(context.Context, int) ([]storage.KBWanted, error) {
	panic("unused")
}

var _ storage.KBDocumentStore = (*docStorage)(nil)

// newTestWatcher builds a watcher without its goroutines, so tests drive the
// scan and the event handlers directly.
func newTestWatcher(t *testing.T, dir string, st storage.Storage) (*Watcher, context.Context) {
	t.Helper()
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fw.Close() })
	docs, _ := st.(storage.KBDocumentStore)
	w := &Watcher{path: dir, storage: st, docs: docs, embedder: fixedEmbedder{}, watcher: fw, chunkSize: 200, chunkOverlap: 20}
	return w, storage.ServiceContext(context.Background())
}

func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestInitialScanSkipsUnchangedFilesAndIndexesNewAndLegacyOnes(t *testing.T) {
	dir := t.TempDir()
	const same = "# Same\n\nunchanged body\n"
	writeFile(t, dir, "same.md", same)
	writeFile(t, dir, "notes/legacy.md", "# Legacy\n\nonly chunk rows before v17\n")
	writeFile(t, dir, "changed.md", "# Changed\n\nnew text\n")
	writeFile(t, dir, "new.md", "# New\n\nnothing stored for it\n")
	writeFile(t, dir, "virt.md", "# Virt\n\nthe file replaces a virtual document\n")
	st := newDocStorage()
	st.put(storage.KBDoc{FilePath: "same.md", Origin: kbmeta.OriginFile, ContentHash: kbindex.ContentHash(same)})
	st.put(storage.KBDoc{FilePath: "changed.md", Origin: kbmeta.OriginFile, ContentHash: "old",
		Metadata: map[string]interface{}{"owner": "tool", "front_matter_error": "stale"}})
	virtCreated := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	st.put(storage.KBDoc{FilePath: "virt.md", Origin: kbmeta.OriginVirtual, ContentHash: "v",
		DocCreatedAt: virtCreated, Metadata: map[string]interface{}{"author": "me"}})
	st.legacy["notes/legacy"] = true // pre-v17 rows under the extensionless key

	w, ctx := newTestWatcher(t, dir, st)
	w.initialScan(ctx)

	saved := map[string]storage.KBDocWrite{}
	for _, s := range st.saves {
		saved[s.Doc.FilePath] = s
	}
	if got, want := keys(saved), []string{"changed.md", "new.md", "notes/legacy.md", "virt.md"}; !reflect.DeepEqual(got, want) || len(st.saves) != 4 {
		t.Fatalf("saved %d documents (%v); want %v", len(st.saves), got, want)
	}
	if st.lists != 1 {
		t.Errorf("ListKBFileDocuments called %d times; want once per scan", st.lists)
	}
	if st.gets != 4 {
		t.Errorf("GetKBDocument called %d times; want once per file except the unchanged one", st.gets)
	}

	legacy := saved["notes/legacy.md"]
	if legacy.Doc.Origin != kbmeta.OriginFile {
		t.Errorf("origin = %q; want file", legacy.Doc.Origin)
	}
	if !reflect.DeepEqual(legacy.LegacyPaths, []string{"notes/legacy"}) {
		t.Errorf("legacy paths = %v; want the pre-v17 extensionless key", legacy.LegacyPaths)
	}
	if legacy.Doc.Title != "Legacy" || len(legacy.Chunks) == 0 || len(legacy.Chunks) != len(legacy.Embeddings) {
		t.Errorf("legacy document built wrong: title %q, %d chunks, %d embeddings", legacy.Doc.Title, len(legacy.Chunks), len(legacy.Embeddings))
	}
	// Creation dates: only a path storage has nothing for takes the mtime.
	if !legacy.Doc.DocCreatedAt.IsZero() {
		t.Error("a file with legacy chunk rows must keep the stored creation date (zero in the write), not the mtime")
	}
	if saved["new.md"].Doc.DocCreatedAt.IsZero() {
		t.Error("a new document without a front matter date must take the file mtime as doc_created_at")
	}
	virt := saved["virt.md"]
	if !virt.Doc.DocCreatedAt.IsZero() {
		t.Error("a file replacing a virtual document must keep its creation date (zero in the write)")
	}
	if virt.Doc.Origin != kbmeta.OriginFile || virt.Doc.Metadata["author"] != "me" {
		t.Errorf("virtual document replaced as origin %q metadata %v; want file with the caller metadata", virt.Doc.Origin, virt.Doc.Metadata)
	}
	if got := st.docs["virt.md"].DocCreatedAt; !got.Equal(virtCreated) {
		t.Errorf("virt.md doc_created_at = %v after the scan; want the virtual document's", got)
	}

	changed := saved["changed.md"]
	if !changed.Doc.DocCreatedAt.IsZero() {
		t.Error("an existing document must keep its stored doc_created_at (zero in the write)")
	}
	if changed.Doc.Metadata["owner"] != "tool" {
		t.Errorf("tool metadata lost on re-index: %v", changed.Doc.Metadata)
	}
	if _, ok := changed.Doc.Metadata["front_matter_error"]; ok {
		t.Error("a stale front_matter_error was carried over")
	}
}

func keys(m map[string]storage.KBDocWrite) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestSingleEventSkipsByContentHash(t *testing.T) {
	dir := t.TempDir()
	const raw = "---\ntags: [a]\n---\n# Note\n\nbody\n"
	full := writeFile(t, dir, "note.md", raw)
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)

	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("first event: outcome %v; want indexed", got)
	}
	if got := w.processFile(ctx, full, nil); got != outcomeUnchanged {
		t.Fatalf("same content: outcome %v; want unchanged", got)
	}
	writeFile(t, dir, "note.md", raw+"more\n")
	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("changed content: outcome %v; want indexed", got)
	}
	if st.saveCount() != 2 {
		t.Fatalf("saved %d times; want 2", st.saveCount())
	}
	if got := st.saves[0].Doc.Tags; !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("front matter tags = %v; want [a]", got)
	}
}

func TestAVirtualDocumentWithTheSamePathIsReplacedByTheFile(t *testing.T) {
	dir := t.TempDir()
	const raw = "# Note\n\nbody\n"
	full := writeFile(t, dir, "note.md", raw)
	st := newDocStorage()
	st.put(storage.KBDoc{FilePath: "note.md", Origin: kbmeta.OriginVirtual, ContentHash: kbindex.ContentHash(raw)})
	w, ctx := newTestWatcher(t, dir, st)

	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("outcome %v; want indexed as a file document", got)
	}
}

// countingEmbedder counts the embedding calls.
type countingEmbedder struct {
	fixedEmbedder
	mu    sync.Mutex
	calls int
}

func (e *countingEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	return e.fixedEmbedder.EmbedQuery(ctx, text)
}

func (e *countingEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	e.mu.Lock()
	e.calls += len(texts)
	e.mu.Unlock()
	return e.fixedEmbedder.EmbedDocuments(ctx, texts)
}

func (e *countingEmbedder) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type toolHandler = func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)

// kbToolHandlers returns the registered kb_* tool handlers of a tool manager
// over st with the KB directory dir: the real tool path.
func kbToolHandlers(t *testing.T, st storage.StorageWithStats, emb embedder.Embedder, dir string) map[string]toolHandler {
	t.Helper()
	tm := mcp_tools.NewToolManager(st, emb, dir)
	out := map[string]toolHandler{}
	if err := tm.RegisterKBToolsWith(func(name string, _ *protocol.Tool, h toolHandler) error {
		out[name] = h
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func callTool(t *testing.T, h toolHandler, ctx context.Context, args map[string]interface{}) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := h(ctx, &protocol.CallToolRequest{RawArguments: raw})
	if err != nil {
		t.Fatalf("tool call %v: %v", args, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*protocol.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// A metadata tool on a file-backed document rewrites the file's front matter
// and stores the new file's hash in the same update, through the real tool
// handlers: the watcher pass that follows the write re-embeds nothing.
func TestSelfWritesOfToolsAreIdempotent(t *testing.T) {
	dir := t.TempDir()
	full := writeFile(t, dir, "doc.md", "---\nowner: ops # kept\nreview: someday\n---\n# Doc\n\nbody\n")
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)
	emb := &countingEmbedder{}
	w.embedder = emb
	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("outcome %v; want indexed", got)
	}
	tools := kbToolHandlers(t, st, emb, dir)

	out := callTool(t, tools["kb_update_document_metadata"], ctx, map[string]interface{}{"file_path": "doc", "tags": []string{"Ops"}})
	if !strings.Contains(out, "file_updated: true") {
		t.Fatalf("the tool did not rewrite the file:\n%s", out)
	}
	callTool(t, tools["kb_mark_outdated"], ctx, map[string]interface{}{"file_path": "doc.md"})
	raw, _ := os.ReadFile(full)
	if p := kbmeta.Parse(string(raw)); !reflect.DeepEqual(p.Tags, []string{"ops"}) || p.Status != kbmeta.StatusOutdated {
		t.Fatalf("front matter not rewritten:\n%s", raw)
	}
	if !strings.Contains(string(raw), "owner: ops # kept") || !strings.Contains(string(raw), "review: someday") {
		t.Errorf("an untouched key or its comment was re-rendered:\n%s", raw)
	}
	if got := st.docs["doc.md"].ContentHash; got != kbindex.ContentHash(string(raw)) {
		t.Fatalf("stored hash %q is not the hash of the written file", got)
	}

	saves, embeds := st.saveCount(), emb.count()
	if got := w.processFile(ctx, full, nil); got != outcomeUnchanged {
		t.Fatalf("event after the tool's write: outcome %v; want unchanged", got)
	}
	known, _ := st.ListKBFileDocuments(ctx)
	if got := w.processFile(ctx, full, known); got != outcomeUnchanged {
		t.Fatalf("scan after the tool's write: outcome %v; want unchanged", got)
	}
	if st.saveCount() != saves || emb.count() != embeds {
		t.Fatalf("the watcher re-indexed a file the tool had just written (%d saves, %d embeddings)", st.saveCount()-saves, emb.count()-embeds)
	}
}

// kb_add_document's tags argument is written into the file's front matter,
// so the database and the file agree and the watcher keeps the tags.
func TestAddDocumentTagsAreWrittenToTheFile(t *testing.T) {
	dir := t.TempDir()
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)
	tools := kbToolHandlers(t, st, fixedEmbedder{}, dir)

	callTool(t, tools["kb_add_document"], ctx, map[string]interface{}{"file_path": "tagged",
		"content": "---\ntags: [a]\nowner: ops\n---\n# T\n\nbody\n", "tags": []string{"Override", "x/y"}})
	full := filepath.Join(dir, "tagged.md")
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"override", "x/y"}
	if p := kbmeta.Parse(string(raw)); !reflect.DeepEqual(p.Tags, want) || p.Extra["owner"] != "ops" {
		t.Fatalf("tags not written to the file:\n%s", raw)
	}
	if got := st.docs["tagged.md"]; got.ContentHash != kbindex.ContentHash(string(raw)) || !reflect.DeepEqual(got.Tags, want) {
		t.Fatalf("stored hash/tags do not match the file: %q %v", got.ContentHash, got.Tags)
	}
	saves := st.saveCount()
	if got := w.processFile(ctx, full, nil); got != outcomeUnchanged {
		t.Fatalf("watcher after kb_add_document: outcome %v; want unchanged", got)
	}
	if st.saveCount() != saves || !reflect.DeepEqual(st.docs["tagged.md"].Tags, want) {
		t.Fatal("the watcher re-indexed the file or reverted the tags")
	}
}

// A file that becomes empty invalidates its document; an empty file at the
// path of a virtual document leaves the virtual document alone.
func TestAnEmptiedFileInvalidatesItsDocument(t *testing.T) {
	dir := t.TempDir()
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)
	full := writeFile(t, dir, "note.md", "# Note\n\nbody\n")
	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("outcome %v; want indexed", got)
	}
	writeFile(t, dir, "note.md", " \n\t\n")
	if got := w.processFile(ctx, full, nil); got != outcomeRemoved {
		t.Fatalf("emptied file: outcome %v; want removed", got)
	}
	if _, ok := st.docs["note.md"]; ok {
		t.Fatal("the document of an emptied file is still stored")
	}
	if want := [][]string{{"note.md", "note"}}; !reflect.DeepEqual(st.deletes, want) {
		t.Fatalf("deletes = %v; want %v", st.deletes, want)
	}

	// Initial scan: an emptied file document is invalidated too.
	writeFile(t, dir, "scan.md", "")
	st.put(storage.KBDoc{FilePath: "scan.md", Origin: kbmeta.OriginFile, ContentHash: "h"})
	st.put(storage.KBDoc{FilePath: "virt.md", Origin: kbmeta.OriginVirtual, ContentHash: "h"})
	writeFile(t, dir, "virt.md", "")
	writeFile(t, dir, "other.md", "# Other\n\nbody\n")
	w.initialScan(ctx)
	if _, ok := st.docs["scan.md"]; ok {
		t.Error("the initial scan kept the document of an emptied file")
	}
	if _, ok := st.docs["virt.md"]; !ok {
		t.Error("an empty file removed the virtual document at its path")
	}
	if got := w.processFile(ctx, filepath.Join(dir, "virt.md"), nil); got != outcomeSkipped {
		t.Errorf("empty file at a virtual document's path: outcome %v; want skipped", got)
	}
	if _, ok := st.docs["virt.md"]; !ok {
		t.Error("an empty file event removed the virtual document at its path")
	}
}

// An atomic-save editor removes (or renames away) the file and writes it
// back within the debounce window: the document must survive and the new
// content be indexed. A file still missing after the window is removed.
func TestAnAtomicSaveDoesNotDeleteTheDocument(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "note.md", "# Note\n\nfirst\n")
	st := newDocStorage()
	w, err := StartWatcher(context.Background(), dir, st, fixedEmbedder{}, 200, 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	waitFor(t, "the initial scan", func() bool { return st.saveCount() == 1 })

	full := filepath.Join(dir, "note.md")
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the Remove event is read, the file is still missing
	writeFile(t, dir, "note.md", "# Note\n\nsecond\n")
	waitFor(t, "the re-index of the saved file", func() bool { return st.saveCount() == 2 })
	time.Sleep(quietWindow + 600*time.Millisecond)
	if got := st.deletedPaths(); len(got) != 0 {
		t.Fatalf("deleted %v during an atomic save", got)
	}
	st.mu.Lock()
	doc, ok := st.docs["note.md"]
	st.mu.Unlock()
	if !ok || !strings.Contains(doc.Content, "second") {
		t.Fatalf("document after the atomic save: %v %q", ok, doc.Content)
	}

	// A rename away with no file coming back removes the document.
	if err := os.Rename(full, filepath.Join(dir, "note.txt")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the removal", func() bool { return len(st.deletedPaths()) == 1 })
}

// The debounce settle on its own: a removed file that is back by the end of
// the window is reprocessed, one still missing is removed.
func TestFlushReprocessesAFileThatCameBack(t *testing.T) {
	dir := t.TempDir()
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)
	back := writeFile(t, dir, "back.md", "# Back\n\nbody\n")
	gone := filepath.Join(dir, "gone.md")
	st.put(storage.KBDoc{FilePath: "gone.md", Origin: kbmeta.OriginFile})

	t0 := time.Now()
	pending := map[string]time.Time{back: t0, gone: t0}
	w.flush(ctx, pending, t0.Add(quietWindow/2))
	if len(pending) != 2 || st.saveCount() != 0 || len(st.deletes) != 0 {
		t.Fatal("files were settled inside the quiet window")
	}
	w.flush(ctx, pending, t0.Add(2*quietWindow))
	if len(pending) != 0 {
		t.Fatalf("pending after the window: %v", pending)
	}
	if st.saveCount() != 1 || st.saves[0].Doc.FilePath != "back.md" {
		t.Errorf("the file that came back was not reprocessed: %d saves", st.saveCount())
	}
	if got := st.deletedPaths(); !reflect.DeepEqual(got, []string{"gone.md"}) {
		t.Errorf("deleted %v; want [gone.md]", got)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestFileRules(t *testing.T) {
	dir := t.TempDir()
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)

	empty := writeFile(t, dir, "empty.md", "  \n\t\n")
	if got := w.processFile(ctx, empty, nil); got != outcomeSkipped {
		t.Errorf("empty file: outcome %v; want skipped", got)
	}
	big := writeFile(t, dir, "big.md", string(make([]byte, maxFileSize+1)))
	if got := w.processFile(ctx, big, nil); got != outcomeSkipped {
		t.Errorf("large file: outcome %v; want skipped", got)
	}
	fmOnly := writeFile(t, dir, "meta.md", "---\ntitle: Only metadata\ntags: [x/y]\n---\n")
	if got := w.processFile(ctx, fmOnly, nil); got != outcomeIndexed {
		t.Fatalf("front matter only: outcome %v; want indexed", got)
	}
	if st.saveCount() != 1 {
		t.Fatalf("saved %d documents; want only the front matter one", st.saveCount())
	}
	s := st.saves[0]
	if len(s.Chunks) != 0 || s.Doc.ChunkCount != 0 || s.Doc.Title != "Only metadata" {
		t.Errorf("front matter only document: %d chunks, title %q; want no chunks and the title", len(s.Chunks), s.Doc.Title)
	}
	if !reflect.DeepEqual(s.TagIndex, []string{"x", "x/y"}) {
		t.Errorf("tag index = %v", s.TagIndex)
	}
}

func TestRemoveDeletesTheDocumentAndItsLegacyKey(t *testing.T) {
	dir := t.TempDir()
	st := newDocStorage()
	st.put(storage.KBDoc{FilePath: "notes/x.md", Origin: kbmeta.OriginFile})
	w, ctx := newTestWatcher(t, dir, st)

	w.removeFile(ctx, filepath.Join(dir, "notes", "x.md"))
	if want := [][]string{{"notes/x.md", "notes/x"}}; !reflect.DeepEqual(st.deletes, want) {
		t.Fatalf("deletes = %v; want %v", st.deletes, want)
	}
	if _, ok := st.docs["notes/x.md"]; ok {
		t.Fatal("document still stored")
	}
}

func TestReconciliationDeletesMissingFileDocumentsOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "kept.md", "# Kept\n\nbody\n")
	st := newDocStorage()
	st.put(storage.KBDoc{FilePath: "kept.md", Origin: kbmeta.OriginFile, ContentHash: kbindex.ContentHash("# Kept\n\nbody\n")})
	st.put(storage.KBDoc{FilePath: "gone.md", Origin: kbmeta.OriginFile, ContentHash: "h"})
	st.put(storage.KBDoc{FilePath: "sub/gone-too.md", Origin: kbmeta.OriginFile, ContentHash: "h"})
	st.put(storage.KBDoc{FilePath: "virtual.md", Origin: kbmeta.OriginVirtual, ContentHash: "h"})
	st.put(storage.KBDoc{FilePath: "../outside.md", Origin: kbmeta.OriginFile, ContentHash: "h"})
	st.put(storage.KBDoc{FilePath: "/abs/path.md", Origin: kbmeta.OriginFile, ContentHash: "h"})

	w, ctx := newTestWatcher(t, dir, st)
	w.initialScan(ctx)

	if got, want := st.deletedPaths(), []string{"gone.md", "sub/gone-too.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("deleted %v; want %v", got, want)
	}
	for _, p := range []string{"kept.md", "virtual.md", "../outside.md", "/abs/path.md"} {
		if _, ok := st.docs[p]; !ok {
			t.Errorf("%s was deleted", p)
		}
	}
	if st.saveCount() != 0 {
		t.Errorf("saved %d documents; the only file is unchanged", st.saveCount())
	}
}

func TestReconciliationIsSkippedWhenTheKBLooksUnmounted(t *testing.T) {
	stored := func() *docStorage {
		st := newDocStorage()
		st.put(storage.KBDoc{FilePath: "gone.md", Origin: kbmeta.OriginFile, ContentHash: "h"})
		return st
	}

	t.Run("no .md files", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "readme.txt", "not markdown")
		st := stored()
		w, ctx := newTestWatcher(t, dir, st)
		w.initialScan(ctx)
		if len(st.deletes) != 0 {
			t.Fatalf("deleted %v from an empty KB directory", st.deletedPaths())
		}
	})

	t.Run("missing directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "unmounted")
		st := stored()
		w, ctx := newTestWatcher(t, dir, st)
		w.initialScan(ctx)
		if len(st.deletes) != 0 {
			t.Fatalf("deleted %v while the KB directory is missing", st.deletedPaths())
		}
	})

	t.Run("unreadable root", func(t *testing.T) {
		dir := t.TempDir()
		st := stored()
		w, ctx := newTestWatcher(t, dir, st)
		w.reconcile(ctx, map[string]string{"gone.md": "h"}, 3, os.ErrPermission)
		if len(st.deletes) != 0 {
			t.Fatalf("deleted %v while the KB root was unreadable", st.deletedPaths())
		}
	})

	t.Run("list failed", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "other.md", "# Other\n\nbody\n")
		st := stored()
		st.listErr = os.ErrDeadlineExceeded
		w, ctx := newTestWatcher(t, dir, st)
		w.initialScan(ctx)
		if len(st.deletes) != 0 {
			t.Fatalf("deleted %v without a document list", st.deletedPaths())
		}
		if st.saveCount() != 1 {
			t.Fatalf("saved %d; the file must still be indexed (per-file lookup)", st.saveCount())
		}
	})
}

func TestTheWatcherWritesDocumentsAsTheServicePrincipal(t *testing.T) {
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(true)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })

	dir := t.TempDir()
	writeFile(t, dir, "note.md", "# a note\n\nwith content\n")
	st := newDocStorage()
	w, err := StartWatcher(context.Background(), dir, st, fixedEmbedder{}, 200, 20)
	if err != nil {
		t.Fatalf("StartWatcher: %v", err)
	}
	t.Cleanup(w.Stop)

	var p *principal.Principal
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		st.mu.Lock()
		p = st.saverPri
		st.mu.Unlock()
		if p != nil {
			break
		}
	}
	if p == nil {
		t.Fatal("the initial scan never saved the document")
	}
	if !p.IsService {
		t.Errorf("the watcher wrote as %s, want the service principal", p)
	}

	// A later event goes through the same principal: deletion of the file.
	if err := os.Remove(filepath.Join(dir, "note.md")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if len(st.deletedPaths()) > 0 {
			break
		}
	}
	if got := st.deletedPaths(); !reflect.DeepEqual(got, []string{"note.md"}) {
		t.Fatalf("deleted %v after removing the file; want [note.md]", got)
	}
}

// failingDocStorage fails every document store call with an error that
// embeds ids, as a real storage error can.
type failingDocStorage struct{ *docStorage }

var errWithIDs = errors.New("query failed for org:secret_org in mem_scope:secret_scope on kb_doc:secret_row")

func (failingDocStorage) SaveKBDocument(context.Context, storage.KBDocWrite) (*storage.KBDoc, error) {
	return nil, errWithIDs
}
func (failingDocStorage) GetKBDocument(context.Context, string, ...string) (*storage.KBDoc, error) {
	return nil, errWithIDs
}
func (failingDocStorage) DeleteKBDocument(context.Context, string, ...string) (bool, error) {
	return false, errWithIDs
}
func (failingDocStorage) ListKBFileDocuments(context.Context) (map[string]string, error) {
	return nil, errWithIDs
}
func (failingDocStorage) UpdateKBDocumentMetadata(context.Context, string, storage.KBMetadataPatch) (*storage.KBDoc, error) {
	return nil, errWithIDs
}

// Storage errors never reach the watcher logs or the tool errors: they can
// carry record, org or scope ids. Fixed codes do.
func TestStorageErrorsAreNotLoggedOrReturned(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dir := t.TempDir()
	st := failingDocStorage{newDocStorage()}
	w, ctx := newTestWatcher(t, dir, st)
	full := writeFile(t, dir, "note.md", "# Note\n\nbody\n")
	w.initialScan(ctx)
	w.processFile(ctx, full, nil)
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	w.removeFile(ctx, full)
	writeFile(t, dir, "empty.md", "")
	w.processFile(ctx, filepath.Join(dir, "empty.md"), nil)

	tools := kbToolHandlers(t, st, fixedEmbedder{}, dir)
	for name, args := range map[string]map[string]interface{}{
		"kb_add_document":             {"file_path": "x.md", "content": "# X\n\nbody\n"},
		"kb_get_document":             {"file_path": "x.md"},
		"kb_delete_document":          {"file_path": "x.md"},
		"kb_update_document_metadata": {"file_path": "x.md", "tags": []string{"a"}},
	} {
		raw, _ := json.Marshal(args)
		_, err := tools[name](ctx, &protocol.CallToolRequest{RawArguments: raw})
		if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "storage error (code=kb_") {
			t.Errorf("%s: error %v; want a storage error with a code and no ids", name, err)
		}
	}

	logs := buf.String()
	if strings.Contains(logs, "secret") {
		t.Fatalf("a storage error reached the logs:\n%s", logs)
	}
	for _, code := range []string{"code=kb_list_failed", "code=kb_get_failed", "code=kb_save_failed", "code=kb_delete_failed"} {
		if !strings.Contains(logs, code) {
			t.Errorf("logs lack %s:\n%s", code, logs)
		}
	}
}
