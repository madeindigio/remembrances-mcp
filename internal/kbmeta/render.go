package kbmeta

import (
	"bytes"
	"fmt"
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

// SetFrontMatter rewrites the front matter of raw from fields, with the
// "zero removes" semantics of FrontMatterFields: a non-zero known field sets
// its key, a zero one removes it, a non-nil Extra value sets its key and a nil
// one removes it. Extra keys with a known key name are ignored. Every other
// key of raw is kept as it was. It is a thin wrapper over SetFrontMatterKeys;
// callers that only change some keys should call SetFrontMatterKeys, which
// leaves every key it is not told about untouched (including known keys whose
// value Parse could not read, such as "status: archived").
func SetFrontMatter(raw string, fields FrontMatterFields) string {
	set := map[string]any{}
	var remove []string
	str := func(key, v string) {
		if v == "" {
			remove = append(remove, key)
		} else {
			set[key] = v
		}
	}
	list := func(key string, v []string) {
		if len(v) == 0 {
			remove = append(remove, key)
		} else {
			set[key] = v
		}
	}
	date := func(key string, v *time.Time) {
		if v == nil {
			remove = append(remove, key)
		} else {
			set[key] = *v
		}
	}
	str("title", fields.Title)
	list("tags", fields.Tags)
	list("aliases", fields.Aliases)
	str("status", strings.ToLower(strings.TrimSpace(fields.Status)))
	str("superseded_by", fields.SupersededBy)
	date("valid_until", fields.ValidUntil)
	date("review_by", fields.ReviewBy)
	date("created", fields.CreatedAt)
	date("updated", fields.UpdatedAt)
	for k, v := range fields.Extra {
		if knownKeys[k] {
			continue
		}
		if v == nil {
			remove = append(remove, k)
		} else {
			set[k] = v
		}
	}
	return SetFrontMatterKeys(raw, set, remove)
}

// renderOrder is the order SetFrontMatterKeys appends new known keys in.
var renderOrder = []string{"title", "tags", "aliases", "status", "superseded_by", "valid_until", "review_by", "created", "updated"}

// legacySpellings maps a canonical date key to the spellings Parse also
// reads for it, canonical first.
var legacySpellings = map[string][]string{
	"created":    {"created", "created_at", "date"},
	"created_at": {"created", "created_at", "date"},
	"date":       {"created", "created_at", "date"},
	"updated":    {"updated", "updated_at"},
	"updated_at": {"updated", "updated_at"},
}

// canonicalKey maps a legacy date spelling to its canonical key.
func canonicalKey(k string) string {
	if sp, ok := legacySpellings[k]; ok {
		return sp[0]
	}
	return k
}

// SetFrontMatterKeys edits the front matter of raw in place, on the YAML node
// tree: every key in set gets the given value, every key in remove is
// deleted, and every other key, value, comment and the key order are kept as
// they are, including values Parse could not interpret. Values are a string,
// a []string, a time.Time (written as RFC 3339 UTC) or anything yaml.v3 can
// encode; a nil value in set removes the key.
//
// An existing key keeps its position (a new key is appended, known keys in
// Render order, then the others by name). A date key may be given in a legacy
// spelling; it is always written as the canonical key ("created",
// "updated"): setting it replaces the first spelling present (created,
// created_at or date; updated or updated_at) in place and drops the other
// spellings, and removing it removes every spelling.
//
// The body is kept byte for byte. A BOM and blank lines before the block are
// dropped. When raw has no front matter a block is created; when it has an
// invalid one (or one that is not a mapping) the whole raw is treated as body
// and a fresh block is prepended. When the mapping ends up empty the block is
// dropped and the body returned.
func SetFrontMatterKeys(raw string, set map[string]any, remove []string) string {
	yamlText, body, found := splitFrontMatter(raw)
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	var docNode *yaml.Node
	if found {
		if m, d, ok := parseMappingNode(yamlText); ok {
			mapping, docNode = m, d
		} else {
			body = raw
		}
	} else {
		body = raw
	}

	// Canonicalise the request: legacy date spellings become their
	// canonical key, a nil set value is a removal, and a key both set and
	// removed is set.
	want := map[string]any{}
	for k, v := range set {
		k = canonicalKey(k)
		if v == nil {
			remove = append(remove, k)
			continue
		}
		want[k] = v
	}
	drop := map[string]bool{}
	for _, k := range remove {
		k = canonicalKey(k)
		if _, setToo := want[k]; setToo {
			continue
		}
		drop[k] = true
	}

	// spellingsOf is every key name stored for canonical key k.
	spellingsOf := func(k string) []string {
		if sp, ok := legacySpellings[k]; ok {
			return sp
		}
		return []string{k}
	}

	// Removals.
	for k := range drop {
		for _, name := range spellingsOf(k) {
			removeKey(mapping, name)
		}
	}

	// Replacements in place, then appends.
	var appendKeys []string
	for k := range want {
		names := spellingsOf(k)
		idx := -1
		for i := 0; i+1 < len(mapping.Content); i += 2 {
			if containsKey(names, mapping.Content[i].Value) {
				idx = i
				break
			}
		}
		if idx < 0 {
			appendKeys = append(appendKeys, k)
			continue
		}
		val, ok := valueNode(want[k], mapping.Content[idx+1])
		if !ok {
			continue
		}
		keyNode := mapping.Content[idx]
		if keyNode.Value != k {
			keyNode.Value = k
			keyNode.Tag = "!!str"
			keyNode.Style = 0
		}
		mapping.Content[idx+1] = val
		// Drop the other spellings after the one kept.
		for _, name := range names {
			for i := idx + 2; i+1 < len(mapping.Content); {
				if mapping.Content[i].Value == name {
					mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
					continue
				}
				i += 2
			}
		}
		for i := 0; i < idx && i+1 < len(mapping.Content); {
			if containsKey(names, mapping.Content[i].Value) {
				mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
				idx -= 2
				continue
			}
			i += 2
		}
	}
	sort.Slice(appendKeys, func(i, j int) bool {
		ri, rj := orderRank(appendKeys[i]), orderRank(appendKeys[j])
		if ri != rj {
			return ri < rj
		}
		return appendKeys[i] < appendKeys[j]
	})
	for _, k := range appendKeys {
		val, ok := valueNode(want[k], nil)
		if !ok {
			continue // unencodable values (channels, funcs) are skipped
		}
		mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, val)
	}

	if len(mapping.Content) == 0 {
		return body
	}
	out := mapping
	if docNode != nil {
		out = docNode
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(out); err != nil {
		return raw
	}
	_ = enc.Close()
	return "---\n" + buf.String() + "---\n" + body
}

// parseMappingNode decodes a front matter block into its document node and
// top-level mapping. An empty block is an empty mapping.
func parseMappingNode(text string) (mapping, doc *yaml.Node, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			mapping, doc, ok = nil, nil, false
		}
	}()
	var d yaml.Node
	if err := yaml.Unmarshal([]byte(text), &d); err != nil {
		return nil, nil, false
	}
	if d.Kind == 0 {
		return &yaml.Node{Kind: yaml.MappingNode}, nil, true
	}
	if d.Kind != yaml.DocumentNode || len(d.Content) != 1 {
		return nil, nil, false
	}
	m := d.Content[0]
	switch {
	case m.Kind == yaml.MappingNode:
		return m, &d, true
	case m.Kind == yaml.ScalarNode && m.Tag == "!!null":
		d.Content[0] = &yaml.Node{Kind: yaml.MappingNode, HeadComment: m.HeadComment, FootComment: m.FootComment}
		return d.Content[0], &d, true
	}
	return nil, nil, false
}

