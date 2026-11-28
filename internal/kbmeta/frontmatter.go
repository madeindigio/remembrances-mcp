package kbmeta

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const bom = "\uFEFF"

// knownKeys lists every front matter key with a meaning of its own. Extra
// never holds them, and Render skips them in FrontMatterFields.Extra.
var knownKeys = map[string]bool{
	"title":         true,
	"tags":          true,
	"aliases":       true,
	"status":        true,
	"superseded_by": true,
	"valid_until":   true,
	"review_by":     true,
	"created":       true,
	"created_at":    true,
	"date":          true,
	"updated":       true,
	"updated_at":    true,
}

// IsKnownKey reports whether key is a front matter key handled by Parse
// (title, tags, aliases, status, superseded_by, valid_until, review_by,
// created, created_at, date, updated, updated_at).
func IsKnownKey(key string) bool { return knownKeys[key] }

// Parse splits raw into front matter and body and extracts the document
// metadata. It never fails: invalid front matter makes the whole input the
// body and sets FrontMatterError.
func Parse(raw string) Parsed {
	var p Parsed
	yamlText, body, found := splitFrontMatter(raw)
	if !found {
		p.Body = raw
	} else {
		fm, err := decodeYAML(yamlText)
		if err != nil {
			p.Body = raw
			p.FrontMatterError = err.Error()
		} else {
			p.Body = body
			p.HasFrontMatter = true
			p.applyFrontMatter(fm)
		}
	}
	if p.Title == "" {
		p.Title = firstHeading(p.Body)
	}
	p.Links = ExtractLinks(p.Body)
	return p
}

// splitFrontMatter finds a leading front matter block. It returns the YAML
// text between the delimiters (line endings normalised to "\n"), the body
// that follows the closing delimiter line, and whether a complete block was
// found. A leading BOM and blank lines before the opening "---" are allowed.
func splitFrontMatter(raw string) (yamlText, body string, found bool) {
	s := strings.TrimPrefix(raw, bom)
	offset := len(raw) - len(s)
	pos := 0
	opened := false
	// Skip blank lines, then expect the opening delimiter.
	for pos < len(s) {
		line, next := nextLine(s, pos)
		pos = next
		if strings.TrimSpace(line) == "" {
			continue
		}
		if trimLineEnd(line) != "---" {
			return "", "", false
		}
		opened = true
		break
	}
	if !opened {
		return "", "", false
	}
	start := pos
	for pos < len(s) {
		line, next := nextLine(s, pos)
		if t := trimLineEnd(line); t == "---" || t == "..." {
			y := s[start:pos]
			y = strings.ReplaceAll(y, "\r\n", "\n")
			return y, raw[offset+next:], true
		}
		pos = next
	}
	return "", "", false
}

// nextLine returns the line starting at i without its terminator ("\n" or
// "\r\n") and the index just past the terminator.
func nextLine(s string, i int) (string, int) {
	j := strings.IndexByte(s[i:], '\n')
	if j < 0 {
		return strings.TrimSuffix(s[i:], "\r"), len(s)
	}
	return strings.TrimSuffix(s[i:i+j], "\r"), i + j + 1
}

func trimLineEnd(line string) string { return strings.TrimRight(line, " \t\r") }

// decodeYAML decodes a front matter block into a string-keyed map. An empty
// block yields an empty map. A block that is not a mapping is an error.
func decodeYAML(text string) (m map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			m, err = nil, fmt.Errorf("front matter: yaml decoder panic: %v", r)
		}
	}()
	var v any
	if err := yaml.Unmarshal([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("front matter: %w", err)
	}
	switch t := v.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		return t, nil
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[fmt.Sprint(k)] = val
		}
		return out, nil
	default:
		return nil, errors.New("front matter: not a YAML mapping")
	}
}

func (p *Parsed) warn(format string, args ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, args...))
}

