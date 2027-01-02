package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// The vector memory surface, scoped per RM-2.
//
// Before this change these methods wrote vector_memories and read
// semantic_memories, a table no migration has ever defined, so an update or a
// delete was a no-op against an empty table. Everything here now addresses
// vector_memories, which is the table the schema, the HNSW index and the v13
// backfill know about.

// vectorContentHash fills content_hash on vector_memories. It must agree with
// migrations.ContentHash: the v14 uniqueness index depends on the two sides
// computing the same value.
var vectorContentHash = migrations.ContentHashSurrealExpr("$content")

// IndexVector stores a vector embedding with content and metadata in the
// caller's write scope.
func (s *SurrealDBStorage) IndexVector(ctx context.Context, userID, content string, embedding []float32, metadata map[string]interface{}) error {
	return s.IndexVectorPieces(ctx, userID, content, embedding, nil, metadata)
}

// IndexVectorPieces is IndexVector with the search-piece vectors of a long
// memory (docs/adr/multi-piece-embeddings.md). The memory row keeps the
// whole-text vector; each piece becomes a vector_pieces row linked to it,
// written in the same transaction and with the same tenancy. With no pieces
// it is exactly IndexVector's single CREATE.
func (s *SurrealDBStorage) IndexVectorPieces(ctx context.Context, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return err
	}

	// SurrealDB schema defines `metadata` as an object. Ensure we never send NULL.
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	params := t.params(map[string]interface{}{
		"content": content,
		// Pad or truncate to the configured vector width: SurrealDB reads
		// array<float, N> as exactly N elements.
		"embedding": normalizeEmbedding(embedding),
		"metadata":  metadata,
		"user_id":   t.Principal().LegacyUserID,
	})

	create := vectorMemoryCreate(t)
	query := create
	if len(pieces) > 0 {
		params["pieces"] = pieceParams(pieces)
		params["piece_count"] = len(pieces)
		query = fmt.Sprintf("BEGIN TRANSACTION;\nLET $__mem = (%s RETURN id)[0].id;\n%s\nCOMMIT TRANSACTION;",
			strings.TrimSpace(create), vectorPiecesCreate(t))
	}

	if c := WriteCompanionFromContext(ctx); c != nil {
		if _, err := s.commitWithCompanion(ctx, c, vectorCompanionWrite(t, nil, len(pieces) > 0), params); err != nil {
			return fmt.Errorf("failed to index vector: %w", err)
		}
	} else if _, err := s.query(ctx, query, params); err != nil {
		return fmt.Errorf("failed to index vector: %w", err)
	}

	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "vector_count", 0); err != nil {
		// Log the error but don't fail the operation
		slog.Warn("failed to update vector_count stat", "user_id", userID, "error", err)
	}
	return nil
}

// vectorCompanionWrite is the write of one memory and, when it has any, of its
// pieces, for a transaction shared with a companion.
func vectorCompanionWrite(t *tenancy, before []string, pieces bool) companionWrite {
	w := companionWrite{before: before, rows: vectorMemoryCreate(t)}
	if pieces {
		w.after = []string{"LET $__mem = " + WrittenVar + "[0].id", vectorPiecesCreate(t)}
	}
	return w
}

// vectorMemoryCreate renders the CREATE of one vector_memories row from
// $content, $embedding, $metadata and $user_id.
func vectorMemoryCreate(t *tenancy) string {
	return fmt.Sprintf(`
		CREATE vector_memories CONTENT {
			%suser_id: $user_id,
			content: $content,
			embedding: $embedding,
			metadata: $metadata,
			content_hash: %s
		}
	`, t.contentFields(), vectorContentHash)
}

// vectorPiecesCreate renders the CREATE of the vector_pieces rows of $__mem
// from $pieces and $piece_count.
func vectorPiecesCreate(t *tenancy) string {
	return fmt.Sprintf(`FOR $p IN $pieces {
	CREATE vector_pieces CONTENT {
			%smemory: $__mem,
			piece_index: $p.piece_index,
			piece_count: $piece_count,
			embedding: $p.embedding
		} RETURN NONE;
};`, t.contentFields())
}

// pieceParams renders piece vectors as the $pieces parameter, each padded to
// the configured width.
func pieceParams(pieces [][]float32) []map[string]interface{} {
	out := make([]map[string]interface{}, len(pieces))
	for i, p := range pieces {
		out[i] = map[string]interface{}{"piece_index": i, "embedding": normalizeEmbedding(p)}
	}
	return out
}