// valueNode encodes v as a YAML node. When it replaces old, the old node's
// comments and, for sequences, its flow style are kept.
func valueNode(v any, old *yaml.Node) (*yaml.Node, bool) {
	switch t := v.(type) {
	case time.Time:
		v = t.UTC().Format(time.RFC3339)
	case *time.Time:
		if t == nil {
			return nil, false
		}
		v = t.UTC().Format(time.RFC3339)
	}
	n := &yaml.Node{}
	if err := encodeNode(n, v); err != nil {
		return nil, false
	}
	if old != nil {
		n.HeadComment, n.LineComment, n.FootComment = old.HeadComment, old.LineComment, old.FootComment
		if n.Kind == yaml.SequenceNode && old.Kind == yaml.SequenceNode && old.Style&yaml.FlowStyle != 0 {
			n.Style |= yaml.FlowStyle
		}
	}
	return n, true
}

func encodeNode(n *yaml.Node, v any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kbmeta: unencodable front matter value: %v", r)
		}
	}()
	return n.Encode(v)
}

func removeKey(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			continue
		}
		i += 2
	}
}

func containsKey(list []string, k string) bool {
	for _, v := range list {
		if v == k {
			return true
		}
	}
	return false
}

func orderRank(k string) int {
	for i, v := range renderOrder {
		if v == k {
			return i
		}
	}
	return len(renderOrder)
}
