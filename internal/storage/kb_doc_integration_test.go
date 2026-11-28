//go:build integration

package storage

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// Integration tests of the v17 document store (KBDocumentStore), against the
// real engine: embedded by default, remote with SURREALDB_URL set.

// kbEmb builds an embedding with the given weights at the given positions.
func kbEmb(weights map[int]float32) []float32 {
	out := make([]float32, EmbeddingDimension())
	for i, w := range weights {
		out[i] = w
	}
	return out
}

func kbDay(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func kbTimePtr(t time.Time) *time.Time { return &t }

type kbFixtureDoc struct {
	path       string
	tags       []string
	aliases    []string
	links      []KBLink
	status     string
	validUntil *time.Time
	reviewBy   *time.Time
	created    time.Time
	updated    time.Time
	origin     string
	chunks     []string
	embs       [][]float32
	legacy     []string
	title      string
}

func kbSave(t *testing.T, st *SurrealDBStorage, ctx context.Context, f kbFixtureDoc) *KBDoc {
	t.Helper()
	if f.chunks == nil {
		f.chunks = []string{"body of " + f.path}
	}
	if f.embs == nil {
		f.embs = [][]float32{vec(1)}
	}
	slugs := kbFallbackSlugs(f.path, f.aliases)
	w := KBDocWrite{
		Doc: KBDoc{
			FilePath:     f.path,
			Slug:         slugs[0],
			Slugs:        slugs,
			Title:        f.title,
			Tags:         f.tags,
			Aliases:      f.aliases,
			Status:       f.status,
			ValidUntil:   f.validUntil,
			ReviewBy:     f.reviewBy,
			DocCreatedAt: f.created,
			DocUpdatedAt: f.updated,
			Origin:       f.origin,
			Content:      strings.Join(f.chunks, "\n\n"),
			ContentHash:  "hash-" + f.path,
			Links:        f.links,
			Metadata:     map[string]interface{}{"source": "test"},
			FrontMatter:  map[string]interface{}{"custom": "value"},
		},
		Chunks:      f.chunks,
		Embeddings:  f.embs,
		LegacyPaths: f.legacy,
	}
	doc, err := st.SaveKBDocument(ctx, w)
	if err != nil {
		t.Fatalf("SaveKBDocument(%s): %v", f.path, err)
	}
	return doc
}

func kbLiveChunkIDs(t *testing.T, st *SurrealDBStorage, path string) []string {
	t.Helper()
	res, err := st.query(context.Background(),
		"SELECT id, chunk_index FROM knowledge_base WHERE (source_file = $p OR file_path = $p) AND valid_to = NONE ORDER BY chunk_index ASC",
		map[string]interface{}{"p": path})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range (*res)[0].Result {
		id, _ := RecordIDString(row["id"])
		ids = append(ids, id)
	}
	return ids
}

func kbHitPaths(hits []KBSearchHit) []string {
	out := []string{}
	for _, h := range hits {
		out = append(out, h.FilePath)
	}
	return out
}

func kbSorted(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func TestKBDocSaveGetRoundTripAndInPlaceUpdate(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	links := []KBLink{{TargetRaw: "Other Doc", TargetSlug: "other-doc", Heading: "Part", Label: "see", Position: 4}}
	reviewBy := kbDay("2030-01-01")
	saved := kbSave(t, tn.st, alice, kbFixtureDoc{
		path: "notes/first.md", tags: []string{"proj/alpha", "x"}, aliases: []string{"First One"}, links: links,
		title: "First", reviewBy: &reviewBy, origin: "file",
		chunks: []string{"chunk zero", "chunk one"}, embs: [][]float32{vec(1), vec(2)},
		updated: kbDay("2026-01-10"),
	})
	if saved.FilePath != "notes/first.md" || saved.Slug != "notes/first" || saved.Title != "First" {
		t.Fatalf("unexpected stored doc: %+v", saved)
	}
	if !reflect.DeepEqual(saved.Slugs, []string{"notes/first", "first", "first-one"}) {
		t.Errorf("slugs = %v", saved.Slugs)
	}
	if !reflect.DeepEqual(saved.Tags, []string{"proj/alpha", "x"}) || !reflect.DeepEqual(saved.Links, links) {
		t.Errorf("tags/links = %v / %+v", saved.Tags, saved.Links)
	}
	if saved.Status != "active" || saved.Origin != "file" || saved.ChunkCount != 2 || saved.Content != "chunk zero\n\nchunk one" {
		t.Errorf("status/origin/chunks/content = %q %q %d %q", saved.Status, saved.Origin, saved.ChunkCount, saved.Content)
	}
	if saved.ReviewBy == nil || !saved.ReviewBy.Equal(reviewBy) {
		t.Errorf("review_by = %v", saved.ReviewBy)
	}
	if !saved.DocUpdatedAt.Equal(kbDay("2026-01-10")) {
		t.Errorf("doc_updated_at = %v", saved.DocUpdatedAt)
	}
	if saved.DocCreatedAt.IsZero() || time.Since(saved.DocCreatedAt) > time.Minute {
		t.Errorf("doc_created_at should default to now, got %v", saved.DocCreatedAt)
	}
	if saved.CreatedBy != "app_user:alice" || saved.UpdatedBy != "app_user:alice" {
		t.Errorf("created_by/updated_by = %q / %q", saved.CreatedBy, saved.UpdatedBy)
	}
	if saved.FrontMatter["custom"] != "value" || saved.Metadata["source"] != "test" {
		t.Errorf("front_matter/metadata = %v / %v", saved.FrontMatter, saved.Metadata)
	}
	if ids := kbLiveChunkIDs(t, tn.st, "notes/first.md"); len(ids) != 2 {
		t.Fatalf("expected 2 live chunks, got %d", len(ids))
	}

	got, err := tn.st.GetKBDocument(alice, "notes/first.md")
	if err != nil || got == nil {
		t.Fatalf("GetKBDocument: %v %v", got, err)
	}
	if !got.DocCreatedAt.Equal(saved.DocCreatedAt) {
		t.Errorf("get differs from save: %v vs %v", got.DocCreatedAt, saved.DocCreatedAt)
	}

	// A second user of the same scope re-saves with no created date: the
	// date and the creator of the first version are kept, updated_by moves.
	time.Sleep(10 * time.Millisecond)
	coworker := as(&principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a1"})
	again := kbSave(t, tn.st, coworker, kbFixtureDoc{
		path: "notes/first.md", tags: []string{"y"}, chunks: []string{"only chunk"}, embs: [][]float32{vec(3)},
	})
	if !again.DocCreatedAt.Equal(saved.DocCreatedAt) {
		t.Errorf("doc_created_at not kept: %v vs %v", again.DocCreatedAt, saved.DocCreatedAt)
	}
	if again.CreatedBy != "app_user:alice" || again.UpdatedBy != "app_user:amy" {
		t.Errorf("created_by/updated_by after re-save = %q / %q", again.CreatedBy, again.UpdatedBy)
	}
	if !again.DocUpdatedAt.After(saved.DocUpdatedAt) {
		t.Errorf("doc_updated_at should default to now on re-save, got %v", again.DocUpdatedAt)
	}
	if ids := kbLiveChunkIDs(t, tn.st, "notes/first.md"); len(ids) != 1 {
		t.Errorf("expected 1 live chunk after re-save, got %d", len(ids))
	}
	list, err := tn.st.ListKBDocuments(alice, KBListQuery{IncludeOutdated: true})
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one live kb_doc row, got %d (%v)", len(list), err)
	}

	// An explicit created date wins.
	explicit := kbSave(t, tn.st, alice, kbFixtureDoc{path: "notes/first.md", created: kbDay("2020-02-02")})
	if !explicit.DocCreatedAt.Equal(kbDay("2020-02-02")) {
		t.Errorf("explicit doc_created_at = %v", explicit.DocCreatedAt)
	}

	if none, err := tn.st.GetKBDocument(alice, "notes/absent.md"); err != nil || none != nil {
		t.Errorf("absent doc: %v %v", none, err)
	}
}

func TestKBDocLegacyPathsAreInvalidated(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)

	if err := tn.st.SaveDocumentChunks(alice, "notes/x", []string{"old a", "old b"}, [][]float32{vec(1), vec(1)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.SaveDocument(alice, "notes/x.md", "single row", vec(1), nil); err != nil {
		t.Fatal(err)
	}
	legacyHits, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: vec(1), GroupByDocument: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := kbSorted(kbHitPaths(legacyHits)); !reflect.DeepEqual(got, []string{"notes/x", "notes/x.md"}) {
		t.Fatalf("legacy hits = %v", got)
	}
	for _, h := range legacyHits {
		if !h.Legacy {
			t.Errorf("legacy hit not flagged: %+v", h)
		}
	}

	time.Sleep(10 * time.Millisecond)
	doc := kbSave(t, tn.st, alice, kbFixtureDoc{path: "notes/x.md", legacy: []string{"notes/x"}})
	// The legacy chunk time stands in for the creation date.
	if time.Since(doc.DocCreatedAt) < 10*time.Millisecond {
		t.Errorf("doc_created_at should come from the legacy rows, got %v", doc.DocCreatedAt)
	}
	if ids := kbLiveChunkIDs(t, tn.st, "notes/x"); len(ids) != 0 {
		t.Errorf("legacy chunks still live: %d", len(ids))
	}
	hits, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: vec(1), GroupByDocument: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].FilePath != "notes/x.md" || hits[0].Legacy {
		t.Fatalf("after save: %+v", hits)
	}
	if got, err := tn.st.GetKBDocument(alice, "notes/x", "notes/x.md"); err != nil || got == nil || got.FilePath != "notes/x.md" {
		t.Errorf("alt path lookup: %v %v", got, err)
	}
}

// kbSearchFixture stores the documents the search tests share. The query
// vector is position 0; similarity falls with the weight of position i.
func kbSearchFixture(t *testing.T) (*tenants, context.Context, []float32) {
	tn := newTenants(t)
	alice := as(tn.alice)
	past := kbDay("2020-01-01")
	emb := func(i int, w float32) []float32 { return kbEmb(map[int]float32{0: 1, i: w}) }

	kbSave(t, tn.st, alice, kbFixtureDoc{path: "a.md", tags: []string{"proj/alpha", "x"}, updated: kbDay("2026-01-10"), created: kbDay("2025-01-01"),
		chunks: []string{"a0", "a1"}, embs: [][]float32{emb(1, 0.1), emb(2, 0.5)}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "b.md", tags: []string{"proj/beta"}, updated: kbDay("2026-03-01"), created: kbDay("2025-06-01"),
		embs: [][]float32{emb(3, 0.2)}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "sub/c.md", tags: []string{"x"}, status: "outdated", updated: kbDay("2026-05-01"), created: kbDay("2024-01-01"),
		embs: [][]float32{emb(4, 0.3)}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "d.md", validUntil: &past, updated: kbDay("2026-02-01"),
		embs: [][]float32{emb(5, 0.4)}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "e.md", reviewBy: &past, updated: kbDay("2026-04-01"), created: kbDay("2026-04-01"),
		embs: [][]float32{emb(6, 0.6)}})
	if err := tn.st.SaveDocumentChunks(alice, "legacy.md", []string{"legacy"}, [][]float32{emb(7, 0.7)}, nil); err != nil {
		t.Fatal(err)
	}
	return tn, alice, vec(0)
}

func TestKBDocSearchFiltersAndFlags(t *testing.T) {
	tn, alice, q := kbSearchFixture(t)
	search := func(q2 KBSearchQuery) []KBSearchHit {
		t.Helper()
		q2.Embedding = q
		q2.GroupByDocument = true
		hits, err := tn.st.SearchKBDocuments(alice, q2)
		if err != nil {
			t.Fatalf("search %+v: %v", q2, err)
		}
		return hits
	}

	def := search(KBSearchQuery{})
	if got := kbHitPaths(def); !reflect.DeepEqual(got, []string{"a.md", "b.md", "e.md", "legacy.md"}) {
		t.Errorf("default search = %v", got)
	}
	for _, h := range def {
		switch h.FilePath {
		case "e.md":
			if !h.Stale || h.Outdated {
				t.Errorf("e.md should be stale, not outdated: %+v", h)
			}
		case "legacy.md":
			if !h.Legacy {
				t.Errorf("legacy.md not flagged legacy")
			}
		case "a.md":
			if h.ChunkIndex != 0 || h.Origin != "virtual" || !reflect.DeepEqual(h.Tags, []string{"proj/alpha", "x"}) || h.DocUpdatedAt == nil {
				t.Errorf("a.md hit = %+v", h)
			}
		}
	}

	all := search(KBSearchQuery{IncludeOutdated: true})
	if got := kbHitPaths(all); !reflect.DeepEqual(got, []string{"a.md", "b.md", "sub/c.md", "d.md", "e.md", "legacy.md"}) {
		t.Errorf("include outdated = %v", got)
	}
	for _, h := range all {
		if (h.FilePath == "sub/c.md" || h.FilePath == "d.md") != h.Outdated {
			t.Errorf("outdated flag wrong on %s: %v", h.FilePath, h.Outdated)
		}
		if h.FilePath == "sub/c.md" && h.Status != "outdated" {
			t.Errorf("c status = %q", h.Status)
		}
	}

	cases := []struct {
		name string
		q    KBSearchQuery
		want []string
	}{
		{"tag ancestor", KBSearchQuery{Tags: []string{"proj"}}, []string{"a.md", "b.md"}},
		{"tags all", KBSearchQuery{Tags: []string{"proj/alpha", "x"}, TagsMode: "all"}, []string{"a.md"}},
		{"tags any hides outdated", KBSearchQuery{Tags: []string{"x"}}, []string{"a.md"}},
		{"tags any with outdated", KBSearchQuery{Tags: []string{"x"}, IncludeOutdated: true}, []string{"a.md", "sub/c.md"}},
		{"no substring tag match", KBSearchQuery{Tags: []string{"alpha"}}, []string{}},
		{"path prefix", KBSearchQuery{PathPrefix: "sub/", IncludeOutdated: true}, []string{"sub/c.md"}},
		{"path prefix hides outdated", KBSearchQuery{PathPrefix: "sub/"}, []string{}},
		{"path prefix keeps legacy", KBSearchQuery{PathPrefix: "leg"}, []string{"legacy.md"}},
		{"since", KBSearchQuery{Since: kbTimePtr(kbDay("2026-02-15"))}, []string{"b.md", "e.md"}},
		{"until", KBSearchQuery{Until: kbTimePtr(kbDay("2026-02-15"))}, []string{"a.md"}},
		{"since and until", KBSearchQuery{Since: kbTimePtr(kbDay("2026-01-15")), Until: kbTimePtr(kbDay("2026-03-15")), IncludeOutdated: true}, []string{"b.md", "d.md"}},
	}
	for _, c := range cases {
		if got := kbHitPaths(search(c.q)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestKBDocSearchGroupingSortsAndDecay(t *testing.T) {
	tn, alice, q := kbSearchFixture(t)

	chunks, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, Tags: []string{"proj/alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0].ChunkIndex != 0 || chunks[1].ChunkIndex != 1 || chunks[0].FilePath != "a.md" {
		t.Errorf("ungrouped chunks = %+v", chunks)
	}
	grouped, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, Tags: []string{"proj/alpha"}, GroupByDocument: true})
	if err != nil || len(grouped) != 1 || grouped[0].ChunkIndex != 0 {
		t.Errorf("grouped = %+v %v", grouped, err)
	}

	byUpdated, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, Sort: "updated", GroupByDocument: true, IncludeOutdated: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := kbHitPaths(byUpdated); !reflect.DeepEqual(got, []string{"sub/c.md", "e.md", "b.md", "d.md", "a.md", "legacy.md"}) {
		t.Errorf("sort updated = %v", got)
	}
	byCreated, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, Sort: "created", GroupByDocument: true, Tags: []string{"proj"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := kbHitPaths(byCreated); !reflect.DeepEqual(got, []string{"b.md", "a.md"}) {
		t.Errorf("sort created = %v", got)
	}

	limited, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true, Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Errorf("limit 2 = %d %v", len(limited), err)
	}

	// b.md (updated 2026-03-01) is less similar than a.md (2026-01-10); a
	// short half-life puts the newer one first.
	now := kbDay("2026-03-02")
	plain, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true, Tags: []string{"proj"}, Now: now})
	if err != nil || len(plain) != 2 || plain[0].FilePath != "a.md" {
		t.Fatalf("relevance = %+v %v", plain, err)
	}
	decayed, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true, Tags: []string{"proj"}, Now: now, HalfLifeDays: 7})
	if err != nil || len(decayed) != 2 || decayed[0].FilePath != "b.md" {
		t.Fatalf("decayed = %+v %v", decayed, err)
	}
	if decayed[0].Score >= decayed[0].Similarity {
		t.Errorf("decay did not lower the score: %+v", decayed[0])
	}
}

