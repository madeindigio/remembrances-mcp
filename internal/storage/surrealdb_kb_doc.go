package storage

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// The document-level knowledge base (schema v17, docs/adr/kb-document-metadata.md).
//
// A document is one live kb_doc row plus its chunk rows in knowledge_base
// (file_path "<path>#chunk<i>", source_file "<path>"). Both are written in one
// transaction and read through the tenancy predicates like every other table.
// The chunk rows carry denormalised copies of the fields the search filters
// on (tag_index, status, valid_until, doc_created_at, doc_updated_at, title),
// so the filters run inside the vector query rather than after it.

var _ KBDocumentStore = (*SurrealDBStorage)(nil)

const (
	kbDefaultSearchLimit = 10
	kbMaxSearchLimit     = 100
	// kbOverFetchFactor and kbMaxFetch bound the candidate set fetched when
	// results are grouped per document or re-ranked in Go.
	kbOverFetchFactor = 5
	kbMaxFetch        = 500

	kbDefaultListLimit    = 50
	kbMaxListLimit        = 500
	kbDefaultRelatedLimit = 10
	kbDefaultWantedLimit  = 20

	kbStatusActive = "active"
	kbOriginFile   = "file"
	kbOriginVirt   = "virtual"
)

// kbOutdatedStatuses are the statuses default search hides.
var kbOutdatedStatuses = []string{"outdated", "superseded"}

// kbDocColumns is every kb_doc column but content, for listings.
const kbDocColumns = "id, org_id, scope, file_path, slug, slugs, title, tags, tag_index, aliases, status, superseded_by, " +
	"valid_until, review_by, outdated_by, outdated_at, outdated_reason, doc_created_at, doc_updated_at, origin, " +
	"front_matter, metadata, content_hash, links, link_slugs, chunk_count, created_by, updated_by, created_at, updated_at"

// kbKNNCondition is the vector predicate of SearchKBDocuments.
//
// It is the exact brute-force operator `<|k,COSINE|>`, not the HNSW
// `<|k,ef|>` knnCondition renders, because SearchKBDocuments always combines
// the vector predicate with other conditions (tenancy, tags, path, dates,
// status). Probed on SurrealDB 4.0.1 with 3000 chunk rows of which 5 carry
// a given tag (embedded unless noted):
//
//   - `embedding <|3,150|> $q AND tag_index CONTAINSANY [...]` returned the
//     three tagged rows, but the same conditions in the other order returned
//     one, and with an index on tag_index the planner served the tag index
//     and returned one;
//   - `<|3,150|>` with a `string::starts_with(...)` condition matched by
//     hundreds of rows returned two;
//   - `<|k,COSINE|>` with the same conditions returned exactly k rows, the
//     same set as a full `ORDER BY similarity` scan, in every order, on the
//     embedded engine and on a remote server;
//   - on that (deliberately tie-heavy) data set the unfiltered `<|5,150|>`
//     returned rows of similarity 0 while rows of 0.89 existed, embedded
//     and remote.
//
// The HNSW operator filters inside its candidate list, so a selective
// condition starves it; the brute-force operator applies the conditions
// first. The cost is a cosine per live row of the caller's scopes (about
// 10 to 60 ms per 3000 rows in the probe), which a knowledge base of
// documents affords; a store with very many chunks would want an HNSW path
// for unfiltered queries. For the same reason knowledge_base gets no index
// on tag_index.
func kbKNNCondition(k int) string {
	return fmt.Sprintf("embedding <|%d,COSINE|> $query_embedding", k)
}

// ---------------------------------------------------------------------------
// Writes

