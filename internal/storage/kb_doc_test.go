package storage

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

func TestKBTagIndexAddsAncestors(t *testing.T) {
	got := kbmeta.TagIndex([]string{"a/b/c", "x", "a/b", "a/d"})
	want := []string{"a", "a/b", "a/b/c", "x", "a/d"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kbmeta.TagIndex = %v, want %v", got, want)
	}
	if kbmeta.TagIndex(nil) != nil {
		t.Error("kbmeta.TagIndex(nil) should be nil")
	}
}

func TestKBSlugFollowsTheADRRule(t *testing.T) {
	for in, want := range map[string]string{
		"Notes/My Doc.md":     "notes/my-doc",
		"/a//b_c--d.markdown": "a/b-c-d",
		"  Install  Guide ":   "install-guide",
		"x.mdx":               "x",
		"a/./b.md":            "a/b",
	} {
		if got := kbmeta.NormalizeSlug(in); got != want {
			t.Errorf("NormalizeSlug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := kbFallbackSlugs("guides/Setup.md", []string{"Install Guide", "setup"}); !reflect.DeepEqual(got, []string{"guides/setup", "setup", "install-guide"}) {
		t.Errorf("kbFallbackSlugs = %v", got)
	}
	if got := kbFallbackSlugs("dir\\file.md", nil); !reflect.DeepEqual(got, []string{"dir/file", "file"}) {
		t.Errorf("kbFallbackSlugs(dir\\file.md) = %v", got)
	}
	if got := kbFallbackSlugs("top.md", nil); !reflect.DeepEqual(got, []string{"top"}) {
		t.Errorf("kbFallbackSlugs(top.md) = %v", got)
	}
}

func TestKBResolvePrecedenceAndTies(t *testing.T) {
	rows := []kbLinkRow{
		{path: "guides/setup.md", slug: "guides/setup", slugs: []string{"guides/setup", "setup"}},
		{path: "setup.md", slug: "setup", slugs: []string{"setup"}},
		{path: "a/intro.md", slug: "a/intro", slugs: []string{"a/intro", "intro"}},
		{path: "b/intro.md", slug: "b/intro", slugs: []string{"b/intro", "intro"}},
		{path: "x.md", slug: "x", slugs: []string{"x", "intro-alias", "setup"}},
		{path: "y.md", slug: "y", slugs: []string{"y", "shared"}},
		{path: "z.md", slug: "z", slugs: []string{"z", "shared"}},
	}
	cases := []struct {
		target string
		path   string
		amb    []string
	}{
		{"setup", "setup.md", nil}, // path slug beats basename and alias
		{"guides/setup", "guides/setup.md", nil},
		{"intro", "", []string{"a/intro.md", "b/intro.md"}}, // basename tie
		{"intro-alias", "x.md", nil},
		{"shared", "", []string{"y.md", "z.md"}}, // alias tie
		{"nothing", "", nil},
		{"", "", nil},
	}
	for _, c := range cases {
		p, amb := kbResolve(c.target, rows)
		if p != c.path || !reflect.DeepEqual(amb, c.amb) {
			t.Errorf("kbResolve(%q) = %q %v, want %q %v", c.target, p, amb, c.path, c.amb)
		}
	}
	// One path seen in two scopes is one candidate, not a tie.
	dup := []kbLinkRow{{path: "d.md", slug: "d"}, {path: "d.md", slug: "d"}}
	if p, amb := kbResolve("d", dup); p != "d.md" || amb != nil {
		t.Errorf("duplicate path = %q %v", p, amb)
	}
}

func TestKBDecay(t *testing.T) {
	if got := kbDecay(0.8, 10*24*time.Hour, 10); math.Abs(got-0.4) > 1e-9 {
		t.Errorf("one half-life = %v", got)
	}
	if got := kbDecay(0.8, -time.Hour, 10); got != 0.8 {
		t.Errorf("future date = %v", got)
	}
	if got := kbDecay(0.8, time.Hour, 0); got != 0.8 {
		t.Errorf("no half-life = %v", got)
	}
}

func TestKBFilterConditions(t *testing.T) {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	own := map[string]interface{}{}
	conds := kbFilterConditions(own, kbFilter{
		tags: []string{"a"}, tagsMode: "all", prefix: "p/", pathExpr: "(source_file ?? file_path)",
		since: &since, until: &now, now: now,
	})
	joined := strings.Join(conds, " AND ")
	for _, want := range []string{
		"tag_index != NONE AND tag_index CONTAINSALL $filter_tags",
		"string::starts_with((source_file ?? file_path), $filter_prefix)",
		"doc_updated_at != NONE AND doc_updated_at >= <datetime>$filter_since",
		"doc_updated_at != NONE AND doc_updated_at <= <datetime>$filter_until",
		"(status = NONE OR status NOT IN $outdated_statuses)",
		"(valid_until = NONE OR valid_until > <datetime>$filter_now)",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("conditions miss %q:\n%s", want, joined)
		}
	}
	if own["filter_since"] != since.Format(time.RFC3339Nano) || !reflect.DeepEqual(own["outdated_statuses"], []string{"outdated", "superseded"}) {
		t.Errorf("params = %v", own)
	}

	own = map[string]interface{}{}
	if conds := kbFilterConditions(own, kbFilter{includeOutdated: true}); len(conds) != 0 || len(own) != 0 {
		t.Errorf("no filters should render nothing: %v %v", conds, own)
	}
	if c := kbFilterConditions(map[string]interface{}{}, kbFilter{tags: []string{"a"}, includeOutdated: true}); !strings.Contains(c[0], "CONTAINSANY") {
		t.Errorf("default tags mode = %v", c)
	}
}

func TestKBKNNConditionIsBruteForce(t *testing.T) {
	if got := kbKNNCondition(50); got != "embedding <|50,COSINE|> $query_embedding" {
		t.Errorf("kbKNNCondition = %q", got)
	}
}

func TestKBSmallHelpers(t *testing.T) {
	if got := kbPaths("a.md", "a", "", "a.md", "b"); !reflect.DeepEqual(got, []string{"a.md", "a", "b"}) {
		t.Errorf("kbPaths = %v", got)
	}
	if kbPathRank([]string{"a", "b"}, "b") != 1 || kbPathRank([]string{"a"}, "z") != 1 {
		t.Error("kbPathRank")
	}
	links := []KBLink{{TargetSlug: "b"}, {TargetSlug: ""}, {TargetSlug: "a"}, {TargetSlug: "b"}}
	if got := kbLinkSlugs(links); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Errorf("kbLinkSlugs = %v", got)
	}
	if got := kbLinkSlugs(nil); got == nil || len(got) != 0 {
		t.Errorf("kbLinkSlugs(nil) = %#v", got)
	}
	p := kbLinksParam([]KBLink{{TargetRaw: "A", TargetSlug: "a", Position: 3}, {TargetRaw: "B", TargetSlug: "b", Heading: "h", Label: "l"}})
	if _, ok := p[0]["heading"]; ok {
		t.Error("empty heading should be left out")
	}
	if p[1]["heading"] != "h" || p[1]["label"] != "l" || p[0]["position"] != 3 {
		t.Errorf("kbLinksParam = %v", p)
	}
	if got := kbRecomputeSlugs(&KBDoc{FilePath: "g/s.md", Slug: "g/s"}, []string{"Alias One"}); !reflect.DeepEqual(got, []string{"g/s", "s", "alias-one"}) {
		t.Errorf("kbRecomputeSlugs = %v", got)
	}
	if got := kbDocSlugs(&KBDoc{FilePath: "Q.md"}); !reflect.DeepEqual(got, []string{"q"}) {
		t.Errorf("kbDocSlugs fallback = %v", got)
	}
	a, b := KBSearchHit{Score: 0.5, ChunkIndex: 2}, KBSearchHit{Score: 0.5, ChunkIndex: 1}
	if kbBetterChunk(a, b) || !kbBetterChunk(b, a) {
		t.Error("kbBetterChunk tie-break")
	}
}

