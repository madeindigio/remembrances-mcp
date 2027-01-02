package migrations

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// Definitions as INFO FOR TABLE renders them on embedded SurrealDB 4.0.1.
const (
	realHNSWDef        = "DEFINE INDEX idx_vector_embedding ON vector_memories FIELDS embedding HNSW DIMENSION 768 DIST COSINE TYPE F32 EFC 150 M 12 M0 24 LM 0.40242960438184466f"
	realCodeHNSWDef    = "DEFINE INDEX idx_code_chunk_embedding ON code_chunks FIELDS embedding HNSW DIMENSION 384 DIST COSINE TYPE F32 EFC 150 M 12 M0 24 LM 0.40242960438184466f"
	realUniqueDef      = "DEFINE INDEX idx_vector_hash ON vector_memories FIELDS org_id, scope, content_hash, valid_to UNIQUE"
	realFieldDef       = "DEFINE FIELD embedding ON vector_memories TYPE array<float, 768> PERMISSIONS FULL"
	realOptionFieldDef = "DEFINE FIELD embedding ON code_symbols TYPE none | array<float, 768> PERMISSIONS FULL"
	realElementDef     = "DEFINE FIELD embedding.* ON code_symbols TYPE float PERMISSIONS FULL"
)

func TestParseHNSWDimensionOnRealDefinitions(t *testing.T) {
	for _, tc := range []struct {
		def  string
		want int
		ok   bool
	}{
		{realHNSWDef, 768, true},
		{realCodeHNSWDef, 384, true},
		{realUniqueDef, 0, false},
		{"DEFINE INDEX x ON t FIELDS a FULLTEXT ANALYZER an BM25", 0, false},
		{"", 0, false},
	} {
		got, ok := ParseHNSWDimension(tc.def)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseHNSWDimension(%q) = %d, %v; want %d, %v", tc.def, got, ok, tc.want, tc.ok)
		}
	}
	// What hnswIndex renders parses back to the same width.
	if got, ok := ParseHNSWDimension(hnswIndex("i", "t", "embedding", 1024, true)); !ok || got != 1024 {
		t.Errorf("hnswIndex round trip: %d, %v", got, ok)
	}
}

func TestParseVectorFieldTypeOnRealDefinitions(t *testing.T) {
	for _, tc := range []struct {
		def      string
		dim      int
		optional bool
		ok       bool
	}{
		{realFieldDef, 768, false, true},
		{realOptionFieldDef, 768, true, true},
		{"DEFINE FIELD embedding ON t TYPE option<array<float, 384>>;", 384, true, true},
		{"DEFINE FIELD embedding ON t TYPE array<float, 384> | none PERMISSIONS FULL", 384, true, true},
		{realElementDef, 0, false, false},
		{"DEFINE FIELD content ON t TYPE string PERMISSIONS FULL", 0, false, false},
	} {
		dim, optional, ok := ParseVectorFieldType(tc.def)
		if dim != tc.dim || optional != tc.optional || ok != tc.ok {
			t.Errorf("ParseVectorFieldType(%q) = %d, %v, %v; want %d, %v, %v", tc.def, dim, optional, ok, tc.dim, tc.optional, tc.ok)
		}
	}
}

// infoExec answers the INFO FOR TABLE wrapper StoredVectorColumns sends.
type infoExec struct {
	tables map[string]map[string]interface{}
	err    error
}

func (e infoExec) Query(_ context.Context, q string, _ map[string]interface{}) ([]map[string]interface{}, error) {
	if e.err != nil {
		return nil, e.err
	}
	for name, row := range e.tables {
		if strings.Contains(q, "INFO FOR TABLE "+name+")") {
			return []map[string]interface{}{row}, nil
		}
	}
	return []map[string]interface{}{{"idx": map[string]interface{}{}, "fields": map[string]interface{}{}}}, nil
}

