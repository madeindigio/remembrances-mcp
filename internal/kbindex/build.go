// Package kbindex turns the raw text of a KB document into the write the
// storage layer stores (storage.KBDocWrite): it parses front matter with
// internal/kbmeta, chunks and embeds the body, and fills the derived fields
// (slugs, tag index, links, content hash). The MCP tools and the KB watcher
// both use it, so a document indexes the same way whichever path wrote it.
package kbindex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Options are the inputs of Build besides the raw text.
type Options struct {
	// FilePath is the canonical path (kbmeta.CanonicalPath).
	FilePath string
	// LegacyPaths are older keys of the same document to invalidate.
	LegacyPaths []string
	// Origin is kbmeta.OriginFile or kbmeta.OriginVirtual.
	Origin string
	// Tags, when non-nil, replace the front matter tags (tool argument).
	Tags []string
	// Metadata is caller metadata stored as is (tool argument).
	Metadata map[string]interface{}
	// FileModTime, when set, is the fallback for doc_updated_at (watcher).
	FileModTime time.Time
	// ChunkSize and ChunkOverlap configure chunking; <= 0 / < 0 use defaults.
	ChunkSize, ChunkOverlap int
	// Now is the time used when no date is known; zero means time.Now().
	Now time.Time
}

// Result is what Build returns.
type Result struct {
	Write    storage.KBDocWrite
	Parsed   kbmeta.Parsed
	Warnings []string
}

// ContentHash is the hash stored in kb_doc.content_hash: sha256 of the raw
// text, front matter included.
func ContentHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Build parses raw, embeds its body and returns the storage write.
// DocCreatedAt stays zero when the front matter has no creation date, so
// storage keeps the previous value (or uses now for a new document).
func Build(ctx context.Context, emb embedder.Embedder, raw string, opts Options) (*Result, error) {
	if opts.FilePath == "" {
		return nil, fmt.Errorf("kbindex: empty file path")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	origin := opts.Origin
	if origin == "" {
		origin = kbmeta.OriginVirtual
	}

	p := kbmeta.Parse(raw)
	warnings := append([]string(nil), p.Warnings...)
	if p.FrontMatterError != "" {
		warnings = append(warnings, "front matter ignored: "+p.FrontMatterError)
	}

	tags := p.Tags
	if opts.Tags != nil {
		tags = kbmeta.NormalizeTags(opts.Tags)
	}

	status := p.Status
	if status == "" {
		status = kbmeta.StatusActive
	}

	updated := now
	switch {
	case p.UpdatedAt != nil:
		updated = p.UpdatedAt.UTC()
	case !opts.FileModTime.IsZero():
		updated = opts.FileModTime.UTC()
	}
	var created time.Time
	if p.CreatedAt != nil {
		created = p.CreatedAt.UTC()
	}

	links := make([]storage.KBLink, 0, len(p.Links))
	for _, l := range p.Links {
		links = append(links, storage.KBLink{
			TargetRaw:  l.TargetRaw,
			TargetSlug: l.TargetSlug,
			Heading:    l.Heading,
			Label:      l.Label,
			Position:   l.Position,
		})
	}

	metadata := map[string]interface{}{}
	for k, v := range opts.Metadata {
		metadata[k] = v
	}
	if p.FrontMatterError != "" {
		metadata["front_matter_error"] = p.FrontMatterError
	}

	body := p.Body
	var chunks []string
	var embeddings [][]float32
	if strings.TrimSpace(body) != "" {
		var err error
		chunks, embeddings, err = embedChunks(ctx, emb, body, p.Title, opts.ChunkSize, opts.ChunkOverlap)
		if err != nil {
			return nil, err
		}
	}

	doc := storage.KBDoc{
		FilePath:     opts.FilePath,
		Slug:         kbmeta.NormalizeSlug(opts.FilePath),
		Slugs:        kbmeta.Slugs(opts.FilePath, p.Aliases),
		Title:        p.Title,
		Tags:         tags,
		Aliases:      p.Aliases,
		Status:       status,
		SupersededBy: p.SupersededBy,
		ValidUntil:   p.ValidUntil,
		ReviewBy:     p.ReviewBy,
		DocCreatedAt: created,
		DocUpdatedAt: updated,
		Origin:       origin,
		FrontMatter:  p.Extra,
		Metadata:     metadata,
		Content:      body,
		ContentHash:  ContentHash(raw),
		Links:        links,
		ChunkCount:   len(chunks),
	}
	return &Result{
		Write: storage.KBDocWrite{
			Doc:         doc,
			TagIndex:    kbmeta.TagIndex(tags),
			Chunks:      chunks,
			Embeddings:  embeddings,
			LegacyPaths: opts.LegacyPaths,
		},
		Parsed:   p,
		Warnings: warnings,
	}, nil
}

// embedChunks chunks the body and embeds each chunk. With a title, the
// embedded text of each chunk is prefixed with it (ADR section 2); the
// stored chunk text stays the body slice.
func embedChunks(ctx context.Context, emb embedder.Embedder, body, title string, size, overlap int) ([]string, [][]float32, error) {
	if emb == nil {
		return nil, nil, fmt.Errorf("kbindex: no embedder")
	}
	if size <= 0 {
		size = embedder.DefaultMaxChunkSize
	}
	if overlap < 0 {
		overlap = embedder.DefaultChunkOverlap
	}
	chunks := embedder.ChunkText(body, size, overlap)
	if len(chunks) == 0 {
		chunks = []string{body}
	}
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		if title != "" {
			texts[i] = title + "\n\n" + c
		} else {
			texts[i] = c
		}
	}
	embeddings := make([][]float32, len(texts))
	for i, t := range texts {
		e, err := emb.EmbedQuery(ctx, t)
		if err != nil {
			return nil, nil, fmt.Errorf("kbindex: embed chunk %d: %w", i, err)
		}
		embeddings[i] = e
	}
	return chunks, embeddings, nil
}
