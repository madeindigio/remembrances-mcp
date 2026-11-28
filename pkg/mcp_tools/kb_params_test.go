package mcp_tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

func TestKBDocPathsCanonicalAndLegacy(t *testing.T) {
	cases := []struct {
		in, canonical string
		legacy        []string
	}{
		{"notes/x", "notes/x.md", []string{"notes/x"}},
		{"notes/x.md", "notes/x.md", []string{"notes/x"}},
		{"./a//b.md", "a/b.md", []string{"./a//b.md", "a/b"}},
		{"  spaced.md ", "spaced.md", []string{"spaced"}},
		{"data.txt", "data.txt.md", []string{"data.txt"}},
		{"notes/v1.2", "notes/v1.2.md", []string{"notes/v1.2"}},
		{"notes/x.mdx", "notes/x.mdx", nil},
	}
	for _, c := range cases {
		got, legacy, err := kbDocPaths(c.in)
		if err != nil || got != c.canonical || !reflect.DeepEqual(legacy, c.legacy) {
			t.Errorf("kbDocPaths(%q) = %q %v %v; want %q %v", c.in, got, legacy, err, c.canonical, c.legacy)
		}
	}
	for _, bad := range []string{"", "../x", "a/../../x", "/etc/passwd", "C:/x"} {
		if _, _, err := kbDocPaths(bad); err == nil {
			t.Errorf("kbDocPaths(%q) accepted", bad)
		}
	}
}

func TestKBSearchQueryDefaultsAndMapping(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	q, err := kbSearchQuery(SearchDocumentsInput{Query: "x"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if q.Limit != 10 || q.Sort != "relevance" || q.TagsMode != "any" || !q.GroupByDocument || q.IncludeOutdated || !q.Now.Equal(now) {
		t.Errorf("defaults = %+v", q)
	}

	f := false
	q, err = kbSearchQuery(SearchDocumentsInput{
		Query: "x", Limit: 1000, Tags: []string{" Ops/Deploy ", "#K8s", "ops/deploy"}, TagsMode: "ALL",
		PathPrefix: "./guides/", Since: "2026-01-01", Until: "2026-02-01", Sort: "updated",
		IncludeOutdated: true, GroupByDocument: &f,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if q.Limit != kbMaxSearchLimit || q.TagsMode != "all" || q.Sort != "updated" || q.GroupByDocument || !q.IncludeOutdated {
		t.Errorf("mapping = %+v", q)
	}
	if !reflect.DeepEqual(q.Tags, []string{"ops/deploy", "k8s"}) || q.PathPrefix != "guides/" {
		t.Errorf("tags/prefix = %v %q", q.Tags, q.PathPrefix)
	}
	if !q.Since.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("since = %v", q.Since)
	}
	if want := time.Date(2026, 2, 1, 23, 59, 59, 999999999, time.UTC); !q.Until.Equal(want) {
		t.Errorf("a date-only until should cover the day: %v", q.Until)
	}

	q, err = kbSearchQuery(SearchDocumentsInput{Query: "x", Until: "2026-02-01T10:00:00Z", RecencyHalfLifeDays: 30}, now)
	if err != nil || !q.Until.Equal(time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)) || q.HalfLifeDays != 30 {
		t.Errorf("RFC3339 until / half life = %+v %v", q, err)
	}
}

func TestKBSearchQueryRejectsBadValuesListingTheValidOnes(t *testing.T) {
	now := time.Now()
	cases := []struct {
		in   SearchDocumentsInput
		want string
	}{
		{SearchDocumentsInput{}, "query is required"},
		{SearchDocumentsInput{Query: "x", Sort: "newest"}, "relevance, updated, created"},
		{SearchDocumentsInput{Query: "x", TagsMode: "some"}, "any, all"},
		{SearchDocumentsInput{Query: "x", Since: "yesterday"}, "RFC3339"},
		{SearchDocumentsInput{Query: "x", Until: "31/12/2026"}, "YYYY-MM-DD"},
		{SearchDocumentsInput{Query: "x", Since: "2026-02-02", Until: "2026-02-01"}, "before since"},
		{SearchDocumentsInput{Query: "x", Limit: -1}, "between 1 and 100"},
		{SearchDocumentsInput{Query: "x", RecencyHalfLifeDays: -2}, "positive"},
		{SearchDocumentsInput{Query: "x", Sort: "created", RecencyHalfLifeDays: 2}, "relevance only"},
		{SearchDocumentsInput{Query: "x", PathPrefix: "../secret"}, "inside the knowledge base"},
	}
	for _, c := range cases {
		if _, err := kbSearchQuery(c.in, now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("kbSearchQuery(%+v) error = %v; want it to contain %q", c.in, err, c.want)
		}
	}
}

func TestKBListQueryMapping(t *testing.T) {
	q, err := kbListQuery(ListDocumentsInput{}, time.Now())
	if err != nil || q.Limit != 50 || q.Sort != "updated" || q.TagsMode != "any" {
		t.Errorf("defaults = %+v %v", q, err)
	}
	q, err = kbListQuery(ListDocumentsInput{Limit: 9999, Sort: "path", Tags: []string{"A B"}}, time.Now())
	if err != nil || q.Limit != kbMaxListLimit || q.Sort != "path" || !reflect.DeepEqual(q.Tags, []string{"a-b"}) {
		t.Errorf("mapping = %+v %v", q, err)
	}
	if _, err := kbListQuery(ListDocumentsInput{Sort: "relevance"}, time.Now()); err == nil || !strings.Contains(err.Error(), "updated, created, path") {
		t.Errorf("relevance is not a listing sort: %v", err)
	}
}

func strp(s string) *string { return &s }

func TestKBMetadataPatchMapping(t *testing.T) {
	tags := []string{"Ops", "ops", " a/b "}
	aliases := []string{" Deploy Guide ", "", "Deploy Guide", "dg"}
	p, err := kbMetadataPatch(UpdateDocumentMetadataInput{
		Tags: &tags, Aliases: &aliases, Title: strp(" T "), Status: strp("Superseded"),
		SupersededBy: strp("v2.md"), ValidUntil: strp("2027-01-01"), ReviewBy: strp(""), Reason: strp("moved"),
	}, "guides/deploy.md")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*p.Tags, []string{"ops", "a/b"}) || !reflect.DeepEqual(*p.Aliases, []string{"Deploy Guide", "dg"}) {
		t.Errorf("tags/aliases = %v %v", *p.Tags, *p.Aliases)
	}
	if !reflect.DeepEqual(*p.Slugs, []string{"guides/deploy", "deploy", "deploy-guide", "dg"}) {
		t.Errorf("slugs = %v", *p.Slugs)
	}
	if *p.Title != "T" || *p.Status != "superseded" || *p.SupersededBy != "v2.md" || *p.Reason != "moved" {
		t.Errorf("scalars = %q %q %q %q", *p.Title, *p.Status, *p.SupersededBy, *p.Reason)
	}
	if p.ValidUntil == nil || *p.ValidUntil == nil || !(**p.ValidUntil).Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("valid_until = %v", p.ValidUntil)
	}
	if p.ReviewBy == nil || *p.ReviewBy != nil {
		t.Errorf("an empty review_by should clear it: %v", p.ReviewBy)
	}

	empty := []string{}
	p, err = kbMetadataPatch(UpdateDocumentMetadataInput{Tags: &empty}, "x.md")
	if err != nil || p.Tags == nil || len(*p.Tags) != 0 || p.Aliases != nil || p.Slugs != nil {
		t.Errorf("clearing tags = %+v %v", p, err)
	}

	for _, c := range []struct {
		in   UpdateDocumentMetadataInput
		want string
	}{
		{UpdateDocumentMetadataInput{}, "nothing to update"},
		{UpdateDocumentMetadataInput{Status: strp("archived")}, "active, draft, outdated, superseded"},
		{UpdateDocumentMetadataInput{Status: strp("")}, "valid values"},
		{UpdateDocumentMetadataInput{ValidUntil: strp("soon")}, "RFC3339"},
		{UpdateDocumentMetadataInput{Title: strp("x"), Reason: strp("why")}, "give status too"},
	} {
		if _, err := kbMetadataPatch(c.in, "x.md"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("kbMetadataPatch(%+v) error = %v; want %q", c.in, err, c.want)
		}
	}
}

