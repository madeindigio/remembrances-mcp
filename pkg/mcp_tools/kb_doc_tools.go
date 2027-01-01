package mcp_tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// Handlers of the document-level kb_* tools (schema v17,
// docs/adr/kb-document-metadata.md). They work through the scoped
// storage.KBDocumentStore methods and refuse to run on a storage without it.
// Logs carry fixed codes only, never paths or document content, and the
// error a tool returns for a failed storage call names a fixed code only
// (kbStorageError): a storage error can carry record, org or scope ids.

const maxToolDocBytes = 500 * 1024 // keep consistent with the KB watcher

// errNoKBDocumentStore is returned when the configured storage has no
// document-level KB API.
var errNoKBDocumentStore = errors.New("the knowledge-base document tools need a storage implementing the v17 document store (storage.KBDocumentStore); this storage does not")

func (tm *ToolManager) kbStore() (storage.KBDocumentStore, error) {
	if st, ok := tm.storage.(storage.KBDocumentStore); ok {
		return st, nil
	}
	return nil, errNoKBDocumentStore
}

func textResult(text string) *protocol.CallToolResult {
	return protocol.NewCallToolResult([]protocol.Content{&protocol.TextContent{Type: "text", Text: text}}, false)
}

func toonResult(v interface{}) *protocol.CallToolResult { return textResult(MarshalTOON(v)) }

func kbTime(t *time.Time) interface{} {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// putIf adds v under k unless it is empty.
func putIf(m map[string]interface{}, k string, v interface{}) {
	switch x := v.(type) {
	case nil:
		return
	case string:
		if x == "" {
			return
		}
	case []string:
		if len(x) == 0 {
			return
		}
	case map[string]interface{}:
		if len(x) == 0 {
			return
		}
	case bool:
		if !x {
			return
		}
	}
	m[k] = v
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// kbDocView renders a document for a tool result.
func kbDocView(d *storage.KBDoc, now time.Time, withContent bool) map[string]interface{} {
	m := map[string]interface{}{
		"file_path": d.FilePath,
		"status":    d.Status,
		"tags":      nonNilStrings(d.Tags),
		"origin":    d.Origin,
	}
	putIf(m, "title", d.Title)
	putIf(m, "aliases", d.Aliases)
	putIf(m, "superseded_by", d.SupersededBy)
	putIf(m, "valid_until", kbTime(d.ValidUntil))
	putIf(m, "review_by", kbTime(d.ReviewBy))
	putIf(m, "outdated", d.Outdated(now))
	putIf(m, "stale", d.Stale(now))
	putIf(m, "outdated_by", d.OutdatedBy)
	putIf(m, "outdated_at", kbTime(d.OutdatedAt))
	putIf(m, "outdated_reason", d.OutdatedReason)
	putIf(m, "doc_created_at", kbTime(&d.DocCreatedAt))
	putIf(m, "doc_updated_at", kbTime(&d.DocUpdatedAt))
	putIf(m, "created_by", d.CreatedBy)
	putIf(m, "updated_by", d.UpdatedBy)
	m["chunk_count"] = d.ChunkCount
	if withContent {
		m["content"] = d.Content
		putIf(m, "front_matter", d.FrontMatter)
		putIf(m, "metadata", d.Metadata)
	}
	return m
}

func kbHitView(h storage.KBSearchHit, grouped bool) map[string]interface{} {
	m := map[string]interface{}{
		"file_path":  h.FilePath,
		"similarity": h.Similarity,
		"score":      h.Score,
		"content":    h.Content,
	}
	if !grouped || h.ChunkIndex > 0 {
		m["chunk_index"] = h.ChunkIndex
	}
	putIf(m, "title", h.Title)
	putIf(m, "tags", h.Tags)
	putIf(m, "status", h.Status)
	putIf(m, "outdated", h.Outdated)
	putIf(m, "stale", h.Stale)
	putIf(m, "superseded_by", h.SupersededBy)
	putIf(m, "doc_created_at", kbTime(h.DocCreatedAt))
	putIf(m, "doc_updated_at", kbTime(h.DocUpdatedAt))
	putIf(m, "origin", h.Origin)
	putIf(m, "legacy", h.Legacy)
	return m
}

func kbLinkViews(views []storage.KBLinkView) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(views))
	for _, v := range views {
		m := map[string]interface{}{"target": v.TargetRaw, "slug": v.TargetSlug, "resolved": v.Resolved}
		putIf(m, "heading", v.Heading)
		putIf(m, "label", v.Label)
		putIf(m, "file_path", v.FilePath)
		putIf(m, "ambiguous", v.Ambiguous)
		out = append(out, m)
	}
	return out
}

