package kbmeta

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func date(y int, m time.Month, d int) *time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func eqTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func TestParseFrontMatter(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		body      string
		hasFM     bool
		fmErr     bool
		title     string
		tags      []string
		aliases   []string
		status    string
		supBy     string
		valid     *time.Time
		review    *time.Time
		created   *time.Time
		updated   *time.Time
		extra     map[string]any
		nWarnings int
	}{
		{
			name:  "no front matter",
			raw:   "# Hello\n\ntext\n",
			body:  "# Hello\n\ntext\n",
			title: "Hello",
		},
		{
			name:  "all known keys",
			raw:   "---\ntitle: My Doc\ntags: [Go, \"web dev\", go]\naliases:\n  - Doc\n  - ' Doc '\n  - Other\nstatus: Superseded\nsuperseded_by: notes/new.md\nvalid_until: 2025-01-01\nreview_by: \"2024-06-01T10:00:00+02:00\"\ncreated: 2023-05-01\nupdated_at: 2024-02-03T04:05:06.789Z\n---\n# Heading\nbody\n",
			body:  "# Heading\nbody\n",
			hasFM: true, title: "My Doc",
			tags:    []string{"go", "web-dev"},
			aliases: []string{"Doc", "Other"},
			status:  StatusSuperseded, supBy: "notes/new.md",
			valid:   date(2025, 1, 1),
			review:  ptr(time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)),
			created: date(2023, 5, 1),
			updated: ptr(time.Date(2024, 2, 3, 4, 5, 6, 789000000, time.UTC)),
		},
		{
			name:  "comma separated tags and aliases",
			raw:   "---\ntags: \"a, B ,#c,,a/b\"\naliases: x, y\n---\nbody",
			body:  "body",
			hasFM: true, tags: []string{"a", "b", "c", "a/b"}, aliases: []string{"x", "y"},
		},
		{
			name:  "created precedence and date alias",
			raw:   "---\ndate: 2020-01-01\ncreated_at: 2021-01-01\n---\n",
			hasFM: true, created: date(2021, 1, 1),
		},
		{
			name:  "created wins over created_at",
			raw:   "---\ncreated: 2022-01-01\ncreated_at: 2021-01-01\nupdated: 2022-02-02\n---\n",
			hasFM: true, created: date(2022, 1, 1), updated: date(2022, 2, 2),
		},
		{
			name: "invalid known values dropped with warnings",
			raw:  "---\nstatus: archived\nvalid_until: tomorrow\nreview_by: 12\ntitle: [a, b]\n---\n# H\n",
			body: "# H\n", hasFM: true, title: "H", nWarnings: 4,
		},
		{
			name:  "invalid date falls back to next key",
			raw:   "---\ncreated: nope\ndate: 2020-03-04\n---\n",
			hasFM: true, created: date(2020, 3, 4), nWarnings: 1,
		},
		{
			name: "unknown keys to extra",
			raw:  "---\nauthor: Ann\ncount: 3\nnested:\n  a: 1\n  list: [x, {y: 2}]\n1: one\n---\nB",
			body: "B", hasFM: true,
			extra: map[string]any{
				"author": "Ann",
				"count":  3,
				"nested": map[string]any{"a": 1, "list": []any{"x", map[string]any{"y": 2}}},
				"1":      "one",
			},
		},
		{
			name: "invalid yaml",
			raw:  "---\ntitle: [unclosed\n---\n# Real\n",
			body: "---\ntitle: [unclosed\n---\n# Real\n", fmErr: true, title: "Real",
		},
		{
			name: "yaml not a mapping",
			raw:  "---\n- a\n- b\n---\nbody",
			body: "---\n- a\n- b\n---\nbody", fmErr: true,
		},
		{
			name: "duplicate key is invalid",
			raw:  "---\ntitle: a\ntitle: b\n---\nbody",
			body: "---\ntitle: a\ntitle: b\n---\nbody", fmErr: true,
		},
		{
			name: "empty block",
			raw:  "---\n---\nbody\n",
			body: "body\n", hasFM: true,
		},
		{
			name: "empty body after block",
			raw:  "---\ntitle: T\n---\n",
			body: "", hasFM: true, title: "T",
		},
		{
			name: "closing without trailing newline",
			raw:  "---\ntitle: T\n---",
			body: "", hasFM: true, title: "T",
		},
		{
			name: "dots close the block",
			raw:  "---\ntitle: T\n...\nrest",
			body: "rest", hasFM: true, title: "T",
		},
		{
			name: "leading BOM and blank lines",
			raw:  "\uFEFF\n  \n---\ntitle: T\n---\nrest",
			body: "rest", hasFM: true, title: "T",
		},
		{
			name: "CRLF line endings",
			raw:  "---\r\ntitle: T\r\ntags:\r\n  - a\r\n---\r\nline1\r\n# H\r\n",
			body: "line1\r\n# H\r\n", hasFM: true, title: "T", tags: []string{"a"},
		},
		{
			name: "heading title with CRLF",
			raw:  "intro\r\n# Title Here\r\n",
			body: "intro\r\n# Title Here\r\n", title: "Title Here",
		},
		{
			name: "only dashes",
			raw:  "---",
			body: "---",
		},
		{
			name: "only dashes and newline",
			raw:  "---\n",
			body: "---\n",
		},
		{
			name: "unterminated block",
			raw:  "---\ntitle: T\nno close\n",
			body: "---\ntitle: T\nno close\n",
		},
		{
			name: "dashes not on first content line",
			raw:  "text\n---\ntitle: T\n---\n",
			body: "text\n---\ntitle: T\n---\n",
		},
		{
			name: "four dashes is not a delimiter",
			raw:  "----\ntitle: T\n----\n",
			body: "----\ntitle: T\n----\n",
		},
		{
			name: "empty input",
			raw:  "",
			body: "",
		},
		{
			name:  "status case-insensitive and padded",
			raw:   "---\nstatus: ' DRAFT '\n---\n",
			hasFM: true, status: StatusDraft,
		},
		{
			name: "null values ignored",
			raw:  "---\ntitle:\ntags:\nstatus: ~\n---\n# H\n",
			body: "# H\n", hasFM: true, title: "H",
		},
		{
			name:  "numeric title",
			raw:   "---\ntitle: 2024\n---\n",
			hasFM: true, title: "2024",
		},
		{
			name: "heading inside code fence ignored",
			raw:  "```\n# not\n```\n# Yes ##\n",
			body: "```\n# not\n```\n# Yes ##\n", title: "Yes",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := Parse(tc.raw)
			if p.Body != tc.body {
				t.Errorf("Body = %q, want %q", p.Body, tc.body)
			}
			if p.HasFrontMatter != tc.hasFM {
				t.Errorf("HasFrontMatter = %v, want %v", p.HasFrontMatter, tc.hasFM)
			}
			if (p.FrontMatterError != "") != tc.fmErr {
				t.Errorf("FrontMatterError = %q, want error %v", p.FrontMatterError, tc.fmErr)
			}
			if p.Title != tc.title {
				t.Errorf("Title = %q, want %q", p.Title, tc.title)
			}
			if !reflect.DeepEqual(p.Tags, tc.tags) {
				t.Errorf("Tags = %#v, want %#v", p.Tags, tc.tags)
			}
			if !reflect.DeepEqual(p.Aliases, tc.aliases) {
				t.Errorf("Aliases = %#v, want %#v", p.Aliases, tc.aliases)
			}
			if p.Status != tc.status || p.SupersededBy != tc.supBy {
				t.Errorf("Status/SupersededBy = %q/%q, want %q/%q", p.Status, p.SupersededBy, tc.status, tc.supBy)
			}
			for _, d := range []struct {
				name      string
				got, want *time.Time
			}{
				{"ValidUntil", p.ValidUntil, tc.valid},
				{"ReviewBy", p.ReviewBy, tc.review},
				{"CreatedAt", p.CreatedAt, tc.created},
				{"UpdatedAt", p.UpdatedAt, tc.updated},
			} {
				if !eqTime(d.got, d.want) {
					t.Errorf("%s = %v, want %v", d.name, d.got, d.want)
				}
				if d.got != nil && d.got.Location() != time.UTC {
					t.Errorf("%s not UTC: %v", d.name, d.got)
				}
			}
			if !reflect.DeepEqual(p.Extra, tc.extra) {
				t.Errorf("Extra = %#v, want %#v", p.Extra, tc.extra)
			}
			if len(p.Warnings) != tc.nWarnings {
				t.Errorf("Warnings = %q, want %d", p.Warnings, tc.nWarnings)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestParseExtraIsJSONSafe(t *testing.T) {
	raw := "---\nwhen: !!timestamp 2024-01-02T03:04:05Z\nm: {1: {2: [a, {3: x}]}}\ninf: .inf\nnan: .nan\n---\n"
	p := Parse(raw)
	if p.FrontMatterError != "" {
		t.Fatalf("unexpected error %q", p.FrontMatterError)
	}
	if _, err := json.Marshal(p.Extra); err != nil {
		t.Fatalf("Extra not JSON-safe: %v (%#v)", err, p.Extra)
	}
	if s, ok := p.Extra["when"].(string); !ok || s != "2024-01-02T03:04:05Z" {
		t.Errorf("when = %#v, want RFC3339 string", p.Extra["when"])
	}
	m, ok := p.Extra["m"].(map[string]any)
	if !ok {
		t.Fatalf("m = %T, want map[string]any", p.Extra["m"])
	}
	if _, ok := m["1"].(map[string]any); !ok {
		t.Errorf("m[1] = %T, want map[string]any", m["1"])
	}
}

func TestParseLinksUseBody(t *testing.T) {
	p := Parse("---\ntitle: \"[[not-a-link]]\"\n---\nsee [[Other Doc|that]]\n")
	if len(p.Links) != 1 || p.Links[0].TargetSlug != "other-doc" || p.Links[0].Label != "that" {
		t.Fatalf("Links = %+v", p.Links)
	}
}

func TestParseNeverPanics(t *testing.T) {
	inputs := []string{
		"", "-", "--", "---", "---\n", "---\r\n", "---\n---", "---\r\n---\r\n", "\uFEFF---\n---\n",
		"---\n...\n", "...\n", "---\n:\n---\n", "---\n&a [*a]\n---\n", "---\n*undefined\n---\n",
		"---\n\t\tbad: indent\n---\n", "---\n? [a, b]\n: c\n---\n", "---\n!!binary aGVsbG8=\n---\n",
		"---\nkey: !!binary aGVsbG8=\n---\n", "---\na: &x {b: *x}\n---\n",
		"[[", "]]", "[[]]", "[[|]]", "[[#]]", "[[a#]]", "[[a|]]", "`", "``", "```", "~~~\n[[x]]",
		"`[[a]]", "[[a]]`", "\x00\xff\xfe", strings.Repeat("[[a]]", 1000), strings.Repeat("`", 1000),
		strings.Repeat("---\n", 100), "# ", "#", "#\n# \n",
	}
	for _, in := range inputs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("Parse(%q) panicked: %v", in, r)
				}
			}()
			p := Parse(in)
			if !p.HasFrontMatter && p.Body != in {
				t.Errorf("Parse(%q).Body = %q without front matter", in, p.Body)
			}
		}()
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"---\ntitle: a\n---\n[[b]]", "```\n[[x]]\n```", "---\r\n---\r\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p := Parse(s)
		if !p.HasFrontMatter && p.Body != s {
			t.Fatalf("body changed without front matter")
		}
		_ = SetFrontMatter(s, FrontMatterFields{Title: "t"})
	})
}