func TestKBMarkOutdatedPatch(t *testing.T) {
	p := kbMarkOutdatedPatch(MarkOutdatedInput{})
	if *p.Status != kbmeta.StatusOutdated || p.SupersededBy != nil || p.Reason != nil {
		t.Errorf("outdated patch = %+v", p)
	}
	p = kbMarkOutdatedPatch(MarkOutdatedInput{SupersededBy: " new.md ", Reason: "old"})
	if *p.Status != kbmeta.StatusSuperseded || *p.SupersededBy != "new.md" || *p.Reason != "old" {
		t.Errorf("superseded patch = %+v", p)
	}
}

func TestKBFrontMatterKeysTouchOnlyThePatchedKeys(t *testing.T) {
	raw := "---\ntitle: Kept\ntags: [old] # old tags\nowner: ops # comment\nstatus: archived\nvalid_until: someday\ncreated: 2026-01-02\n---\n# Heading\n\nbody [[x]]\n"
	newTags := []string{"new", "a/b"}
	patch := storage.KBMetadataPatch{Tags: &newTags}
	set, remove := kbFrontMatterKeys(raw, patch)
	out := kbmeta.SetFrontMatterKeys(raw, set, remove)
	p := kbmeta.Parse(out)
	if !reflect.DeepEqual(p.Tags, newTags) || p.Title != "Kept" || p.Extra["owner"] != "ops" {
		t.Errorf("rewritten front matter = %+v\n%s", p, out)
	}
	// Keys the patch does not touch stay as written, even values Parse
	// cannot read, with their comments.
	for _, keep := range []string{"owner: ops # comment", "status: archived", "valid_until: someday", "created: 2026-01-02", "title: Kept"} {
		if !strings.Contains(out, keep) {
			t.Errorf("untouched %q lost:\n%s", keep, out)
		}
	}
	if p.CreatedAt == nil || !p.CreatedAt.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("created lost: %s", out)
	}
	if !strings.HasSuffix(out, "# Heading\n\nbody [[x]]\n") {
		t.Errorf("body changed: %q", out)
	}

	// Status, dates and superseded_by set and clear their keys.
	status, by := "superseded", "new.md"
	var noDate *time.Time
	review := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	reviewPtr := &review
	set, remove = kbFrontMatterKeys(raw, storage.KBMetadataPatch{Status: &status, SupersededBy: &by, ValidUntil: &noDate, ReviewBy: &reviewPtr})
	out = kbmeta.SetFrontMatterKeys(raw, set, remove)
	p = kbmeta.Parse(out)
	if p.Status != "superseded" || p.SupersededBy != "new.md" || p.ValidUntil != nil || p.ReviewBy == nil || !p.ReviewBy.Equal(review) {
		t.Errorf("status/dates not written: %+v\n%s", p, out)
	}
	if strings.Contains(out, "valid_until") || !strings.Contains(out, "owner: ops # comment") {
		t.Errorf("valid_until not removed or another key touched:\n%s", out)
	}

	// A title that comes from the heading is not copied into the front
	// matter, and active (the default) is not written.
	raw = "# Only Heading\n\ntext\n"
	title, active := "Only Heading", kbmeta.StatusActive
	set, remove = kbFrontMatterKeys(raw, storage.KBMetadataPatch{Title: &title, Status: &active, Tags: &newTags})
	out = kbmeta.SetFrontMatterKeys(raw, set, remove)
	if strings.Contains(out, "title:") || strings.Contains(out, "status:") || !strings.Contains(out, "tags:") || !strings.HasSuffix(out, raw) {
		t.Errorf("heading title or default status copied, or body changed:\n%s", out)
	}
}