func kbBacklinkViews(backs []storage.KBBacklink) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(backs))
	for _, b := range backs {
		m := map[string]interface{}{"file_path": b.FilePath}
		putIf(m, "label", b.Label)
		out = append(out, m)
	}
	return out
}

func kbRelatedViews(rel []storage.KBRelated) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(rel))
	for _, r := range rel {
		out = append(out, map[string]interface{}{"file_path": r.FilePath, "score": r.Score, "reasons": nonNilStrings(r.Reasons)})
	}
	return out
}

func kbLinkCounts(views []storage.KBLinkView) map[string]interface{} {
	resolved, ambiguous := 0, 0
	for _, v := range views {
		if v.Resolved {
			resolved++
		} else if len(v.Ambiguous) > 0 {
			ambiguous++
		}
	}
	m := map[string]interface{}{
		"total":      len(views),
		"resolved":   resolved,
		"unresolved": len(views) - resolved,
	}
	if ambiguous > 0 {
		m["ambiguous"] = ambiguous
	}
	return m
}

func (tm *ToolManager) kbNotFound(ctx context.Context, rawPath string) *protocol.CallToolResult {
	paths := tm.kbVisiblePaths(ctx)
	suggestions := AlternativeSuggestions{
		SimilarNames: FindSimilarStrings(rawPath, paths, defaultMaxDistance),
		OtherIDs:     paths,
	}
	if len(paths) > kbMaxSuggestedPaths {
		suggestions.OtherIDs = paths[:kbMaxSuggestedPaths]
	}
	return textResult(CreateEmptyResultTOON(fmt.Sprintf("No document found at path '%s'", rawPath), suggestions))
}

const kbMaxSuggestedPaths = 20

// kbVisiblePaths lists the document paths the caller can see: v17 documents
// and legacy chunk rows (their "#chunk<i>" suffix stripped), deduplicated.
func (tm *ToolManager) kbVisiblePaths(ctx context.Context) []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if i := strings.LastIndex(p, "#chunk"); i >= 0 {
			p = p[:i]
		}
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if st, ok := tm.storage.(storage.KBDocumentStore); ok {
		docs, err := st.ListKBDocuments(ctx, storage.KBListQuery{Sort: "path", IncludeOutdated: true, Limit: kbMaxListLimit})
		if err != nil {
			slog.Warn("kb: listing documents for suggestions failed", "code", "kb_suggest_list_failed")
		}
		for _, d := range docs {
			add(d.FilePath)
		}
	}
	legacy, err := tm.storage.ListDocumentPaths(ctx)
	if err != nil {
		slog.Warn("kb: listing legacy documents for suggestions failed", "code", "kb_suggest_legacy_failed")
	}
	for _, p := range legacy {
		add(p)
	}
	return paths
}

// kbStorageError logs a failed storage call with its fixed code and returns
// the tool error for it. The storage error itself is not passed on: it can
// embed record, org or scope ids, some of them of scopes the caller cannot
// read. what says which step failed.
func kbStorageError(what, code string, err error) error {
	if errors.Is(err, storage.ErrKBReasonWithoutStatusChange) {
		return fmt.Errorf("%s: a reason is recorded only with a status change, and the document already has this status: give a different status or leave reason out", what)
	}
	if errors.Is(err, storage.ErrReadOnlyScope) {
		return fmt.Errorf("%s: %w", what, err)
	}
	slog.Warn("kb: storage call failed", "code", code)
	return fmt.Errorf("%s: storage error (code=%s)", what, code)
}

