package storage

import (
	"context"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// DegradedGGUFPooling: the vectors of the store were pooled in another way
// than the GGUF model asks for. The server keeps theirs, so searches work as
// before, until the operator runs reembed.
const DegradedGGUFPooling = "gguf-pooling-differs"

// Pooling and PoolingState are the record of how the vectors were pooled.
type (
	Pooling      = migrations.Pooling
	PoolingState = migrations.PoolingState
)

// ReadPooling reads how the vectors of the store were pooled.
func (s *SurrealDBStorage) ReadPooling(ctx context.Context) (PoolingState, error) {
	return migrations.ReadPooling(ctx, s)
}

// WritePooling records how the vectors of the store are pooled.
func (s *SurrealDBStorage) WritePooling(ctx context.Context, p PoolingState) error {
	return migrations.WritePooling(ctx, s, p)
}

// HasVectors tells whether the store holds vectors of the text and of the code.
func (s *SurrealDBStorage) HasVectors(ctx context.Context) (text, code bool, err error) {
	return migrations.HasVectors(ctx, s)
}

// ClearForPooling removes the vectors that Reembed has to make again with
// another pooling. Only the reembed subcommand calls it.
func (s *SurrealDBStorage) ClearForPooling(ctx context.Context, dim int, target Pooling, text, code bool) error {
	return migrations.ClearForPooling(ctx, s, dim, target, text, code)
}
