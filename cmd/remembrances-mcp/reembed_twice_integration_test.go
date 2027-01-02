//go:build integration

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// The engine runs a named row migration once, so converting again to a width
// that an earlier run converted to needs new names.
func TestReembedCanGoBackToAWidth(t *testing.T) {
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	storage.SetEmbeddingDimension(768)
	target := newRepairTarget(t)
	target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := st.IndexVector(context.Background(), "ana", "a memory", make1(768), nil); err != nil {
			t.Fatal(err)
		}
	})
	for _, width := range []int{384, 768, 384} {
		target.with(t, func(st *storage.SurrealDBStorage) {
			var b bytes.Buffer
			if code := reembedStore(context.Background(), st, &widthEmbedder{width: width}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &b, &b); code != repairExitOK {
				t.Fatalf("to %d: exit %d\n%s", width, code, b.String())
			}
		})
	}
}

func make1(n int) []float32 {
	v := make([]float32, n)
	v[0] = 1
	return v
}