func TestKBDocMetadataPatchIsInPlaceAndAudited(t *testing.T) {
	tn, alice, q := kbSearchFixture(t)
	before := kbLiveChunkIDs(t, tn.st, "a.md")
	orig, _ := tn.st.GetKBDocument(alice, "a.md")

	status, reason, title := "outdated", "replaced by b", "Alpha doc"
	tags := []string{"moved/here"}
	aliases := []string{"Alpha"}
	sup := "b.md"
	future := kbDay("2031-01-01")
	futurePtr := &future
	got, err := tn.st.UpdateKBDocumentMetadata(alice, "a.md", KBMetadataPatch{
		Status: &status, Reason: &reason, Title: &title, Tags: &tags, Aliases: &aliases, SupersededBy: &sup, ReviewBy: &futurePtr,
	})
	if err != nil || got == nil {
		t.Fatalf("patch: %v %v", got, err)
	}
	if got.Status != "outdated" || got.OutdatedBy != "app_user:alice" || got.OutdatedAt == nil || got.OutdatedReason != reason {
		t.Errorf("audit = %q %q %v %q", got.Status, got.OutdatedBy, got.OutdatedAt, got.OutdatedReason)
	}
	if got.Title != title || !reflect.DeepEqual(got.Tags, tags) || got.SupersededBy != "b.md" || got.ReviewBy == nil {
		t.Errorf("patched fields = %+v", got)
	}
	if !reflect.DeepEqual(got.Slugs, []string{"a", "alpha"}) {
		t.Errorf("slugs = %v", got.Slugs)
	}
	if !got.DocCreatedAt.Equal(orig.DocCreatedAt) || !got.DocUpdatedAt.Equal(orig.DocUpdatedAt) || got.Content != orig.Content {
		t.Errorf("patch changed content or dates")
	}
	if after := kbLiveChunkIDs(t, tn.st, "a.md"); !reflect.DeepEqual(after, before) {
		t.Errorf("chunks were reinserted: %v -> %v", before, after)
	}

	// The denormalised chunk fields follow.
	hits, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true})
	if err != nil || containsString(kbHitPaths(hits), "a.md") {
		t.Errorf("outdated a.md still returned: %v %v", kbHitPaths(hits), err)
	}
	hits, err = tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true, Tags: []string{"moved"}, IncludeOutdated: true})
	if err != nil || !reflect.DeepEqual(kbHitPaths(hits), []string{"a.md"}) {
		t.Fatalf("new tag search = %v %v", kbHitPaths(hits), err)
	}
	if !hits[0].Outdated || hits[0].SupersededBy != "b.md" || hits[0].Title != title {
		t.Errorf("hit flags = %+v", hits[0])
	}

	// Clearing a date and reactivating.
	active := "active"
	var clear *time.Time
	got, err = tn.st.UpdateKBDocumentMetadata(alice, "d.md", KBMetadataPatch{ValidUntil: &clear, Status: &active})
	if err != nil || got.ValidUntil != nil {
		t.Fatalf("clear valid_until: %+v %v", got, err)
	}
	if got.OutdatedBy != "" {
		// unchanged status (already active): no audit
		t.Errorf("audit written without a status change: %q", got.OutdatedBy)
	}
	hits, _ = tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true})
	if !containsString(kbHitPaths(hits), "d.md") {
		t.Errorf("d.md not back after clearing valid_until: %v", kbHitPaths(hits))
	}

	if none, err := tn.st.UpdateKBDocumentMetadata(alice, "missing.md", KBMetadataPatch{Title: &title}); none != nil || err != nil {
		t.Errorf("patch of a missing doc = %v %v", none, err)
	}
}

