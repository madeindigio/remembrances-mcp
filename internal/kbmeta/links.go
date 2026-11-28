package kbmeta

import (
	"regexp"
	"strings"
)

// linkRe matches one single-line wiki link: [[target]], [[target|label]],
// [[target#heading]] and [[target#heading|label]].
var linkRe = regexp.MustCompile(`\[\[([^\[\]|\n#]+)(?:#([^\[\]|\n]*))?(?:\|([^\[\]\n]*))?\]\]`)

// fenceState tracks fenced code blocks (``` or ~~~) line by line.
type fenceState struct {
	char byte // 0 when outside a fence
	n    int  // length of the opening fence
}

// step consumes one line and reports whether it belongs to a fenced code
// block (the opening and closing fence lines included).
func (f *fenceState) step(line string) bool {
	l := stripIndent(line, 3)
	if f.char != 0 {
		c, n, rest := fenceRun(l)
		if c == f.char && n >= f.n && strings.TrimSpace(rest) == "" {
			f.char, f.n = 0, 0
		}
		return true
	}
	c, n, rest := fenceRun(l)
	if c == 0 {
		return false
	}
	if c == '`' && strings.ContainsRune(rest, '`') {
		return false // backtick fences cannot have backticks in the info string
	}
	f.char, f.n = c, n
	return true
}

// fenceRun returns the fence character and run length at the start of l
// (at least three backticks or tildes), and what follows it.
func fenceRun(l string) (byte, int, string) {
	if l == "" || (l[0] != '`' && l[0] != '~') {
		return 0, 0, ""
	}
	c := l[0]
	n := 0
	for n < len(l) && l[n] == c {
		n++
	}
	if n < 3 {
		return 0, 0, ""
	}
	return c, n, l[n:]
}

// maskCode returns body with fenced code blocks and inline code spans
// replaced by spaces (newlines kept), so that byte offsets are preserved and
// nothing inside code can match a link.
func maskCode(body string) string {
	out := []byte(body)
	var fence fenceState
	paraStart := -1 // start of the current run of prose lines
	flush := func(end int) {
		if paraStart >= 0 {
			maskSpans(out[paraStart:end])
			paraStart = -1
		}
	}
	for pos := 0; pos < len(body); {
		line, next := nextLine(body, pos)
		if fence.step(line) {
			flush(pos)
			blank(out[pos:next])
		} else if strings.TrimSpace(line) == "" {
			flush(pos) // code spans do not cross paragraphs
		} else if paraStart < 0 {
			paraStart = pos
		}
		pos = next
	}
	flush(len(out))
	return string(out)
}

// maskSpans blanks inline code spans in b: a run of n backticks up to the
// next run of exactly n backticks. An unmatched run is literal text.
func maskSpans(b []byte) {
	for i := 0; i < len(b); {
		if b[i] != '`' || (i > 0 && b[i-1] == '\\') {
			i++
			continue
		}
		n := runLen(b, i)
		closeAt := -1
		for j := i + n; j < len(b); {
			if b[j] != '`' {
				j++
				continue
			}
			m := runLen(b, j)
			if m == n {
				closeAt = j
				break
			}
			j += m
		}
		if closeAt < 0 {
			i += n
			continue
		}
		blank(b[i : closeAt+n])
		i = closeAt + n
	}
}

func runLen(b []byte, i int) int {
	n := 0
	for i+n < len(b) && b[i+n] == '`' {
		n++
	}
	return n
}

func blank(b []byte) {
	for i := range b {
		if b[i] != '\n' && b[i] != '\r' {
			b[i] = ' '
		}
	}
}

// ExtractLinks returns the wiki links of body outside fenced code blocks and
// inline code, deduped by (TargetSlug, Heading) with the first occurrence
// kept, numbered by Position in order of appearance. Links whose target has
// an empty slug are skipped.
func ExtractLinks(body string) []Link {
	if !strings.Contains(body, "[[") {
		return nil
	}
	masked := maskCode(body)
	var links []Link
	seen := make(map[string]bool)
	for _, m := range linkRe.FindAllStringSubmatch(masked, -1) {
		target := strings.TrimSpace(m[1])
		slug := NormalizeSlug(target)
		if slug == "" {
			continue
		}
		heading := strings.TrimSpace(m[2])
		key := slug + "\x00" + heading
		if seen[key] {
			continue
		}
		seen[key] = true
		links = append(links, Link{
			TargetRaw:  target,
			TargetSlug: slug,
			Heading:    heading,
			Label:      strings.TrimSpace(m[3]),
			Position:   len(links),
		})
	}
	return links
}
