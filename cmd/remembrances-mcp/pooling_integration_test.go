//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/config"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// axisEmbedder gives vectors along one axis, one per pooling, and fails after
// left calls when left is positive.
type axisEmbedder struct{ axis, left int }

func (e *axisEmbedder) Dimension() int { return 768 }
func (e *axisEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	if e.left == 1 {
		return nil, errors.New("killed")
	}
	if e.left > 1 {
		e.left--
	}
	v := make([]float32, 768)
	v[e.axis] = 1
	return v, nil
}
func (e *axisEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		v, err := e.EmbedQuery(ctx, "")
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// poolingModel writes a GGUF header that declares a pooling (1 mean, 2 cls).
func poolingModel(t *testing.T, pooling uint32) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("GGUF")
	key := "bert.pooling_type"
	for _, v := range []interface{}{uint32(3), uint64(0), uint64(1), uint64(len(key)), []byte(key), uint32(4), pooling} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	p := filepath.Join(t.TempDir(), "m.gguf")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const mean, cls = 1, 2

// poolingStoreWith creates a store as an older version left it: vectors on the
// mean axis and no record of it.
func poolingStoreWith(t *testing.T, target repairTarget, memories int, code bool) {
	t.Helper()
	ctx := context.Background()
	v := make([]float32, 768)
	v[mean] = 1
	target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatal(err)
		}
		svc := storage.ServiceContext(ctx)
		for i := 0; i < memories; i++ {
			if err := st.IndexVector(svc, "", fmt.Sprintf("zelda note %d", i), v, nil); err != nil {
				t.Fatal(err)
			}
		}
		if memories > 0 {
			if _, _, err := st.SaveEvent(svc, "", "journal", "zelda event", v, nil); err != nil {
				t.Fatal(err)
			}
		}
		if !code {
			return
		}
		if err := st.CreateCodeProject(svc, &treesitter.CodeProject{ProjectID: "p", Name: "p", RootPath: "/p"}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveCodeFile(svc, &treesitter.CodeFile{ProjectID: "p", FilePath: "a.go", Language: "go", FileHash: "h"}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveCodeSymbol(svc, &treesitter.CodeSymbol{ID: "s", ProjectID: "p", FilePath: "a.go", Language: "go",
			SymbolType: "function", Name: "F", NamePath: "F", StartLine: 1, EndLine: 2, Embedding: v}); err != nil {
			t.Fatal(err)
		}
	})
}

// vectorsOn counts the vectors of a table on each axis, and the rows without.
func vectorsOn(t *testing.T, st *storage.SurrealDBStorage, table string) (onMean, onCLS, none int) {
	t.Helper()
	rows, err := st.Query(context.Background(), fmt.Sprintf(
		"SELECT embedding[%d] ?? 0 AS m, embedding[%d] ?? 0 AS c FROM %s", mean, cls, table), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		switch {
		case fmt.Sprint(r["m"]) == "1":
			onMean++
		case fmt.Sprint(r["c"]) == "1":
			onCLS++
		default:
			none++
		}
	}
	return
}