func (p *Parsed) applyFrontMatter(fm map[string]any) {
	if v, ok := fm["title"]; ok && v != nil {
		if s, ok := scalarString(v); ok {
			p.Title = strings.TrimSpace(s)
		} else {
			p.warn("title: not a string")
		}
	}
	if v, ok := fm["tags"]; ok && v != nil {
		list, bad := stringList(v)
		if bad {
			p.warn("tags: ignored non-scalar values")
		}
		p.Tags = NormalizeTags(list)
	}
	if v, ok := fm["aliases"]; ok && v != nil {
		list, bad := stringList(v)
		if bad {
			p.warn("aliases: ignored non-scalar values")
		}
		p.Aliases = dedupeTrimmed(list)
	}
	if v, ok := fm["status"]; ok && v != nil {
		s, _ := scalarString(v)
		s = strings.ToLower(strings.TrimSpace(s))
		if ValidStatus(s) {
			p.Status = s
		} else {
			p.warn("status: unknown value %q", fmt.Sprint(v))
		}
	}
	if v, ok := fm["superseded_by"]; ok && v != nil {
		if s, ok := scalarString(v); ok {
			p.SupersededBy = strings.TrimSpace(s)
		} else {
			p.warn("superseded_by: not a string")
		}
	}
	p.ValidUntil = p.dateField(fm, "valid_until")
	p.ReviewBy = p.dateField(fm, "review_by")
	p.CreatedAt = p.dateField(fm, "created", "created_at", "date")
	p.UpdatedAt = p.dateField(fm, "updated", "updated_at")

	for k, v := range fm {
		if knownKeys[k] {
			continue
		}
		if p.Extra == nil {
			p.Extra = make(map[string]any)
		}
		p.Extra[k] = jsonSafe(v)
	}
}

// dateField returns the first valid date among keys (in that order). Every
// present but invalid value adds a warning.
func (p *Parsed) dateField(fm map[string]any, keys ...string) *time.Time {
	var out *time.Time
	for _, k := range keys {
		v, ok := fm[k]
		if !ok || v == nil {
			continue
		}
		t, err := toTime(v)
		if err != nil {
			p.warn("%s: invalid date %q", k, fmt.Sprint(v))
			continue
		}
		if out == nil {
			out = &t
		}
	}
	return out
}

func toTime(v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t.UTC(), nil
	case string:
		return ParseDate(t)
	default:
		return time.Time{}, errors.New("not a date")
	}
}

// ParseDate parses RFC3339, RFC3339Nano or YYYY-MM-DD (midnight UTC). The
// result is in UTC.
func ParseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("kbmeta: invalid date %q (want RFC3339 or YYYY-MM-DD)", s)
}

// ValidStatus reports whether s is one of the Status* constants (exact,
// lowercase match).
func ValidStatus(s string) bool {
	switch s {
	case StatusActive, StatusDraft, StatusOutdated, StatusSuperseded:
		return true
	}
	return false
}

// scalarString converts a YAML scalar (string, number, bool) to a string.
func scalarString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case int, int64, uint64, float64, bool:
		return fmt.Sprint(t), true
	case time.Time:
		return t.UTC().Format(time.RFC3339), true
	}
	return "", false
}

// stringList accepts a YAML list of scalars or a comma-separated string. bad
// reports that some non-scalar list items were skipped.
func stringList(v any) (list []string, bad bool) {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			if item == nil {
				continue
			}
			s, ok := scalarString(item)
			if !ok {
				bad = true
				continue
			}
			list = append(list, s)
		}
		return list, bad
	default:
		s, ok := scalarString(v)
		if !ok {
			return nil, true
		}
		return strings.Split(s, ","), false
	}
}

func dedupeTrimmed(list []string) []string {
	var out []string
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// jsonSafe converts a decoded YAML value into a value encoding/json accepts:
// times become RFC3339 strings, maps get string keys, non-finite floats
// become strings; slices and maps are converted recursively.
func jsonSafe(v any) any {
	switch t := v.(type) {
	case time.Time:
		return t.Format(time.RFC3339)
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return fmt.Sprint(t)
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = jsonSafe(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[fmt.Sprint(k)] = jsonSafe(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = jsonSafe(val)
		}
		return out
	}
	return v
}

// firstHeading returns the text of the first level-1 ATX heading ("# x")
// outside fenced code blocks, or "".
func firstHeading(body string) string {
	var fence fenceState
	for pos := 0; pos < len(body); {
		line, next := nextLine(body, pos)
		pos = next
		if fence.step(line) {
			continue
		}
		l := stripIndent(line, 3)
		if l == "#" {
			continue
		}
		if !strings.HasPrefix(l, "# ") && !strings.HasPrefix(l, "#\t") {
			continue
		}
		text := strings.TrimSpace(l[1:])
		// Optional closing sequence: " ###".
		if trimmed := strings.TrimRight(text, "#"); trimmed != text {
			if trimmed == "" {
				text = ""
			} else if strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
				text = strings.TrimSpace(trimmed)
			}
		}
		if text != "" {
			return text
		}
	}
	return ""
}

// stripIndent removes up to n leading spaces. A line indented further is
// indented code, so it returns a blank placeholder that matches no marker.
func stripIndent(line string, n int) string {
	i := 0
	for i < len(line) && i < n && line[i] == ' ' {
		i++
	}
	if i < len(line) && line[i] == ' ' {
		return "    " // indented code: never a heading or a fence
	}
	return line[i:]
}