func TestKBDocDelete(t *testing.T) {
	tn, alice, q := kbSearchFixture(t)
	if err := tn.st.SaveDocumentChunks(alice, "b", []string{"legacy b"}, [][]float32{vec(0)}, nil); err != nil {
		t.Fatal(err)
	}
	ok, err := tn.st.DeleteKBDocument(alice, "b.md", "b")
	if err != nil || !ok {
		t.Fatalf("delete = %v %v", ok, err)
	}
	if d, _ := tn.st.GetKBDocument(alice, "b.md"); d != nil {
		t.Errorf("deleted doc still readable")
	}
	if ids := kbLiveChunkIDs(t, tn.st, "b"); len(ids) != 0 {
		t.Errorf("legacy chunks of the alt path still live")
	}
	hits, _ := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: q, GroupByDocument: true, IncludeOutdated: true})
	if containsString(kbHitPaths(hits), "b.md") || containsString(kbHitPaths(hits), "b") {
		t.Errorf("deleted doc still searchable: %v", kbHitPaths(hits))
	}
	if ok, err := tn.st.DeleteKBDocument(alice, "b.md"); ok || err != nil {
		t.Errorf("second delete = %v %v", ok, err)
	}
	// A legacy-only document can be deleted too.
	if ok, err := tn.st.DeleteKBDocument(alice, "legacy.md"); !ok || err != nil {
		t.Errorf("legacy delete = %v %v", ok, err)
	}
}