// SaveKBDocument writes the kb_doc row and its chunk rows in one transaction.
func (s *SurrealDBStorage) SaveKBDocument(ctx context.Context, w KBDocWrite) (*KBDoc, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	doc := w.Doc
	if strings.TrimSpace(doc.FilePath) == "" {
		return nil, fmt.Errorf("kb document: empty file path")
	}
	if len(w.Chunks) != len(w.Embeddings) {
		return nil, fmt.Errorf("kb document: chunks and embeddings length mismatch: %d chunks vs %d embeddings", len(w.Chunks), len(w.Embeddings))
	}
	status := doc.Status
	if status == "" {
		status = kbStatusActive
	}
	if !containsString(migrations.KBDocStatuses, status) {
		return nil, fmt.Errorf("kb document: invalid status %q", status)
	}
	origin := doc.Origin
	if origin == "" {
		origin = kbOriginVirt
	}
	if !containsString(migrations.KBDocOrigins, origin) {
		return nil, fmt.Errorf("kb document: invalid origin %q", origin)
	}

	paths := kbPaths(doc.FilePath, w.LegacyPaths...)
	slugs := kbDedupe(doc.Slugs)
	if len(slugs) == 0 {
		slugs = kbFallbackSlugs(doc.FilePath, doc.Aliases)
	}
	slug := doc.Slug
	if slug == "" && len(slugs) > 0 {
		slug = slugs[0]
	}
	tagIndex := w.TagIndex
	if tagIndex == nil {
		tagIndex = kbmeta.TagIndex(doc.Tags)
	}
	metadata := doc.Metadata
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	frontMatter := doc.FrontMatter
	if frontMatter == nil {
		frontMatter = map[string]interface{}{}
	}

	chunkCount := len(w.Chunks)
	chunks := make([]map[string]interface{}, 0, chunkCount)
	for i, text := range w.Chunks {
		chunkMetadata := make(map[string]interface{}, len(metadata)+2)
		for k, v := range metadata {
			chunkMetadata[k] = v
		}
		chunkMetadata["chunk_index"] = i
		chunkMetadata["chunk_count"] = chunkCount
		chunks = append(chunks, map[string]interface{}{
			"file_path":   fmt.Sprintf("%s#chunk%d", doc.FilePath, i),
			"content":     text,
			"embedding":   normalizeEmbedding(w.Embeddings[i]),
			"metadata":    chunkMetadata,
			"chunk_index": i,
		})
	}

	own := map[string]interface{}{
		"paths":         paths,
		"file_path":     doc.FilePath,
		"slug":          slug,
		"slugs":         slugs,
		"title":         doc.Title,
		"tags":          kbNonNil(doc.Tags),
		"tag_index":     kbNonNil(tagIndex),
		"aliases":       kbNonNil(doc.Aliases),
		"status":        status,
		"superseded_by": doc.SupersededBy,
		"origin":        origin,
		"front_matter":  frontMatter,
		"metadata":      metadata,
		"content":       doc.Content,
		"content_hash":  doc.ContentHash,
		"links":         kbLinksParam(doc.Links),
		"link_slugs":    kbLinkSlugs(doc.Links),
		"chunk_count":   chunkCount,
		"chunks":        chunks,
		"user_id":       t.Principal().LegacyUserID,
	}

	// Optional values are rendered in Go: an absent one is the literal NONE
	// rather than a NULL parameter, which the remote server refuses for an
	// option<datetime>, and datetimes travel as RFC 3339 text cast with
	// <datetime>, which both client paths accept.
	optTime := func(name string, v *time.Time) string {
		if v == nil || v.IsZero() {
			return "NONE"
		}
		own[name] = v.UTC().Format(time.RFC3339Nano)
		return "<datetime>$" + name
	}
	validUntil := optTime("valid_until", doc.ValidUntil)
	reviewBy := optTime("review_by", doc.ReviewBy)

	// $hist is the most recently invalidated row of the same paths in the
	// write scope, read only when there is no live one: a watcher's atomic
	// save (delete, then create) or a delete followed by a re-add keeps the
	// creation date and the creator. Nothing else is inherited from it.
	createdAt := "($prev.doc_created_at ?? $hist.doc_created_at ?? $prev_chunk.created_at ?? time::now())"
	if !doc.DocCreatedAt.IsZero() {
		createdAt = optTime("doc_created_at", &doc.DocCreatedAt)
	}
	updatedAt := "time::now()"
	if !doc.DocUpdatedAt.IsZero() {
		updatedAt = optTime("doc_updated_at", &doc.DocUpdatedAt)
	}

	// The status audit: values the caller supplies win; otherwise a status
	// change against the previous row is recorded as this principal now, and
	// an unchanged status keeps the previous audit.
	outdatedBy := "(IF $status_changed { " + t.userExpr() + " } ELSE { $prev.outdated_by })"
	if key, ok := keyOfTable(doc.OutdatedBy, "app_user"); ok {
		own["outdated_by_key"] = key
		outdatedBy = "type::record('app_user', $outdated_by_key)"
	}
	outdatedAt := "(IF $status_changed { time::now() } ELSE { $prev.outdated_at })"
	if doc.OutdatedAt != nil && !doc.OutdatedAt.IsZero() {
		outdatedAt = optTime("outdated_at", doc.OutdatedAt)
	}
	outdatedReason := "(IF $status_changed { NONE } ELSE { $prev.outdated_reason })"
	if doc.OutdatedReason != "" {
		own["outdated_reason"] = doc.OutdatedReason
		outdatedReason = "$outdated_reason"
	}

	// $hist is NONE whenever $prev exists, so the coalesce never mixes them.
	creator := "($prev.created_by ?? $hist.created_by)"
	if t.Principal().User != "" {
		creator = "($prev.created_by ?? $hist.created_by ?? " + t.userExpr() + ")"
	}

	// The previous rows read, invalidated and replaced are those of the
	// caller's write scope only. A copy of the same path in another readable
	// scope (an org or team scope) is left alone: the new row is created in
	// the write scope and shadows it for this caller (GetKBDocument prefers
	// the write scope), it does not tombstone someone else's document.
	docWhere := t.where(kbInWriteScope, "file_path IN $paths")
	chunkWhere := t.where(kbInWriteScope, "(source_file IN $paths OR file_path IN $paths)")
	histWhere := t.whereAny(kbInWriteScope, "valid_to != NONE", "file_path IN $paths")
	query := fmt.Sprintf(`BEGIN TRANSACTION;
LET $prev = (SELECT created_by, doc_created_at, status, outdated_by, outdated_at, outdated_reason FROM kb_doc %[1]s ORDER BY doc_created_at ASC LIMIT 1)[0];
LET $hist = IF $prev = NONE { (SELECT created_by, doc_created_at, valid_to FROM kb_doc %[15]s ORDER BY valid_to DESC LIMIT 1)[0] } ELSE { NONE };
LET $prev_chunk = (SELECT created_at FROM knowledge_base %[2]s ORDER BY created_at ASC LIMIT 1)[0];
LET $status_changed = $prev != NONE AND $prev.status != $status;
LET $dca = %[3]s;
LET $dua = %[4]s;
LET $vu = %[5]s;
UPDATE kb_doc SET %[6]s %[1]s;
UPDATE knowledge_base SET %[6]s %[2]s;
CREATE kb_doc CONTENT {
			%[7]supdated_by: %[8]s,
			file_path: $file_path,
			slug: $slug,
			slugs: $slugs,
			title: $title OR NONE,
			tags: $tags,
			tag_index: $tag_index,
			aliases: $aliases,
			status: $status,
			superseded_by: $superseded_by OR NONE,
			valid_until: $vu,
			review_by: %[9]s,
			outdated_by: %[10]s,
			outdated_at: %[11]s,
			outdated_reason: %[12]s,
			doc_created_at: $dca,
			doc_updated_at: $dua,
			origin: $origin,
			front_matter: $front_matter,
			metadata: $metadata,
			content: $content,
			content_hash: $content_hash,
			links: $links,
			link_slugs: $link_slugs,
			chunk_count: $chunk_count
		};
FOR $c IN $chunks {
	CREATE knowledge_base CONTENT {
			%[13]suser_id: $user_id,
			file_path: $c.file_path,
			content: $c.content,
			embedding: $c.embedding,
			metadata: $c.metadata,
			chunk_index: $c.chunk_index,
			chunk_count: $chunk_count,
			source_file: $file_path,
			content_hash: %[14]s,
			tag_index: $tag_index,
			status: $status,
			valid_until: $vu,
			doc_created_at: $dca,
			doc_updated_at: $dua,
			title: $title OR NONE
		};
};
COMMIT TRANSACTION;`,
		docWhere, chunkWhere, createdAt, updatedAt, validUntil, t.invalidateSet(),
		t.contentFieldsCreatedBy(creator), t.userExpr(), reviewBy, outdatedBy, outdatedAt, outdatedReason,
		t.contentFields(), migrations.ContentHashSurrealExpr("$c.content"), histWhere)

	if _, err := s.query(ctx, query, t.params(own)); err != nil {
		return nil, kbErr("save", err)
	}

	s.kbBumpDocumentCount(ctx, t, 1)

	stored, err := s.GetKBDocument(ctx, doc.FilePath)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("kb document: saved document is not readable back")
	}
	return stored, nil
}