// kbFilesystemAllowed reports whether a tool call may touch the KB
// directory. The watcher indexes the files as the service principal
// (storage.ServicePrincipal), so the files belong to the service scope: a
// caller reads, writes or removes them only when its write scope is the
// service principal's (same org and write scope, which is how storage
// scopes rows). In single-scope and team mode they are equal. A call without
// a principal runs as the local principal (the legacy path), unless
// require_principal is on, in which case storage refuses it anyway.
func (tm *ToolManager) kbFilesystemAllowed(ctx context.Context) bool {
	if tm.knowledgeBasePath == "" {
		return false
	}
	caller, ok := principal.FromContext(ctx)
	if !ok {
		if storage.RequirePrincipal() {
			return false
		}
		caller = storage.LocalPrincipal()
	}
	svc := storage.ServicePrincipal()
	return caller.Org == svc.Org && caller.WriteScope == svc.WriteScope
}

const kbForeignScopeNote = "the knowledge base directory belongs to the service scope (the watcher indexes it as the service principal) and this caller writes to another scope"

// kbFileExists reports whether the KB directory holds a regular file for the
// document path rel, named as readMarkdownFile and saveMarkdownFile name it.
func (tm *ToolManager) kbFileExists(rel string) bool {
	if tm.knowledgeBasePath == "" {
		return false
	}
	_, err := pathguard.ReadPath(tm.knowledgeBasePath, kbMarkdownName(rel))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("kb: document file check failed", "code", "kb_file_stat_failed")
	}
	return err == nil
}

// ---------------------------------------------------------------------------
// kb_add_document

func (tm *ToolManager) addDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input AddDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	canonical, legacy, err := kbDocPaths(input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("invalid file_path: %w", err)
	}
	content := input.Content
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("document content is empty")
	}
	if len(content) > maxToolDocBytes {
		return nil, fmt.Errorf("document too large: %d bytes (max %d)", len(content), maxToolDocBytes)
	}

	var warnings []string
	origin := kbmeta.OriginFile
	switch {
	case input.Virtual:
		origin = kbmeta.OriginVirtual
	case tm.knowledgeBasePath == "":
		origin = kbmeta.OriginVirtual
	case !tm.kbFilesystemAllowed(ctx):
		origin = kbmeta.OriginVirtual
		warnings = append(warnings, "stored as a virtual document, no file written: "+kbForeignScopeNote)
	case !kbIsMarkdown(canonical):
		// .markdown and .mdx keep their extension (kbmeta.CanonicalPath) but
		// the watcher indexes .md files only.
		origin = kbmeta.OriginVirtual
		warnings = append(warnings, "stored as a virtual document: the watcher indexes .md files only, so .markdown and .mdx paths are not written to the knowledge base directory")
	}

	// The tags argument replaces the front matter tags. For a file-backed
	// document the file says so too, so that the database and the file agree
	// and the watcher does not revert the tags at its next pass.
	if origin == kbmeta.OriginFile && input.Tags != nil {
		if tags := kbmeta.NormalizeTags(input.Tags); len(tags) > 0 {
			content = kbmeta.SetFrontMatterKeys(content, map[string]any{"tags": tags}, nil)
		} else {
			content = kbmeta.SetFrontMatterKeys(content, nil, []string{"tags"})
		}
		if len(content) > maxToolDocBytes {
			return nil, fmt.Errorf("document too large with its tags: %d bytes (max %d)", len(content), maxToolDocBytes)
		}
	}

	chunkSize, chunkOverlap := tm.kbChunkSize, tm.kbChunkOverlap
	if chunkSize <= 0 {
		chunkSize = 800
	}
	if chunkOverlap < 0 {
		chunkOverlap = 200
	}
	metadata := input.Metadata.AsMap()
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	metadata["source"] = "tool"
	metadata["tool"] = "kb_add_document"
	metadata["total_size"] = len(content)
	metadata["chunk_size"] = chunkSize
	metadata["chunk_overlap"] = chunkOverlap

	built, err := kbindex.Build(ctx, tm.embedder, content, kbindex.Options{
		FilePath:     canonical,
		LegacyPaths:  legacy,
		Origin:       origin,
		Tags:         input.Tags,
		Metadata:     metadata,
		ChunkSize:    chunkSize,
		ChunkOverlap: chunkOverlap,
	})
	if err != nil {
		return nil, fmt.Errorf(errGenEmbedding, err)
	}
	warnings = append(warnings, built.Warnings...)

	// The file goes first so that a refused path (symlink, outside the
	// directory) fails the call before anything is stored. Its content hash
	// is the one built above (same text), so the watcher event that follows
	// finds the document unchanged. A failed database write restores the
	// previous file, or removes the new one.
	existed, previous := false, ""
	if origin == kbmeta.OriginFile {
		existed = tm.kbFileExists(canonical)
		if existed {
			if previous, err = tm.readMarkdownFile(canonical); err != nil {
				slog.Warn("kb: document file read failed", "code", "kb_file_read_failed")
				return nil, fmt.Errorf("failed to read the existing document file: %w", err)
			}
		}
		if err := tm.saveMarkdownFile(canonical, content); err != nil {
			slog.Warn("kb: document file write failed", "code", "kb_file_write_failed")
			return nil, fmt.Errorf("failed to write the document file: %w", err)
		}
	}

	doc, err := st.SaveKBDocument(ctx, built.Write)
	if err != nil {
		if origin == kbmeta.OriginFile {
			var rbErr error
			if existed {
				rbErr = tm.saveMarkdownFile(canonical, previous)
			} else {
				rbErr = tm.removeMarkdownFile(canonical)
			}
			if rbErr != nil {
				slog.Warn("kb: rollback of the document file failed", "code", "kb_file_rollback_failed")
			}
		}
		return nil, kbStorageError("failed to add document to database", "kb_save_failed", err)
	}

	views, err := st.ResolveKBLinks(ctx, doc)
	if err != nil {
		return nil, kbStorageError("failed to resolve the document links", "kb_links_failed", err)
	}

	resp := map[string]interface{}{
		"message":   fmt.Sprintf("Document '%s' stored (%s)", doc.FilePath, doc.Origin),
		"file_path": doc.FilePath,
		"origin":    doc.Origin,
		"status":    doc.Status,
		"tags":      nonNilStrings(doc.Tags),
		"chunks":    doc.ChunkCount,
		"links":     kbLinkCounts(views),
	}
	putIf(resp, "title", doc.Title)
	putIf(resp, "warnings", warnings)
	return toonResult(resp), nil
}