func TestKBDocListing(t *testing.T) {
	tn, alice, _ := kbSearchFixture(t)
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "f.md", origin: "file", updated: kbDay("2026-06-01")})

	list := func(q KBListQuery) []string {
		t.Helper()
		docs, err := tn.st.ListKBDocuments(alice, q)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, d := range docs {
			if d.Content != "" {
				t.Errorf("listing carries content for %s", d.FilePath)
			}
			out = append(out, d.FilePath)
		}
		return out
	}
	if got := list(KBListQuery{}); !reflect.DeepEqual(got, []string{"f.md", "e.md", "b.md", "a.md"}) {
		t.Errorf("default list = %v", got)
	}
	if got := list(KBListQuery{Sort: "path", IncludeOutdated: true}); !reflect.DeepEqual(got, []string{"a.md", "b.md", "d.md", "e.md", "f.md", "sub/c.md"}) {
		t.Errorf("path list = %v", got)
	}
	if got := list(KBListQuery{Sort: "created", Tags: []string{"proj"}}); !reflect.DeepEqual(got, []string{"b.md", "a.md"}) {
		t.Errorf("created list = %v", got)
	}
	if got := list(KBListQuery{PathPrefix: "sub/", IncludeOutdated: true, Limit: 1}); !reflect.DeepEqual(got, []string{"sub/c.md"}) {
		t.Errorf("prefix list = %v", got)
	}
	files, err := tn.st.ListKBFileDocuments(alice)
	if err != nil || !reflect.DeepEqual(files, map[string]string{"f.md": "hash-f.md"}) {
		t.Errorf("file documents = %v %v", files, err)
	}
}

