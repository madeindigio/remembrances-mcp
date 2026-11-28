package kb

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// docStorage is a storage with the v17 document store, in memory. It refuses
// calls without a principal (like a scoped store with require_principal on)
// and records the writes. The embedded storage.Storage is nil: any legacy
// call panics, which proves the watcher does not use the legacy path.
type docStorage struct {
	storage.Storage

	mu       sync.Mutex
	docs     map[string]storage.KBDoc
	saves    []storage.KBDocWrite
	deletes  [][]string
	gets     int
	lists    int
	saverPri *principal.Principal
	listErr  error
}

func newDocStorage() *docStorage {
	return &docStorage{docs: map[string]storage.KBDoc{}}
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
func (s *docStorage) UpdateKBDocumentMetadata(context.Context, string, storage.KBMetadataPatch) (*storage.KBDoc, error) {
	panic("unused")
}
func (s *docStorage) ResolveKBLinks(context.Context, *storage.KBDoc) ([]storage.KBLinkView, error) {
	panic("unused")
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

	st := newDocStorage()
	st.put(storage.KBDoc{FilePath: "same.md", Origin: kbmeta.OriginFile, ContentHash: kbindex.ContentHash(same)})
	st.put(storage.KBDoc{FilePath: "changed.md", Origin: kbmeta.OriginFile, ContentHash: "old",
		Metadata: map[string]interface{}{"owner": "tool", "front_matter_error": "stale"}})

	w, ctx := newTestWatcher(t, dir, st)
	w.initialScan(ctx)

	saved := map[string]storage.KBDocWrite{}
	for _, s := range st.saves {
		saved[s.Doc.FilePath] = s
	}
	if len(st.saves) != 2 || saved["notes/legacy.md"].Doc.FilePath == "" || saved["changed.md"].Doc.FilePath == "" {
		t.Fatalf("saved %d documents (%v); want notes/legacy.md and changed.md only", len(st.saves), keys(saved))
	}
	if st.lists != 1 {
		t.Errorf("ListKBFileDocuments called %d times; want once per scan", st.lists)
	}
	if st.gets != 1 {
		t.Errorf("GetKBDocument called %d times; want once, for the changed file only", st.gets)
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
	if legacy.Doc.DocCreatedAt.IsZero() {
		t.Error("a new document without a front matter date must take the file mtime as doc_created_at")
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

// A tool that updates the metadata of a file-backed document rewrites the
// file's front matter and stores the new hash; the watcher event that follows
// must not re-index it.
func TestSelfWritesOfToolsAreIdempotent(t *testing.T) {
	dir := t.TempDir()
	full := writeFile(t, dir, "doc.md", "# Doc\n\nbody\n")
	st := newDocStorage()
	w, ctx := newTestWatcher(t, dir, st)
	if got := w.processFile(ctx, full, nil); got != outcomeIndexed {
		t.Fatalf("outcome %v; want indexed", got)
	}

	// The tool: rewrite the front matter, store the document with the new
	// raw text's hash.
	raw, _ := os.ReadFile(full)
	rewritten := kbmeta.SetFrontMatter(string(raw), kbmeta.FrontMatterFields{Tags: []string{"ops"}, Status: kbmeta.StatusOutdated})
	if rewritten == string(raw) {
		t.Fatal("SetFrontMatter changed nothing")
	}
	writeFile(t, dir, "doc.md", rewritten)
	res, err := kbindex.Build(ctx, fixedEmbedder{}, rewritten, kbindex.Options{FilePath: "doc.md", Origin: kbmeta.OriginFile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveKBDocument(ctx, res.Write); err != nil {
		t.Fatal(err)
	}
	before := st.saveCount()

	if got := w.processFile(ctx, full, nil); got != outcomeUnchanged {
		t.Fatalf("event after the tool's write: outcome %v; want unchanged", got)
	}
	known, _ := st.ListKBFileDocuments(ctx)
	if got := w.processFile(ctx, full, known); got != outcomeUnchanged {
		t.Fatalf("scan after the tool's write: outcome %v; want unchanged", got)
	}
	if st.saveCount() != before {
		t.Fatal("the watcher re-indexed a file the tool had just written")
	}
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