func TestKBDocFromRowDecodesBothClientShapes(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	row := map[string]interface{}{
		"file_path":      "a.md",
		"slug":           "a",
		"slugs":          []interface{}{"a", "alias"},
		"tags":           []interface{}{"x"},
		"status":         "superseded",
		"superseded_by":  "b.md",
		"valid_until":    nil,
		"review_by":      when.Format(time.RFC3339Nano), // embedded: JSON text
		"doc_created_at": when,                          // remote: time.Time
		"doc_updated_at": when.Format(time.RFC3339Nano),
		"outdated_by":    "app_user:amy",
		"created_by":     "app_user:alice",
		"links": []interface{}{
			map[string]interface{}{"target_raw": "B", "target_slug": "b", "position": float64(7)},
		},
		"chunk_count":  uint64(3),
		"front_matter": map[string]interface{}{},
		"metadata":     map[string]interface{}{"k": "v"},
	}
	d := kbDocFromRow(row)
	if d.FilePath != "a.md" || !reflect.DeepEqual(d.Slugs, []string{"a", "alias"}) || d.ChunkCount != 3 {
		t.Errorf("decoded = %+v", d)
	}
	if d.ValidUntil != nil || d.ReviewBy == nil || !d.ReviewBy.Equal(when) || !d.DocCreatedAt.Equal(when) || !d.DocUpdatedAt.Equal(when) {
		t.Errorf("times = %v %v %v %v", d.ValidUntil, d.ReviewBy, d.DocCreatedAt, d.DocUpdatedAt)
	}
	if len(d.Links) != 1 || d.Links[0].Position != 7 || d.Links[0].TargetSlug != "b" {
		t.Errorf("links = %+v", d.Links)
	}
	if d.OutdatedBy != "app_user:amy" || d.CreatedBy != "app_user:alice" || d.FrontMatter != nil || d.Metadata["k"] != "v" {
		t.Errorf("records/maps = %q %q %v %v", d.OutdatedBy, d.CreatedBy, d.FrontMatter, d.Metadata)
	}
	if !d.Outdated(when) || d.Stale(when) || !d.Stale(when.Add(time.Second)) {
		t.Error("Outdated/Stale")
	}
	if got := kbDocFromRow(map[string]interface{}{"file_path": "x"}); got.Status != "active" || got.Tags == nil {
		t.Errorf("defaults = %+v", got)
	}
}

