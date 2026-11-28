package kbmeta

import (
	"errors"
	"reflect"
	"testing"
)

func TestNormalizeTag(t *testing.T) {
	tests := map[string]string{
		"":                 "",
		"   ":              "",
		"#":                "",
		"Go":               "go",
		"  #Go ":           "go",
		"##double":         "double",
		"web dev":          "web-dev",
		"web \t  dev":      "web-dev",
		"a/b/c":            "a/b/c",
		"/a//b/":           "a/b",
		"a / b":            "a/b",
		"Project/Sub Area": "project/sub-area",
		"///":              "",
		"ÁRBOL":            "árbol",
		"already-dashed":   "already-dashed",
	}
	for in, want := range tests {
		if got := NormalizeTag(in); got != want {
			t.Errorf("NormalizeTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeTags(t *testing.T) {
	tests := []struct {
		in, want []string
	}{
		{nil, nil},
		{[]string{"", " ", "#"}, nil},
		{[]string{"B", "a", "b", "#A", "c d"}, []string{"b", "a", "c-d"}},
		{[]string{"x/y", "/x/y/"}, []string{"x/y"}},
	}
	for _, tc := range tests {
		if got := NormalizeTags(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("NormalizeTags(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestTagIndex(t *testing.T) {
	tests := []struct {
		in, want []string
	}{
		{nil, nil},
		{[]string{"a/b/c"}, []string{"a", "a/b", "a/b/c"}},
		{[]string{"x", "a/b", "a/c", "a"}, []string{"x", "a", "a/b", "a/c"}},
		{[]string{"A/B", "a/b/c"}, []string{"a", "a/b", "a/b/c"}},
		{[]string{"", "/"}, nil},
	}
	for _, tc := range tests {
		if got := TagIndex(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("TagIndex(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeSlug(t *testing.T) {
	tests := map[string]string{
		"":                        "",
		"  ":                      "",
		"/":                       "",
		"Hello World":             "hello-world",
		"hello_world":             "hello-world",
		"hello - _ world":         "hello-world",
		"Notes/My Note.md":        "notes/my-note",
		"notes/x.markdown":        "notes/x",
		"notes/x.MDX":             "notes/x",
		"notes/x.md.md":           "notes/x.md",
		"notes/x.txt":             "notes/x.txt",
		"/notes/x/":               "notes/x",
		"notes/ x":                "notes/x",
		"notes- /-x":              "notes/x",
		"a//b":                    "a/b",
		"./a/./b":                 "a/b",
		"-lead-":                  "lead",
		"ADR 0001 — Decision":     "adr-0001-—-decision",
		"  Mixed_Case  Thing.md ": "mixed-case-thing",
	}
	for in, want := range tests {
		if got := NormalizeSlug(in); got != want {
			t.Errorf("NormalizeSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugs(t *testing.T) {
	tests := []struct {
		path    string
		aliases []string
		want    []string
	}{
		{"notes/My Note.md", nil, []string{"notes/my-note", "my-note"}},
		{"top.md", []string{"Top", "Other Name", ""}, []string{"top", "other-name"}},
		{"a/b/c.md", []string{"c", "a/b/c"}, []string{"a/b/c", "c"}},
		{`win\dir\x.md`, nil, []string{"win/dir/x", "x"}},
		{"", []string{"alias"}, []string{"alias"}},
	}
	for _, tc := range tests {
		if got := Slugs(tc.path, tc.aliases); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Slugs(%q, %q) = %#v, want %#v", tc.path, tc.aliases, got, tc.want)
		}
	}
}

func TestCanonicalPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
		err  bool
	}{
		{in: "notes/x", want: "notes/x.md"},
		{in: "notes/x.md", want: "notes/x.md"},
		{in: "Notes/X.MD", want: "Notes/X.MD"},
		{in: "notes/x.txt", want: "notes/x.txt.md"},
		{in: "data.txt", want: "data.txt.md"},
		{in: "notes/v1.2", want: "notes/v1.2.md"},
		{in: "notes/x.markdown", want: "notes/x.markdown"},
		{in: "notes/x.MDX", want: "notes/x.MDX"},
		{in: "notes/x.Markdown", want: "notes/x.Markdown"},
		{in: "notes/x.mdown", want: "notes/x.mdown.md"},
		{in: "./notes/x", want: "notes/x.md"},
		{in: "notes//./x", want: "notes/x.md"},
		{in: `notes\sub\x`, want: "notes/sub/x.md"},
		{in: "a/b/../c", want: "a/c.md"},
		{in: "a/..b", want: "a/..b.md"},
		{in: "dir.v2/file", want: "dir.v2/file.md"},
		{in: "x/", want: "x.md"},
		{in: "", err: true},
		{in: "   ", err: true},
		{in: ".", err: true},
		{in: "./", err: true},
		{in: "a/..", err: true},
		{in: "..", err: true},
		{in: "../x", err: true},
		{in: "a/../../x", err: true},
		{in: `..\x`, err: true},
		{in: "/etc/passwd", err: true},
		{in: `\abs`, err: true},
		{in: `\\server\share\x`, err: true},
		{in: "C:/x", err: true},
		{in: `c:\x`, err: true},
		{in: "C:x", err: true},
		{in: "a\x00b", err: true},
	}
	for _, tc := range tests {
		got, err := CanonicalPath(tc.in)
		if (err != nil) != tc.err {
			t.Errorf("CanonicalPath(%q) = %q, %v; want err %v", tc.in, got, err, tc.err)
			continue
		}
		if err != nil {
			if !errors.Is(err, ErrInvalidPath) {
				t.Errorf("CanonicalPath(%q) error %v does not wrap ErrInvalidPath", tc.in, err)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("CanonicalPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