// SearchSimilar performs vector similarity search over the caller's visible
// scopes. The scope predicate is applied in SurrealQL, alongside the KNN
// operator, so a row outside the caller's scopes is never a candidate.
//
// A memory's similarity is the best of its whole-text vector and its piece
// vectors (docs/adr/multi-piece-embeddings.md). Two KNN reads give the
// candidates: the memory rows by their own vector, and the pieces, grouped by
// memory. Each read alone holds the true top `limit` memories of its kind, so
// their union, ranked by the best similarity, holds the true top `limit`.
// Results are one per memory, content is the full memory text, and ties are
// broken by id so the order is deterministic.
func (s *SurrealDBStorage) SearchSimilar(ctx context.Context, userID string, queryEmbedding []float32, limit int) ([]VectorResult, error) {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	q := normalizeEmbedding(queryEmbedding)

	query := fmt.Sprintf(`
		SELECT id, user_id, content, %s AS similarity,
		       metadata, created_at, updated_at
		FROM vector_memories
		%s
		ORDER BY similarity DESC, id
		LIMIT %d
	`, zeroSafeCosine("embedding", "query_embedding"), s.vectorWhere(ctx, t, "vector_memories", "embedding", "query_embedding", limit), limit)

	result, err := s.query(ctx, query, t.params(map[string]interface{}{
		"query_embedding": q,
	}))
	if err != nil {
		return nil, fmt.Errorf("failed to search similar vectors: %w", err)
	}

	rows, err := s.parseVectorResults(result)
	if err != nil {
		return nil, err
	}

	hits, err := s.searchVectorPieces(ctx, t, q, limit)
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 {
		return rows, nil
	}
	return s.mergePieceHits(ctx, t, rows, hits, limit)
}

// zeroSafeCosine renders the cosine similarity of field to $param, 0 when the
// field is a zero vector. Both engines give a zero vector a NONE or NaN
// cosine that sorts above every real score and passes every `>` floor; a
// zero vector is stored for a memory, event or chunk without text (reembed,
// or an empty embedding padded by normalizeEmbedding) and must rank as
// unrelated, not first.
func zeroSafeCosine(field, param string) string {
	return fmt.Sprintf("(IF vector::magnitude(%[1]s) > 0 THEN vector::similarity::cosine(%[1]s, $%[2]s) ELSE 0.0 END)", field, param)
}

// pieceHit is the best piece of one memory.
type pieceHit struct {
	similarity float64
	index      int
}

// Piece over-fetch: a memory can have many pieces near the query, so the
// piece read asks for more rows than `limit` and, when the rows it gets
// belong to fewer than `limit` memories, asks again with twice as many, up to
// maxPieceFetch rows.
const (
	pieceFetchFactor = 4
	minPieceFetch    = 20
	maxPieceFetch    = 1280
)

// searchVectorPieces returns the best piece of each memory among the nearest
// pieces, with enough pieces read to cover `limit` distinct memories when
// that many have pieces.
func (s *SurrealDBStorage) searchVectorPieces(ctx context.Context, t *tenancy, q []float64, limit int) (map[string]pieceHit, error) {
	k := limit * pieceFetchFactor
	if k < minPieceFetch {
		k = minPieceFetch
	}
	n := s.readableRows(ctx, t, migrations.VectorPiecesTable)
	where := func(k int) string {
		if compareAll(n) {
			return t.whereByScope()
		}
		return t.where(knnCondition(migrations.VectorPiecesTable, "embedding", "query_embedding", k, searchEF(n)))
	}
	for {
		query := fmt.Sprintf(`
		SELECT <string> memory AS memory, piece_index, vector::similarity::cosine(embedding, $query_embedding) AS similarity
		FROM vector_pieces
		%s
		ORDER BY similarity DESC, memory, piece_index
		LIMIT %d
	`, where(k), k)
		res, err := s.query(ctx, query, t.params(map[string]interface{}{"query_embedding": q}))
		if err != nil {
			return nil, fmt.Errorf("failed to search vector pieces: %w", err)
		}
		hits := map[string]pieceHit{}
		n := 0
		if res != nil && len(*res) > 0 && (*res)[0].Status == "OK" {
			for _, row := range (*res)[0].Result {
				n++
				mem, err := RecordIDString(row["memory"])
				if err != nil || mem == "" {
					continue
				}
				sim, err := getFloat64(row, "similarity")
				if err != nil {
					return nil, err
				}
				idx, _ := ToInt(row["piece_index"])
				if h, ok := hits[mem]; !ok || sim > h.similarity || (sim == h.similarity && idx < h.index) {
					hits[mem] = pieceHit{similarity: sim, index: idx}
				}
			}
		}
		if len(hits) >= limit || n < k || k >= maxPieceFetch {
			return hits, nil
		}
		k *= 2
		if k > maxPieceFetch {
			k = maxPieceFetch
		}
	}
}

