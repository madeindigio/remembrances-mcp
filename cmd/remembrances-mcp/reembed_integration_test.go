//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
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

// stopsAt fails at the first query that contains at, as a run that is killed.
type stopsAt struct {
	migrations.Executor
	at string
}

func (s stopsAt) Query(ctx context.Context, q string, p map[string]interface{}) ([]map[string]interface{}, error) {
	if strings.Contains(q, s.at) {
		return nil, errors.New("killed")
	}
	return s.Executor.Query(ctx, q, p)
}

// stderrOf returns what run writes to os.Stderr.
func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stderr
	os.Stderr = w
	got := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		got <- string(b)
	}()
	run()
	os.Stderr = prev
	w.Close()
	return <-got
}

// A reembed of an older release stopped, and then this one was installed. The
// server and migrate refuse the store and name reembed, which finishes it and
// migrates it. It holds for every version with reembed, whatever the target is.
func TestReembedFinishesAStoreOfAnOlderVersion(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	tables := migrations.VectorIndexes
	for version := migrations.ReembedMinVersion; version < migrations.TargetVersion; version++ {
		// The index of none is defined when stopped is len(tables): only the
		// migrations are left, as when one of them failed.
		for _, stopped := range []int{0, 1, len(tables) - 1, len(tables)} {
			t.Run(fmt.Sprintf("version %d, table %d", version, stopped), func(t *testing.T) {
				storage.SetEmbeddingDimension(768)
				widths := []int{768, 384}
				if stopped == len(tables) {
					widths = nil // the next start would migrate it
				}
				target := newRepairTarget(t)
				target.with(t, func(st *storage.SurrealDBStorage) {
					if err := st.InitializeSchema(ctx); err != nil {
						t.Fatal(err)
					}
					svc := storage.ServiceContext(ctx)
					v := make([]float32, 768)
					v[0] = 1
					for i := range 3 {
						name := fmt.Sprint("row ", i)
						if err := st.IndexVectorPieces(svc, "", name, v, [][]float32{v, v}, nil); err != nil {
							t.Fatal(err)
						}
						if err := st.SaveDocument(svc, name, name, v, nil); err != nil {
							t.Fatal(err)
						}
					}
					storage.SetEmbeddingDimension(384)
					at := "nothing"
					if stopped < len(tables) {
						at = "DEFINE INDEX IF NOT EXISTS " + tables[stopped].Index + " "
					}
					_, err := migrations.Reembed(ctx, stopsAt{st, at}, migrations.ReembedOptions{Dimension: 384, Embed: reembedFunc(&widthEmbedder{width: 384})})
					if (err != nil) != (stopped < len(tables)) {
						t.Fatalf("fixture: %v", err)
					}
					// The column as a release from before v20 leaves it meanwhile.
					if stopped < len(tables) {
						mustQuery(t, st, fmt.Sprintf("DEFINE FIELD OVERWRITE embedding ON %s TYPE option<array<float, 384>> MIGRATE EXISTING ROWS AS fixture USING $value FALLBACK NONE", tables[stopped].Table), nil)
					}
					mustQuery(t, st, "UPSERT schema_version:current SET version = $v", map[string]interface{}{"v": version})

					for _, width := range widths {
						storage.SetEmbeddingDimension(width)
						err := st.InitializeSchema(ctx)
						if err == nil || !strings.Contains(err.Error(), "remembrances-mcp reembed") {
							t.Errorf("server at %d: %v", width, err)
						}
						if got, _ := st.SchemaVersion(ctx); got != version {
							t.Errorf("server at %d: it migrated to %d", width, got)
						}
					}
				})

				for _, width := range widths {
					storage.SetEmbeddingDimension(width)
					flags := append([]string{"--no-backup", "--embedding-dimension", fmt.Sprint(width)}, target.flags...)
					if width == 768 {
						flags = append([]string{"--no-backup"}, target.flags...)
					}
					code, errOut := 0, ""
					for range 100 {
						errOut = stderrOf(t, func() { code = runMigrate(ctx, flags) })
						// The embedded engine lets go of the files a bit later.
						if !strings.Contains(errOut, "already locked") {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					if code == 0 || !strings.Contains(errOut, "remembrances-mcp reembed") {
						t.Errorf("migrate %v: %d %s", flags[:2], code, errOut)
					}
				}

				var out, errOut bytes.Buffer
				target.with(t, func(st *storage.SurrealDBStorage) {
					run := func(o reembedOptions) int {
						out.Reset()
						return reembedStore(ctx, st, &widthEmbedder{width: 384}, nil, o, strings.NewReader(""), &out, &errOut)
					}
					if code := run(reembedOptions{DryRun: true}); code != repairExitOK || !strings.Contains(out.String(), "Nothing was written") {
						t.Errorf("dry run: %d\n%s", code, &out)
					}
					if got, _ := st.SchemaVersion(ctx); got != version {
						t.Errorf("the dry run migrated to %d", got)
					}
					mustQuery(t, st, "DEFINE EVENT stop ON schema_version THEN { THROW 'stop' }", nil)
					if code := run(reembedOptions{Yes: true}); code != repairExitFailed || !strings.Contains(errOut.String(), "schema-migration-failed") {
						t.Errorf("a migration that fails: %d\n%s\n%s", code, &out, &errOut)
					}
					mustQuery(t, st, "REMOVE EVENT stop ON schema_version", nil)
					if code := run(reembedOptions{Yes: true}); code != repairExitOK || !strings.Contains(out.String(), fmt.Sprintf("Schema is at version %d.", migrations.TargetVersion)) {
						t.Fatalf("reembed: %d\n%s\n%s", code, &out, &errOut)
					}
					if code := run(reembedOptions{Yes: true}); code != repairExitOK || !strings.Contains(out.String(), "Nothing to re-embed") {
						t.Errorf("a second run: %d\n%s", code, &out)
					}
					if err := st.InitializeSchema(ctx); err != nil {
						t.Fatal(err)
					}
					v := make([]float32, 384)
					v[0] = 1
					if got, err := st.SearchSimilar(storage.ServiceContext(ctx), "", v, 5); err != nil || len(got) != 3 {
						t.Errorf("%v %v", got, err)
					}
				})
			})
		}
	}
}

// A store that a later release migrated opens, with a warning.
func TestANewerSchemaIsReported(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(storage.ClearDegraded)
	prev, prevLog := storage.EmbeddingDimension(), slog.Default()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev); slog.SetDefault(prevLog) })
	storage.SetEmbeddingDimension(384)
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		for _, newer := range []int{0, 1} {
			storage.ClearDegraded()
			if err := st.InitializeSchema(ctx); err != nil {
				t.Fatal(err)
			}
			version := storage.TargetSchemaVersion + newer
			mustQuery(t, st, "UPSERT schema_version:current SET version = $v", map[string]interface{}{"v": version})
			var log, out, errOut bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			err := st.InitializeSchema(ctx)
			slog.SetDefault(prevLog)
			if err != nil {
				t.Fatal(err)
			}
			if got := storage.DegradedReason(); (got == storage.DegradedNewerSchema) != (newer > 0) || strings.Count(log.String(), storage.NewerSchemaWarning) != newer {
				t.Errorf("%d newer: %q\n%s", newer, got, &log)
			}
			code := reembedStore(ctx, st, &widthEmbedder{width: 384}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &out, &errOut)
			// reembed would bring back what that release changed.
			if (code == repairExitOK) != (newer == 0) || strings.Contains(errOut.String(), fmt.Sprintf("schema version %d and this release knows up to %d", version, storage.TargetSchemaVersion)) != (newer > 0) {
				t.Errorf("reembed, %d newer: %d %s", newer, code, &errOut)
			}
			if got, _ := st.SchemaVersion(ctx); got != version {
				t.Errorf("the version is %d now", got)
			}
		}
	})
}