func TestStoredVectorColumnsReadsIndexAndFieldWidths(t *testing.T) {
	exec := infoExec{tables: map[string]map[string]interface{}{
		"vector_memories": {
			"idx":    map[string]interface{}{"idx_vector_embedding": realHNSWDef, "idx_vector_hash": realUniqueDef},
			"fields": map[string]interface{}{"embedding": realFieldDef},
		},
		"code_symbols": {
			"idx":    map[string]interface{}{},
			"fields": map[string]interface{}{"embedding": realOptionFieldDef, "embedding.*": realElementDef},
		},
	}}
	cols, err := StoredVectorColumns(context.Background(), exec)
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != len(VectorIndexes) {
		t.Fatalf("%d columns, want %d", len(cols), len(VectorIndexes))
	}
	byTable := map[string]VectorColumn{}
	for _, c := range cols {
		byTable[c.Table] = c
	}
	if c := byTable["vector_memories"]; c.IndexDim != 768 || c.FieldDim != 768 || c.FieldOptional {
		t.Errorf("vector_memories: %+v", c)
	}
	if c := byTable["code_symbols"]; c.IndexDim != 0 || c.FieldDim != 768 || !c.FieldOptional || !c.Defined() {
		t.Errorf("code_symbols: %+v", c)
	}
	if c := byTable["events"]; c.Defined() {
		t.Errorf("events is not defined in this store: %+v", c)
	}
	dims, err := StoredVectorDimensions(context.Background(), exec)
	if err != nil || len(dims) != 1 || dims["vector_memories"] != 768 {
		t.Errorf("StoredVectorDimensions = %v, %v", dims, err)
	}
}

func TestStoredVectorColumnsTreatsAMissingTableAsFresh(t *testing.T) {
	cols, err := StoredVectorColumns(context.Background(), infoExec{err: errors.New("The table 'vector_memories' does not exist")})
	if err != nil {
		t.Fatalf("a missing table is a fresh store, got %v", err)
	}
	for _, c := range cols {
		if c.Defined() {
			t.Errorf("%+v", c)
		}
	}
	if _, err := StoredVectorColumns(context.Background(), infoExec{err: errors.New("connection reset")}); err == nil {
		t.Error("any other error must be returned")
	}
}

// rowsExec answers "SELECT id ... LIMIT 1" with one row.
type rowsExec struct{ rows bool }

func (e rowsExec) Query(_ context.Context, _ string, _ map[string]interface{}) ([]map[string]interface{}, error) {
	if e.rows {
		return []map[string]interface{}{{"id": "t:1"}}, nil
	}
	return nil, nil
}

func TestReembedFieldStatementAddsMigrateRowsOnlyWhereNeeded(t *testing.T) {
	ctx := context.Background()
	plain := reembedFieldStatement(ctx, rowsExec{rows: true}, 3, "vector_memories", "embedding", 4, true, "relax")
	if plain != vectorField("embedding", "vector_memories", 4, true) {
		t.Errorf("level 3 must keep the plain statement: %s", plain)
	}
	empty := reembedFieldStatement(ctx, rowsExec{rows: false}, 4, "vector_memories", "embedding", 4, true, "relax")
	if strings.Contains(empty, "MIGRATE") {
		t.Errorf("an empty table needs no clause: %s", empty)
	}
	relax := reembedFieldStatement(ctx, rowsExec{rows: true}, 4, "vector_memories", "embedding", 4, true, "relax")
	if !regexp.MustCompile(`MIGRATE EXISTING ROWS AS reembed_vector_memories_embedding_4_relax_\d+ USING \$value FALLBACK NONE;$`).MatchString(relax) {
		t.Errorf("relax: %s", relax)
	}
	require := reembedFieldStatement(ctx, rowsExec{rows: true}, 4, "vector_memories", "embedding", 4, false, "require")
	if !regexp.MustCompile(`MIGRATE EXISTING ROWS AS reembed_vector_memories_embedding_4_require_\d+ USING \$value FALLBACK \[0\.0f,0\.0f,0\.0f,0\.0f\];$`).MatchString(require) {
		t.Errorf("require: %s", require)
	}
	if again := reembedFieldStatement(ctx, rowsExec{rows: true}, 4, "vector_memories", "embedding", 4, false, "require"); again == require {
		t.Error("the engine ignores a name it has already run, so each call needs its own")
	}
}
