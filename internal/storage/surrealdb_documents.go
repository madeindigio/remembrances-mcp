package storage

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// The knowledge base surface, scoped per RM-3.
//
// These methods had no tenant filter at all: SearchDocuments searched every
// document in the datastore and knowledge_base.file_path was globally unique,
// so two tenants could not even hold a file of the same name. Uniqueness is
// now (org_id, scope, file_path, valid_to) and every read carries the scope
// predicate.

// documentContentHash fills content_hash on knowledge_base rows.
var documentContentHash = migrations.ContentHashSurrealExpr("$content")

// SaveDocument saves a knowledge base document in the caller's write scope,
// replacing any live document with the same path.
func (s *SurrealDBStorage) SaveDocument(ctx context.Context, filePath, content string, embedding []float32, metadata map[string]interface{}) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	params := t.params(map[string]interface{}{
		"file_path": filePath,
		"content":   content,
		"embedding": normalizeEmbedding(embedding),
		"metadata":  metadata,
		"user_id":   t.Principal().LegacyUserID,
	})

	invalidate := fmt.Sprintf("UPDATE knowledge_base SET %s %s",
		t.invalidateSet(), t.whereWritable("file_path = $file_path"))
	create := fmt.Sprintf(`
		CREATE knowledge_base CONTENT {
			%suser_id: $user_id,
			file_path: $file_path,
			content: $content,
			embedding: $embedding,
			metadata: $metadata,
			content_hash: %s
		}
	`, t.contentFields(), documentContentHash)
	if c := WriteCompanionFromContext(ctx); c != nil {
		if _, err := s.commitWithCompanion(ctx, c, companionWrite{before: []string{invalidate}, rows: create}, params); err != nil {
			return fmt.Errorf("failed to save document: %w", err)
		}
	} else {
		if _, err := s.query(ctx, invalidate, params); err != nil {
			return fmt.Errorf("failed to invalidate the existing document: %w", err)
		}
		if _, err := s.query(ctx, create, params); err != nil {
			return fmt.Errorf("failed to create document: %w", err)
		}
	}

	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "document_count", 1); err != nil {
		slog.Warn("failed to update document_count stat", "error", err)
	}

	return nil
}

// SearchDocuments performs similarity search over the documents the caller may
// read. Passing no scope means the caller's visible scopes, never all scopes.
func (s *SurrealDBStorage) SearchDocuments(ctx context.Context, queryEmbedding []float32, limit int) ([]DocumentResult, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}

	query := fmt.Sprintf(`
		SELECT id, user_id, file_path, content, embedding, metadata, created_at, updated_at,
		       %s AS similarity
		FROM knowledge_base
		%s
		ORDER BY similarity DESC, id
		LIMIT %d
	`, zeroSafeCosine("embedding", "query_embedding"), s.vectorWhere(ctx, t, "knowledge_base", "embedding", "query_embedding", limit), limit)

	result, err := s.query(ctx, query, t.params(map[string]interface{}{
		"query_embedding": normalizeEmbedding(queryEmbedding),
	}))
	if err != nil {
		return nil, fmt.Errorf("failed to search documents: %w", err)
	}

	return s.parseDocumentResults(result)
}

// DeleteDocument invalidates a document and all of its chunks.
func (s *SurrealDBStorage) DeleteDocument(ctx context.Context, filePath string) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	if err := s.requireWritable(ctx, t, "knowledge_base", "(source_file = $file_path OR file_path = $file_path)", map[string]interface{}{"file_path": filePath}); err != nil {
		return err
	}
	query := fmt.Sprintf("UPDATE knowledge_base SET %s %s", t.invalidateSet(),
		t.whereWritable("(source_file = $file_path OR file_path = $file_path)"))
	if err := s.runWrite(ctx, query, t.params(map[string]interface{}{"file_path": filePath})); err != nil {
		return fmt.Errorf("failed to delete document: %w", err)
	}

	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "document_count", -1); err != nil {
		slog.Warn("failed to update document_count stat", "error", err)
	}

	return nil
}