// ---------------------------------------------------------------------------
// kb_search_documents

func (tm *ToolManager) searchDocumentsHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input SearchDocumentsInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	q, err := kbSearchQuery(input, now)
	if err != nil {
		return nil, err
	}
	q.Embedding, err = tm.embedder.EmbedQuery(ctx, input.Query)
	if err != nil {
		return nil, fmt.Errorf(errGenQueryEmbedding, err)
	}
	hits, err := st.SearchKBDocuments(ctx, q)
	if err != nil {
		return nil, kbStorageError("failed to search documents", "kb_search_failed", err)
	}
	if len(hits) == 0 {
		paths := tm.kbVisiblePaths(ctx)
		suggestions := AlternativeSuggestions{SimilarNames: FindSimilarStrings(input.Query, paths, defaultMaxDistance), OtherIDs: paths}
		if len(paths) > kbMaxSuggestedPaths {
			suggestions.OtherIDs = paths[:kbMaxSuggestedPaths]
		}
		return textResult(CreateEmptyResultTOON(fmt.Sprintf("No documents found for query '%s'", input.Query), suggestions)), nil
	}

	results := make([]map[string]interface{}, 0, len(hits))
	for _, h := range hits {
		results = append(results, kbHitView(h, q.GroupByDocument))
	}
	resp := map[string]interface{}{
		"query":   input.Query,
		"limit":   q.Limit,
		"sort":    q.Sort,
		"count":   len(results),
		"results": results,
	}
	if !q.GroupByDocument {
		resp["group_by_document"] = false
	}
	if top := hits[0]; !top.Legacy {
		doc, err := st.GetKBDocument(ctx, top.FilePath)
		if err != nil {
			return nil, kbStorageError("failed to read the top result", "kb_get_failed", err)
		}
		if doc != nil {
			related, err := st.RelatedKBDocuments(ctx, doc, kbRelatedTopN)
			if err != nil {
				return nil, kbStorageError("failed to list the documents related to the top result", "kb_related_failed", err)
			}
			if len(related) > 0 {
				resp["related_to_top_result"] = kbRelatedViews(related)
			}
		}
	}
	return toonResult(resp), nil
}