// UpdateKBDocumentMetadata patches a document in place, without re-embedding.
//
// It acts on one row: the one GetKBDocument picks (the write scope wins), and
// on the chunks of that row's scope only, so a patch never reaches a copy of
// the same path in another scope. Write permission follows the rule of every
// other update and delete path of the storage layer: a principal may change
// any live row of a scope it can read (ReadScopes); narrowing what a caller
// may change is the job of the scope set its resolver hands over (Mem), not
// of this layer. So a copy visible only in a read scope is patched there.
func (s *SurrealDBStorage) UpdateKBDocumentMetadata(ctx context.Context, filePath string, patch KBMetadataPatch) (*KBDoc, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	row, err := s.kbPickDocument(ctx, t, kbPaths(filePath))
	if err != nil || row == nil {
		return nil, err
	}
	cur := kbDocFromRow(row)
	scopeKey, ok := keyOfTable(scopeOf(row), "mem_scope")
	if !ok {
		return nil, fmt.Errorf("kb document: stored row has no readable scope")
	}

	if patch.Reason != nil && strings.TrimSpace(*patch.Reason) != "" &&
		(patch.Status == nil || *patch.Status == cur.Status) {
		return nil, ErrKBReasonWithoutStatusChange
	}

	own := map[string]interface{}{"file_path": cur.FilePath, "kb_scope_key": scopeKey}
	var docSet, chunkSet []string
	set := func(field, expr string, chunks bool) {
		docSet = append(docSet, field+" = "+expr)
		if chunks {
			chunkSet = append(chunkSet, field+" = "+expr)
		}
	}
	optTime := func(name string, v *time.Time) string {
		if v == nil || v.IsZero() {
			return "NONE"
		}
		own[name] = v.UTC().Format(time.RFC3339Nano)
		return "<datetime>$" + name
	}

	if patch.Title != nil {
		own["title"] = *patch.Title
		set("title", "$title OR NONE", true)
	}
	if patch.Tags != nil {
		tags := kbNonNil(*patch.Tags)
		own["tags"] = tags
		own["tag_index"] = kbNonNil(kbmeta.TagIndex(tags))
		set("tags", "$tags", false)
		set("tag_index", "$tag_index", true)
	}
	if patch.Aliases != nil || patch.Slugs != nil {
		aliases := cur.Aliases
		if patch.Aliases != nil {
			aliases = kbNonNil(*patch.Aliases)
			own["aliases"] = aliases
			set("aliases", "$aliases", false)
		}
		var slugs []string
		if patch.Slugs != nil {
			slugs = kbDedupe(*patch.Slugs)
		} else {
			slugs = kbRecomputeSlugs(cur, aliases)
		}
		own["slugs"] = kbNonNil(slugs)
		set("slugs", "$slugs", false)
	}
	if patch.SupersededBy != nil {
		own["superseded_by"] = *patch.SupersededBy
		set("superseded_by", "$superseded_by OR NONE", false)
	}
	if patch.ValidUntil != nil {
		set("valid_until", optTime("valid_until", *patch.ValidUntil), true)
	}
	if patch.ReviewBy != nil {
		set("review_by", optTime("review_by", *patch.ReviewBy), false)
	}
	if patch.ContentHash != nil {
		own["content_hash"] = *patch.ContentHash
		set("content_hash", "$content_hash", false)
	}
	if patch.Status != nil {
		status := *patch.Status
		if !containsString(migrations.KBDocStatuses, status) {
			return nil, fmt.Errorf("kb document: invalid status %q", status)
		}
		own["status"] = status
		set("status", "$status", true)
		if status != cur.Status {
			set("outdated_by", t.userExpr(), false)
			set("outdated_at", "time::now()", false)
			reason := ""
			if patch.Reason != nil {
				reason = *patch.Reason
			}
			own["outdated_reason"] = reason
			set("outdated_reason", "$outdated_reason OR NONE", false)
		}
	}
	if len(docSet) == 0 {
		return cur, nil
	}
	docSet = append(docSet, "updated_by = "+t.userExpr())

	stmts := []string{
		"BEGIN TRANSACTION;",
		fmt.Sprintf("UPDATE kb_doc SET %s%s %s;", t.updateSet(), strings.Join(docSet, ", "),
			t.where(kbInPickedScope, "file_path = $file_path")),
	}
	if len(chunkSet) > 0 {
		stmts = append(stmts, fmt.Sprintf("UPDATE knowledge_base SET %s%s %s;", t.updateSet(), strings.Join(chunkSet, ", "),
			t.where(kbInPickedScope, "source_file = $file_path")))
	}
	stmts = append(stmts, "COMMIT TRANSACTION;")
	if _, err := s.query(ctx, strings.Join(stmts, "\n"), t.params(own)); err != nil {
		return nil, kbErr("update metadata", err)
	}
	return s.GetKBDocument(ctx, cur.FilePath)
}

// DeleteKBDocument invalidates the document, its chunks and any legacy chunk
// rows stored under the same paths, in one scope: the scope of the row
// GetKBDocument picks, or, when only legacy chunk rows exist, the write scope
// if it holds some, else the first scope (by id) that does. Copies in other
// scopes stay; a second call reaches the next one. Write permission follows
// UpdateKBDocumentMetadata.
func (s *SurrealDBStorage) DeleteKBDocument(ctx context.Context, filePath string, altPaths ...string) (bool, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return false, err
	}
	paths := kbPaths(filePath, altPaths...)

	scope := ""
	row, err := s.kbPickDocument(ctx, t, paths)
	if err != nil {
		return false, err
	}
	if row != nil {
		scope = scopeOf(row)
	} else {
		q := fmt.Sprintf("SELECT scope FROM knowledge_base %s GROUP BY scope",
			t.where("(source_file IN $paths OR file_path IN $paths)"))
		rows, err := s.kbRows(ctx, q, t.params(map[string]interface{}{"paths": paths}))
		if err != nil {
			return false, kbErr("delete", err)
		}
		var scopes []string
		for _, r := range rows {
			if sc := scopeOf(r); sc != "" {
				scopes = append(scopes, sc)
			}
		}
		sort.Strings(scopes)
		if containsString(scopes, t.Principal().WriteScope) {
			scope = t.Principal().WriteScope
		} else if len(scopes) > 0 {
			scope = scopes[0]
		}
	}
	if scope == "" {
		return false, nil
	}
	scopeKey, ok := keyOfTable(scope, "mem_scope")
	if !ok {
		return false, fmt.Errorf("kb document: stored row has no readable scope")
	}

	params := t.params(map[string]interface{}{"paths": paths, "kb_scope_key": scopeKey})
	query := fmt.Sprintf("BEGIN TRANSACTION;\nUPDATE kb_doc SET %[1]s %[2]s;\nUPDATE knowledge_base SET %[1]s %[3]s;\nCOMMIT TRANSACTION;",
		t.invalidateSet(),
		t.where(kbInPickedScope, "file_path IN $paths"),
		t.where(kbInPickedScope, "(source_file IN $paths OR file_path IN $paths)"))
	if _, err := s.query(ctx, query, params); err != nil {
		return false, kbErr("delete", err)
	}
	s.kbBumpDocumentCount(ctx, t, -1)
	return true, nil
}

