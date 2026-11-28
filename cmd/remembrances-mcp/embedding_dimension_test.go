package main

import (
	"context"
	"errors"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// widthEmbedder returns vectors of a fixed width, or fails.
type widthEmbedder struct {
	width int
	err   error
	calls int
}

func (w *widthEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v, err := w.EmbedQuery(ctx, t)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (w *widthEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	w.calls++
	if w.err != nil {
		return nil, w.err
	}
	v := make([]float32, w.width)
	v[0] = 1
	return v, nil
}

func (w *widthEmbedder) Dimension() int { return 768 }

func TestResolveEmbeddingDimension(t *testing.T) {
	ctx := context.Background()
	down := errors.New("connection refused")
	stored := func(n int) func(context.Context) (int, error) {
		return func(context.Context) (int, error) { return n, nil }
	}

	t.Run("override skips the probe", func(t *testing.T) {
		e := &widthEmbedder{width: 384}
		dim, src, err := resolveEmbeddingDimension(ctx, 1024, e, nil, stored(768))
		if err != nil || dim != 1024 || src != dimensionSourceConfig || e.calls != 0 {
			t.Fatalf("%d %s %v, %d probes", dim, src, err, e.calls)
		}
	})
	t.Run("probe measures the model, not the guessed Dimension()", func(t *testing.T) {
		dim, src, err := resolveEmbeddingDimension(ctx, 0, &widthEmbedder{width: 384}, nil, stored(768))
		if err != nil || dim != 384 || src != dimensionSourceProbe {
			t.Fatalf("%d %s %v", dim, src, err)
		}
	})
	t.Run("main and code of the same width", func(t *testing.T) {
		dim, _, err := resolveEmbeddingDimension(ctx, 0, &widthEmbedder{width: 384}, &widthEmbedder{width: 384}, nil)
		if err != nil || dim != 384 {
			t.Fatalf("%d %v", dim, err)
		}
	})
	t.Run("main and code of different widths are refused", func(t *testing.T) {
		_, _, err := resolveEmbeddingDimension(ctx, 0, &widthEmbedder{width: 768}, &widthEmbedder{width: 384}, nil)
		if !errors.Is(err, storage.ErrEmbeddingDimensionMismatch) {
			t.Fatalf("want ErrEmbeddingDimensionMismatch, got %v", err)
		}
	})
	t.Run("probe down falls back to the store's width", func(t *testing.T) {
		dim, src, err := resolveEmbeddingDimension(ctx, 0, &widthEmbedder{err: down}, nil, stored(384))
		if err != nil || dim != 384 || src != dimensionSourceStore {
			t.Fatalf("%d %s %v", dim, src, err)
		}
	})
	t.Run("probe down on a fresh store is an error", func(t *testing.T) {
		_, _, err := resolveEmbeddingDimension(ctx, 0, &widthEmbedder{err: down}, nil, stored(0))
		if !errors.Is(err, errDimensionProbeFailed) {
			t.Fatalf("want errDimensionProbeFailed, got %v", err)
		}
	})
}
