package kbmeta

import (
	"bytes"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// IsZero reports whether f carries no known key and no Extra key.
func (f FrontMatterFields) IsZero() bool {
	return f.Title == "" && len(f.Tags) == 0 && len(f.Aliases) == 0 &&
		f.Status == "" && f.SupersededBy == "" && f.ValidUntil == nil &&
		f.ReviewBy == nil && f.CreatedAt == nil && f.UpdatedAt == nil &&
		len(f.Extra) == 0
}

// Render returns a front matter block with the non-zero known fields (in
// FrontMatterFields order, dates as RFC3339 UTC) followed by the Extra keys
// sorted by name, then body. Extra keys that are known key names, and Extra
// keys with a nil value, are skipped. When nothing would be written, body is
// returned unchanged.
func Render(fields FrontMatterFields, body string) string {
	doc := &yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, value any) {
		k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
		v := &yaml.Node{}
		if err := v.Encode(value); err != nil {
			// Unencodable Extra values (channels, funcs) are skipped.
			return
		}
		doc.Content = append(doc.Content, k, v)
	}
	addDate := func(key string, t *time.Time) {
		if t != nil {
			add(key, t.UTC().Format(time.RFC3339))
		}
	}
	if fields.Title != "" {
		add("title", fields.Title)
	}
	if len(fields.Tags) > 0 {
		add("tags", fields.Tags)
	}
	if len(fields.Aliases) > 0 {
		add("aliases", fields.Aliases)
	}
	if fields.Status != "" {
		add("status", strings.ToLower(strings.TrimSpace(fields.Status)))
	}
	if fields.SupersededBy != "" {
		add("superseded_by", fields.SupersededBy)
	}
	addDate("valid_until", fields.ValidUntil)
	addDate("review_by", fields.ReviewBy)
	addDate("created", fields.CreatedAt)
	addDate("updated", fields.UpdatedAt)

	keys := make([]string, 0, len(fields.Extra))
	for k, v := range fields.Extra {
		if knownKeys[k] || v == nil {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(k, fields.Extra[k])
	}

	if len(doc.Content) == 0 {
		return body
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return body
	}
	_ = enc.Close()
	return "---\n" + buf.String() + "---\n" + body
}

// SetFrontMatter rewrites the front matter of raw: known keys come from
// fields (a zero field removes the key), unknown keys of raw are kept and
// merged with fields.Extra (fields.Extra wins; a nil value removes the key),
// and the body is kept byte for byte. When raw has invalid front matter, the
// whole raw is treated as body and a fresh block is prepended.
func SetFrontMatter(raw string, fields FrontMatterFields) string {
	p := Parse(raw)
	body := p.Body // whole raw when there is no block or it is invalid
	merged := make(map[string]any, len(p.Extra)+len(fields.Extra))
	if p.HasFrontMatter {
		for k, v := range p.Extra {
			merged[k] = v
		}
	}
	for k, v := range fields.Extra {
		if v == nil {
			delete(merged, k)
			continue
		}
		merged[k] = v
	}
	fields.Extra = merged
	return Render(fields, body)
}