func TestReembedRefusesAStoreFromBeforeIt(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatal(err)
		}
		mustQuery(t, st, "UPSERT schema_version:current SET version = $v", map[string]interface{}{"v": migrations.ReembedMinVersion - 1})
		var out, errOut bytes.Buffer
		code := reembedStore(ctx, st, &widthEmbedder{width: 384}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &out, &errOut)
		if code != repairExitFailed || !strings.Contains(errOut.String(), "run remembrances-mcp migrate first") {
			t.Errorf("%d %s", code, &errOut)
		}
	})
}

// codeStore saves three indexed files with vectors of the width: two with a
// vector for the symbol, and one that has no symbols.
func codeStore(t *testing.T, st *storage.SurrealDBStorage, width int) {
	t.Helper()
	ctx := storage.ServiceContext(context.Background())
	storage.SetEmbeddingDimension(width)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	mustQuery(t, st, "DELETE code_files; DELETE code_symbols; DELETE code_chunks; DELETE code_projects;", nil)
	if err := st.CreateCodeProject(ctx, &treesitter.CodeProject{ProjectID: "p", Name: "p", RootPath: "/p"}); err != nil {
		t.Fatal(err)
	}
	v := make([]float32, width)
	v[0] = 1
	for _, f := range []string{"a.go", "b.go", "empty.go"} {
		if err := st.SaveCodeFile(ctx, &treesitter.CodeFile{ProjectID: "p", FilePath: f, Language: "go", FileHash: "hash"}); err != nil {
			t.Fatal(err)
		}
		if f == "empty.go" {
			continue
		}
		if err := st.SaveCodeSymbols(ctx, []*treesitter.CodeSymbol{{ProjectID: "p", FilePath: f, Language: "go", SymbolType: "function", Name: f, NamePath: f, Embedding: v}}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveCodeChunks(ctx, []*storage.CodeChunk{{SymbolID: f, ProjectID: "p", FilePath: f, ChunkCount: 1, Content: f, Embedding: v, SymbolName: f, SymbolType: "function", Language: "go"}}); err != nil {
			t.Fatal(err)
		}
	}
}

func hashes(t *testing.T, st *storage.SurrealDBStorage) string {
	t.Helper()
	var out []string
	for _, r := range mustQuery(t, st, "SELECT file_path, file_hash FROM code_files ORDER BY file_path", nil) {
		out = append(out, fmt.Sprintf("%v=%v", r["file_path"], r["file_hash"]))
	}
	return strings.Join(out, " ")
}

// Wherever a run stops, no file is left without vectors and with the hash that
// makes the indexer skip it, and the run that finishes tells what to do.
func TestAStoppedReembedLeavesNoCodeBehind(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	at := []string{"UPDATE code_files", "DELETE vector_pieces"}
	for _, v := range migrations.VectorIndexes[3:] {
		at = append(at, "REMOVE INDEX IF EXISTS "+v.Index+" ", "DEFINE INDEX IF NOT EXISTS "+v.Index+" ")
		if v.Table != migrations.VectorPiecesTable {
			at = append(at, "UPDATE "+v.Table+" SET")
		}
	}
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		for i, at := range at {
			// Each case goes on from the width of the one before.
			width := 33 + i
			codeStore(t, st, width-1)
			storage.SetEmbeddingDimension(width)
			_, err := migrations.Reembed(ctx, stopsAt{st, at}, migrations.ReembedOptions{Dimension: width, Embed: reembedFunc(&widthEmbedder{width: width})})
			if err == nil {
				t.Errorf("%s: the run did not stop", at)
			}
			for _, r := range mustQuery(t, st, "SELECT file_path FROM code_symbols WHERE embedding = NONE AND (SELECT VALUE file_hash FROM code_files WHERE file_path = $parent.file_path)[0] != ''", nil) {
				t.Errorf("%s: %v has no vector and its hash", at, r["file_path"])
			}
			for range 2 {
				var out, errOut bytes.Buffer
				code := reembedStore(ctx, st, &widthEmbedder{width: width}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &out, &errOut)
				if code != repairExitOK || !strings.Contains(out.String(), "Re-index each code project") {
					t.Errorf("%s: %d\n%s\n%s", at, code, &out, &errOut)
				}
			}
			if got := hashes(t, st); got != "a.go= b.go= empty.go=" {
				t.Errorf("%s: %s", at, got)
			}
		}
	})
}