func TestKBDocLinks(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	link := func(slug string) KBLink { return KBLink{TargetRaw: slug, TargetSlug: slug} }

	kbSave(t, tn.st, alice, kbFixtureDoc{path: "guides/setup.md", tags: []string{"ops"}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "setup.md"})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "a/intro.md"})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "b/intro.md"})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "install.md", aliases: []string{"Install Guide"}})
	src := kbSave(t, tn.st, alice, kbFixtureDoc{path: "src.md", tags: []string{"ops"}, links: []KBLink{
		link("setup"), link("intro"), link("install-guide"), link("guides/setup"), link("missing"), {TargetRaw: "Setup", TargetSlug: "setup", Label: "again"},
	}})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "other.md", links: []KBLink{link("missing"), {TargetRaw: "Src", TargetSlug: "src", Label: "back"}, link("nowhere")}})

	views, err := tn.st.ResolveKBLinks(alice, src)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		path      string
		ambiguous []string
	}{
		{"setup.md", nil}, // path slug beats the basename of guides/setup
		{"", []string{"a/intro.md", "b/intro.md"}},
		{"install.md", nil},
		{"guides/setup.md", nil},
		{"", nil},
		{"setup.md", nil},
	}
	if len(views) != len(want) {
		t.Fatalf("views = %+v", views)
	}
	for i, w := range want {
		v := views[i]
		if v.FilePath != w.path || v.Resolved != (w.path != "") || !reflect.DeepEqual(v.Ambiguous, w.ambiguous) {
			t.Errorf("link %d (%s) = %+v, want %s %v", i, v.TargetSlug, v, w.path, w.ambiguous)
		}
	}

	backs, err := tn.st.KBBacklinks(alice, src)
	if err != nil || len(backs) != 1 || backs[0].FilePath != "other.md" || backs[0].Label != "back" {
		t.Errorf("backlinks of src = %+v %v", backs, err)
	}
	setup, _ := tn.st.GetKBDocument(alice, "setup.md")
	backs, err = tn.st.KBBacklinks(alice, setup)
	if err != nil || len(backs) != 1 || backs[0].FilePath != "src.md" {
		t.Errorf("backlinks of setup = %+v %v", backs, err)
	}

	related, err := tn.st.RelatedKBDocuments(alice, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantRel := []KBRelated{
		{FilePath: "guides/setup.md", Score: 1.3, Reasons: []string{"links to it", "shared tags: ops"}},
		{FilePath: "install.md", Score: 1, Reasons: []string{"links to it"}},
		{FilePath: "setup.md", Score: 1, Reasons: []string{"links to it"}},
		{FilePath: "other.md", Score: 0.9, Reasons: []string{"links here"}},
	}
	if !reflect.DeepEqual(related, wantRel) {
		t.Errorf("related = %+v", related)
	}
	if limited, _ := tn.st.RelatedKBDocuments(alice, src, 2); len(limited) != 2 {
		t.Errorf("related limit = %d", len(limited))
	}

	wanted, err := tn.st.WantedKBTargets(alice, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantW := []KBWanted{
		{Slug: "missing", Raw: "missing", Count: 2, Sources: []string{"other.md", "src.md"}},
		{Slug: "nowhere", Raw: "nowhere", Count: 1, Sources: []string{"other.md"}},
	}
	if !reflect.DeepEqual(wanted, wantW) {
		t.Errorf("wanted = %+v", wanted)
	}
	if one, _ := tn.st.WantedKBTargets(alice, 1); len(one) != 1 || one[0].Slug != "missing" {
		t.Errorf("wanted limit = %+v", one)
	}
}

// TestKBDocTenantIsolation: a document of a scope the caller cannot read
// never shows up in search, link resolution, backlinks, related or wanted.
func TestKBDocTenantIsolation(t *testing.T) {
	tn := newTenants(t)
	alice, amy, nosy, bob := as(tn.alice), as(tn.amy), as(tn.nosy), as(tn.bob)
	link := func(slug string) KBLink { return KBLink{TargetRaw: slug, TargetSlug: slug} }

	secret := kbSave(t, tn.st, alice, kbFixtureDoc{path: "secret.md", tags: []string{"t"}, links: []KBLink{link("only-a1")},
		embs: [][]float32{vec(0)}, origin: "file"})
	mine := kbSave(t, tn.st, amy, kbFixtureDoc{path: "mine.md", tags: []string{"t"}, links: []KBLink{link("secret"), link("mine")},
		embs: [][]float32{vec(0)}, origin: "file"})
	// A second document of amy's own, so the listings are not trivially empty.
	kbSave(t, tn.st, amy, kbFixtureDoc{path: "other.md", tags: []string{"t"}, links: []KBLink{link("mine")}, embs: [][]float32{vec(0)}})

	// noSecret fails when secret.md appears anywhere in paths.
	noSecret := func(who, read string, paths []string) {
		t.Helper()
		if containsString(paths, "secret.md") {
			t.Errorf("%s sees secret.md through %s: %v", who, read, paths)
		}
	}
	for name, ctx := range map[string]context.Context{"amy": amy, "bob": bob} {
		hits, err := tn.st.SearchKBDocuments(ctx, KBSearchQuery{Embedding: vec(0), GroupByDocument: true, IncludeOutdated: true})
		if err != nil {
			t.Fatal(err)
		}
		noSecret(name, "grouped search", kbHitPaths(hits))
		chunks, err := tn.st.SearchKBDocuments(ctx, KBSearchQuery{Embedding: vec(0), IncludeOutdated: true, Tags: []string{"t"}})
		if err != nil {
			t.Fatal(err)
		}
		noSecret(name, "chunk search", kbHitPaths(chunks))
		if d, err := tn.st.GetKBDocument(ctx, "secret.md"); d != nil || err != nil {
			t.Errorf("%s can get secret.md: %v %v", name, d, err)
		}
		list, err := tn.st.ListKBDocuments(ctx, KBListQuery{IncludeOutdated: true, Sort: "path"})
		if err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, d := range list {
			listed = append(listed, d.FilePath)
		}
		noSecret(name, "list", listed)
		files, err := tn.st.ListKBFileDocuments(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, has := files["secret.md"]; has {
			t.Errorf("%s sees secret.md in the file documents", name)
		}
		wanted, err := tn.st.WantedKBTargets(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wanted {
			noSecret(name, "wanted sources", w.Sources)
		}
	}
	if list, _ := tn.st.ListKBDocuments(amy, KBListQuery{IncludeOutdated: true}); len(list) != 2 {
		t.Errorf("amy should list her two documents, got %d", len(list))
	}
	backsOfMine, err := tn.st.KBBacklinks(amy, mine)
	if err != nil || len(backsOfMine) != 1 || backsOfMine[0].FilePath != "other.md" {
		t.Errorf("amy backlinks of mine = %+v %v", backsOfMine, err)
	}

	views, err := tn.st.ResolveKBLinks(amy, mine)
	if err != nil || len(views) != 2 || views[0].Resolved || len(views[0].Ambiguous) != 0 {
		t.Errorf("amy resolved a link into a1: %+v %v", views, err)
	}
	for _, v := range views {
		noSecret("amy", "resolve", append([]string{v.FilePath}, v.Ambiguous...))
	}
	related, err := tn.st.RelatedKBDocuments(amy, mine, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range related {
		noSecret("amy", "related", []string{r.FilePath})
	}
	if len(related) != 1 || related[0].FilePath != "other.md" {
		t.Errorf("amy related = %+v", related)
	}
	wanted, err := tn.st.WantedKBTargets(amy, 0)
	if err != nil || len(wanted) != 1 || wanted[0].Slug != "secret" {
		t.Errorf("amy wanted = %+v %v", wanted, err)
	}
	backs, err := tn.st.KBBacklinks(alice, secret)
	if err != nil || len(backs) != 0 {
		t.Errorf("alice sees a backlink from a2: %+v %v", backs, err)
	}
	related, err = tn.st.RelatedKBDocuments(alice, secret, 0)
	if err != nil || len(related) != 0 {
		t.Errorf("alice related = %+v %v", related, err)
	}
	wanted, err = tn.st.WantedKBTargets(alice, 0)
	if err != nil || len(wanted) != 1 || wanted[0].Slug != "only-a1" {
		t.Errorf("alice wanted = %+v %v", wanted, err)
	}
	if w, err := tn.st.WantedKBTargets(bob, 0); err != nil || len(w) != 0 {
		t.Errorf("bob wanted = %+v %v", w, err)
	}
	if f, err := tn.st.ListKBFileDocuments(bob); err != nil || len(f) != 0 {
		t.Errorf("bob file documents = %v %v", f, err)
	}
	if ok, err := tn.st.DeleteKBDocument(bob, "secret.md"); ok || err != nil {
		t.Errorf("bob deleted secret.md: %v %v", ok, err)
	}
	title := "pwned"
	if d, err := tn.st.UpdateKBDocumentMetadata(amy, "secret.md", KBMetadataPatch{Title: &title}); d != nil || err != nil {
		t.Errorf("amy patched secret.md: %v %v", d, err)
	}

	// nosy reads a1, so the same link resolves for nosy and the backlink and
	// relation appear.
	views, err = tn.st.ResolveKBLinks(nosy, mine)
	if err != nil || len(views) != 2 || views[0].FilePath != "secret.md" {
		t.Errorf("nosy resolve = %+v %v", views, err)
	}
	related, err = tn.st.RelatedKBDocuments(nosy, mine, 0)
	if err != nil || len(related) != 2 || related[0].FilePath != "secret.md" || related[0].Score != 1.3 {
		t.Errorf("nosy related = %+v %v", related, err)
	}
}

func TestKBDocRequiresAPrincipal(t *testing.T) {
	tn := newTenants(t)
	withRequirePrincipal(t, true)
	ctx := context.Background()
	if _, err := tn.st.SaveKBDocument(ctx, KBDocWrite{Doc: KBDoc{FilePath: "x.md"}}); err == nil {
		t.Error("SaveKBDocument without a principal succeeded")
	}
	if _, err := tn.st.SearchKBDocuments(ctx, KBSearchQuery{Embedding: vec(0)}); err == nil {
		t.Error("SearchKBDocuments without a principal succeeded")
	}
	if _, err := tn.st.WantedKBTargets(ctx, 0); err == nil {
		t.Error("WantedKBTargets without a principal succeeded")
	}
}

// TestV17ReplayOnPopulatedTablesRewritesNothing replays v17 on a store whose
// knowledge_base and kb_doc hold rows, which on a 4.x engine at
// compatibility level 4 runs every DEFINE FIELD through MIGRATE EXISTING
// ROWS: it must succeed and leave every row as it was.
func TestV17ReplayOnPopulatedTablesRewritesNothing(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	if err := tn.st.SaveDocumentChunks(alice, "legacy.md", []string{"l0"}, [][]float32{vec(1)}, nil); err != nil {
		t.Fatal(err)
	}
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "doc.md", tags: []string{"a/b"}})

	snapshot := func() []map[string]interface{} {
		t.Helper()
		var out []map[string]interface{}
		for _, q := range []string{
			"SELECT * OMIT embedding FROM knowledge_base ORDER BY file_path, version",
			"SELECT * FROM kb_doc ORDER BY file_path, version",
		} {
			res, err := tn.st.query(context.Background(), q, nil)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, (*res)[0].Result...)
		}
		return out
	}
	before := snapshot()
	// The test is about the MIGRATE EXISTING ROWS path, so it must run at
	// level 4. Only SurrealDB 4 is supported (a 3.x remote is refused at
	// connect) and a fresh 4.x database, embedded or remote, starts at level
	// 4, so a lower level here means the test would pass without exercising
	// what it claims to: fail rather than log.
	if level := migrations.CompatibilityLevel(context.Background(), tn.st); level < migrations.MigrateRowsLevel {
		t.Fatalf("compatibility level %d: this test needs level %d (a fresh SurrealDB 4 database)", level, migrations.MigrateRowsLevel)
	}
	if err := tn.st.applyMigrationWithData(context.Background(), 17, migrations.V13Options{}); err != nil {
		t.Fatalf("replaying v17 on populated tables: %v", err)
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("v17 replay changed rows:\nbefore %v\nafter  %v", before, after)
	}
	for _, row := range before {
		if getString(row, "file_path") == "legacy.md#chunk0" {
			if _, has := row["tag_index"]; has && row["tag_index"] != nil {
				t.Errorf("legacy chunk gained a tag_index: %v", row["tag_index"])
			}
		}
	}
	hits, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: vec(1), GroupByDocument: true, Tags: []string{"a"}})
	if err != nil || len(hits) != 1 || hits[0].FilePath != "doc.md" {
		t.Errorf("search after replay = %+v %v", hits, err)
	}
}