// ---------------------------------------------------------------------------
// Reads

// GetKBDocument returns the visible document stored under filePath, or under
// the first of altPaths that has one. When the caller sees the same path in
// several scopes, the write scope wins, then the most recently updated.
func (s *SurrealDBStorage) GetKBDocument(ctx context.Context, filePath string, altPaths ...string) (*KBDoc, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	row, err := s.kbPickDocument(ctx, t, kbPaths(filePath, altPaths...))
	if err != nil || row == nil {
		return nil, err
	}
	return kbDocFromRow(row), nil
}

// kbPickDocument reads the visible kb_doc rows of paths and returns the one
// GetKBDocument answers with: earliest path of paths first, then the write
// scope, then the most recently updated. nil when there is none.
func (s *SurrealDBStorage) kbPickDocument(ctx context.Context, t *tenancy, paths []string) (map[string]interface{}, error) {
	query := fmt.Sprintf("SELECT * FROM kb_doc %s ORDER BY doc_updated_at DESC, file_path ASC", t.where("file_path IN $paths"))
	rows, err := s.kbRows(ctx, query, t.params(map[string]interface{}{"paths": paths}))
	if err != nil {
		return nil, kbErr("get", err)
	}
	var best map[string]interface{}
	bestRank := -1
	for _, row := range rows {
		rank := kbPathRank(paths, getString(row, "file_path")) * 2
		if scopeOf(row) != t.Principal().WriteScope {
			rank++
		}
		if best == nil || rank < bestRank {
			best, bestRank = row, rank
		}
	}
	return best, nil
}

// ListKBDocuments lists visible documents, without content.
func (s *SurrealDBStorage) ListKBDocuments(ctx context.Context, q KBListQuery) ([]KBDoc, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = kbDefaultListLimit
	}
	if limit > kbMaxListLimit {
		limit = kbMaxListLimit
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}
	own := map[string]interface{}{}
	conds := kbFilterConditions(own, kbFilter{
		tags: q.Tags, tagsMode: q.TagsMode, prefix: q.PathPrefix, pathExpr: "file_path",
		since: q.Since, until: q.Until, includeOutdated: q.IncludeOutdated, now: now,
	})

	order := "doc_updated_at DESC, file_path ASC"
	switch q.Sort {
	case "created":
		order = "doc_created_at DESC, file_path ASC"
	case "path":
		order = "file_path ASC"
	}
	query := fmt.Sprintf("SELECT %s FROM kb_doc %s ORDER BY %s LIMIT %d", kbDocColumns, t.where(conds...), order, limit)
	rows, err := s.kbRows(ctx, query, t.params(own))
	if err != nil {
		return nil, kbErr("list", err)
	}
	out := make([]KBDoc, 0, len(rows))
	for _, row := range rows {
		out = append(out, *kbDocFromRow(row))
	}
	return out, nil
}