// mergePieceHits ranks the memory rows and the piece hits together by the
// best similarity per memory and returns the top `limit`. Memories found only
// through a piece are read back with the live predicate, so a piece whose
// memory is gone or unreadable never yields a result.
func (s *SurrealDBStorage) mergePieceHits(ctx context.Context, t *tenancy, rows []VectorResult, hits map[string]pieceHit, limit int) ([]VectorResult, error) {
	byID := make(map[string]*VectorResult, len(rows)+len(hits))
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	var missing []string
	for id := range hits {
		if _, ok := byID[id]; !ok {
			missing = append(missing, id)
		}
	}
	// Record keys, not id strings: type::record is only given a table and
	// a key, never a string that may not be a record id.
	var keys []string
	for _, id := range missing {
		if key, ok := keyOfTable(id, "vector_memories"); ok {
			keys = append(keys, key)
		}
	}
	if len(keys) > 0 {
		sort.Strings(keys)
		query := fmt.Sprintf(`
		SELECT id, user_id, content, 0.0 AS similarity, metadata, created_at, updated_at
		FROM vector_memories
		%s
		ORDER BY id
	`, t.where("id IN $keys.map(|$k| type::record('vector_memories', $k))"))
		res, err := s.query(ctx, query, t.params(map[string]interface{}{"keys": keys}))
		if err != nil {
			return nil, fmt.Errorf("failed to read the memories of vector pieces: %w", err)
		}
		extra, err := s.parseVectorResults(res)
		if err != nil {
			return nil, err
		}
		for i := range extra {
			byID[extra[i].ID] = &extra[i]
		}
	}

	out := make([]VectorResult, 0, len(byID))
	for id, r := range byID {
		if h, ok := hits[id]; ok {
			if _, fromRows := rowIndex(rows, id); !fromRows || h.similarity > r.Similarity {
				r.Similarity = h.similarity
				idx := h.index
				r.PieceIndex = &idx
			}
		}
		out = append(out, *r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Similarity != out[j].Similarity {
			return out[i].Similarity > out[j].Similarity
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func rowIndex(rows []VectorResult, id string) (int, bool) {
	for i := range rows {
		if rows[i].ID == id {
			return i, true
		}
	}
	return 0, false
}

// UpdateVector replaces a vector memory. As everywhere else the previous row
// is invalidated rather than removed, so the change feed carries both halves
// of the edit.
func (s *SurrealDBStorage) UpdateVector(ctx context.Context, id, userID, content string, embedding []float32, metadata map[string]interface{}) error {
	return s.UpdateVectorPieces(ctx, id, userID, content, embedding, nil, metadata)
}

// UpdateVectorPieces is UpdateVector with the search-piece vectors of the new
// text. The previous row and its pieces are invalidated and the new row and
// its pieces created in one transaction, so a search never sees the pieces
// of one version with the row of another.
func (s *SurrealDBStorage) UpdateVectorPieces(ctx context.Context, id, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return err
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	key, ok := keyOfTable(id, "vector_memories")
	if !ok {
		return fmt.Errorf("invalid vector id %q: expected vector_memories:<key>", id)
	}

	if err := s.requireWritable(ctx, t, "vector_memories", "id = type::record('vector_memories', $id_key)", map[string]interface{}{"id_key": key}); err != nil {
		return err
	}
	params := t.params(map[string]interface{}{
		"id_key":    key,
		"content":   content,
		"embedding": normalizeEmbedding(embedding),
		"metadata":  metadata,
		"user_id":   t.Principal().LegacyUserID,
	})

	if len(pieces) > 0 {
		params["pieces"] = pieceParams(pieces)
		params["piece_count"] = len(pieces)
	}
	if c := WriteCompanionFromContext(ctx); c != nil {
		if _, err := s.commitWithCompanion(ctx, c, vectorCompanionWrite(t, []string{vectorInvalidate(t)}, len(pieces) > 0), params); err != nil {
			return fmt.Errorf("failed to update vector: %w", err)
		}
		return nil
	}

	stmts := []string{
		"BEGIN TRANSACTION;",
		vectorInvalidate(t) + ";",
	}
	if len(pieces) > 0 {
		stmts = append(stmts,
			fmt.Sprintf("LET $__mem = (%s RETURN id)[0].id;", strings.TrimSpace(vectorMemoryCreate(t))),
			vectorPiecesCreate(t))
	} else {
		stmts = append(stmts, strings.TrimSpace(vectorMemoryCreate(t))+";")
	}
	stmts = append(stmts, "COMMIT TRANSACTION;")
	if _, err := s.query(ctx, strings.Join(stmts, "\n"), params); err != nil {
		return fmt.Errorf("failed to update vector: %w", err)
	}

	return nil
}

// vectorInvalidate renders the invalidation of the memory $id_key and of its
// pieces, two statements without the final semicolon.
func vectorInvalidate(t *tenancy) string {
	return vectorMemoryInvalidate(t) + ";\n" + vectorPiecesInvalidate(t)
}

// vectorMemoryInvalidate renders the invalidation of the memory $id_key alone.
func vectorMemoryInvalidate(t *tenancy) string {
	return fmt.Sprintf("UPDATE vector_memories SET %s %s", t.invalidateSet(),
		t.whereWritable("id = type::record('vector_memories', $id_key)"))
}

// vectorPiecesInvalidate renders the invalidation of the pieces of $id_key.
func vectorPiecesInvalidate(t *tenancy) string {
	return fmt.Sprintf("UPDATE vector_pieces SET %s %s", t.invalidateSet(),
		t.whereWritable("memory = type::record('vector_memories', $id_key)"))
}

// DeleteVector invalidates a vector memory and its pieces in the caller's
// scopes, in one transaction.
func (s *SurrealDBStorage) DeleteVector(ctx context.Context, id, userID string) error {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return err
	}

	key, ok := keyOfTable(id, "vector_memories")
	if !ok {
		return fmt.Errorf("invalid vector id %q: expected vector_memories:<key>", id)
	}
	if err := s.requireWritable(ctx, t, "vector_memories", "id = type::record('vector_memories', $id_key)", map[string]interface{}{"id_key": key}); err != nil {
		return err
	}
	params := t.params(map[string]interface{}{"id_key": key})
	if c := WriteCompanionFromContext(ctx); c != nil {
		_, err = s.commitWithCompanion(ctx, c, companionWrite{
			rows: vectorMemoryInvalidate(t), after: []string{vectorPiecesInvalidate(t)},
		}, params)
	} else {
		_, err = s.query(ctx, "BEGIN TRANSACTION;\n"+vectorInvalidate(t)+";\nCOMMIT TRANSACTION;", params)
	}
	if err != nil {
		return fmt.Errorf("failed to delete vector: %w", err)
	}

	if err := s.updateUserStat(ctx, t.Principal().LegacyUserID, "vector_count", 0); err != nil {
		// Log the error but don't fail the operation
		slog.Warn("failed to update vector_count stat", "user_id", userID, "error", err)
	}

	return nil
}

func (s *SurrealDBStorage) parseVectorResults(result *[]QueryResult) ([]VectorResult, error) {
	var results []VectorResult

	if result != nil && len(*result) > 0 {
		queryResult := (*result)[0]
		if queryResult.Status == "OK" && queryResult.Result != nil {
			resultSlice := queryResult.Result
			for _, itemMap := range resultSlice {
				similarity, err := getFloat64(itemMap, "similarity")
				if err != nil {
					return nil, err
				}
				id := getString(itemMap, "id")
				if id == "" {
					id, _ = RecordIDString(itemMap["id"])
				}
				vectorResult := VectorResult{
					ID:         id,
					Content:    getString(itemMap, "content"),
					Similarity: similarity,
					Metadata:   getMap(itemMap, "metadata"),
					CreatedAt:  getTime(itemMap, "created_at"),
					UpdatedAt:  getTime(itemMap, "updated_at"),
				}
				if uid := getString(itemMap, "user_id"); uid != "" {
					vectorResult.UserID = &uid
				}
				results = append(results, vectorResult)
			}
		}
	}

	return results, nil
}