// TestKBDocContentHashPatch: a metadata patch can replace content_hash (the
// tools pass the hash of the rewritten file).
func TestKBDocContentHashPatch(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "f.md", origin: "file"})
	hash := "sha256-new"
	got, err := tn.st.UpdateKBDocumentMetadata(alice, "f.md", KBMetadataPatch{ContentHash: &hash})
	if err != nil || got == nil || got.ContentHash != hash {
		t.Fatalf("patched content_hash = %+v %v", got, err)
	}
	files, err := tn.st.ListKBFileDocuments(alice)
	if err != nil || files["f.md"] != hash {
		t.Errorf("file documents = %v %v", files, err)
	}
}

// TestKBDocBacklinksFollowResolution: a link counts as a backlink only when
// it resolves to the document (or is a tie that includes it).
func TestKBDocBacklinksFollowResolution(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	link := func(slug string) KBLink { return KBLink{TargetRaw: slug, TargetSlug: slug} }

	root := kbSave(t, tn.st, alice, kbFixtureDoc{path: "readme.md"})
	nested := kbSave(t, tn.st, alice, kbFixtureDoc{path: "b/readme.md"})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "c.md", links: []KBLink{link("readme")}})
	a := kbSave(t, tn.st, alice, kbFixtureDoc{path: "a/intro.md"})
	b := kbSave(t, tn.st, alice, kbFixtureDoc{path: "b/intro.md"})
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "d.md", links: []KBLink{link("intro")}})

	backs := func(doc *KBDoc) []string {
		t.Helper()
		bl, err := tn.st.KBBacklinks(alice, doc)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, x := range bl {
			out = append(out, x.FilePath)
		}
		return out
	}
	if got := backs(root); !reflect.DeepEqual(got, []string{"c.md"}) {
		t.Errorf("backlinks of readme.md = %v", got)
	}
	if got := backs(nested); len(got) != 0 {
		t.Errorf("backlinks of b/readme.md = %v, want none ([[readme]] resolves to readme.md)", got)
	}
	related, err := tn.st.RelatedKBDocuments(alice, nested, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range related {
		if r.FilePath == "c.md" {
			t.Errorf("related of b/readme.md lists c.md: %+v", r)
		}
	}
	// A tie lists the source as a backlink of every candidate.
	if got := backs(a); !reflect.DeepEqual(got, []string{"d.md"}) {
		t.Errorf("backlinks of a/intro.md = %v", got)
	}
	if got := backs(b); !reflect.DeepEqual(got, []string{"d.md"}) {
		t.Errorf("backlinks of b/intro.md = %v", got)
	}
}

