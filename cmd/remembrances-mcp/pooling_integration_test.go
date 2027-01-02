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
	if !p.text || !p.code || p.serve() != (storage.Pooling{Text: "mean", Code: "mean"}) || !strings.Contains(p.notice(), "asks for cls") {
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
	if p := plan(); !p.state.Rebuilding() {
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
	if p := plan(); p.differs() || p.state.Rebuilding() || p.serve().Text != "cls" {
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

// poolingCase drives one store as the operator would: start a server with a
// configuration, or run reembed with it.
type poolingCase struct {
	t      *testing.T
	target repairTarget
}

// start does what the server does with the record, and returns what it serves.
func (c poolingCase) start(cfg *config.Config) (p poolingPlan) {
	c.t.Helper()
	c.target.with(c.t, func(st *storage.SurrealDBStorage) {
		var err error
		if p, err = planPooling(context.Background(), cfg, st); err != nil {
			c.t.Fatal(err)
		}
		if p.state.Rebuilding() {
			c.t.Fatal("the server refuses: unfinished")
		}
		if err := st.InitializeSchema(context.Background()); err != nil {
			c.t.Fatal(err)
		}
		if err := st.WritePooling(context.Background(), p.record(p.serve(), false, false)); err != nil {
			c.t.Fatal(err)
		}
	})
	return p
}

func (c poolingCase) reembed(cfg *config.Config, emb *axisEmbedder, want int) {
	c.t.Helper()
	c.target.with(c.t, func(st *storage.SurrealDBStorage) {
		p, err := planPooling(context.Background(), cfg, st)
		if err != nil {
			c.t.Fatal(err)
		}
		var b bytes.Buffer
		if code := reembedStore(context.Background(), st, emb, nil, reembedOptions{Yes: true, BatchSize: 1, Pooling: p}, strings.NewReader(""), &b, &b); code != want {
			c.t.Fatalf("exit %d, want %d\n%s", code, want, b.String())
		}
	})
}

// The engine runs a named row migration once, so going back to a pooling or a
// width the store had before needs new names.
func TestReembedCanGoBack(t *testing.T) {
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	c := poolingCase{t, newRepairTarget(t)}
	poolingStoreWith(t, c.target, 2, false)
	for i, pooling := range []uint32{cls, mean, cls} {
		c.reembed(&config.Config{GGUFModelPath: poolingModel(t, pooling)}, &axisEmbedder{axis: int(pooling)}, repairExitOK)
		c.target.with(t, func(st *storage.SurrealDBStorage) {
			onMean, onCLS, none := vectorsOn(t, st, "vector_memories")
			if got := map[uint32]int{mean: onMean, cls: onCLS}[pooling]; got != 2 || none != 0 {
				t.Errorf("change %d: %d mean, %d cls, %d none", i, onMean, onCLS, none)
			}
		})
	}
	for _, width := range []int{384, 768, 384} {
		c.target.with(t, func(st *storage.SurrealDBStorage) {
			var b bytes.Buffer
			if code := reembedStore(context.Background(), st, &widthEmbedder{width: width}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &b, &b); code != repairExitOK {
				t.Fatalf("to %d: %d\n%s", width, code, b.String())
			}
		})
	}
}

// The record follows the vectors, not the configuration of the day.
func TestPoolingRecordFollowsTheVectors(t *testing.T) {
	onMean, onCLS := poolingModel(t, mean), poolingModel(t, cls)
	separate := &config.Config{GGUFModelPath: onMean, CodeGGUFModelPath: onCLS}
	shared := &config.Config{GGUFModelPath: onMean}
	ollama := &config.Config{OllamaURL: "http://x", OllamaModel: "m"}
	c := poolingCase{t, newRepairTarget(t)}
	poolingStoreWith(t, c.target, 1, true)
	c.target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.WritePooling(context.Background(), storage.PoolingState{Pooling: storage.Pooling{Text: "mean", Code: "cls"}}); err != nil {
			t.Fatal(err)
		}
	})
	if p := c.start(shared); !p.code || p.text || p.notice() == "" {
		t.Errorf("one model for both must tell about the code: %+v %q", p, p.notice())
	}
	// One model for both, with vectors of two kinds: each keeps its own.
	again := *shared
	p := c.start(&again)
	p.apply(&again)
	if !again.HasCodeSpecificEmbedder() || again.GetCodeGGUFModelPath() != onMean || again.GGUFPooling != "mean" || again.CodeGGUFPooling != "cls" {
		t.Errorf("the code must keep cls: %+v", p.serve())
	}
	// Without a difference, the model is loaded once.
	one := *shared
	(poolingPlan{shared: true, hasText: true, have: storage.Pooling{Text: "mean"}, want: storage.Pooling{Text: "cls", Code: "cls"}}).apply(&one)
	if one.HasCodeSpecificEmbedder() || one.GGUFPooling != "mean" {
		t.Error("the model must be loaded once")
	}
	c.start(ollama)
	if p := c.start(separate); p.differs() || p.notice() != "" || p.serve() != (storage.Pooling{Text: "mean", Code: "cls"}) {
		t.Errorf("back to the code model: %+v, serves %+v, %q", p, p.serve(), p.notice())
	}

	// Only code, built with the mean, and then one model that asks for cls.
	c = poolingCase{t, newRepairTarget(t)}
	poolingStoreWith(t, c.target, 0, true)
	c.start(&config.Config{OllamaURL: "http://x", OllamaModel: "m", CodeGGUFModelPath: onCLS})
	if p := c.start(&config.Config{GGUFModelPath: onCLS}); !p.code || p.serve() != (storage.Pooling{Text: "mean", Code: "mean"}) {
		t.Errorf("code only: %+v, serves %+v", p, p.serve())
	}
}

// A change of the code only, interrupted, still leaves the memories alone.
func TestInterruptedCodeChangeKeepsTheMemories(t *testing.T) {
	c := poolingCase{t, newRepairTarget(t)}
	poolingStoreWith(t, c.target, 2, true)
	c.target.with(t, func(st *storage.SurrealDBStorage) {
		if err := st.WritePooling(context.Background(), storage.PoolingState{RebuildCode: true, Pooling: storage.Pooling{Text: "mean", Code: "mean"}, Target: storage.Pooling{Text: "mean", Code: "cls"}}); err != nil {
			t.Fatal(err)
		}
	})
	cfg := &config.Config{GGUFModelPath: poolingModel(t, mean), CodeGGUFModelPath: poolingModel(t, cls)}
	c.reembed(cfg, &axisEmbedder{axis: cls}, repairExitOK)
	c.target.with(t, func(st *storage.SurrealDBStorage) {
		if m, n, none := vectorsOn(t, st, "vector_memories"); m != 2 || n != 0 || none != 0 {
			t.Errorf("the memories changed: %d %d %d", m, n, none)
		}
		if _, _, none := vectorsOn(t, st, "code_symbols"); none != 1 {
			t.Error("the code vector stays")
		}
	})
	if p := c.start(cfg); p.differs() || p.serve() != (storage.Pooling{Text: "mean", Code: "cls"}) {
		t.Errorf("after: %+v", p)
	}
}
