package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// Fixed codes for the embedding width checks. They are what logs, errors and
// the CLIs print; none of these paths names a record, a label or content.
const (
	// CodeEmbeddingDimensionMismatch: the configured width differs from the
	// width the store's vector indexes were defined at, the store's vector
	// tables disagree with each other, or the main and code embedders
	// produce different widths.
	CodeEmbeddingDimensionMismatch = "embedding-dimension-mismatch"
	// CodeReembedIncomplete: an index is missing or a field is still at the
	// transitional type, as after a reembed run that stopped part way.
	CodeReembedIncomplete = "reembed-incomplete"
	// CodeEmbeddingWidthMismatch: a single vector handed to the storage
	// layer does not have the configured width.
	CodeEmbeddingWidthMismatch = "embedding-width-mismatch"
)

// ErrEmbeddingDimensionMismatch is the refusal to open a store whose vector
// schema does not match the configured embedding width. Use errors.Is; the
// concrete error is an *EmbeddingDimensionError.
var ErrEmbeddingDimensionMismatch = errors.New(CodeEmbeddingDimensionMismatch)

// EmbeddingDimensionError carries the widths behind a refusal. It holds
// numbers and a fixed code only.
type EmbeddingDimensionError struct {
	// Code is CodeEmbeddingDimensionMismatch or CodeReembedIncomplete.
	Code string
	// Configured is the width the process was configured with.
	Configured int
	// Stored are the distinct HNSW widths found in the store, ascending.
	Stored []int
}

func (e *EmbeddingDimensionError) Error() string {
	stored := joinInts(e.Stored)
	switch {
	case e.Code == CodeReembedIncomplete:
		return fmt.Sprintf("%s: a vector index is missing or a reembed run did not finish (configured width %d, stored widths %s); run `remembrances-mcp reembed`, it does only what is left",
			e.Code, e.Configured, stored)
	case len(e.Stored) > 1:
		return fmt.Sprintf("%s: the store's vector tables use different widths (%s; configured %d); run `remembrances-mcp reembed` to bring every table to %d",
			e.Code, stored, e.Configured, e.Configured)
	default:
		msg := fmt.Sprintf("%s: the embedder produces %d-dimension vectors but the store was built at %s; run `remembrances-mcp reembed` to re-embed it at %d",
			e.Code, e.Configured, stored, e.Configured)
		if len(e.Stored) == 1 {
			msg += fmt.Sprintf(", or set GOMEM_EMBEDDING_DIMENSION=%d to keep working at the stored width (vectors are truncated or padded to it, "+
				"which keeps search quality only for Matryoshka models such as text-embedding-3)", e.Stored[0])
		}
		return msg + ", or configure the embedding model the store was built with"
	}
}

// Is makes every EmbeddingDimensionError match ErrEmbeddingDimensionMismatch.
func (e *EmbeddingDimensionError) Is(target error) bool {
	return target == ErrEmbeddingDimensionMismatch
}

func joinInts(v []int) string {
	if len(v) == 0 {
		return "none"
	}
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, ", ")
}

// VectorColumns reports the stored definition of every embedding column. It
// reads definitions only.
func (s *SurrealDBStorage) VectorColumns(ctx context.Context) ([]migrations.VectorColumn, error) {
	return migrations.StoredVectorColumns(ctx, s)
}

// StoredEmbeddingDimension returns the width the store's vector indexes were
// defined at, 0 for a store without any vector index yet. Tables that
// disagree are an *EmbeddingDimensionError (Configured is the process's
// current setting).
func (s *SurrealDBStorage) StoredEmbeddingDimension(ctx context.Context) (int, error) {
	cols, err := s.VectorColumns(ctx)
	if err != nil {
		return 0, err
	}
	widths := distinctIndexWidths(cols)
	switch len(widths) {
	case 0:
		return 0, nil
	case 1:
		return widths[0], nil
	default:
		return 0, &EmbeddingDimensionError{Code: CodeEmbeddingDimensionMismatch, Configured: EmbeddingDimension(), Stored: widths}
	}
}

// CheckEmbeddingDimension refuses a store whose vector schema does not match
// EmbeddingDimension(). It reads definitions only and writes nothing, so it
// is safe before migrations. A fresh store (no vector index yet) passes.
func (s *SurrealDBStorage) CheckEmbeddingDimension(ctx context.Context) error {
	version, err := s.SchemaVersion(ctx)
	if err != nil {
		return fmt.Errorf("read the schema version: %w", err)
	}
	_, err = s.checkEmbeddingDimension(ctx, version)
	return err
}

func (s *SurrealDBStorage) checkEmbeddingDimension(ctx context.Context, version int) ([]migrations.VectorColumn, error) {
	cols, err := s.VectorColumns(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the vector index definitions: %w", err)
	}
	return cols, checkVectorColumns(cols, EmbeddingDimension(), version >= migrations.ReembedMinVersion)
}

// checkVectorColumns is the decision of CheckEmbeddingDimension. complete is
// true from migrations.ReembedMinVersion on, when every defined vector
// column must carry its index at the field's width; below that a missing
// index is a migration still to run, not an interrupted reembed.
func checkVectorColumns(cols []migrations.VectorColumn, configured int, complete bool) error {
	widths := distinctIndexWidths(cols)
	if len(widths) > 1 {
		return &EmbeddingDimensionError{Code: CodeEmbeddingDimensionMismatch, Configured: configured, Stored: widths}
	}
	if complete {
		for _, c := range cols {
			if !c.Defined() {
				continue
			}
			incomplete := c.IndexDim == 0 ||
				(c.FieldDim > 0 && c.FieldDim != c.IndexDim) ||
				(migrations.RequiredVectorFields[c.Table] && c.FieldOptional)
			if incomplete {
				return &EmbeddingDimensionError{Code: CodeReembedIncomplete, Configured: configured, Stored: widths}
			}
		}
	}
	if len(widths) == 1 && widths[0] != configured {
		return &EmbeddingDimensionError{Code: CodeEmbeddingDimensionMismatch, Configured: configured, Stored: widths}
	}
	return nil
}

func distinctIndexWidths(cols []migrations.VectorColumn) []int {
	seen := map[int]bool{}
	var out []int
	for _, c := range cols {
		if c.IndexDim > 0 && !seen[c.IndexDim] {
			seen[c.IndexDim] = true
			out = append(out, c.IndexDim)
		}
	}
	sort.Ints(out)
	return out
}

// PlanReembed reports what Reembed would do at dim. It reads only.
func (s *SurrealDBStorage) PlanReembed(ctx context.Context, dim, pieceSize int) (*migrations.ReembedPlan, error) {
	return migrations.PlanReembed(ctx, s, dim, pieceSize)
}

// PlanReembedCounted is PlanReembed counting rows cut at another piece size
// as pending (migrations.PlanReembedCounted). It reads only.
func (s *SurrealDBStorage) PlanReembedCounted(ctx context.Context, dim, pieceSize int, count migrations.PieceCountFunc) (*migrations.ReembedPlan, error) {
	return migrations.PlanReembedCounted(ctx, s, dim, pieceSize, count)
}

// Reembed brings every vector table to opts.Dimension (see
// migrations.Reembed). It is operator-run (`remembrances-mcp reembed`);
// startup never calls it.
func (s *SurrealDBStorage) Reembed(ctx context.Context, opts migrations.ReembedOptions) (*migrations.ReembedReport, error) {
	return migrations.Reembed(ctx, s, opts)
}