// GetDocument retrieves a live knowledge base document by file path, from the
// caller's visible scopes.
func (s *SurrealDBStorage) GetDocument(ctx context.Context, filePath string) (*Document, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	// Try to find by source_file first (for chunked documents), then by
	// file_path. Ordering by chunk_index returns the first chunk.
	query := fmt.Sprintf("SELECT * FROM knowledge_base %s ORDER BY chunk_index ASC LIMIT 1",
		t.where("(source_file = $file_path OR file_path = $file_path)"))
	result, err := s.query(ctx, query, t.params(map[string]interface{}{"file_path": filePath}))
	if err != nil {
		return nil, fmt.Errorf("failed to get document: %w", err)
	}

	if result == nil || len(*result) == 0 {
		return nil, nil
	}

	queryResult := (*result)[0]
	if queryResult.Status != "OK" || len(queryResult.Result) == 0 {
		return nil, nil
	}

	return documentFromRow(queryResult.Result[0])
}

// documentFromRow decodes one knowledge_base row.
func documentFromRow(row map[string]interface{}) (*Document, error) {
	embedding, err := embeddingFromRow(row["embedding"])
	if err != nil {
		return nil, fmt.Errorf("document %v: embedding: %w", row["id"], err)
	}
	doc := &Document{
		ID:        getString(row, "id"),
		FilePath:  getString(row, "file_path"),
		Content:   getString(row, "content"),
		Embedding: embedding,
		Metadata:  getMap(row, "metadata"),
		CreatedAt: getTime(row, "created_at"),
		UpdatedAt: getTime(row, "updated_at"),
	}
	if uid := getString(row, "user_id"); uid != "" {
		doc.UserID = &uid
	}
	return doc, nil
}

// embeddingFromRow converts a decoded SurrealDB number array back to
// []float32. An absent embedding is nil; an element that is not a number is
// an error rather than a silent 0 in the vector.
func embeddingFromRow(raw interface{}) ([]float32, error) {
	slice, ok := raw.([]interface{})
	if !ok {
		return nil, nil
	}
	out := make([]float32, len(slice))
	for i, v := range slice {
		f, err := ToFloat64(v)
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out[i] = float32(f)
	}
	return out, nil
}

func (s *SurrealDBStorage) parseDocumentResults(result *[]QueryResult) ([]DocumentResult, error) {
	var results []DocumentResult

	if result != nil && len(*result) > 0 {
		queryResult := (*result)[0]
		if queryResult.Status == "OK" && queryResult.Result != nil {
			for _, itemMap := range queryResult.Result {
				similarity, err := getFloat64(itemMap, "similarity")
				if err != nil {
					return nil, err
				}
				doc, err := documentFromRow(itemMap)
				if err != nil {
					return nil, err
				}
				results = append(results, DocumentResult{
					Document:   doc,
					Similarity: similarity,
					Score:      similarity,
				})
			}
		}
	}

	return results, nil
}

// SaveDocumentChunks saves a document as individual chunks with embeddings, in
// the caller's write scope.
func (s *SurrealDBStorage) SaveDocumentChunks(ctx context.Context, filePath string, chunks []string, embeddings [][]float32, metadata map[string]interface{}) error {
	// The principal is resolved before the arguments are validated, so that a
	// call with no identity fails closed whatever else is wrong with it.
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}
	if len(chunks) == 0 {
		return fmt.Errorf("no chunks provided")
	}
	if len(chunks) != len(embeddings) {
		return fmt.Errorf("chunks and embeddings length mismatch: %d chunks vs %d embeddings", len(chunks), len(embeddings))
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	if c := WriteCompanionFromContext(ctx); c != nil {
		if err := s.saveDocumentChunksWithCompanion(ctx, t, c, filePath, chunks, embeddings, metadata); err != nil {
			return err
		}
		if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "document_count", 1); err != nil {
			slog.Warn("failed to update document_count stat", "error", err)
		}
		return nil
	}

	// Invalidate the previous generation of chunks first, so the unique
	// (org_id, scope, file_path, valid_to) key is free for the new ones.
	invalidate := fmt.Sprintf("UPDATE knowledge_base SET %s %s", t.invalidateSet(),
		t.whereWritable("(source_file = $file_path OR file_path = $file_path)"))
	if err := s.withTxnRetry(ctx, func(ctx context.Context) error {
		_, err := s.query(ctx, invalidate, t.params(map[string]interface{}{"file_path": filePath}))
		return err
	}); err != nil {
		return fmt.Errorf("failed to invalidate existing chunks: %w", err)
	}

	chunkCount := len(chunks)
	create := fmt.Sprintf(`
		CREATE knowledge_base CONTENT {
			%suser_id: $user_id,
			file_path: $file_path,
			content: $content,
			embedding: $embedding,
			metadata: $metadata,
			chunk_index: $chunk_index,
			chunk_count: $chunk_count,
			source_file: $source_file,
			content_hash: %s
		}
	`, t.contentFields(), documentContentHash)

	for i, chunk := range chunks {
		params := t.params(map[string]interface{}{
			// A unique file_path per chunk keeps the uniqueness index usable.
			"file_path":   documentChunkPath(filePath, i),
			"content":     chunk,
			"embedding":   normalizeEmbedding(embeddings[i]),
			"metadata":    documentChunkMetadata(metadata, i, chunkCount),
			"chunk_index": i,
			"chunk_count": chunkCount,
			"source_file": filePath,
			"user_id":     t.Principal().LegacyUserID,
		})

		if _, err := s.query(ctx, create, params); err != nil {
			return fmt.Errorf("failed to create chunk %d: %w", i, err)
		}
	}

	// Update document count stat (count by source_file, not by chunks)
	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "document_count", 1); err != nil {
		slog.Warn("failed to update document_count stat", "error", err)
	}

	return nil
}

