package kbindex

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
)

// fakeEmbedder records the texts it embeds and returns a deterministic
// vector per text.
type fakeEmbedder struct {
	texts []string
	fail  bool
}

func (f *fakeEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v, err := f.EmbedQuery(ctx, t)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (f *fakeEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	if f.fail {
		return nil, errors.New("boom")
	}
	f.texts = append(f.texts, text)
	return []float32{float32(len(text)), 1, 0}, nil
}

func (f *fakeEmbedder) Dimension() int { return 3 }

var fixedNow = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

func TestBuildParsesFrontMatterAndFillsTheWrite(t *testing.T) {
	raw := "---\ntitle: Deploy Guide\ntags: [Ops/Deploy, k8s]\naliases: [Deploying]\nstatus: draft\n" +
		"superseded_by: v2.md\nvalid_until: 2027-01-01\nreview_by: 2026-12-01\ncreated: 2026-01-02\n" +
		"updated: 2026-03-04\nowner: ops\n---\n# Heading\n\nSee [[Other Doc#Part|other]] and [[k8s]].\n"
	emb := &fakeEmbedder{}
	res, err := Build(context.Background(), emb, raw, Options{
		FilePath: "guides/deploy.md", LegacyPaths: []string{"guides/deploy"}, Origin: kbmeta.OriginFile,
		Metadata: map[string]interface{}{"source": "tool"}, Now: fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := res.Write
	d := w.Doc
	if d.FilePath != "guides/deploy.md" || d.Slug != "guides/deploy" || d.Origin != kbmeta.OriginFile {
		t.Errorf("path fields = %q %q %q", d.FilePath, d.Slug, d.Origin)
	}
	if !reflect.DeepEqual(d.Slugs, []string{"guides/deploy", "deploy", "deploying"}) {
		t.Errorf("slugs = %v", d.Slugs)
	}
	if d.Title != "Deploy Guide" || d.Status != "draft" || d.SupersededBy != "v2.md" {
		t.Errorf("scalars = %q %q %q", d.Title, d.Status, d.SupersededBy)
	}
	if !reflect.DeepEqual(d.Tags, []string{"ops/deploy", "k8s"}) || !reflect.DeepEqual(w.TagIndex, []string{"ops", "ops/deploy", "k8s"}) {
		t.Errorf("tags = %v index = %v", d.Tags, w.TagIndex)
	}
	if !d.DocCreatedAt.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) || !d.DocUpdatedAt.Equal(time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("dates = %v %v", d.DocCreatedAt, d.DocUpdatedAt)
	}
	if d.ValidUntil == nil || d.ReviewBy == nil {
		t.Errorf("valid_until/review_by missing")
	}
	if d.FrontMatter["owner"] != "ops" || d.Metadata["source"] != "tool" {
		t.Errorf("front matter %v metadata %v", d.FrontMatter, d.Metadata)
	}
	if strings.Contains(d.Content, "---") || !strings.HasPrefix(d.Content, "# Heading") {
		t.Errorf("content should be the body only: %q", d.Content)
	}
	if d.ContentHash != ContentHash(raw) || len(d.ContentHash) != 64 {
		t.Errorf("hash = %q", d.ContentHash)
	}
	if len(d.Links) != 2 || d.Links[0].TargetSlug != "other-doc" || d.Links[0].Heading != "Part" || d.Links[0].Label != "other" {
		t.Errorf("links = %+v", d.Links)
	}
	if !reflect.DeepEqual(w.LegacyPaths, []string{"guides/deploy"}) {
		t.Errorf("legacy = %v", w.LegacyPaths)
	}
	if len(w.Chunks) != 1 || len(w.Embeddings) != 1 || d.ChunkCount != 1 {
		t.Fatalf("chunks %d embeddings %d count %d", len(w.Chunks), len(w.Embeddings), d.ChunkCount)
	}
	// The embedded text carries the title; the stored chunk does not.
	if len(emb.texts) != 1 || !strings.HasPrefix(emb.texts[0], "Deploy Guide\n\n# Heading") {
		t.Errorf("embedded texts = %q", emb.texts)
	}
	if strings.HasPrefix(w.Chunks[0], "Deploy Guide") {
		t.Errorf("stored chunk carries the title prefix: %q", w.Chunks[0])
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestBuildTagsArgumentReplacesFrontMatterTags(t *testing.T) {
	raw := "---\ntags: [a]\n---\nbody\n"
	res, err := Build(context.Background(), &fakeEmbedder{}, raw, Options{FilePath: "x.md", Tags: []string{"B C", "b-c"}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Write.Doc.Tags, []string{"b-c"}) {
		t.Errorf("tags = %v", res.Write.Doc.Tags)
	}
	res, err = Build(context.Background(), &fakeEmbedder{}, raw, Options{FilePath: "x.md", Tags: []string{}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Write.Doc.Tags) != 0 {
		t.Errorf("an empty tags argument should clear the tags: %v", res.Write.Doc.Tags)
	}
}

func TestBuildDefaultsWithoutFrontMatter(t *testing.T) {
	mtime := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	res, err := Build(context.Background(), &fakeEmbedder{}, "# Title\n\ntext", Options{FilePath: "n.md", FileModTime: mtime, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Write.Doc
	if d.Status != kbmeta.StatusActive || d.Origin != kbmeta.OriginVirtual || d.Title != "Title" {
		t.Errorf("defaults = %q %q %q", d.Status, d.Origin, d.Title)
	}
	if !d.DocCreatedAt.IsZero() {
		t.Errorf("doc_created_at should stay zero so storage keeps the previous one: %v", d.DocCreatedAt)
	}
	if !d.DocUpdatedAt.Equal(mtime) {
		t.Errorf("doc_updated_at should fall back to the file mtime: %v", d.DocUpdatedAt)
	}
	res, _ = Build(context.Background(), &fakeEmbedder{}, "text", Options{FilePath: "n.md", Now: fixedNow})
	if !res.Write.Doc.DocUpdatedAt.Equal(fixedNow) {
		t.Errorf("doc_updated_at should fall back to now: %v", res.Write.Doc.DocUpdatedAt)
	}
}

func TestBuildInvalidFrontMatterIsIndexedWhole(t *testing.T) {
	raw := "---\ntags: [unclosed\n---\nbody\n"
	res, err := Build(context.Background(), &fakeEmbedder{}, raw, Options{FilePath: "bad.md", Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Write.Doc
	if d.Content != raw || d.Metadata["front_matter_error"] == nil {
		t.Errorf("content %q metadata %v", d.Content, d.Metadata)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.Join(res.Warnings, " "), "front matter ignored") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestBuildDropsInvalidKnownValuesWithAWarning(t *testing.T) {
	raw := "---\nstatus: archived\nreview_by: someday\n---\nbody\n"
	res, err := Build(context.Background(), &fakeEmbedder{}, raw, Options{FilePath: "x.md", Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if res.Write.Doc.Status != kbmeta.StatusActive || res.Write.Doc.ReviewBy != nil || len(res.Warnings) != 2 {
		t.Errorf("status %q review_by %v warnings %v", res.Write.Doc.Status, res.Write.Doc.ReviewBy, res.Warnings)
	}
}

func TestBuildChunksLongBodies(t *testing.T) {
	body := strings.Repeat("word ", 600)
	emb := &fakeEmbedder{}
	res, err := Build(context.Background(), emb, body, Options{FilePath: "long.md", ChunkSize: 500, ChunkOverlap: 50, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	w := res.Write
	if len(w.Chunks) < 2 || len(w.Chunks) != len(w.Embeddings) || w.Doc.ChunkCount != len(w.Chunks) || len(emb.texts) != len(w.Chunks) {
		t.Errorf("chunks %d embeddings %d count %d embedded %d", len(w.Chunks), len(w.Embeddings), w.Doc.ChunkCount, len(emb.texts))
	}
}

func TestBuildErrors(t *testing.T) {
	if _, err := Build(context.Background(), &fakeEmbedder{}, "x", Options{}); err == nil {
		t.Error("an empty file path was accepted")
	}
	if _, err := Build(context.Background(), nil, "x", Options{FilePath: "x.md"}); err == nil {
		t.Error("a nil embedder was accepted")
	}
	if _, err := Build(context.Background(), &fakeEmbedder{fail: true}, "x", Options{FilePath: "x.md"}); err == nil {
		t.Error("an embedding failure was swallowed")
	}
	// An empty body needs no embedder.
	res, err := Build(context.Background(), nil, "---\ntitle: t\n---\n", Options{FilePath: "e.md"})
	if err != nil || res.Write.Doc.ChunkCount != 0 || len(res.Write.Chunks) != 0 {
		t.Errorf("empty body: %+v %v", res, err)
	}
}