func TestParseDate(t *testing.T) {
	tests := []struct {
		in   string
		want time.Time
		err  bool
	}{
		{in: "2024-01-02", want: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)},
		{in: " 2024-01-02 ", want: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)},
		{in: "2024-01-02T03:04:05Z", want: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)},
		{in: "2024-01-02T03:04:05+01:00", want: time.Date(2024, 1, 2, 2, 4, 5, 0, time.UTC)},
		{in: "2024-01-02T03:04:05.123456789Z", want: time.Date(2024, 1, 2, 3, 4, 5, 123456789, time.UTC)},
		{in: "", err: true},
		{in: "2024-13-01", err: true},
		{in: "02/01/2024", err: true},
		{in: "2024-01-02T03:04:05", err: true},
	}
	for _, tc := range tests {
		got, err := ParseDate(tc.in)
		if (err != nil) != tc.err {
			t.Errorf("ParseDate(%q) err = %v, want err %v", tc.in, err, tc.err)
			continue
		}
		if err == nil && (!got.Equal(tc.want) || got.Location() != time.UTC) {
			t.Errorf("ParseDate(%q) = %v, want %v UTC", tc.in, got, tc.want)
		}
	}
}

func TestValidStatus(t *testing.T) {
	for _, s := range []string{StatusActive, StatusDraft, StatusOutdated, StatusSuperseded} {
		if !ValidStatus(s) {
			t.Errorf("ValidStatus(%q) = false", s)
		}
	}
	for _, s := range []string{"", "Active", "archived", " draft"} {
		if ValidStatus(s) {
			t.Errorf("ValidStatus(%q) = true", s)
		}
	}
}