// ListKBFileDocuments maps the path of every visible origin=file document to
// its content hash.
func (s *SurrealDBStorage) ListKBFileDocuments(ctx context.Context) (map[string]string, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	query := fmt.Sprintf("SELECT file_path, content_hash FROM kb_doc %s ORDER BY file_path ASC", t.where("origin = $origin"))
	rows, err := s.kbRows(ctx, query, t.params(map[string]interface{}{"origin": kbOriginFile}))
	if err != nil {
		return nil, kbErr("list file documents", err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		if p := getString(row, "file_path"); p != "" {
			out[p] = getString(row, "content_hash")
		}
	}
	return out, nil
}

// SearchKBDocuments runs the filtered vector search over the chunk rows.
func (s *SurrealDBStorage) SearchKBDocuments(ctx context.Context, q KBSearchQuery) ([]KBSearchHit, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = kbDefaultSearchLimit
	}
	if limit > kbMaxSearchLimit {
		limit = kbMaxSearchLimit
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}

	own := map[string]interface{}{"query_embedding": normalizeEmbedding(q.Embedding)}
	conds := kbFilterConditions(own, kbFilter{
		tags: q.Tags, tagsMode: q.TagsMode, prefix: q.PathPrefix, pathExpr: "(source_file ?? file_path)",
		since: q.Since, until: q.Until, includeOutdated: q.IncludeOutdated, now: now,
	})
	// Grouped results fetch the whole candidate cap: one long document can
	// hold every one of the top limit*5 chunks, and the brute-force operator
	// scans every live row of the caller's scopes whatever k is, so a larger
	// k costs the transfer of the extra rows only.
	fetch := limit
	switch {
	case q.GroupByDocument:
		fetch = kbMaxFetch
	case len(conds) > 0 || q.Sort == "updated" || q.Sort == "created" || q.HalfLifeDays > 0:
		fetch = limit * kbOverFetchFactor
		if fetch > kbMaxFetch {
			fetch = kbMaxFetch
		}
	}

	query := fmt.Sprintf(`
		SELECT scope, file_path, source_file, chunk_index, content, title, status, valid_until,
		       doc_created_at, doc_updated_at, created_at, updated_at,
		       vector::similarity::cosine(embedding, $query_embedding) AS similarity
		FROM knowledge_base
		%s
		ORDER BY similarity DESC
		LIMIT %d
	`, t.where(append([]string{kbKNNCondition(fetch)}, conds...)...), fetch)
	rows, err := s.kbRows(ctx, query, t.params(own))
	if err != nil {
		return nil, kbErr("search", err)
	}

	type cand struct {
		hit   KBSearchHit
		scope string
		docAt time.Time // decay and sort reference
	}
	cands := make([]cand, 0, len(rows))
	paths := map[string]bool{}
	for _, row := range rows {
		sim, err := getFloat64(row, "similarity")
		if err != nil {
			return nil, err
		}
		path := getString(row, "source_file")
		if path == "" {
			path = getString(row, "file_path")
		}
		idx := 0
		if v, ok := row["chunk_index"]; ok && v != nil {
			if n, err := ToInt(v); err == nil {
				idx = n
			}
		}
		c := cand{scope: scopeOf(row), hit: KBSearchHit{
			FilePath:     path,
			ChunkIndex:   idx,
			Content:      getString(row, "content"),
			Similarity:   sim,
			Score:        sim,
			Title:        getString(row, "title"),
			Status:       getString(row, "status"),
			DocCreatedAt: kbOptTime(row, "doc_created_at"),
			DocUpdatedAt: kbOptTime(row, "doc_updated_at"),
		}}
		if vu := kbOptTime(row, "valid_until"); vu != nil && now.After(*vu) {
			c.hit.Outdated = true
		}
		if containsString(kbOutdatedStatuses, c.hit.Status) {
			c.hit.Outdated = true
		}
		paths[path] = true
		cands = append(cands, c)
	}

	// Document-level fields live on kb_doc only (review_by, superseded_by,
	// origin, tags): one scoped query for every hit path.
	meta := map[string]*KBDoc{}
	if len(paths) > 0 {
		list := make([]string, 0, len(paths))
		for p := range paths {
			list = append(list, p)
		}
		sort.Strings(list)
		mq := fmt.Sprintf("SELECT %s FROM kb_doc %s ORDER BY file_path ASC", kbDocColumns, t.where("file_path IN $paths"))
		mrows, err := s.kbRows(ctx, mq, t.params(map[string]interface{}{"paths": list}))
		if err != nil {
			return nil, kbErr("search metadata", err)
		}
		for _, row := range mrows {
			meta[scopeOf(row)+"|"+getString(row, "file_path")] = kbDocFromRow(row)
		}
	}

	kept := cands[:0]
	for _, c := range cands {
		if d := meta[c.scope+"|"+c.hit.FilePath]; d != nil {
			c.hit.Title = d.Title
			c.hit.Tags = d.Tags
			c.hit.Status = d.Status
			c.hit.SupersededBy = d.SupersededBy
			c.hit.Origin = d.Origin
			c.hit.Outdated = d.Outdated(now)
			c.hit.Stale = d.Stale(now)
			dc, du := d.DocCreatedAt, d.DocUpdatedAt
			c.hit.DocCreatedAt, c.hit.DocUpdatedAt = &dc, &du
		} else {
			c.hit.Legacy = true
		}
		if c.hit.Outdated && !q.IncludeOutdated {
			continue
		}
		// Legacy rows have no doc_updated_at: no decay, and they sort last
		// under the date sorts.
		if c.hit.DocUpdatedAt != nil {
			c.docAt = *c.hit.DocUpdatedAt
		}
		if q.HalfLifeDays > 0 && !c.docAt.IsZero() {
			c.hit.Score = kbDecay(c.hit.Similarity, now.Sub(c.docAt), q.HalfLifeDays)
		}
		kept = append(kept, c)
	}
	cands = kept

	if q.GroupByDocument {
		best := map[string]int{}
		grouped := cands[:0:0]
		for _, c := range cands {
			key := c.scope + "|" + c.hit.FilePath
			if i, ok := best[key]; ok {
				if kbBetterChunk(c.hit, grouped[i].hit) {
					grouped[i] = c
				}
				continue
			}
			best[key] = len(grouped)
			grouped = append(grouped, c)
		}
		cands = grouped
	}

	dateOf := func(h KBSearchHit, created bool) time.Time {
		p := h.DocUpdatedAt
		if created {
			p = h.DocCreatedAt
		}
		if p == nil {
			return time.Time{}
		}
		return *p
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i].hit, cands[j].hit
		switch q.Sort {
		case "updated", "created":
			da, db := dateOf(a, q.Sort == "created"), dateOf(b, q.Sort == "created")
			if !da.Equal(db) {
				return da.After(db)
			}
		default:
			if a.Score != b.Score {
				return a.Score > b.Score
			}
		}
		if a.FilePath != b.FilePath {
			return a.FilePath < b.FilePath
		}
		return a.ChunkIndex < b.ChunkIndex
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]KBSearchHit, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.hit)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Links

// kbLinkRow is the slice of a kb_doc row link resolution reads.
type kbLinkRow struct {
	path  string
	slug  string
	slugs []string
	links []KBLink
	tags  []string
}

func kbLinkRowFrom(row map[string]interface{}) kbLinkRow {
	return kbLinkRow{
		path:  getString(row, "file_path"),
		slug:  getString(row, "slug"),
		slugs: kbStrings(row["slugs"]),
		links: kbLinksFrom(row["links"]),
		tags:  kbStrings(row["tags"]),
	}
}