// kbRawLive reads the live kb_doc rows of path in scope, bypassing tenancy.
func kbRawLive(t *testing.T, st *SurrealDBStorage, scope, path string) []map[string]interface{} {
	t.Helper()
	key, _ := keyOfTable(scope, "mem_scope")
	res, err := st.query(context.Background(),
		"SELECT * FROM kb_doc WHERE scope = type::record('mem_scope', $k) AND file_path = $p AND valid_to = NONE",
		map[string]interface{}{"k": key, "p": path})
	if err != nil {
		t.Fatal(err)
	}
	return (*res)[0].Result
}

func kbRawLiveChunks(t *testing.T, st *SurrealDBStorage, scope, path string) int {
	t.Helper()
	key, _ := keyOfTable(scope, "mem_scope")
	res, err := st.query(context.Background(),
		"SELECT id FROM knowledge_base WHERE scope = type::record('mem_scope', $k) AND source_file = $p AND valid_to = NONE",
		map[string]interface{}{"k": key, "p": path})
	if err != nil {
		t.Fatal(err)
	}
	return len((*res)[0].Result)
}

// TestKBDocWritesStayInTheWriteScope: a principal that reads the org scope
// and writes its personal scope saves, patches and deletes x.md without
// touching the org scope's copy.
func TestKBDocWritesStayInTheWriteScope(t *testing.T) {
	tn := newTenants(t)
	if _, err := tn.st.query(context.Background(),
		"UPSERT mem_scope:aorg SET org = org:a, kind = 'org', label = 'a/org';", nil); err != nil {
		t.Fatal(err)
	}
	orgWriter := as(&principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:aorg"})
	reader := as(&principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1",
		Scopes: []string{"mem_scope:aorg"}})

	kbSave(t, tn.st, orgWriter, kbFixtureDoc{path: "x.md", title: "Org copy", tags: []string{"org"}})
	if n := len(kbRawLive(t, tn.st, "mem_scope:aorg", "x.md")); n != 1 {
		t.Fatalf("org copy rows = %d", n)
	}

	// Save: the personal copy is created, the org copy stays live.
	mine := kbSave(t, tn.st, reader, kbFixtureDoc{path: "x.md", title: "Mine"})
	if mine.Title != "Mine" {
		t.Errorf("saved copy = %+v", mine)
	}
	org := kbRawLive(t, tn.st, "mem_scope:aorg", "x.md")
	if len(org) != 1 || getString(org[0], "title") != "Org copy" {
		t.Fatalf("saving tombstoned or changed the org copy: %v", org)
	}
	if n := kbRawLiveChunks(t, tn.st, "mem_scope:aorg", "x.md"); n != 1 {
		t.Errorf("org chunks live = %d, want 1", n)
	}
	if n := len(kbRawLive(t, tn.st, "mem_scope:a1", "x.md")); n != 1 {
		t.Errorf("personal rows = %d", n)
	}

	// Patch: only the personal copy changes, chunks included.
	title, status := "Patched", "outdated"
	got, err := tn.st.UpdateKBDocumentMetadata(reader, "x.md", KBMetadataPatch{Title: &title, Status: &status})
	if err != nil || got == nil || got.Title != "Patched" {
		t.Fatalf("patch = %+v %v", got, err)
	}
	org = kbRawLive(t, tn.st, "mem_scope:aorg", "x.md")
	if len(org) != 1 || getString(org[0], "title") != "Org copy" || getString(org[0], "status") != "active" {
		t.Errorf("patch reached the org copy: %v", org)
	}
	if hits, _ := tn.st.SearchKBDocuments(orgWriter, KBSearchQuery{Embedding: vec(1), GroupByDocument: true}); len(hits) != 1 || hits[0].Title != "Org copy" {
		t.Errorf("org writer search after patch = %+v", hits)
	}

	// Delete: the personal copy goes, the org copy becomes visible again.
	ok, err := tn.st.DeleteKBDocument(reader, "x.md")
	if err != nil || !ok {
		t.Fatalf("delete = %v %v", ok, err)
	}
	if n := len(kbRawLive(t, tn.st, "mem_scope:aorg", "x.md")); n != 1 {
		t.Errorf("delete tombstoned the org copy")
	}
	if n := kbRawLiveChunks(t, tn.st, "mem_scope:aorg", "x.md"); n != 1 {
		t.Errorf("delete invalidated org chunks: %d live", n)
	}
	if n := len(kbRawLive(t, tn.st, "mem_scope:a1", "x.md")); n != 0 {
		t.Errorf("personal copy still live")
	}
	if d, _ := tn.st.GetKBDocument(reader, "x.md"); d == nil || d.Title != "Org copy" {
		t.Errorf("after delete the reader sees %+v", d)
	}
}

