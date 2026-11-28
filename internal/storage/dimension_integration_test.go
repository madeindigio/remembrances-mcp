//go:build integration

package storage

import (
	"bytes"
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// withDimension sets the process-wide embedding width for one test and
// restores it afterwards, so the rest of the package keeps the default.
func withDimension(t *testing.T, dim int) {
	t.Helper()
	prev := EmbeddingDimension()
	SetEmbeddingDimension(dim)
	t.Cleanup(func() { SetEmbeddingDimension(prev) })
}

// bagVec is a deterministic "bag of words" embedding: every word hashes into
// a bucket, and the vector is L2-normalised. Texts sharing words are close.
func bagVec(text string, dim int) []float32 {
	out := make([]float32, dim)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		out[int(h.Sum32())%dim]++
	}
	var n float64
	for _, x := range out {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		out[0] = 1
		return out
	}
	n = math.Sqrt(n)
	for i := range out {
		out[i] = float32(float64(out[i]) / n)
	}
	return out
}

func bagEmbed(dim int) migrations.ReembedFunc {
	return func(_ context.Context, _ string, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i, t := range texts {
			out[i] = bagVec(t, dim)
		}
		return out, nil
	}
}

// TestInitializeSchemaRefusesAStoreBuiltAtAnotherWidth: a store built at 768
// opened by a 384 process is refused before anything is written, with the
// two widths and the way out.
func TestInitializeSchemaRefusesAStoreBuiltAtAnotherWidth(t *testing.T) {
	ctx := context.Background()
	withDimension(t, 768)
	st := newIntegrationStorage(t)
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("init at 768: %v", err)
	}
	if got, err := st.StoredEmbeddingDimension(ctx); err != nil || got != 768 {
		t.Fatalf("stored width = %d, %v; want 768", got, err)
	}

	SetEmbeddingDimension(384)
	err := st.InitializeSchema(ctx)
	if !errors.Is(err, ErrEmbeddingDimensionMismatch) {
		t.Fatalf("init at 384 over a 768 store: want ErrEmbeddingDimensionMismatch, got %v", err)
	}
	var de *EmbeddingDimensionError
	if !errors.As(err, &de) || de.Configured != 384 || len(de.Stored) != 1 || de.Stored[0] != 768 {
		t.Fatalf("error carries the wrong widths: %#v", err)
	}
	for _, want := range []string{CodeEmbeddingDimensionMismatch, "384", "768", "remembrances-mcp reembed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	// Nothing was rewritten: the indexes are still at 768.
	if got, _ := st.StoredEmbeddingDimension(ctx); got != 768 {
		t.Fatalf("the refused start changed the store's width to %d", got)
	}
}

// TestFreshStoreAtANonDefaultWidthInitializesAndSearches: a new store at 384
// gets 384-wide indexes and field types, and writes and searches at 384
// without any padding.
func TestFreshStoreAtANonDefaultWidthInitializesAndSearches(t *testing.T) {
	ctx := context.Background()
	withDimension(t, 384)
	before := EmbeddingWidthMismatches()
	tn := newTenants(t)

	cols, err := tn.st.VectorColumns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.IndexDim != 384 || c.FieldDim != 384 {
			t.Errorf("%s: index %d, field %d; want 384", c.Table, c.IndexDim, c.FieldDim)
		}
	}
	alice := as(tn.alice)
	for _, c := range []string{"the cat sat on the mat", "rust ownership and borrowing", "postgres vacuum tuning"} {
		if err := tn.st.IndexVector(alice, "", c, bagVec(c, 384), nil); err != nil {
			t.Fatalf("IndexVector: %v", err)
		}
	}
	hits, err := tn.st.SearchSimilar(alice, "", bagVec("rust borrowing", 384), 3)
	if err != nil {
		t.Fatalf("SearchSimilar: %v", err)
	}
	if len(hits) == 0 || hits[0].Content != "rust ownership and borrowing" {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	if got := EmbeddingWidthMismatches() - before; got != 0 {
		t.Errorf("%d vectors were padded or truncated at the configured width", got)
	}
	if err := tn.st.InitializeSchema(ctx); err != nil {
		t.Fatalf("a second start at the same width: %v", err)
	}
}