func TestKBRevertPatchRestoresTheTouchedFields(t *testing.T) {
	until := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	cur := &storage.KBDoc{Title: "T", Tags: []string{"a"}, Status: "active", ValidUntil: &until, ContentHash: "h0"}
	tags, status, hash := []string{"b"}, "outdated", "h1"
	r := kbRevertPatch(cur, storage.KBMetadataPatch{Tags: &tags, Status: &status, ContentHash: &hash})
	if r.Tags == nil || !reflect.DeepEqual(*r.Tags, []string{"a"}) || r.Status == nil || *r.Status != "active" ||
		r.ContentHash == nil || *r.ContentHash != "h0" {
		t.Errorf("revert patch = %+v", r)
	}
	if r.Title != nil || r.ValidUntil != nil || r.Aliases != nil || r.Reason != nil {
		t.Errorf("revert patch touches fields the patch did not: %+v", r)
	}
}

// noKBStorage is a storage without the v17 document store.
type noKBStorage struct{ storage.StorageWithStats }

func TestKBToolsFailClosedWithoutTheDocumentStore(t *testing.T) {
	tm := &ToolManager{storage: noKBStorage{}}
	handlers := map[string]func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error){
		"add":     tm.addDocumentHandler,
		"search":  tm.searchDocumentsHandler,
		"get":     tm.getDocumentHandler,
		"delete":  tm.deleteDocumentHandler,
		"update":  tm.updateDocumentMetadataHandler,
		"outdate": tm.markOutdatedHandler,
		"related": tm.relatedDocumentsHandler,
		"list":    tm.listDocumentsHandler,
	}
	raw, _ := json.Marshal(map[string]interface{}{"file_path": "x.md", "content": "x", "query": "x"})
	for name, h := range handlers {
		_, err := h(context.Background(), &protocol.CallToolRequest{RawArguments: raw})
		if err == nil || !strings.Contains(err.Error(), "KBDocumentStore") {
			t.Errorf("%s: error = %v; want the missing document store", name, err)
		}
	}
}

func TestKBToolsAreRegisteredWithHelp(t *testing.T) {
	tm := &ToolManager{}
	var names []string
	err := tm.RegisterKBToolsWith(func(name string, tool *protocol.Tool, _ func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error {
		if tool == nil || tool.Name != name {
			t.Errorf("tool %s: %+v", name, tool)
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kb_add_document", "kb_search_documents", "kb_get_document", "kb_delete_document",
		"kb_update_document_metadata", "kb_mark_outdated", "kb_related_documents", "kb_list_documents"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("registered %v, want %v", names, want)
	}
	group, _ := readDocFile("docs/kb_group.txt")
	for _, n := range names {
		doc, err := readDocFile("docs/tools/" + n + ".txt")
		if err != nil || !strings.Contains(doc, "TOOL: "+n) || !strings.Contains(doc, "PURPOSE") {
			t.Errorf("help for %s missing or incomplete: %v", n, err)
		}
		if !strings.Contains(group, n) {
			t.Errorf("kb_group.txt does not mention %s", n)
		}
	}
}