func TestPoolingChangesOnlyWithReembed(t *testing.T) {
	ctx := context.Background()
	target := newRepairTarget(t)
	poolingStoreWith(t, target, 5, true)
	cfg := func() *config.Config { return &config.Config{GGUFModelPath: poolingModel(t, 2)} }

	plan := func() (p poolingPlan) {
		target.with(t, func(st *storage.SurrealDBStorage) {
			var err error
			if p, err = planPooling(ctx, cfg(), st); err != nil {
				t.Fatal(err)
			}
		})
		return p
	}
	p := plan()
	if !p.text || !p.code || p.serve() != (storage.Pooling{Text: "mean"}) || !strings.Contains(p.notice(), "asks for cls") {
		t.Fatalf("an old store must keep the mean and say so: %+v, serve %+v, %q", p, p.serve(), p.notice())
	}

	run := func(emb *axisEmbedder, o reembedOptions) (code int, out string) {
		o.Pooling = plan()
		var b bytes.Buffer
		target.with(t, func(st *storage.SurrealDBStorage) {
			code = reembedStore(ctx, st, emb, nil, o, strings.NewReader(""), &b, &b)
		})
		if strings.Contains(b.String(), "zelda") {
			t.Errorf("the output names a memory:\n%s", b.String())
		}
		return code, b.String()
	}
	check := func(when, table string, m, c, n int) {
		t.Helper()
		target.with(t, func(st *storage.SurrealDBStorage) {
			if gm, gc, gn := vectorsOn(t, st, table); gm != m || gc != c || gn != n {
				t.Errorf("%s, %s: %d mean, %d cls, %d none; want %d, %d, %d", when, table, gm, gc, gn, m, c, n)
			}
		})
	}

	if code, out := run(&axisEmbedder{axis: cls}, reembedOptions{DryRun: true}); code != repairExitOK || !strings.Contains(out, "asks for cls") {
		t.Fatalf("dry run: %d\n%s", code, out)
	}
	check("after the dry run", "vector_memories", 5, 0, 0)

	// Killed after some rows: the server refuses, and the next run goes on.
	if code, out := run(&axisEmbedder{axis: cls, left: 4}, reembedOptions{Yes: true, BatchSize: 1}); code != repairExitFailed {
		t.Fatalf("interrupted run: %d\n%s", code, out)
	}
	if p := plan(); !p.state.Rebuilding {
		t.Fatalf("an unfinished change is not recorded: %+v", p.state)
	}
	check("interrupted", "vector_memories", 0, 2, 3) // the first call measured the width
	code, out := run(&axisEmbedder{axis: cls}, reembedOptions{Yes: true})
	if code != repairExitOK || !strings.Contains(out, "re-index each code project") {
		t.Fatalf("second run: %d\n%s", code, out)
	}
	if !strings.Contains(out, "Re-embedded 4 rows") || !strings.Contains(out, "did not finish") { // three memories and the event
		t.Errorf("the second run did not keep what the first did:\n%s", out)
	}
	check("done", "vector_memories", 0, 5, 0)
	check("done", "events", 0, 1, 0)
	check("done", "code_symbols", 0, 0, 1)
	target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Errorf("start after the change: %v", err)
		}
		rows, err := st.Query(ctx, "SELECT file_hash FROM code_files", nil)
		if err != nil || len(rows) != 1 || rows[0]["file_hash"] != "" {
			t.Errorf("the code file is not marked: %v, %v", rows, err)
		}
	})
	if p := plan(); p.differs() || p.state.Rebuilding || p.serve().Text != "cls" {
		t.Errorf("after the change: %+v", p)
	}
	if code, out := run(&axisEmbedder{axis: cls}, reembedOptions{Yes: true}); code != repairExitOK || !strings.Contains(out, "Nothing to re-embed") {
		t.Errorf("third run: %d\n%s", code, out)
	}
}

// A code model of its own changes the code only, and a new store or one with
// another provider has nothing to change.
func TestPoolingOfTheCodeModel(t *testing.T) {
	ctx := context.Background()
	target := newRepairTarget(t)
	poolingStoreWith(t, target, 2, true)
	cfg := &config.Config{GGUFModelPath: poolingModel(t, 1), CodeGGUFModelPath: poolingModel(t, 2)}
	target.with(t, func(st *storage.SurrealDBStorage) {
		p, err := planPooling(ctx, cfg, st)
		if err != nil || p.text || !p.code || p.serve() != (storage.Pooling{Text: "mean", Code: "mean"}) {
			t.Fatalf("%+v, %v", p, err)
		}
		var b bytes.Buffer
		if code := reembedStore(ctx, st, &axisEmbedder{axis: cls}, &axisEmbedder{axis: cls}, reembedOptions{Yes: true, Pooling: p}, strings.NewReader(""), &b, &b); code != repairExitOK {
			t.Fatalf("%d\n%s", code, b.String())
		}
		if m, c, n := vectorsOn(t, st, "vector_memories"); m != 2 || c != 0 || n != 0 {
			t.Errorf("the memories changed: %d %d %d", m, c, n)
		}
		if m, c, n := vectorsOn(t, st, "code_symbols"); m != 0 || c != 0 || n != 1 {
			t.Errorf("the code vectors stay: %d %d %d", m, c, n)
		}
		if p, err := planPooling(ctx, cfg, st); err != nil || p.differs() || p.serve() != (storage.Pooling{Text: "mean", Code: "cls"}) {
			t.Errorf("after: %+v, %v", p, err)
		}
		if p, err := planPooling(ctx, &config.Config{OllamaURL: "http://x", OllamaModel: "m"}, st); err != nil || p.differs() || p.serve() != (storage.Pooling{}) {
			t.Errorf("another provider: %+v, %v", p, err)
		}
	})
	fresh := newRepairTarget(t)
	fresh.with(t, func(st *storage.SurrealDBStorage) {
		for i := 0; i < 2; i++ { // before the schema exists, and with it
			p, err := planPooling(ctx, cfg, st)
			if err != nil || p.differs() || p.serve() != (storage.Pooling{Text: "mean", Code: "cls"}) {
				t.Errorf("new store: %+v, %v", p, err)
			}
			if err := st.InitializeSchema(ctx); err != nil {
				t.Fatal(err)
			}
		}
	})
}
