package kbmeta

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRenderEmpty(t *testing.T) {
	for _, body := range []string{"", "body\n", "---\nx\n"} {
		if got := Render(FrontMatterFields{}, body); got != body {
			t.Errorf("Render(zero, %q) = %q", body, got)
		}
		if got := Render(FrontMatterFields{Extra: map[string]any{"title": "x", "n": nil}}, body); got != body {
			t.Errorf("Render(known/nil extra, %q) = %q", body, got)
		}
	}
}

func TestRenderOrder(t *testing.T) {
	loc := time.FixedZone("x", 2*3600)
	f := FrontMatterFields{
		Title:        "A: title",
		Tags:         []string{"a", "b/c"},
		Aliases:      []string{"Al"},
		Status:       "Outdated",
		SupersededBy: "new.md",
		ValidUntil:   date(2025, 1, 1),
		ReviewBy:     date(2024, 6, 1),
		CreatedAt:    ptr(time.Date(2023, 1, 1, 12, 0, 0, 0, loc)),
		UpdatedAt:    date(2024, 1, 2),
		Extra:        map[string]any{"zeta": 1, "alpha": "x", "date": "dropped"},
	}
	want := "---\n" +
		"title: 'A: title'\n" +
		"tags:\n  - a\n  - b/c\n" +
		"aliases:\n  - Al\n" +
		"status: outdated\n" +
		"superseded_by: new.md\n" +
		"valid_until: \"2025-01-01T00:00:00Z\"\n" +
		"review_by: \"2024-06-01T00:00:00Z\"\n" +
		"created: \"2023-01-01T10:00:00Z\"\n" +
		"updated: \"2024-01-02T00:00:00Z\"\n" +
		"alpha: x\n" +
		"zeta: 1\n" +
		"---\nbody"
	if got := Render(f, "body"); got != want {
		t.Errorf("Render =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderParseRoundTrip(t *testing.T) {
	f := FrontMatterFields{
		Title:        "Round: trip #1",
		Tags:         []string{"go", "a/b"},
		Aliases:      []string{"RT", "yes"},
		Status:       StatusSuperseded,
		SupersededBy: "notes/next.md",
		ValidUntil:   date(2030, 1, 1),
		ReviewBy:     ptr(time.Date(2029, 2, 3, 4, 5, 6, 0, time.UTC)),
		CreatedAt:    date(2020, 1, 1),
		UpdatedAt:    date(2021, 1, 1),
		Extra: map[string]any{
			"author": "Ann",
			"n":      3,
			"nested": map[string]any{"k": []any{"x", true}},
			"null":   "null",
			"looks":  "2024-01-01",
		},
	}
	body := "# Heading\n\n[[link]]\n"
	p := Parse(Render(f, body))
	if !p.HasFrontMatter || p.FrontMatterError != "" || len(p.Warnings) != 0 {
		t.Fatalf("Parse(Render) = %+v", p)
	}
	if p.Body != body || p.Title != f.Title || !reflect.DeepEqual(p.Tags, f.Tags) ||
		!reflect.DeepEqual(p.Aliases, f.Aliases) || p.Status != f.Status || p.SupersededBy != f.SupersededBy {
		t.Errorf("round trip mismatch: %+v", p)
	}
	for _, d := range [][2]*time.Time{{p.ValidUntil, f.ValidUntil}, {p.ReviewBy, f.ReviewBy}, {p.CreatedAt, f.CreatedAt}, {p.UpdatedAt, f.UpdatedAt}} {
		if !eqTime(d[0], d[1]) {
			t.Errorf("date %v, want %v", d[0], d[1])
		}
	}
	if !reflect.DeepEqual(p.Extra, f.Extra) {
		t.Errorf("Extra = %#v, want %#v", p.Extra, f.Extra)
	}
}

func TestSetFrontMatter(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		fields FrontMatterFields
		want   string
	}{
		{
			name:   "no front matter, nothing to set",
			raw:    "body\n",
			fields: FrontMatterFields{},
			want:   "body\n",
		},
		{
			name:   "add block to plain document",
			raw:    "body\n",
			fields: FrontMatterFields{Tags: []string{"x"}},
			want:   "---\ntags:\n  - x\n---\nbody\n",
		},
		{
			name:   "replace known keys in place, keep unknown, keep body",
			raw:    "---\ntitle: Old\ntags: [a]\nauthor: Ann\ncreated_at: 2020-01-01\n---\n\n  body with spaces  \r\nmore",
			fields: FrontMatterFields{Title: "New", Status: StatusOutdated},
			want:   "---\ntitle: New\nauthor: Ann\nstatus: outdated\n---\n\n  body with spaces  \r\nmore",
		},
		{
			name:   "extra merge, fields win, nil removes",
			raw:    "---\na: 1\nb: 2\nc: 3\n---\nB",
			fields: FrontMatterFields{Extra: map[string]any{"b": "two", "c": nil, "d": 4}},
			want:   "---\na: 1\nb: two\nd: 4\n---\nB",
		},
		{
			name:   "removing everything leaves the body",
			raw:    "---\ntitle: T\ntags: [a]\n---\nB",
			fields: FrontMatterFields{},
			want:   "B",
		},
		{
			name:   "invalid yaml becomes body",
			raw:    "---\nbad: [\n---\nB",
			fields: FrontMatterFields{Title: "T"},
			want:   "---\ntitle: T\n---\n---\nbad: [\n---\nB",
		},
		{
			name:   "CRLF block",
			raw:    "---\r\nk: v\r\ntitle: x\r\n---\r\nB\r\n",
			fields: FrontMatterFields{Title: "y"},
			want:   "---\nk: v\ntitle: \"y\"\n---\nB\r\n",
		},
		{
			name:   "BOM and blank lines before block are dropped",
			raw:    "\uFEFF\n---\nk: v\n---\nB",
			fields: FrontMatterFields{},
			want:   "---\nk: v\n---\nB",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SetFrontMatter(tc.raw, tc.fields)
			if got != tc.want {
				t.Errorf("SetFrontMatter =\n%q\nwant\n%q", got, tc.want)
			}
			// Idempotent: applying the same fields again changes nothing.
			if again := SetFrontMatter(got, tc.fields); again != got && !strings.Contains(tc.name, "invalid") {
				t.Errorf("not idempotent:\n%q\n%q", got, again)
			}
		})
	}
}