// documentChunkPath is the file_path of one chunk row.
func documentChunkPath(filePath string, index int) string {
	return fmt.Sprintf("%s#chunk%d", filePath, index)
}

// documentChunkMetadata is the document metadata plus the chunk coordinates.
func documentChunkMetadata(metadata map[string]interface{}, index, count int) map[string]interface{} {
	out := make(map[string]interface{}, len(metadata)+2)
	for k, v := range metadata {
		out[k] = v
	}
	out["chunk_index"] = index
	out["chunk_count"] = count
	return out
}

// saveDocumentChunksWithCompanion stores the rows SaveDocumentChunks stores,
// all of them and the companion in one transaction.
func (s *SurrealDBStorage) saveDocumentChunksWithCompanion(ctx context.Context, t *tenancy, c *WriteCompanion, filePath string, chunks []string, embeddings [][]float32, metadata map[string]interface{}) error {
	rows := make([]map[string]interface{}, len(chunks))
	for i, chunk := range chunks {
		rows[i] = map[string]interface{}{
			"file_path":   documentChunkPath(filePath, i),
			"content":     chunk,
			"embedding":   normalizeEmbedding(embeddings[i]),
			"metadata":    documentChunkMetadata(metadata, i, len(chunks)),
			"chunk_index": i,
		}
	}
	live := t.where("(source_file = $file_path OR file_path = $file_path)")
	create := fmt.Sprintf(`FOR $c IN $chunks {
	CREATE knowledge_base CONTENT {
			%suser_id: $user_id,
			file_path: $c.file_path,
			content: $c.content,
			embedding: $c.embedding,
			metadata: $c.metadata,
			chunk_index: $c.chunk_index,
			chunk_count: $chunk_count,
			source_file: $file_path,
			content_hash: %s
		} RETURN NONE;
}`, t.contentFields(), migrations.ContentHashSurrealExpr("$c.content"))

	// The previous generation is invalidated first, so the live rows of the
	// path are exactly the ones the loop creates.
	_, err := s.commitWithCompanion(ctx, c, companionWrite{
		before: []string{fmt.Sprintf("UPDATE knowledge_base SET %s %s", t.invalidateSet(), live), create},
		rows:   "SELECT id, version, created_at, chunk_index FROM knowledge_base " + live + " ORDER BY chunk_index ASC",
	}, t.params(map[string]interface{}{
		"file_path":   filePath,
		"chunks":      rows,
		"chunk_count": len(chunks),
		"user_id":     t.Principal().LegacyUserID,
	}))
	if err != nil {
		return fmt.Errorf("failed to save document chunks: %w", err)
	}
	return nil
}

// ListRecentDocumentPaths returns the file paths of the most recently updated
// live knowledge base rows the caller can see, newest first. A chunked
// document contributes one path per chunk, exactly as the rows are stored.
func (s *SurrealDBStorage) ListRecentDocumentPaths(ctx context.Context, limit int) ([]string, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 5
	}

	query := fmt.Sprintf("SELECT file_path, updated_at FROM knowledge_base %s ORDER BY updated_at DESC LIMIT %d",
		t.whereByScope(), limit)
	result, err := s.query(ctx, query, t.params(nil))
	if err != nil {
		return nil, fmt.Errorf("failed to list recent documents: %w", err)
	}
	if result == nil || len(*result) == 0 {
		return nil, nil
	}
	queryResult := (*result)[0]
	if queryResult.Status != "OK" {
		return nil, nil
	}
	paths := make([]string, 0, len(queryResult.Result))
	for _, row := range queryResult.Result {
		if p := getString(row, "file_path"); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