// TestReembedBringsAStoreToANewWidthAndResumes: a 768 store with memories,
// an event and a knowledge base chunk is re-embedded at 384. A run that
// fails part way leaves a store startup refuses, and a second run finishes
// it; every row is then searchable at 384 and a third run has nothing to do.
// What reembed logs carries table names and counts only.
func TestReembedBringsAStoreToANewWidthAndResumes(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	withDimension(t, 768)
	tn := newTenants(t)
	alice := as(tn.alice)
	contents := []string{
		"zebra secret alpha note", "quokka secret bravo note", "narwhal secret charlie note",
		"axolotl secret delta note", "pangolin secret echo note",
	}
	for _, c := range contents {
		if err := tn.st.IndexVector(alice, "", c, bagVec(c, 768), nil); err != nil {
			t.Fatalf("IndexVector: %v", err)
		}
	}
	if _, _, err := tn.st.SaveEvent(alice, "", "standup", "okapi secret event text", bagVec("okapi secret event text", 768), nil); err != nil {
		t.Fatalf("SaveEvent: %v", err)
	}
	if err := tn.st.SaveDocument(alice, "secret-doc.md", "tapir secret document text", bagVec("tapir secret document text", 768), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	// Code: a file, a symbol with a vector. Code vectors are cleared and the
	// file is marked changed so the indexer rebuilds them.
	if err := tn.st.CreateCodeProject(alice, codeProjectFixture()); err != nil {
		t.Fatalf("CreateCodeProject: %v", err)
	}
	if err := tn.st.SaveCodeFile(alice, &treesitter.CodeFile{ProjectID: "proj", FilePath: "main.go",
		Language: treesitter.Language("go"), FileHash: "abc123"}); err != nil {
		t.Fatalf("SaveCodeFile: %v", err)
	}
	if err := tn.st.SaveCodeSymbol(alice, &treesitter.CodeSymbol{ProjectID: "proj", FilePath: "main.go",
		Language: treesitter.Language("go"), SymbolType: treesitter.SymbolType("function"), Name: "Run", NamePath: "Run",
		StartLine: 1, EndLine: 2, SourceCode: "func Run() {}", Embedding: bagVec("func run", 768)}); err != nil {
		t.Fatalf("SaveCodeSymbol: %v", err)
	}
	logs.Reset()

	SetEmbeddingDimension(384)
	plan, err := tn.st.PlanReembed(ctx, 384, 0)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !plan.Pending() {
		t.Fatal("a 768 store must have work at 384")
	}
	for _, tp := range plan.Tables {
		if tp.Table == "vector_memories" && tp.Pending != len(contents) {
			t.Errorf("vector_memories pending = %d, want %d", tp.Pending, len(contents))
		}
	}

	// First run: the embedder fails on the second batch.
	calls := 0
	failing := func(ctx context.Context, table string, texts []string) ([][]float32, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("embedder down")
		}
		return bagEmbed(384)(ctx, table, texts)
	}
	_, err = tn.st.Reembed(ctx, migrations.ReembedOptions{Dimension: 384, BatchSize: 2, Embed: failing})
	if !errors.Is(err, migrations.ErrReembedEmbedFailed) {
		t.Fatalf("first run: want ErrReembedEmbedFailed, got %v", err)
	}
	if err := tn.st.InitializeSchema(ctx); !errors.Is(err, ErrEmbeddingDimensionMismatch) {
		t.Fatalf("startup over an interrupted reembed must be refused, got %v", err)
	}
	mid, err := tn.st.PlanReembed(ctx, 384, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range mid.Tables {
		if tp.Table == "vector_memories" && tp.Pending != len(contents)-2 {
			t.Errorf("after the interrupted run vector_memories pending = %d, want %d (the first batch is kept)", tp.Pending, len(contents)-2)
		}
	}

	// Second run finishes.
	report, err := tn.st.Reembed(ctx, migrations.ReembedOptions{Dimension: 384, BatchSize: 2, Embed: bagEmbed(384)})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got := report.Reembedded["vector_memories"]; got != len(contents)-2 {
		t.Errorf("second run re-embedded %d memories, want %d", got, len(contents)-2)
	}
	if report.Reembedded["events"] != 1 || report.Reembedded["knowledge_base"] != 1 {
		t.Errorf("events and knowledge base: %+v", report.Reembedded)
	}
	if report.Cleared["code_symbols"] != 1 || report.CodeFilesReset != 1 {
		t.Errorf("code: cleared %+v, files reset %d; want 1 and 1", report.Cleared, report.CodeFilesReset)
	}
	file, err := tn.st.GetCodeFile(alice, "proj", "main.go")
	if err != nil || file == nil || file.FileHash != "" {
		t.Errorf("the code file must be marked for re-indexing: %+v, %v", file, err)
	}
	if err := tn.st.CheckEmbeddingDimension(ctx); err != nil {
		t.Fatalf("after reembed: %v", err)
	}
	if err := tn.st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup at 384 after reembed: %v", err)
	}

	before := EmbeddingWidthMismatches()
	for _, c := range contents {
		hits, err := tn.st.SearchSimilar(alice, "", bagVec(c, 384), 1)
		if err != nil {
			t.Fatalf("SearchSimilar: %v", err)
		}
		if len(hits) != 1 || hits[0].Content != c {
			t.Errorf("search for %q: %+v", c, hits)
		}
	}
	docs, err := tn.st.SearchDocuments(alice, bagVec("tapir document", 384), 1)
	if err != nil || len(docs) != 1 {
		t.Errorf("SearchDocuments: %+v, %v", docs, err)
	}
	events, err := tn.st.SearchEvents(alice, EventSearchParams{Embedding: bagVec("okapi event", 384), Limit: 1})
	if err != nil || len(events) != 1 {
		t.Errorf("SearchEvents: %+v, %v", events, err)
	}
	if got := EmbeddingWidthMismatches() - before; got != 0 {
		t.Errorf("%d vectors were padded or truncated after reembed", got)
	}

	// Third run: nothing to do.
	again, err := tn.st.PlanReembed(ctx, 384, 0)
	if err != nil {
		t.Fatal(err)
	}
	if again.Pending() {
		t.Errorf("a finished store still has work: %+v", again.Tables)
	}

	out := logs.String()
	if !strings.Contains(out, "reembed: table done") {
		t.Fatalf("reembed did not log; the hygiene check would be vacuous:\n%s", out)
	}
	for _, secret := range []string{"secret", "zebra", "okapi", "tapir", "secret-doc", "vector_memories:", "events:", "knowledge_base:", "code_symbols:", "code_files:", "main.go", "abc123", "org:", "mem_scope:", "app_user:"} {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, secret) {
				t.Errorf("a reembed log line names %q: %s", secret, line)
			}
		}
	}
}