// What a run of an older release left is found: a file without any vector. A
// file with one is as the indexer left it.
func TestReembedMarksFilesWithoutVectors(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		codeStore(t, st, 768)
		run := func(o reembedOptions) string {
			t.Helper()
			var out, errOut bytes.Buffer
			if code := reembedStore(ctx, st, &widthEmbedder{width: 768}, nil, o, strings.NewReader(""), &out, &errOut); code != repairExitOK {
				t.Errorf("%d\n%s\n%s", code, &out, &errOut)
			}
			return out.String()
		}
		if out := run(reembedOptions{Yes: true}); !strings.Contains(out, "Nothing to re-embed") || strings.Contains(out, "e-index each") {
			t.Errorf("a store in order:\n%s", out)
		}
		// The symbols can be of another scope than the file.
		mustQuery(t, st, "UPDATE code_symbols SET embedding = NONE, scope = mem_scope:other WHERE file_path = 'a.go'", nil)
		mustQuery(t, st, "CREATE code_symbols CONTENT object::extend((SELECT * OMIT id, embedding FROM ONLY code_symbols WHERE file_path = 'b.go' LIMIT 1), { name_path: 'other' })", nil)
		if out := run(reembedOptions{DryRun: true}); !strings.Contains(out, "code files without vectors that the indexer skips: 1\n") || hashes(t, st) != "a.go=hash b.go=hash empty.go=hash" {
			t.Errorf("dry run: %s\n%s", hashes(t, st), out)
		}
		out := run(reembedOptions{Yes: true})
		if !strings.Contains(out, "marked 1 code files for re-indexing, rebuilt 0 indexes") || !strings.Contains(out, "embeddings: 1, of 1 projects.") || !strings.Contains(out, "Re-index each code project") || strings.Contains(out, ".go") {
			t.Errorf("unexpected output:\n%s", out)
		}
		if got := hashes(t, st); got != "a.go= b.go=hash empty.go=hash" {
			t.Error(got)
		}

		// An index that is missing takes no vector with it.
		mustQuery(t, st, "UPDATE code_files SET file_hash = 'hash'; UPDATE code_symbols SET embedding = (SELECT VALUE embedding FROM code_symbols WHERE embedding != NONE LIMIT 1)[0]; REMOVE INDEX idx_code_symbol_embedding ON code_symbols;", nil)
		if err := st.InitializeSchema(ctx); err == nil || !strings.Contains(err.Error(), "a vector index is missing or") {
			t.Errorf("a missing index: %v", err)
		}
		if out := run(reembedOptions{Yes: true}); !strings.Contains(out, "marked 0 code files for re-indexing, rebuilt 1 indexes") || strings.Contains(out, "e-index each") || hashes(t, st) != "a.go=hash b.go=hash empty.go=hash" {
			t.Errorf("a missing index: %s\n%s", hashes(t, st), out)
		}
	})
}