// TestKBDocHistorySurvivesDeleteAndRecreate: delete then save again (the
// watcher's atomic save) keeps doc_created_at and created_by.
func TestKBDocHistorySurvivesDeleteAndRecreate(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	coworker := as(&principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a1"})

	first := kbSave(t, tn.st, alice, kbFixtureDoc{path: "w.md", created: kbDay("2020-02-02"), origin: "file"})
	if ok, err := tn.st.DeleteKBDocument(alice, "w.md"); err != nil || !ok {
		t.Fatalf("delete = %v %v", ok, err)
	}
	again := kbSave(t, tn.st, coworker, kbFixtureDoc{path: "w.md", origin: "file", tags: []string{"new"}})
	if !again.DocCreatedAt.Equal(first.DocCreatedAt) {
		t.Errorf("doc_created_at after delete+create = %v, want %v", again.DocCreatedAt, first.DocCreatedAt)
	}
	if again.CreatedBy != "app_user:alice" || again.UpdatedBy != "app_user:amy" {
		t.Errorf("created_by/updated_by = %q / %q", again.CreatedBy, again.UpdatedBy)
	}
	if !reflect.DeepEqual(again.Tags, []string{"new"}) || again.Status != "active" {
		t.Errorf("the new write's own fields = %+v", again)
	}
	// History from another scope is not inherited.
	other := kbSave(t, tn.st, as(tn.amy), kbFixtureDoc{path: "w.md"})
	if other.DocCreatedAt.Equal(first.DocCreatedAt) || other.CreatedBy != "app_user:amy" {
		t.Errorf("another scope inherited the history: %+v", other)
	}
}

// TestKBDocGroupedSearchLongDocument: a document whose chunks fill the top
// limit*5 candidates does not hide the other documents.
func TestKBDocGroupedSearchLongDocument(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	const n = 60
	chunks := make([]string, n)
	embs := make([][]float32, n)
	for i := range chunks {
		chunks[i] = "long chunk"
		embs[i] = kbEmb(map[int]float32{0: 1, 1: 0.01})
	}
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "long.md", chunks: chunks, embs: embs})
	for _, p := range []string{"s1.md", "s2.md", "s3.md"} {
		kbSave(t, tn.st, alice, kbFixtureDoc{path: p, embs: [][]float32{kbEmb(map[int]float32{0: 1, 2: 0.5})}})
	}
	hits, err := tn.st.SearchKBDocuments(alice, KBSearchQuery{Embedding: vec(0), GroupByDocument: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := kbHitPaths(hits); !reflect.DeepEqual(got, []string{"long.md", "s1.md", "s2.md", "s3.md"}) {
		t.Errorf("grouped search = %v", got)
	}
}

// TestKBDocReasonWithoutStatusChange: a reason that would be dropped is an
// error and nothing is written.
func TestKBDocReasonWithoutStatusChange(t *testing.T) {
	tn := newTenants(t)
	alice := as(tn.alice)
	kbSave(t, tn.st, alice, kbFixtureDoc{path: "r.md", title: "T"})
	reason, title, active := "why", "New", "active"
	if _, err := tn.st.UpdateKBDocumentMetadata(alice, "r.md", KBMetadataPatch{Reason: &reason, Title: &title}); !errors.Is(err, ErrKBReasonWithoutStatusChange) {
		t.Errorf("reason without status = %v", err)
	}
	if _, err := tn.st.UpdateKBDocumentMetadata(alice, "r.md", KBMetadataPatch{Reason: &reason, Status: &active}); !errors.Is(err, ErrKBReasonWithoutStatusChange) {
		t.Errorf("reason with unchanged status = %v", err)
	}
	if d, _ := tn.st.GetKBDocument(alice, "r.md"); d == nil || d.Title != "T" {
		t.Errorf("a refused patch wrote: %+v", d)
	}
	empty := ""
	if _, err := tn.st.UpdateKBDocumentMetadata(alice, "r.md", KBMetadataPatch{Reason: &empty, Title: &title}); err != nil {
		t.Errorf("an empty reason is no reason: %v", err)
	}
}