// kbResolve resolves one target slug against candidate rows. Precedence:
// path slug, then basename slug, then alias (any other slug of the row).
// Several distinct paths at the best level are a tie.
func kbResolve(target string, rows []kbLinkRow) (path string, ambiguous []string) {
	if target == "" {
		return "", nil
	}
	levels := [3]map[string]bool{{}, {}, {}}
	for _, r := range rows {
		switch {
		case r.slug == target:
			levels[0][r.path] = true
		case kbBase(r.slug) == target:
			levels[1][r.path] = true
		case containsString(r.slugs, target):
			levels[2][r.path] = true
		}
	}
	for _, lv := range levels {
		if len(lv) == 0 {
			continue
		}
		paths := make([]string, 0, len(lv))
		for p := range lv {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		if len(paths) == 1 {
			return paths[0], nil
		}
		return "", paths
	}
	return "", nil
}

// ResolveKBLinks resolves doc's links against the documents the caller sees.
func (s *SurrealDBStorage) ResolveKBLinks(ctx context.Context, doc *KBDoc) ([]KBLinkView, error) {
	if doc == nil || len(doc.Links) == 0 {
		if _, err := s.scope(ctx, ""); err != nil {
			return nil, err
		}
		return []KBLinkView{}, nil
	}
	rows, err := s.kbLinkCandidates(ctx, kbLinkSlugs(doc.Links))
	if err != nil {
		return nil, err
	}
	out := make([]KBLinkView, 0, len(doc.Links))
	for _, l := range doc.Links {
		v := KBLinkView{TargetRaw: l.TargetRaw, TargetSlug: l.TargetSlug, Heading: l.Heading, Label: l.Label}
		v.FilePath, v.Ambiguous = kbResolve(l.TargetSlug, rows)
		v.Resolved = v.FilePath != ""
		out = append(out, v)
	}
	return out, nil
}

// kbLinkCandidates reads the visible documents answering to any of targets.
func (s *SurrealDBStorage) kbLinkCandidates(ctx context.Context, targets []string) ([]kbLinkRow, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, nil
	}
	query := fmt.Sprintf("SELECT file_path, slug, slugs FROM kb_doc %s ORDER BY file_path ASC", t.where("slugs CONTAINSANY $targets"))
	rows, err := s.kbRows(ctx, query, t.params(map[string]interface{}{"targets": targets}))
	if err != nil {
		return nil, kbErr("resolve links", err)
	}
	out := make([]kbLinkRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, kbLinkRowFrom(row))
	}
	return out, nil
}

// KBBacklinks lists the visible documents with a link that resolves to doc.
//
// A link counts when ResolveKBLinks would resolve it to doc.FilePath, or
// would find it ambiguous with doc.FilePath among the candidates: a link
// "[[readme]]" that resolves to readme.md (path slug) is not a backlink of
// b/readme.md, whose basename slug is also "readme". Two scoped queries: the
// documents whose link_slugs name a slug of doc, then the visible documents
// answering to those targets, resolved in Go.
func (s *SurrealDBStorage) KBBacklinks(ctx context.Context, doc *KBDoc) ([]KBBacklink, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return []KBBacklink{}, nil
	}
	slugs := kbDocSlugs(doc)
	if len(slugs) == 0 {
		return []KBBacklink{}, nil
	}
	query := fmt.Sprintf("SELECT file_path, slug, links FROM kb_doc %s ORDER BY file_path ASC",
		t.where("link_slugs CONTAINSANY $slugs", "file_path != $self_path"))
	rows, err := s.kbRows(ctx, query, t.params(map[string]interface{}{"slugs": slugs, "self_path": doc.FilePath}))
	if err != nil {
		return nil, kbErr("backlinks", err)
	}
	sources := make([]kbLinkRow, 0, len(rows))
	var targets []string
	for _, row := range rows {
		r := kbLinkRowFrom(row)
		if r.path == doc.FilePath {
			continue
		}
		sources = append(sources, r)
		for _, l := range r.links {
			if containsString(slugs, l.TargetSlug) {
				targets = append(targets, l.TargetSlug)
			}
		}
	}
	targets = kbDedupe(targets)
	cands, err := s.kbLinkCandidates(ctx, targets)
	if err != nil {
		return nil, err
	}
	resolved := make(map[string]bool, len(targets))
	for _, target := range targets {
		path, amb := kbResolve(target, cands)
		resolved[target] = path == doc.FilePath || containsString(amb, doc.FilePath)
	}

	out := []KBBacklink{}
	seen := map[string]bool{}
	for _, r := range sources {
		if seen[r.path] {
			continue
		}
		for _, l := range r.links {
			if !containsString(slugs, l.TargetSlug) || !resolved[l.TargetSlug] {
				continue
			}
			seen[r.path] = true
			out = append(out, KBBacklink{FilePath: r.path, Slug: r.slug, Label: l.Label})
			break
		}
	}
	return out, nil
}