// serverThatRuns is a server that nobody stopped: it indexes a file, with the
// old model, when the query that contains at comes.
type serverThatRuns struct {
	migrations.Executor
	at    string
	index func()
}

func (s *serverThatRuns) Query(ctx context.Context, q string, p map[string]interface{}) ([]map[string]interface{}, error) {
	if s.index != nil && strings.Contains(q, s.at) {
		s.index()
		s.index = nil
	}
	return s.Executor.Query(ctx, q, p)
}

func TestReembedMarksWhatAServerIndexedMeanwhile(t *testing.T) {
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev) })
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		ctx := context.Background()
		codeStore(t, st, 32)
		storage.SetEmbeddingDimension(33)
		exec := &serverThatRuns{Executor: st, at: "REMOVE INDEX IF EXISTS idx_code_symbol_embedding ", index: func() {
			mustQuery(t, st, "UPDATE code_files SET file_hash = 'hash' WHERE file_path = 'a.go'", nil)
		}}
		report, err := migrations.Reembed(ctx, exec, migrations.ReembedOptions{Dimension: 33, Embed: reembedFunc(&widthEmbedder{width: 33})})
		if err != nil {
			t.Fatal(err)
		}
		if got := hashes(t, st); got != "a.go= b.go= empty.go=" || report.CodeFilesReset != 4 || report.CodeFilesWaiting != 3 || report.CodeProjectsWaiting != 1 {
			t.Errorf("%s %+v", got, report)
		}
	})
}

// A second run, with nothing to embed, still fails while a repair of the
// start does.
func TestReembedFailsWhileARepairDoes(t *testing.T) {
	ctx := context.Background()
	prev := storage.EmbeddingDimension()
	t.Cleanup(func() { storage.SetEmbeddingDimension(prev); storage.ClearDegraded() })
	storage.SetEmbeddingDimension(384)
	newRepairTarget(t).with(t, func(st *storage.SurrealDBStorage) {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveFact(storage.ServiceContext(ctx), "", "key", "value"); err != nil {
			t.Fatal(err)
		}
		mustQuery(t, st, "REMOVE INDEX "+migrations.FactIndex+" ON kv_memories; CREATE kv_memories CONTENT object::extend((SELECT * OMIT id FROM ONLY kv_memories LIMIT 1), { content_hash: 'other' }); UPDATE kv_memories SET valid_to = d'2020-01-01T00:00:00Z';", nil)
		for _, want := range []int{repairExitFailed, repairExitFailed, repairExitOK} {
			storage.ClearDegraded()
			if want == repairExitOK {
				mustQuery(t, st, "DELETE kv_memories", nil)
			}
			var out, errOut bytes.Buffer
			if code := reembedStore(ctx, st, &widthEmbedder{width: 384}, nil, reembedOptions{Yes: true}, strings.NewReader(""), &out, &errOut); code != want || strings.Contains(errOut.String(), storage.DegradedFactIndexRepair) != (want != 0) {
				t.Errorf("%d, want %d\n%s\n%s", code, want, &out, &errOut)
			}
		}

		// Another reembed works on the store at the end of this one.
		mustQuery(t, st, "REMOVE INDEX idx_kb_embedding ON knowledge_base", nil)
		var errOut bytes.Buffer
		if code, done := finishSchema(ctx, st, false, &errOut); code != repairExitFailed || done || !strings.Contains(errOut.String(), storage.CodeReembedIncomplete) || !strings.Contains(errOut.String(), "it resumes where it stopped") || strings.Contains(errOut.String(), "vectors are done") {
			t.Errorf("%d %v %s", code, done, &errOut)
		}
	})
}
