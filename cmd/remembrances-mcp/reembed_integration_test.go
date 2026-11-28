//go:build integration

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// TestReembedSubcommand runs the reembed core against a real store built at
// 768 with a 384 embedder: a dry run writes nothing, a run without --yes on
// a non-terminal stdin is refused, a run re-embeds, and a second run has
// nothing to do. What it prints carries table names and counts only.
func TestReembedSubcommand(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	storage.SetEmbeddingDimension(768)

	target := newRepairTarget(t)
	target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatalf("init: %v", err)
		}
		svc := storage.ServiceContext(ctx)
		for _, c := range []string{"zelda secret one", "zelda secret two", "zelda secret three"} {
			v := make([]float32, 768)
			v[len(c)%768] = 1
			if err := st.IndexVector(svc, "", c, v, nil); err != nil {
				t.Fatalf("IndexVector: %v", err)
			}
		}
	})

	run := func(o reembedOptions) (int, string, string) {
		var out, errOut bytes.Buffer
		code := 0
		target.with(t, func(st *storage.SurrealDBStorage) {
			code = reembedStore(ctx, st, &widthEmbedder{width: 384}, nil, o, strings.NewReader(""), &out, &errOut)
		})
		return code, out.String(), errOut.String()
	}

	code, out, _ := run(reembedOptions{DryRun: true})
	if code != repairExitOK || !strings.Contains(out, "Nothing was written") || !strings.Contains(out, "vector_memories") {
		t.Fatalf("dry run: %d\n%s", code, out)
	}
	target.with(t, func(st *storage.SurrealDBStorage) {
		if got, _ := st.StoredEmbeddingDimension(ctx); got != 768 {
			t.Fatalf("the dry run changed the store's width to %d", got)
		}
	})

	if code, _, errOut := run(reembedOptions{}); code != repairExitFailed || !strings.Contains(errOut, "--yes") {
		t.Fatalf("without --yes on a pipe: %d %s", code, errOut)
	}

	code, out, errOut := run(reembedOptions{Yes: true, BatchSize: 2})
	if code != repairExitOK {
		t.Fatalf("reembed: %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Re-embedded 3 rows") || !strings.Contains(out, "The store is at 384 dimensions.") {
		t.Errorf("unexpected output:\n%s", out)
	}
	for _, secret := range []string{"zelda", "secret", "vector_memories:", "org:", "mem_scope:", "app_user:"} {
		if strings.Contains(out+errOut, secret) {
			t.Errorf("reembed output names %q:\n%s%s", secret, out, errOut)
		}
	}
	target.with(t, func(st *storage.SurrealDBStorage) {
		storage.SetEmbeddingDimension(384)
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatalf("startup at 384 after reembed: %v", err)
		}
	})

	if code, out, _ := run(reembedOptions{Yes: true}); code != repairExitOK || !strings.Contains(out, "Nothing to re-embed") {
		t.Fatalf("second run: %d\n%s", code, out)
	}
}