// RelatedKBDocuments scores doc's neighbours: 1.0 for a resolved outgoing
// link, 0.9 for a backlink, 0.3 for shared tags; each kind counts once per
// neighbour.
func (s *SurrealDBStorage) RelatedKBDocuments(ctx context.Context, doc *KBDoc, limit int) ([]KBRelated, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = kbDefaultRelatedLimit
	}
	if doc == nil {
		return []KBRelated{}, nil
	}
	type acc struct {
		score     float64
		out, back bool
		shared    []string
	}
	byPath := map[string]*acc{}
	get := func(p string) *acc {
		a := byPath[p]
		if a == nil {
			a = &acc{}
			byPath[p] = a
		}
		return a
	}

	views, err := s.ResolveKBLinks(ctx, doc)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		if v.Resolved && v.FilePath != doc.FilePath {
			if a := get(v.FilePath); !a.out {
				a.out = true
				a.score += 1.0
			}
		}
	}
	backs, err := s.KBBacklinks(ctx, doc)
	if err != nil {
		return nil, err
	}
	for _, b := range backs {
		if a := get(b.FilePath); !a.back {
			a.back = true
			a.score += 0.9
		}
	}
	if len(doc.Tags) > 0 {
		query := fmt.Sprintf("SELECT file_path, tags FROM kb_doc %s ORDER BY file_path ASC",
			t.where("tags CONTAINSANY $tags", "file_path != $self_path"))
		rows, err := s.kbRows(ctx, query, t.params(map[string]interface{}{"tags": doc.Tags, "self_path": doc.FilePath}))
		if err != nil {
			return nil, kbErr("related", err)
		}
		for _, row := range rows {
			path := getString(row, "file_path")
			if path == doc.FilePath {
				continue
			}
			theirs := kbStrings(row["tags"])
			var shared []string
			for _, tag := range doc.Tags {
				if containsString(theirs, tag) && !containsString(shared, tag) {
					shared = append(shared, tag)
				}
			}
			if len(shared) == 0 {
				continue
			}
			if a := get(path); a.shared == nil {
				a.shared = shared
				a.score += 0.3
			}
		}
	}

	out := make([]KBRelated, 0, len(byPath))
	for p, a := range byPath {
		r := KBRelated{FilePath: p, Score: math.Round(a.score*100) / 100, Reasons: []string{}}
		if a.out {
			r.Reasons = append(r.Reasons, "links to it")
		}
		if a.back {
			r.Reasons = append(r.Reasons, "links here")
		}
		if a.shared != nil {
			r.Reasons = append(r.Reasons, "shared tags: "+strings.Join(a.shared, ", "))
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].FilePath < out[j].FilePath
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// WantedKBTargets lists link targets no visible document answers to.
//
// It reads the slugs and links of every visible document in one scoped query
// and resolves in Go: O(visible documents + links), without content. That is
// a full scan of the caller's kb_doc rows per call, acceptable for a
// knowledge base of documents; a materialised view is the follow-up if a
// store outgrows it.
func (s *SurrealDBStorage) WantedKBTargets(ctx context.Context, limit int) ([]KBWanted, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = kbDefaultWantedLimit
	}
	query := fmt.Sprintf("SELECT file_path, slugs, links FROM kb_doc %s ORDER BY file_path ASC", t.where())
	rows, err := s.kbRows(ctx, query, t.params(nil))
	if err != nil {
		return nil, kbErr("wanted targets", err)
	}
	known := map[string]bool{}
	docs := make([]kbLinkRow, 0, len(rows))
	for _, row := range rows {
		r := kbLinkRowFrom(row)
		for _, sl := range r.slugs {
			known[sl] = true
		}
		docs = append(docs, r)
	}
	wanted := map[string]*KBWanted{}
	for _, d := range docs {
		for _, l := range d.links {
			if l.TargetSlug == "" || known[l.TargetSlug] {
				continue
			}
			w := wanted[l.TargetSlug]
			if w == nil {
				w = &KBWanted{Slug: l.TargetSlug, Raw: l.TargetRaw}
				wanted[l.TargetSlug] = w
			}
			if !containsString(w.Sources, d.path) {
				w.Sources = append(w.Sources, d.path)
			}
		}
	}
	out := make([]KBWanted, 0, len(wanted))
	for _, w := range wanted {
		sort.Strings(w.Sources)
		w.Count = len(w.Sources)
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Slug < out[j].Slug
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Query helpers

// kbInWriteScope narrows a scoped predicate to the caller's write scope. The
// parameter is the principal's WriteScope, validated as a mem_scope record id
// by Principal.Validate, so the one-argument type::record is safe on it.
const kbInWriteScope = "scope = type::record($" + paramScope + ")"

// kbInPickedScope narrows a scoped predicate to the scope of the row an
// update or delete picked, bound as $kb_scope_key (the key of a mem_scope id
// read back from that row, see keyOfTable).
const kbInPickedScope = "scope = type::record('mem_scope', $kb_scope_key)"

// kbBumpDocumentCount adjusts the document_count stat. A failure is logged
// with a fixed code only: the error text of the engine can name record ids,
// scopes and the legacy user label.
func (s *SurrealDBStorage) kbBumpDocumentCount(ctx context.Context, t *tenancy, delta int) {
	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "document_count", delta); err != nil {
		slog.Warn("kb document: document_count stat not updated", "code", "kb-stat-update-failed")
	}
}

// kbRecordIDRe matches record ids of the tenancy and KB tables in engine
// error text: org:x, mem_scope:x, app_user:x, user_group:x, kb_doc:x,
// knowledge_base:x, with plain, backtick or angle-bracket keys.
var kbRecordIDRe = regexp.MustCompile("\\b(org|mem_scope|app_user|user_group|kb_doc|knowledge_base):(?:⟨(?:[^⟩\\\\]|\\\\.)*⟩|`[^`]*`|[A-Za-z0-9_]+)")

// kbRedact replaces every record id of kbRecordIDRe with "<table>:…".
func kbRedact(msg string) string {
	return kbRecordIDRe.ReplaceAllString(msg, "$1:…")
}

// kbStoreError is the error a KB method returns when the engine fails. Its
// text names the operation and the engine's message with record ids
// redacted, so a tool or log that prints it does not leak org, scope, user
// or row ids; Unwrap keeps the original for errors.Is and errors.As.
type kbStoreError struct {
	op  string
	err error
}

func (e *kbStoreError) Error() string {
	return "kb document: " + e.op + " failed: " + kbRedact(e.err.Error())
}

func (e *kbStoreError) Unwrap() error { return e.err }

func kbErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return &kbStoreError{op: op, err: err}
}

// kbRows runs a single-statement query and returns its rows.
func (s *SurrealDBStorage) kbRows(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error) {
	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, err
	}
	if result == nil || len(*result) == 0 {
		return nil, nil
	}
	qr := (*result)[0]
	if qr.Status != "OK" {
		return nil, fmt.Errorf("query status %s", qr.Status)
	}
	return qr.Result, nil
}

// kbFilter is the filter set SearchKBDocuments and ListKBDocuments share.
type kbFilter struct {
	tags            []string
	tagsMode        string
	prefix          string
	pathExpr        string
	since, until    *time.Time
	includeOutdated bool
	now             time.Time
}

// kbFilterConditions renders the filter conditions and binds their
// parameters into own. Every condition on a v17 field is false on a legacy
// chunk row (NONE), except the outdated filter, which reads NONE as active.
func kbFilterConditions(own map[string]interface{}, f kbFilter) []string {
	var conds []string
	if len(f.tags) > 0 {
		own["filter_tags"] = f.tags
		op := "CONTAINSANY"
		if f.tagsMode == "all" {
			op = "CONTAINSALL"
		}
		conds = append(conds, fmt.Sprintf("tag_index != NONE AND tag_index %s $filter_tags", op))
	}
	if f.prefix != "" {
		own["filter_prefix"] = f.prefix
		conds = append(conds, fmt.Sprintf("string::starts_with(%s, $filter_prefix)", f.pathExpr))
	}
	if f.since != nil {
		own["filter_since"] = f.since.UTC().Format(time.RFC3339Nano)
		conds = append(conds, "doc_updated_at != NONE AND doc_updated_at >= <datetime>$filter_since")
	}
	if f.until != nil {
		own["filter_until"] = f.until.UTC().Format(time.RFC3339Nano)
		conds = append(conds, "doc_updated_at != NONE AND doc_updated_at <= <datetime>$filter_until")
	}
	if !f.includeOutdated {
		own["outdated_statuses"] = kbOutdatedStatuses
		own["filter_now"] = f.now.UTC().Format(time.RFC3339Nano)
		conds = append(conds,
			"(status = NONE OR status NOT IN $outdated_statuses)",
			"(valid_until = NONE OR valid_until > <datetime>$filter_now)")
	}
	return conds
}

// ---------------------------------------------------------------------------
// Pure helpers

// kbPaths returns filePath followed by the distinct non-empty altPaths.
func kbPaths(filePath string, alt ...string) []string {
	return kbDedupe(append([]string{filePath}, alt...))
}

