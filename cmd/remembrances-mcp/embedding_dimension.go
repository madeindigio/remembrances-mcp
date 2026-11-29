package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Fixed codes for the startup width decision.
const (
	codeEmbeddingDimensionProbeFailed = "embedding-dimension-probe-failed"
)

// dimensionProbeText is embedded once at startup to measure the width the
// embedder produces. Its content does not matter.
const dimensionProbeText = "dimension probe"

// dimensionProbeTimeout bounds the probe. It is short so an unreachable
// embedder does not hold startup: the store's own width is used then, and a
// fresh store without one refuses to start (set GOMEM_EMBEDDING_DIMENSION).
const dimensionProbeTimeout = 15 * time.Second

// Where the width came from, for the startup log.
const (
	dimensionSourceConfig = "config"
	dimensionSourceProbe  = "probe"
	dimensionSourceStore  = "store"
)

// errDimensionProbeFailed is returned when the width cannot be measured and
// nothing else supplies it.
var errDimensionProbeFailed = errors.New(codeEmbeddingDimensionProbeFailed)

// probeDimension embeds the probe text and returns the vector's width.
func probeDimension(ctx context.Context, e embedder.Embedder) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, dimensionProbeTimeout)
	defer cancel()
	v, err := e.EmbedQuery(ctx, dimensionProbeText)
	if err != nil {
		return 0, err
	}
	if len(v) == 0 {
		return 0, errors.New("the embedder returned an empty vector")
	}
	return len(v), nil
}

// resolveEmbeddingDimension decides the vector width the process runs at.
//
//   - override > 0 (GOMEM_EMBEDDING_DIMENSION, --embedding-dimension) wins
//     and nothing is probed.
//   - Otherwise one probe embed on the main embedder measures it. A distinct
//     code embedder (codeEmb non-nil) is probed as well: the store has one width, so main and
//     code embedders of different widths are refused
//     (embedding-dimension-mismatch).
//   - When the main probe fails (an embedder that is down at startup), the
//     width the store was built at is used, with a warning. A store without
//     vector indexes yet gives nothing to fall back on, and that is an error.
//
// storedWidth returns the store's width, 0 for a fresh store.
func resolveEmbeddingDimension(ctx context.Context, override int, mainEmb, codeEmb embedder.Embedder,
	storedWidth func(context.Context) (int, error)) (int, string, error) {
	if override > 0 {
		return override, dimensionSourceConfig, nil
	}
	dim, err := probeDimension(ctx, mainEmb)
	if err != nil {
		stored := 0
		if storedWidth != nil {
			if n, serr := storedWidth(ctx); serr == nil {
				stored = n
			}
		}
		if stored > 0 {
			// No error text: an embedder error can echo the request.
			slog.Warn("could not measure the embedding width; using the width the store was built at",
				"code", codeEmbeddingDimensionProbeFailed, "dimension", stored,
				"hint", "set GOMEM_EMBEDDING_DIMENSION to skip the probe")
			return stored, dimensionSourceStore, nil
		}
		return 0, "", fmt.Errorf("%w: could not measure the embedding width with one probe embed (%v); "+
			"make the embedder reachable or set GOMEM_EMBEDDING_DIMENSION (--embedding-dimension) to the width the model produces",
			errDimensionProbeFailed, err)
	}
	if codeEmb != nil {
		codeDim, err := probeDimension(ctx, codeEmb)
		switch {
		case err != nil:
			slog.Warn("could not measure the code embedder's width; assuming it matches the main embedder",
				"code", codeEmbeddingDimensionProbeFailed, "dimension", dim)
		case codeDim != dim:
			return 0, "", fmt.Errorf("%w: the main embedder produces %d-dimension vectors and the code embedder %d; "+
				"the store holds one width, so configure a code model of the same width or none",
				storage.ErrEmbeddingDimensionMismatch, dim, codeDim)
		}
	}
	return dim, dimensionSourceProbe, nil
}

// adoptStoreDimension sets the width for the operator CLIs that open a
// store without an embedder (migrate, repair-v13, team). An explicit
// --embedding-dimension wins; 0, the default, adopts the width the store
// was built at, and DefaultEmbeddingDimension for a store without vector
// indexes yet. Call it after Connect and before InitializeSchema, which
// refuses an explicit width that does not match the store.
func adoptStoreDimension(ctx context.Context, st *storage.SurrealDBStorage, explicit int) (int, error) {
	if explicit > 0 {
		storage.SetEmbeddingDimension(explicit)
		return explicit, nil
	}
	stored, err := st.StoredEmbeddingDimension(ctx)
	if err != nil {
		return 0, err
	}
	if stored == 0 {
		stored = storage.DefaultEmbeddingDimension
	}
	storage.SetEmbeddingDimension(stored)
	return stored, nil
}
