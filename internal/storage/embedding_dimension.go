package storage

import (
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// DefaultEmbeddingDimension is the embedding width assumed when nothing else is
// configured. It matches nomic-embed-text-v1.5, the model shipped by default.
const DefaultEmbeddingDimension = migrations.DefaultEmbeddingDimension

// SetEmbeddingDimension configures the vector width used by the schema (HNSW
// indexes and the check of the fields) and by embedding normalisation.
// Values below 1 are ignored so a zero-valued configuration keeps the default.
//
// Call it before InitializeSchema, which refuses a store built at another
// width (ErrEmbeddingDimensionMismatch). Changing the width of a populated
// store is `remembrances-mcp reembed`.
func SetEmbeddingDimension(dim int) {
	migrations.SetEmbeddingDimension(dim)
}

// EmbeddingDimension returns the configured vector width. This is the single
// dimension authority for the storage layer: nothing else may hard-code 768.
func EmbeddingDimension() int {
	return migrations.EmbeddingDimension()
}

var (
	widthMismatches   atomic.Int64
	widthMismatchOnce sync.Once
)

// EmbeddingWidthMismatches returns how many vectors this process handed to
// the storage layer at a width other than the configured one.
func EmbeddingWidthMismatches() int64 {
	return widthMismatches.Load()
}

// normalizeEmbedding pads with zeros or truncates so the vector always matches
// the configured dimension, and converts to []float64 for SurrealDB's JSON
// numeric handling. The fields take exactly N elements (migrations/vector_fields.go),
// so a vector of another width would be rejected at write time.
//
// A width mismatch means the embedder and the configured dimension disagree
// (startup sets the dimension from the embedder, so this is an override that
// does not match the model). It is counted and logged once per process, with
// numbers only. An empty vector is "no embedding", not a mismatch.
func normalizeEmbedding(embedding []float32) []float64 {
	dim := EmbeddingDimension()
	if n := len(embedding); n != 0 && n != dim {
		widthMismatches.Add(1)
		widthMismatchOnce.Do(func() {
			slog.Warn("an embedding does not have the configured width; it is padded or truncated and searches over it are degraded",
				"code", CodeEmbeddingWidthMismatch, "got", n, "want", dim,
				"hint", "the embedding model and the configured embedding dimension disagree")
		})
	}
	out := make([]float64, dim)
	for i := 0; i < dim && i < len(embedding); i++ {
		out[i] = float64(embedding[i])
	}
	return out
}