// ---------------------------------------------------------------------------
// kb_get_document

func (tm *ToolManager) getDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input GetDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	canonical, legacy, err := kbDocPaths(input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("invalid file_path: %w", err)
	}
	doc, err := st.GetKBDocument(ctx, canonical, legacy...)
	if err != nil {
		return nil, kbStorageError("failed to get document", "kb_get_failed", err)
	}
	if doc != nil {
		views, err := st.ResolveKBLinks(ctx, doc)
		if err != nil {
			return nil, kbStorageError("failed to resolve the document links", "kb_links_failed", err)
		}
		backs, err := st.KBBacklinks(ctx, doc)
		if err != nil {
			return nil, kbStorageError("failed to list the document backlinks", "kb_backlinks_failed", err)
		}
		return toonResult(map[string]interface{}{
			"source":    "database",
			"path":      doc.FilePath,
			"document":  kbDocView(doc, time.Now().UTC(), true),
			"links":     kbLinkViews(views),
			"backlinks": kbBacklinkViews(backs),
		}), nil
	}

	// Documents written before v17 have chunk rows only.
	for _, p := range append(legacy, canonical) {
		old, err := tm.storage.GetDocument(ctx, p)
		if err != nil {
			return nil, kbStorageError("failed to get document", "kb_legacy_get_failed", err)
		}
		if old != nil {
			d := *old
			d.ID, d.Embedding = "", nil
			return toonResult(map[string]interface{}{
				"source":   "database",
				"legacy":   true,
				"note":     "document stored before v17: content is its first chunk; re-add it or let the watcher re-index it for the full document",
				"path":     p,
				"document": d,
			}), nil
		}
	}

	// A file with no document yet (the watcher has not indexed it) is read
	// from the directory, by callers of the service scope only: the files
	// belong to it.
	if tm.kbFilesystemAllowed(ctx) {
		content, err := tm.readMarkdownFile(canonical)
		if err != nil {
			slog.Warn("kb: document file read failed", "code", "kb_file_read_failed")
		} else if content != "" {
			return toonResult(map[string]interface{}{
				"source":  "filesystem",
				"path":    canonical,
				"content": content,
			}), nil
		}
	}
	return tm.kbNotFound(ctx, input.FilePath), nil
}

// ---------------------------------------------------------------------------
// kb_delete_document

func (tm *ToolManager) deleteDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input DeleteDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	canonical, legacy, err := kbDocPaths(input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("invalid file_path: %w", err)
	}
	doc, err := st.GetKBDocument(ctx, canonical, legacy...)
	if err != nil {
		return nil, kbStorageError("failed to check document before delete", "kb_get_failed", err)
	}
	// A document stored before v17 has no origin: its file, when there is
	// one, was written at the canonical path plus ".md" when it had no
	// markdown extension, which is the canonical path now. The file is
	// removed by callers of the service scope only: the files belong to it.
	fsAllowed := tm.kbFilesystemAllowed(ctx)
	removeFile := false
	filePath := canonical
	var warnings []string
	if doc != nil {
		filePath = doc.FilePath
		hasFile := doc.Origin == kbmeta.OriginFile && tm.kbFileExists(filePath)
		removeFile = hasFile && fsAllowed
		if hasFile && !fsAllowed {
			warnings = append(warnings, "the file was kept: "+kbForeignScopeNote)
		}
	} else if fsAllowed {
		removeFile = tm.kbFileExists(canonical)
	}

	deleted, err := st.DeleteKBDocument(ctx, canonical, legacy...)
	if err != nil {
		return nil, kbStorageError("failed to delete document from database", "kb_delete_failed", err)
	}
	if !deleted && !removeFile {
		return tm.kbNotFound(ctx, input.FilePath), nil
	}
	fileRemoved := false
	if removeFile {
		if err := tm.removeMarkdownFile(filePath); err != nil {
			slog.Warn("kb: document file removal failed", "code", "kb_file_remove_failed")
			warnings = append(warnings, "the database rows were deleted but the file could not be removed: "+err.Error())
		} else {
			fileRemoved = true
		}
	}
	resp := map[string]interface{}{
		"message":      fmt.Sprintf("Document '%s' deleted", filePath),
		"file_path":    filePath,
		"database":     deleted,
		"file_removed": fileRemoved,
	}
	putIf(resp, "warnings", warnings)
	return toonResult(resp), nil
}

