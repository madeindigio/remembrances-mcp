package kbmeta

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
)

// NormalizeTag trims t, strips a leading "#", lowercases it, turns inner
// whitespace runs into "-" and cleans the "/" hierarchy separators (no empty
// segments, no leading or trailing "/"). Whitespace around "/" is dropped.
// It returns "" for an empty tag.
func NormalizeTag(t string) string {
	t = strings.TrimSpace(t)
	t = strings.TrimLeft(t, "#")
	t = strings.ToLower(strings.TrimSpace(t))
	if t == "" {
		return ""
	}
	parts := strings.Split(t, "/")
	segs := parts[:0]
	for _, p := range parts {
		p = strings.Join(strings.Fields(p), "-")
		if p != "" {
			segs = append(segs, p)
		}
	}
	return strings.Join(segs, "/")
}

// NormalizeTags normalises every tag, drops empties and duplicates, and
// keeps the first-seen order.
func NormalizeTags(tags []string) []string {
	var out []string
	seen := make(map[string]bool, len(tags))
	for _, t := range tags {
		n := NormalizeTag(t)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// TagIndex returns the normalised tags plus every ancestor of hierarchical
// ones ("a/b/c" gives "a", "a/b", "a/b/c"), deduped, in stable order
// (ancestors right before the tag that introduced them).
func TagIndex(tags []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, t := range NormalizeTags(tags) {
		for i := 0; i <= len(t); i++ {
			if i < len(t) && t[i] != '/' {
				continue
			}
			prefix := t[:i]
			if !seen[prefix] {
				seen[prefix] = true
				out = append(out, prefix)
			}
		}
	}
	return out
}

var slugExtensions = []string{".markdown", ".mdx", ".md"}

// NormalizeSlug turns a link target, path or alias into its slug: lowercase,
// trimmed, no leading or trailing "/", no trailing .md/.markdown/.mdx, runs
// of whitespace, "_" and "-" collapsed to one "-", "/" kept as the
// separator with empty and "." segments dropped and "-" trimmed at segment
// edges.
func NormalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, "/")
	for _, ext := range slugExtensions {
		if strings.HasSuffix(s, ext) {
			s = strings.TrimSuffix(s, ext)
			break
		}
	}
	var b strings.Builder
	b.Grow(len(s))
	sep := false // pending "-"
	for _, r := range s {
		if unicode.IsSpace(r) || r == '_' || r == '-' {
			sep = true
			continue
		}
		if sep {
			b.WriteByte('-')
			sep = false
		}
		b.WriteRune(r)
	}
	parts := strings.Split(b.String(), "/")
	segs := parts[:0]
	for _, p := range parts {
		p = strings.Trim(p, "-")
		if p == "" || p == "." {
			continue
		}
		segs = append(segs, p)
	}
	return strings.Join(segs, "/")
}

// Slugs returns the slugs a document answers to, in resolution precedence:
// the path slug, the basename slug (when different), then the alias slugs.
// Empties and duplicates are dropped.
func Slugs(filePath string, aliases []string) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	p := strings.ReplaceAll(filePath, "\\", "/")
	add(NormalizeSlug(p))
	add(NormalizeSlug(path.Base(strings.TrimRight(p, "/"))))
	for _, a := range aliases {
		add(NormalizeSlug(a))
	}
	return out
}

// ErrInvalidPath is wrapped by every CanonicalPath error.
var ErrInvalidPath = errors.New("kbmeta: invalid document path")

// CanonicalPath returns the canonical KB key of a path relative to the KB
// root: "/"-separated, cleaned, without a leading "./", with ".md" appended
// unless the last segment already ends in ".md", ".markdown" or ".mdx"
// (case-insensitive), so "notes/v1.2" is "notes/v1.2.md" and "data.txt" is
// "data.txt.md", as the pre-v17 tools stored path+".md". Case is kept. Absolute paths,
// Windows drive letters, empty paths, "." and paths escaping the root with
// ".." are rejected.
func CanonicalPath(p string) (string, error) {
	orig := p
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("%w: empty", ErrInvalidPath)
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: NUL byte in %q", ErrInvalidPath, orig)
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidPath, orig)
	}
	if len(p) >= 2 && p[1] == ':' && isASCIILetter(p[0]) {
		return "", fmt.Errorf("%w: drive letter in %q", ErrInvalidPath, orig)
	}
	p = path.Clean(p)
	if p == "." {
		return "", fmt.Errorf("%w: %q names the KB root", ErrInvalidPath, orig)
	}
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("%w: %q escapes the KB root", ErrInvalidPath, orig)
	}
	if !HasMarkdownExt(p) {
		p += ".md"
	}
	return p, nil
}

// HasMarkdownExt reports whether the last segment of p ends in ".md",
// ".markdown" or ".mdx", case-insensitive.
func HasMarkdownExt(p string) bool {
	switch strings.ToLower(path.Ext(path.Base(p))) {
	case ".md", ".markdown", ".mdx":
		return true
	}
	return false
}

func isASCIILetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