// kbPathRank is the position of p in paths (len(paths) when absent).
func kbPathRank(paths []string, p string) int {
	for i, q := range paths {
		if q == p {
			return i
		}
	}
	return len(paths)
}

// kbDedupe drops empty and repeated values, keeping order.
func kbDedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func kbNonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// kbBase is the last segment of a slug.
func kbBase(slug string) string {
	if i := strings.LastIndex(slug, "/"); i >= 0 {
		return slug[i+1:]
	}
	return slug
}

// kbFallbackSlugs is path slug, basename slug, alias slugs, deduplicated
// (kbmeta.Slugs), used when a caller passes no slugs.
func kbFallbackSlugs(filePath string, aliases []string) []string {
	return kbmeta.Slugs(filePath, aliases)
}

// kbRecomputeSlugs keeps the path and basename slugs of cur and replaces the
// alias slugs with those of aliases.
func kbRecomputeSlugs(cur *KBDoc, aliases []string) []string {
	slug := cur.Slug
	if slug == "" {
		slug = kbmeta.NormalizeSlug(cur.FilePath)
	}
	all := []string{slug, kbBase(slug)}
	for _, a := range aliases {
		all = append(all, kbmeta.NormalizeSlug(a))
	}
	return kbDedupe(all)
}

// kbDocSlugs is doc.Slugs, or the fallback slugs when it has none.
func kbDocSlugs(doc *KBDoc) []string {
	if s := kbDedupe(doc.Slugs); len(s) > 0 {
		return s
	}
	if doc.Slug != "" {
		return kbDedupe([]string{doc.Slug, kbBase(doc.Slug)})
	}
	return kbFallbackSlugs(doc.FilePath, doc.Aliases)
}

// kbLinkSlugs is the distinct non-empty target slugs, in link order.
func kbLinkSlugs(links []KBLink) []string {
	slugs := make([]string, 0, len(links))
	for _, l := range links {
		slugs = append(slugs, l.TargetSlug)
	}
	return kbNonNil(kbDedupe(slugs))
}

// kbLinksParam renders links for the links field; empty optional parts are
// left out so they are stored as NONE.
func kbLinksParam(links []KBLink) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(links))
	for _, l := range links {
		m := map[string]interface{}{
			"target_raw":  l.TargetRaw,
			"target_slug": l.TargetSlug,
			"position":    l.Position,
		}
		if l.Heading != "" {
			m["heading"] = l.Heading
		}
		if l.Label != "" {
			m["label"] = l.Label
		}
		out = append(out, m)
	}
	return out
}

// kbDecay is similarity * 0.5^(age_days / halfLifeDays); a future date
// counts as age 0.
func kbDecay(similarity float64, age time.Duration, halfLifeDays float64) float64 {
	if halfLifeDays <= 0 {
		return similarity
	}
	days := age.Hours() / 24
	if days < 0 {
		days = 0
	}
	return similarity * math.Pow(0.5, days/halfLifeDays)
}

// kbBetterChunk reports whether a beats b as the representative chunk of a
// document: higher score, then lower chunk index.
func kbBetterChunk(a, b KBSearchHit) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.ChunkIndex < b.ChunkIndex
}

// ---------------------------------------------------------------------------
// Row decoding

func scopeOf(row map[string]interface{}) string {
	s, _ := RecordIDString(row["scope"])
	return s
}

func kbStrings(v interface{}) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []interface{}:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func kbOptTime(row map[string]interface{}, key string) *time.Time {
	if v, ok := row[key]; !ok || v == nil {
		return nil
	}
	t := getTime(row, key)
	if t.IsZero() {
		return nil
	}
	return &t
}

func kbLinksFrom(v interface{}) []KBLink {
	items, ok := v.([]interface{})
	if !ok {
		return nil
	}
	out := make([]KBLink, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		l := KBLink{
			TargetRaw:  getString(m, "target_raw"),
			TargetSlug: getString(m, "target_slug"),
			Heading:    getString(m, "heading"),
			Label:      getString(m, "label"),
		}
		if p, ok := m["position"]; ok && p != nil {
			if n, err := ToInt(p); err == nil {
				l.Position = n
			}
		}
		out = append(out, l)
	}
	return out
}

func kbRecord(row map[string]interface{}, key string) string {
	s, err := RecordIDString(row[key])
	if err != nil {
		return ""
	}
	return s
}

// kbDocFromRow decodes one kb_doc row.
func kbDocFromRow(row map[string]interface{}) *KBDoc {
	d := &KBDoc{
		FilePath:       getString(row, "file_path"),
		Slug:           getString(row, "slug"),
		Slugs:          kbStrings(row["slugs"]),
		Title:          getString(row, "title"),
		Tags:           kbNonNil(kbStrings(row["tags"])),
		Aliases:        kbStrings(row["aliases"]),
		Status:         getString(row, "status"),
		SupersededBy:   getString(row, "superseded_by"),
		ValidUntil:     kbOptTime(row, "valid_until"),
		ReviewBy:       kbOptTime(row, "review_by"),
		OutdatedBy:     kbRecord(row, "outdated_by"),
		OutdatedAt:     kbOptTime(row, "outdated_at"),
		OutdatedReason: getString(row, "outdated_reason"),
		DocCreatedAt:   getTime(row, "doc_created_at"),
		DocUpdatedAt:   getTime(row, "doc_updated_at"),
		Origin:         getString(row, "origin"),
		Content:        getString(row, "content"),
		ContentHash:    getString(row, "content_hash"),
		Links:          kbLinksFrom(row["links"]),
		CreatedBy:      kbRecord(row, "created_by"),
		UpdatedBy:      kbRecord(row, "updated_by"),
		CreatedAt:      getTime(row, "created_at"),
		UpdatedAt:      getTime(row, "updated_at"),
	}
	if fm, ok := row["front_matter"].(map[string]interface{}); ok && len(fm) > 0 {
		d.FrontMatter = fm
	}
	if md, ok := row["metadata"].(map[string]interface{}); ok && len(md) > 0 {
		d.Metadata = md
	}
	if v, ok := row["chunk_count"]; ok && v != nil {
		if n, err := ToInt(v); err == nil {
			d.ChunkCount = n
		}
	}
	if d.Status == "" {
		d.Status = kbStatusActive
	}
	return d
}