// ---------------------------------------------------------------------------
// kb_update_document_metadata and kb_mark_outdated

func (tm *ToolManager) updateDocumentMetadataHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input UpdateDocumentMetadataInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	return tm.patchDocument(ctx, input.FilePath, func(canonical string) (storage.KBMetadataPatch, error) {
		return kbMetadataPatch(input, canonical)
	})
}

func (tm *ToolManager) markOutdatedHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input MarkOutdatedInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	return tm.patchDocument(ctx, input.FilePath, func(string) (storage.KBMetadataPatch, error) {
		return kbMarkOutdatedPatch(input), nil
	})
}

// patchDocument applies a metadata patch to a document and, for a
// file-backed one, rewrites the keys the patch touches in the file's front
// matter, so that the watcher re-indexes the same metadata instead of
// reverting it.
//
// Order for a file-backed document: the new file text is computed first, the
// database is updated with its content hash in the same
// UpdateKBDocumentMetadata call, then the file is written. The watcher event
// that follows the write finds the stored hash equal to the file's and does
// nothing (no re-embedding, updated_by stays the caller). When the file
// cannot be written, the database change is rolled back (kbRevertPatch) and
// the call fails; if the rollback fails too, the stored hash no longer
// matches the file, so the watcher re-indexes the file at its next event or
// scan, which restores the file's metadata: either way the file wins.
func (tm *ToolManager) patchDocument(ctx context.Context, rawPath string, build func(canonical string) (storage.KBMetadataPatch, error)) (*protocol.CallToolResult, error) {
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	canonical, legacy, err := kbDocPaths(rawPath)
	if err != nil {
		return nil, fmt.Errorf("invalid file_path: %w", err)
	}
	cur, err := st.GetKBDocument(ctx, canonical, legacy...)
	if err != nil {
		return nil, kbStorageError("failed to get document", "kb_get_failed", err)
	}
	if cur == nil {
		return tm.kbNotFound(ctx, rawPath), nil
	}
	patch, err := build(cur.FilePath)
	if err != nil {
		return nil, err
	}

	var warnings []string
	next := "" // the new file text, when the file changes
	if cur.Origin == kbmeta.OriginFile && tm.knowledgeBasePath != "" {
		var warn string
		next, warn = tm.frontMatterRewrite(ctx, cur, patch)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		if next != "" {
			hash := kbindex.ContentHash(next)
			patch.ContentHash = &hash
		}
	}

	doc, err := st.UpdateKBDocumentMetadata(ctx, cur.FilePath, patch)
	if err != nil {
		return nil, kbStorageError("failed to update the document metadata", "kb_update_failed", err)
	}
	if doc == nil {
		return tm.kbNotFound(ctx, rawPath), nil
	}

	fileUpdated := false
	if next != "" {
		if err := tm.saveMarkdownFile(doc.FilePath, next); err != nil {
			slog.Warn("kb: document file write failed", "code", "kb_file_write_failed")
			if _, rbErr := st.UpdateKBDocumentMetadata(ctx, cur.FilePath, kbRevertPatch(cur, patch)); rbErr != nil {
				slog.Warn("kb: rollback of the metadata update failed", "code", "kb_update_rollback_failed")
				return nil, fmt.Errorf("the document file could not be written (%v) and the metadata update could not be rolled back: "+
					"the watcher restores the file's metadata at its next pass over the file", err)
			}
			return nil, fmt.Errorf("metadata not updated: the document file could not be written: %w", err)
		}
		fileUpdated = true
	}
	resp := map[string]interface{}{
		"message":      fmt.Sprintf("Metadata of '%s' updated", doc.FilePath),
		"document":     kbDocView(doc, time.Now().UTC(), false),
		"file_updated": fileUpdated,
	}
	putIf(resp, "warnings", warnings)
	return toonResult(resp), nil
}

