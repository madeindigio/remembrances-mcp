package migrations

import (
	"fmt"
	"strings"
	"testing"
)

// TestV18DefinesThePiecesTable checks the v18 DDL against
// docs/adr/multi-piece-embeddings.md.
func TestV18DefinesThePiecesTable(t *testing.T) {
	for _, dim := range []int{384, 768} {
		joined := strings.Join(StatementStrings(MemoryPiecesVersion, dim), "\n")
		if !strings.Contains(joined, "DEFINE TABLE IF NOT EXISTS vector_pieces SCHEMAFULL;") {
			t.Fatal("v18 does not define vector_pieces SCHEMAFULL")
		}
		fields := map[string]string{
			"org_id":      "record<org>",
			"scope":       "record<mem_scope>",
			"created_by":  "option<record<app_user>>",
			"valid_from":  "datetime",
			"valid_to":    "option<datetime>",
			"updated_at":  "datetime",
			"version":     "int",
			"memory":      "record<vector_memories>",
			"piece_index": "int",
			"piece_count": "int",
			"embedding":   fmt.Sprintf("any DEFAULT ALWAYS [] ASSERT type::is_array($value) AND array::len($value) = %d ", dim),
		}
		for f, typ := range fields {
			needle := fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON vector_pieces TYPE %s", f, typ)
			if !strings.Contains(joined, needle) {
				t.Errorf("v18 at %d is missing %q", dim, needle)
			}
		}
		for _, idx := range []string{
			"idx_vpiece_org_scope ON vector_pieces FIELDS org_id, scope;",
			"idx_vpiece_valid ON vector_pieces FIELDS org_id, scope, valid_to;",
			"idx_vpiece_org_version ON vector_pieces FIELDS org_id, version;",
			"idx_vpiece_memory ON vector_pieces FIELDS memory;",
			fmt.Sprintf("idx_vpiece_embedding ON vector_pieces FIELDS embedding HNSW DIMENSION %d", dim),
		} {
			if !strings.Contains(joined, idx) {
				t.Errorf("v18 at %d is missing index %q", dim, idx)
			}
		}
		// Additive only: the events field is optional and nothing is
		// removed or rewritten.
		if !strings.Contains(joined, "DEFINE FIELD OVERWRITE piece_embeddings ON events TYPE any ASSERT $value = NONE OR ") {
			t.Error("v18 does not add the optional events.piece_embeddings")
		}
		for _, bad := range []string{"REMOVE ", "UPDATE ", "DELETE ", "CREATE "} {
			if strings.Contains(joined, bad) {
				t.Errorf("v18 is not DDL only: it contains %q", bad)
			}
		}
	}
}

// TestPiecesTableIsAVectorTableFromV18Only: the dimension check and reembed
// read VectorIndexes, so the pieces table is listed there; v13, which
// rebuilt the indexes that existed then, must not define it.
func TestPiecesTableIsAVectorTableFromV18Only(t *testing.T) {
	found := false
	for _, vi := range VectorIndexes {
		if vi.Table == VectorPiecesTable {
			found = vi.Index == "idx_vpiece_embedding" && vi.Since == MemoryPiecesVersion
		}
	}
	if !found {
		t.Fatal("vector_pieces is not in VectorIndexes as a v18 table")
	}
	if !RequiredVectorFields[VectorPiecesTable] {
		t.Error("vector_pieces.embedding must be a required field")
	}
	if src, ok := reembedSources[VectorPiecesTable]; !ok || src.mode != ReembedModeDerived {
		t.Error("reembed must treat vector_pieces as derived rows")
	}
	for v := 1; v < MemoryPiecesVersion; v++ {
		for _, s := range StatementStrings(v, DefaultEmbeddingDimension) {
			if strings.Contains(s, VectorPiecesTable) || strings.Contains(s, EventPieceField) {
				t.Errorf("v%d mentions a v18 object: %s", v, s)
			}
		}
	}
	for _, table := range MemoryTables {
		if table == VectorPiecesTable {
			t.Error("vector_pieces must not join MemoryTables (v13 history)")
		}
	}
}