func TestSetFrontMatterKeepsBodyAfterParse(t *testing.T) {
	raw := "---\ntitle: T\nx: [1, 2]\n---\nline\n```\n[[code]]\n```\n"
	out := SetFrontMatter(raw, FrontMatterFields{Tags: []string{"n"}})
	p := Parse(out)
	if p.Body != Parse(raw).Body {
		t.Errorf("body changed: %q", p.Body)
	}
	if p.Title != "" || !reflect.DeepEqual(p.Tags, []string{"n"}) {
		t.Errorf("known keys not replaced: %+v", p)
	}
	if !reflect.DeepEqual(p.Extra, map[string]any{"x": []any{1, 2}}) {
		t.Errorf("Extra = %#v", p.Extra)
	}
}

func TestSetFrontMatterKeys(t *testing.T) {
	day := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		raw    string
		set    map[string]any
		remove []string
		want   string
	}{
		{
			name: "values Parse cannot read survive an unrelated change",
			raw:  "---\nstatus: archived\ndate: Q3 2025\ntitle: [a, b]\nauthor: Ann\n---\nB",
			set:  map[string]any{"tags": []string{"x"}},
			want: "---\nstatus: archived\ndate: Q3 2025\ntitle: [a, b]\nauthor: Ann\ntags:\n  - x\n---\nB",
		},
		{
			name: "comments and order are kept",
			raw:  "---\n# head comment\nzeta: 1 # why\ntitle: Old # line\nalpha: 2\n---\nB",
			set:  map[string]any{"title": "New"},
			want: "---\n# head comment\nzeta: 1 # why\ntitle: New # line\nalpha: 2\n---\nB",
		},
		{
			name:   "remove only what is asked",
			raw:    "---\ntitle: T\nstatus: archived\nk: v\n---\nB",
			remove: []string{"title"},
			want:   "---\nstatus: archived\nk: v\n---\nB",
		},
		{
			name: "legacy date spelling replaced in place by the canonical key",
			raw:  "---\na: 1\ncreated_at: 2020-01-01\nb: 2\ndate: 2019-01-01\nupdated_at: x\n---\nB",
			set:  map[string]any{"created": day, "updated_at": day},
			want: "---\na: 1\ncreated: \"2026-11-28T00:00:00Z\"\nb: 2\nupdated: \"2026-11-28T00:00:00Z\"\n---\nB",
		},
		{
			name:   "removing a date removes every spelling",
			raw:    "---\ndate: Q3\ncreated: 2020-01-01\nk: v\n---\nB",
			remove: []string{"created"},
			want:   "---\nk: v\n---\nB",
		},
		{
			name: "flow sequences stay flow",
			raw:  "---\ntags: [a, b]\n---\nB",
			set:  map[string]any{"tags": []string{"c", "d"}},
			want: "---\ntags: [c, d]\n---\nB",
		},
		{
			name: "new keys in render order then by name",
			raw:  "B",
			set:  map[string]any{"zz": "1", "status": "draft", "aa": "2", "title": "T"},
			want: "---\ntitle: T\nstatus: draft\naa: \"2\"\nzz: \"1\"\n---\nB",
		},
		{
			name: "nil set value removes",
			raw:  "---\nk: v\nj: w\n---\nB",
			set:  map[string]any{"k": nil},
			want: "---\nj: w\n---\nB",
		},
		{
			name: "empty block",
			raw:  "---\n---\nB",
			set:  map[string]any{"title": "T"},
			want: "---\ntitle: T\n---\nB",
		},
		{
			name: "a block that is not a mapping is body",
			raw:  "---\n- a\n---\nB",
			set:  map[string]any{"title": "T"},
			want: "---\ntitle: T\n---\n---\n- a\n---\nB",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SetFrontMatterKeys(tc.raw, tc.set, tc.remove)
			if got != tc.want {
				t.Errorf("SetFrontMatterKeys =\n%q\nwant\n%q", got, tc.want)
			}
			if strings.Contains(tc.name, "not a mapping") {
				return
			}
			if again := SetFrontMatterKeys(got, tc.set, tc.remove); again != got {
				t.Errorf("not idempotent:\n%q\n%q", got, again)
			}
		})
	}
}

// TestSetFrontMatterKeysParsesBack: a changed date reads back through Parse
// and a value Parse rejected is still there, byte for byte.
func TestSetFrontMatterKeysParsesBack(t *testing.T) {
	raw := "---\nstatus: archived\ncreated_at: 2020-01-01\n---\nB"
	day := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	out := SetFrontMatterKeys(raw, map[string]any{"review_by": day}, nil)
	p := Parse(out)
	if p.ReviewBy == nil || !p.ReviewBy.Equal(day) {
		t.Errorf("review_by = %v", p.ReviewBy)
	}
	if p.CreatedAt == nil || !p.CreatedAt.Equal(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("created = %v", p.CreatedAt)
	}
	if !strings.Contains(out, "status: archived\n") {
		t.Errorf("unparsed status lost: %q", out)
	}
}
