// Package kbmeta parses knowledge-base markdown: YAML front matter, tags, wiki
// links and canonical paths. It is pure (no storage, no I/O) so that the MCP
// tools, the KB watcher and the storage layer share one implementation.
//
// See docs/adr/kb-document-metadata.md for the rules.
package kbmeta

import "time"

// Document statuses.
const (
	StatusActive     = "active"
	StatusDraft      = "draft"
	StatusOutdated   = "outdated"
	StatusSuperseded = "superseded"
)

// Origins of a KB document.
const (
	OriginFile    = "file"
	OriginVirtual = "virtual"
)

// Parsed is the result of Parse.
type Parsed struct {
	// Body is the document without its front matter block. When there is no
	// front matter, or it is invalid, Body is the whole input.
	Body string
	// HasFrontMatter reports whether a front matter block was found and parsed.
	HasFrontMatter bool
	// FrontMatterError is set when a block was found but its YAML is invalid;
	// the document is then indexed whole as body.
	FrontMatterError string

	Title        string   // front matter title, else the first "# " heading of Body
	Tags         []string // normalised (NormalizeTags)
	Aliases      []string // trimmed, deduped, order kept
	Status       string   // one of the Status* constants, "" when not given
	SupersededBy string
	ValidUntil   *time.Time
	ReviewBy     *time.Time
	CreatedAt    *time.Time // created / created_at / date
	UpdatedAt    *time.Time // updated / updated_at

	// Extra holds every unknown key, JSON-safe: times as RFC3339 strings,
	// nested maps as map[string]any, other scalars as they are.
	Extra map[string]any

	// Warnings lists dropped invalid known values ("status: unknown value x").
	Warnings []string

	// Links are the wiki links of Body, outside code, deduped by slug+heading,
	// in order of appearance.
	Links []Link
}

// Link is one [[target#heading|label]] occurrence.
type Link struct {
	TargetRaw  string `json:"target_raw"`
	TargetSlug string `json:"target_slug"`
	Heading    string `json:"heading,omitempty"`
	Label      string `json:"label,omitempty"`
	Position   int    `json:"position"`
}

// FrontMatterFields is the set of known keys Render writes, in this order.
// Zero values are omitted. Extra keys are written after them, sorted.
type FrontMatterFields struct {
	Title        string
	Tags         []string
	Aliases      []string
	Status       string
	SupersededBy string
	ValidUntil   *time.Time
	ReviewBy     *time.Time
	CreatedAt    *time.Time
	UpdatedAt    *time.Time
	Extra        map[string]any
}

// API implemented in this package (see the *_test.go files for the contract):
//
//   func Parse(raw string) Parsed
//   func NormalizeTag(t string) string
//   func NormalizeTags(tags []string) []string
//   func TagIndex(tags []string) []string        // tags plus their ancestors, deduped
//   func NormalizeSlug(s string) string
//   func Slugs(filePath string, aliases []string) []string // path slug, basename slug, alias slugs, deduped, in that order
//   func ExtractLinks(body string) []Link
//   func CanonicalPath(p string) (string, error)  // see the ADR, section 6
//   func ParseDate(s string) (time.Time, error)   // RFC3339, RFC3339Nano, YYYY-MM-DD (UTC)
//   func ValidStatus(s string) bool
//   func Render(fields FrontMatterFields, body string) string // front matter block + body
//   func SetFrontMatterKeys(raw string, set map[string]any, remove []string) string // edit keys in place on the YAML node tree, keep everything else
//   func SetFrontMatter(raw string, fields FrontMatterFields) string // wrapper over SetFrontMatterKeys: zero known field removes its key
//   func HasMarkdownExt(p string) bool             // last segment ends in .md, .markdown or .mdx