// frontMatterRewrite returns the text a file-backed document's file gets
// for patch, or "" when the file is left as it is, with a warning when the
// file cannot be (or may not be) rewritten. Only the keys the patch touches
// are set or removed (kbmeta.SetFrontMatterKeys); every other key, comment
// and the key order stay as written.
func (tm *ToolManager) frontMatterRewrite(ctx context.Context, doc *storage.KBDoc, patch storage.KBMetadataPatch) (string, string) {
	if !tm.kbFilesystemAllowed(ctx) {
		return "", "the metadata was stored but the file front matter was not updated: " + kbForeignScopeNote
	}
	raw, err := tm.readMarkdownFile(doc.FilePath)
	if err != nil {
		slog.Warn("kb: document file read failed", "code", "kb_file_read_failed")
		return "", "the metadata was stored but the file could not be read to update its front matter: " + err.Error()
	}
	if raw == "" {
		return "", "the metadata was stored but the document file is missing; the watcher will remove the document at its next scan"
	}
	set, remove := kbFrontMatterKeys(raw, patch)
	next := kbmeta.SetFrontMatterKeys(raw, set, remove)
	if next == raw {
		return "", ""
	}
	return next, ""
}

// ---------------------------------------------------------------------------
// kb_related_documents

func (tm *ToolManager) relatedDocumentsHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input RelatedDocumentsInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	limit, err := kbLimit("limit", input.Limit, kbMaxLinkLimit)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(input.FilePath) == "" {
		wanted, err := st.WantedKBTargets(ctx, limit)
		if err != nil {
			return nil, kbStorageError("failed to list wanted documents", "kb_wanted_failed", err)
		}
		out := make([]map[string]interface{}, 0, len(wanted))
		for _, w := range wanted {
			out = append(out, map[string]interface{}{"slug": w.Slug, "target": w.Raw, "count": w.Count, "sources": nonNilStrings(w.Sources)})
		}
		return toonResult(map[string]interface{}{
			"message": "Link targets no visible document answers to, most wanted first",
			"count":   len(out),
			"wanted":  out,
		}), nil
	}

	canonical, legacy, err := kbDocPaths(input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("invalid file_path: %w", err)
	}
	doc, err := st.GetKBDocument(ctx, canonical, legacy...)
	if err != nil {
		return nil, kbStorageError("failed to get document", "kb_get_failed", err)
	}
	if doc == nil {
		return tm.kbNotFound(ctx, input.FilePath), nil
	}
	related, err := st.RelatedKBDocuments(ctx, doc, limit)
	if err != nil {
		return nil, kbStorageError("failed to list related documents", "kb_related_failed", err)
	}
	views, err := st.ResolveKBLinks(ctx, doc)
	if err != nil {
		return nil, kbStorageError("failed to resolve the document links", "kb_links_failed", err)
	}
	backs, err := st.KBBacklinks(ctx, doc)
	if err != nil {
		return nil, kbStorageError("failed to list the document backlinks", "kb_backlinks_failed", err)
	}
	return toonResult(map[string]interface{}{
		"file_path": doc.FilePath,
		"related":   kbRelatedViews(related),
		"links":     kbLinkViews(views),
		"backlinks": kbBacklinkViews(backs),
	}), nil
}

// ---------------------------------------------------------------------------
// kb_list_documents

func (tm *ToolManager) listDocumentsHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input ListDocumentsInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}
	st, err := tm.kbStore()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	q, err := kbListQuery(input, now)
	if err != nil {
		return nil, err
	}
	docs, err := st.ListKBDocuments(ctx, q)
	if err != nil {
		return nil, kbStorageError("failed to list documents", "kb_list_failed", err)
	}
	out := make([]map[string]interface{}, 0, len(docs))
	for i := range docs {
		out = append(out, kbDocView(&docs[i], now, false))
	}
	return toonResult(map[string]interface{}{
		"sort":      q.Sort,
		"limit":     q.Limit,
		"count":     len(out),
		"documents": out,
	}), nil
}
