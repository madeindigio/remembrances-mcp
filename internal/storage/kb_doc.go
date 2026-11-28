package storage

import (
	"context"
	"errors"
	"time"
)

// KBDoc is one knowledge-base document (table kb_doc, migration v17). The
// chunk rows of knowledge_base hold its embeddings. See
// docs/adr/kb-document-metadata.md.
type KBDoc struct {
	FilePath       string                 `json:"file_path"`
	Slug           string                 `json:"slug"`
	Slugs          []string               `json:"slugs,omitempty"`
	Title          string                 `json:"title,omitempty"`
	Tags           []string               `json:"tags"`
	Aliases        []string               `json:"aliases,omitempty"`
	Status         string                 `json:"status"`
	SupersededBy   string                 `json:"superseded_by,omitempty"`
	ValidUntil     *time.Time             `json:"valid_until,omitempty"`
	ReviewBy       *time.Time             `json:"review_by,omitempty"`
	OutdatedBy     string                 `json:"outdated_by,omitempty"`
	OutdatedAt     *time.Time             `json:"outdated_at,omitempty"`
	OutdatedReason string                 `json:"outdated_reason,omitempty"`
	DocCreatedAt   time.Time              `json:"doc_created_at"`
	DocUpdatedAt   time.Time              `json:"doc_updated_at"`
	Origin         string                 `json:"origin"`
	FrontMatter    map[string]interface{} `json:"front_matter,omitempty"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
	Content        string                 `json:"content,omitempty"`
	ContentHash    string                 `json:"content_hash,omitempty"`
	Links          []KBLink               `json:"links,omitempty"`
	ChunkCount     int                    `json:"chunk_count"`
	CreatedBy      string                 `json:"created_by,omitempty"`
	UpdatedBy      string                 `json:"updated_by,omitempty"`
	CreatedAt      time.Time              `json:"created_at"` // row times
	UpdatedAt      time.Time              `json:"updated_at"`
}

// Outdated reports whether the document counts as outdated at now: status
// outdated or superseded, or past valid_until.
func (d *KBDoc) Outdated(now time.Time) bool {
	if d == nil {
		return false
	}
	if d.Status == "outdated" || d.Status == "superseded" {
		return true
	}
	return d.ValidUntil != nil && now.After(*d.ValidUntil)
}

// Stale reports whether review_by has passed.
func (d *KBDoc) Stale(now time.Time) bool {
	return d != nil && d.ReviewBy != nil && now.After(*d.ReviewBy)
}

// KBLink is a stored, unresolved wiki link of a document.
type KBLink struct {
	TargetRaw  string `json:"target_raw"`
	TargetSlug string `json:"target_slug"`
	Heading    string `json:"heading,omitempty"`
	Label      string `json:"label,omitempty"`
	Position   int    `json:"position"`
}

// KBDocWrite is what SaveKBDocument stores. The caller (tool or watcher) has
// already parsed front matter, normalised tags, extracted links and computed
// the canonical path with internal/kbmeta.
type KBDocWrite struct {
	Doc        KBDoc       // FilePath, Title, Tags, Aliases, Status, ..., Origin, FrontMatter, Metadata, Content, ContentHash, Links
	TagIndex   []string    // kbmeta.TagIndex(Doc.Tags)
	Chunks     []string    // chunk texts (body only)
	Embeddings [][]float32 // one per chunk
	// LegacyPaths are older keys of the same document (for example "notes/x"
	// for "notes/x.md"); their rows are invalidated with the write.
	LegacyPaths []string
	// KeepCreatedAt: when Doc.DocCreatedAt is zero, keep the previous row's
	// doc_created_at (else now).
}

// KBSearchQuery are the options of SearchKBDocuments.
type KBSearchQuery struct {
	Embedding       []float32
	Limit           int      // results after grouping; default 10, max 100
	Tags            []string // normalised; matched against tag_index
	TagsMode        string   // "any" (default) or "all"
	PathPrefix      string   // canonical prefix, matched on the document path
	Since, Until    *time.Time
	Sort            string  // "relevance" (default), "updated", "created"
	HalfLifeDays    float64 // >0: relevance * 0.5^(age_days/half_life), age from doc_updated_at
	IncludeOutdated bool
	GroupByDocument bool // best chunk per document
	Now             time.Time
}

// KBSearchHit is one result of SearchKBDocuments.
type KBSearchHit struct {
	FilePath     string     `json:"file_path"`
	ChunkIndex   int        `json:"chunk_index"`
	Content      string     `json:"content"` // chunk text
	Similarity   float64    `json:"similarity"`
	Score        float64    `json:"score"`
	Title        string     `json:"title,omitempty"`
	Tags         []string   `json:"tags,omitempty"`
	Status       string     `json:"status,omitempty"`
	SupersededBy string     `json:"superseded_by,omitempty"`
	Outdated     bool       `json:"outdated,omitempty"`
	Stale        bool       `json:"stale,omitempty"`
	DocCreatedAt *time.Time `json:"doc_created_at,omitempty"`
	DocUpdatedAt *time.Time `json:"doc_updated_at,omitempty"`
	Origin       string     `json:"origin,omitempty"`
	// Legacy is true for chunk rows written before v17 (no kb_doc row).
	Legacy bool `json:"legacy,omitempty"`
}

// KBListQuery are the options of ListKBDocuments.
type KBListQuery struct {
	Tags            []string
	TagsMode        string
	PathPrefix      string
	Since, Until    *time.Time
	Sort            string // "updated" (default), "created", "path"
	IncludeOutdated bool
	Limit           int // default 50, max 500
	Now             time.Time
}

// ErrKBReasonWithoutStatusChange is returned by UpdateKBDocumentMetadata
// when the patch carries a non-empty Reason but no status change (Status nil
// or equal to the stored status). The reason is stored only as the audit of a
// status change; rather than drop it silently, nothing is written and the
// caller is told.
var ErrKBReasonWithoutStatusChange = errors.New("kb document: a reason is recorded only with a status change")

// KBMetadataPatch is a partial metadata update; nil fields are unchanged.
type KBMetadataPatch struct {
	Title   *string
	Tags    *[]string // normalised
	Aliases *[]string
	// Slugs replaces the stored slugs (kbmeta.Slugs(path, aliases)); when
	// nil and Aliases is set, storage recomputes them with its minimal slug
	// rule. Callers changing Aliases should pass it.
	Slugs        *[]string
	Status       *string
	SupersededBy *string
	ValidUntil   **time.Time // pointer to nil clears
	ReviewBy     **time.Time
	// Reason is stored as outdated_reason when the status changes; a
	// non-empty Reason without a status change is ErrKBReasonWithoutStatusChange.
	Reason *string
	// ContentHash, when set, replaces content_hash: the tools rewrite the
	// front matter of a file-backed document and pass the new file's hash so
	// the watcher sees the file as unchanged and does not re-embed it.
	ContentHash *string
}

// KBLinkView is a link resolved against the visible documents.
type KBLinkView struct {
	TargetRaw  string   `json:"target"`
	TargetSlug string   `json:"slug"`
	Heading    string   `json:"heading,omitempty"`
	Label      string   `json:"label,omitempty"`
	FilePath   string   `json:"file_path,omitempty"` // resolved document
	Resolved   bool     `json:"resolved"`
	Ambiguous  []string `json:"ambiguous,omitempty"` // candidates when several tie
}

// KBBacklink is a document linking to a given document.
type KBBacklink struct {
	FilePath string `json:"file_path"`
	Slug     string `json:"slug"`
	Label    string `json:"label,omitempty"`
}

// KBRelated is a neighbour of a document.
type KBRelated struct {
	FilePath string   `json:"file_path"`
	Score    float64  `json:"score"`
	Reasons  []string `json:"reasons"`
}

// KBWanted is an unresolved link target.
type KBWanted struct {
	Slug    string   `json:"slug"`
	Raw     string   `json:"raw"`
	Count   int      `json:"count"`
	Sources []string `json:"sources"`
}

// KBDocumentStore is the document-level KB API (v17). Like
// RecentActivityLister it is standalone so the commercial wrappers keep
// compiling; they forward it in optional_storage.go. Every method is scoped
// to the caller's principal (livePredicate / contentFields).
type KBDocumentStore interface {
	// SaveKBDocument writes the kb_doc row and its chunk rows in one
	// transaction, in the caller's write scope, updating in place: the
	// previous live rows of Doc.FilePath and LegacyPaths in the write scope
	// are invalidated (copies in other readable scopes are not touched), and
	// doc_created_at and created_by are kept when the write has none, from
	// the live row or, when there is none, from the most recently
	// invalidated row of the same paths in the write scope (delete plus
	// re-create). It returns the stored document.
	SaveKBDocument(ctx context.Context, w KBDocWrite) (*KBDoc, error)

	// GetKBDocument returns the visible document with this canonical path (or
	// one of altPaths), with Content. nil, nil when there is none.
	GetKBDocument(ctx context.Context, filePath string, altPaths ...string) (*KBDoc, error)

	// SearchKBDocuments runs the filtered KNN search. Legacy chunk rows (no
	// kb_doc row) are returned with Legacy=true when no filter excludes them
	// (tags, status and date filters exclude them).
	SearchKBDocuments(ctx context.Context, q KBSearchQuery) ([]KBSearchHit, error)

	// ListKBDocuments lists visible documents without content.
	ListKBDocuments(ctx context.Context, q KBListQuery) ([]KBDoc, error)

	// UpdateKBDocumentMetadata patches a document without re-embedding,
	// updating the denormalised fields of its chunks. It changes one row,
	// the one GetKBDocument returns, and the chunks of that row's scope. It
	// returns the stored document, or nil, nil when it does not exist, and
	// ErrKBReasonWithoutStatusChange for a reason without a status change.
	UpdateKBDocumentMetadata(ctx context.Context, filePath string, patch KBMetadataPatch) (*KBDoc, error)

	// DeleteKBDocument invalidates the document and its chunks in one scope
	// (the scope of the row GetKBDocument returns). It reports whether
	// something was deleted.
	DeleteKBDocument(ctx context.Context, filePath string, altPaths ...string) (bool, error)

	// ResolveKBLinks resolves a document's links against visible documents.
	ResolveKBLinks(ctx context.Context, doc *KBDoc) ([]KBLinkView, error)

	// KBBacklinks lists visible documents linking to doc (any of its slugs).
	KBBacklinks(ctx context.Context, doc *KBDoc) ([]KBBacklink, error)

	// RelatedKBDocuments scores neighbours of doc (ADR section 4).
	RelatedKBDocuments(ctx context.Context, doc *KBDoc, limit int) ([]KBRelated, error)

	// WantedKBTargets lists unresolved link targets, most wanted first.
	WantedKBTargets(ctx context.Context, limit int) ([]KBWanted, error)

	// ListKBFileDocuments lists the canonical paths of visible origin=file
	// documents with their content hash (watcher reconciliation and skip).
	ListKBFileDocuments(ctx context.Context) (map[string]string, error)
}
