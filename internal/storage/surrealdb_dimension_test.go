package storage

import (
	"errors"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

func col(table string, index, field int, optional bool) migrations.VectorColumn {
	return migrations.VectorColumn{Table: table, IndexDim: index, FieldDim: field, FieldOptional: optional}
}

func TestCheckVectorColumns(t *testing.T) {
	healthy768 := []migrations.VectorColumn{
		col("vector_memories", 768, 768, false), col("knowledge_base", 768, 768, false), col("events", 768, 768, false),
		col("code_symbols", 768, 768, true), col("code_chunks", 768, 768, true),
	}
	for _, tc := range []struct {
		name     string
		cols     []migrations.VectorColumn
		dim      int
		complete bool
		code     string // "" = accepted
	}{
		{"fresh store", []migrations.VectorColumn{{Table: "vector_memories"}, {Table: "events"}}, 384, true, ""},
		{"same width", healthy768, 768, true, ""},
		{"other width", healthy768, 384, true, CodeEmbeddingDimensionMismatch},
		{"mixed widths", []migrations.VectorColumn{col("vector_memories", 384, 384, false), col("events", 768, 768, false)}, 384, true, CodeEmbeddingDimensionMismatch},
		{"index missing after a reembed stopped", []migrations.VectorColumn{col("vector_memories", 0, 384, true), col("events", 384, 384, false)}, 384, true, CodeReembedIncomplete},
		{"required field left optional", []migrations.VectorColumn{col("vector_memories", 384, 384, true)}, 384, true, CodeReembedIncomplete},
		{"no width while a reembed runs", []migrations.VectorColumn{{Table: "events", FieldDefined: true}, col("vector_memories", 384, 384, false)}, 384, true, CodeReembedIncomplete},
		{"index missing below the target version is a migration to run", []migrations.VectorColumn{col("vector_memories", 768, 768, false), col("events", 0, 768, false)}, 768, false, ""},
		{"partly migrated store at another width", []migrations.VectorColumn{col("vector_memories", 768, 768, false)}, 384, false, CodeEmbeddingDimensionMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkVectorColumns(tc.cols, tc.dim, tc.complete)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("want accepted, got %v", err)
				}
				return
			}
			var de *EmbeddingDimensionError
			if !errors.As(err, &de) || de.Code != tc.code || !errors.Is(err, ErrEmbeddingDimensionMismatch) {
				t.Fatalf("want %s, got %v", tc.code, err)
			}
			if !strings.Contains(err.Error(), "remembrances-mcp reembed") {
				t.Errorf("the error must name the way out: %v", err)
			}
		})
	}
}

func TestNormalizeEmbeddingCountsWidthMismatches(t *testing.T) {
	prev := EmbeddingDimension()
	SetEmbeddingDimension(4)
	t.Cleanup(func() { SetEmbeddingDimension(prev) })

	before := EmbeddingWidthMismatches()
	if got := normalizeEmbedding([]float32{1, 2, 3, 4}); len(got) != 4 {
		t.Fatalf("len %d", len(got))
	}
	if EmbeddingWidthMismatches() != before {
		t.Error("a vector at the configured width is not a mismatch")
	}
	if got := normalizeEmbedding(nil); len(got) != 4 || EmbeddingWidthMismatches() != before {
		t.Error("an empty vector is not a mismatch")
	}
	padded := normalizeEmbedding([]float32{1, 2})
	truncated := normalizeEmbedding([]float32{1, 2, 3, 4, 5, 6})
	if len(padded) != 4 || padded[3] != 0 || len(truncated) != 4 || truncated[3] != 4 {
		t.Errorf("padding or truncation changed: %v %v", padded, truncated)
	}
	if got := EmbeddingWidthMismatches() - before; got != 2 {
		t.Errorf("counted %d mismatches, want 2", got)
	}
}

// TestMismatchRefusalNamesBothWaysOut: the refusal of a store built at one
// width offers reembed and, for one stored width, keeping that width with
// GOMEM_EMBEDDING_DIMENSION. It carries numbers and a fixed code only.
func TestMismatchRefusalNamesBothWaysOut(t *testing.T) {
	msg := (&EmbeddingDimensionError{Code: CodeEmbeddingDimensionMismatch, Configured: 1536, Stored: []int{768}}).Error()
	for _, want := range []string{CodeEmbeddingDimensionMismatch, "remembrances-mcp reembed", "GOMEM_EMBEDDING_DIMENSION=768", "1536"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q lacks %q", msg, want)
		}
	}
	mixed := (&EmbeddingDimensionError{Code: CodeEmbeddingDimensionMismatch, Configured: 384, Stored: []int{384, 768}}).Error()
	if strings.Contains(mixed, "GOMEM_EMBEDDING_DIMENSION") {
		t.Errorf("a store with mixed widths has no single width to keep: %q", mixed)
	}
}