func TestKBWritesNeedAPrincipal(t *testing.T) {
	withRequirePrincipal(t, true)
	st := &SurrealDBStorage{}
	if _, err := st.SaveKBDocument(t.Context(), KBDocWrite{}); err == nil {
		t.Error("SaveKBDocument without a principal succeeded")
	}
	ctx := principal.NewContext(t.Context(), &principal.Principal{Org: "org:a", User: "app_user:a", WriteScope: "mem_scope:a"})
	if _, err := st.SaveKBDocument(ctx, KBDocWrite{Doc: KBDoc{FilePath: "x.md"}, Chunks: []string{"a"}}); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("mismatched chunks = %v", err)
	}
	if _, err := st.SaveKBDocument(ctx, KBDocWrite{Doc: KBDoc{FilePath: "x.md", Status: "gone"}}); err == nil || !strings.Contains(err.Error(), "invalid status") {
		t.Errorf("invalid status = %v", err)
	}
	if _, err := st.SaveKBDocument(ctx, KBDocWrite{Doc: KBDoc{FilePath: " "}}); err == nil {
		t.Error("empty path accepted")
	}
}

func TestTenancyContentFieldsCreatedBy(t *testing.T) {
	tn := &tenancy{p: &principal.Principal{Org: "org:a", User: "app_user:a", WriteScope: "mem_scope:a"}}
	if !strings.Contains(tn.contentFields(), "created_by: type::record($__user)") {
		t.Errorf("contentFields = %s", tn.contentFields())
	}
	if got := tn.contentFieldsCreatedBy("$prev.created_by"); !strings.Contains(got, "created_by: $prev.created_by") || strings.Contains(got, "$__user") {
		t.Errorf("contentFieldsCreatedBy = %s", got)
	}
	noUser := &tenancy{p: &principal.Principal{Org: "org:a", WriteScope: "mem_scope:a"}}
	if strings.Contains(noUser.contentFields(), "created_by") || noUser.userExpr() != "NONE" {
		t.Errorf("no-user tenancy = %s / %s", noUser.contentFields(), noUser.userExpr())
	}
}

// TestKBErrRedactsRecordIDs: engine errors returned by the KB methods carry
// no org, scope, user or row ids, and still unwrap to the original.
func TestKBErrRedactsRecordIDs(t *testing.T) {
	inner := errors.New("Found record: `kb_doc:abc123` in scope mem_scope:legacy_personal_zelda for org:acme, " +
		"user app_user:⟨x-y⟩, chunk knowledge_base:k9, group user_group:`g 1`; at 12:30 on ws://host:8000")
	err := kbErr("save", inner)
	msg := err.Error()
	for _, leak := range []string{"abc123", "legacy_personal_zelda", "acme", "x-y", "k9", "g 1"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error text leaks %q: %s", leak, msg)
		}
	}
	for _, keep := range []string{"kb document: save failed", "kb_doc:…", "mem_scope:…", "12:30", "ws://host:8000"} {
		if !strings.Contains(msg, keep) {
			t.Errorf("error text lost %q: %s", keep, msg)
		}
	}
	if !errors.Is(err, inner) {
		t.Error("kbErr does not unwrap to the engine error")
	}
	if kbErr("x", nil) != nil {
		t.Error("kbErr(nil) is not nil")
	}
}
