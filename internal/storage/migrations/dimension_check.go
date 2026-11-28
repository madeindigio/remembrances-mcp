package migrations

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// VectorColumn is what the store says about one embedding column: the width
// its HNSW index was defined at and the width and optionality of the field
// type. A zero width means the definition is missing.
type VectorColumn struct {
	Table string
	Index string
	// IndexDim is the HNSW DIMENSION of the index, 0 when the index is absent.
	IndexDim int
	// FieldDim is N in the field's array<float, N>, 0 when the field is not
	// defined or carries no fixed width.
	FieldDim int
	// FieldOptional is true when the field type is option<array<float, N>>.
	FieldOptional bool
}

// Defined reports whether the store defines the column at all. A table the
// schema has not reached yet (a fresh store, or one below the version that
// adds it) defines neither the field nor the index.
func (c VectorColumn) Defined() bool {
	return c.IndexDim > 0 || c.FieldDim > 0
}

// RequiredVectorFields lists the tables whose embedding field is required
// (array<float, N>, not option<...>) in the canonical schema. The code tables
// carry an optional embedding because the indexer writes symbols before their
// vectors.
var RequiredVectorFields = map[string]bool{
	"vector_memories": true,
	"knowledge_base":  true,
	"events":          true,
	VectorPiecesTable: true,
}

var (
	hnswDimensionRe = regexp.MustCompile(`(?i)\bHNSW\s+DIMENSION\s+(\d+)\b`)
	// The field type, up to the next clause. 4.x renders option<T> as
	// "none | T".
	fieldTypeRe    = regexp.MustCompile(`(?i)\bTYPE\s+(.+?)(?:\s+(?:FLEXIBLE|DEFAULT|READONLY|ASSERT|VALUE|PERMISSIONS|COMMENT|REFERENCE)\b|\s*;?\s*$)`)
	vectorTypeRe   = regexp.MustCompile(`(?i)\barray\s*<\s*float\s*,\s*(\d+)\s*>`)
	optionalTypeRe = regexp.MustCompile(`(?i)\boption\s*<|\bnone\b`)
)

// ParseHNSWDimension returns the DIMENSION of an HNSW index definition as
// INFO FOR TABLE renders it, for example
//
//	DEFINE INDEX idx_vector_embedding ON vector_memories FIELDS embedding HNSW DIMENSION 768 DIST COSINE TYPE F32 EFC 150 M 12 M0 24 LM 0.40242960438184466f
//
// and false for any other index kind.
func ParseHNSWDimension(def string) (int, bool) {
	m := hnswDimensionRe.FindStringSubmatch(def)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// ParseVectorFieldType returns N and whether the type is optional for a field
// definition such as
//
//	DEFINE FIELD embedding ON vector_memories TYPE array<float, 768> PERMISSIONS FULL
//	DEFINE FIELD embedding ON code_symbols TYPE none | array<float, 768> PERMISSIONS FULL
//
// and false when the field has no fixed-width float array type.
func ParseVectorFieldType(def string) (dim int, optional bool, ok bool) {
	tm := fieldTypeRe.FindStringSubmatch(def)
	if tm == nil {
		return 0, false, false
	}
	m := vectorTypeRe.FindStringSubmatch(tm[1])
	if m == nil {
		return 0, false, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return 0, false, false
	}
	return n, optionalTypeRe.MatchString(tm[1]), true
}

// StoredVectorColumns reads, for every table in VectorIndexes, the width the
// store's HNSW index and embedding field were defined at. It reads
// definitions only, never rows. INFO FOR TABLE returns an object, which
// neither engine path decodes as a row set, so the result is wrapped into a
// one-row array (as tableIndexNames does). INFO FOR TABLE on a table that
// does not exist returns empty maps on 4.x; an error naming a missing table
// is treated the same way.
func StoredVectorColumns(ctx context.Context, exec Executor) ([]VectorColumn, error) {
	out := make([]VectorColumn, 0, len(VectorIndexes))
	for _, vi := range VectorIndexes {
		col := VectorColumn{Table: vi.Table, Index: vi.Index}
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"RETURN [{ idx: (INFO FOR TABLE %s).indexes, fields: (INFO FOR TABLE %s).fields }];",
			vi.Table, vi.Table), nil)
		if err != nil {
			if isMissingTableError(err) {
				out = append(out, col)
				continue
			}
			return nil, fmt.Errorf("read the %s definitions: %w", vi.Table, err)
		}
		for _, row := range rows {
			if idx, ok := row["idx"].(map[string]interface{}); ok {
				if def, ok := idx[vi.Index].(string); ok {
					col.IndexDim, _ = ParseHNSWDimension(def)
				}
			}
			if fields, ok := row["fields"].(map[string]interface{}); ok {
				if def, ok := fields[vi.Field].(string); ok {
					col.FieldDim, col.FieldOptional, _ = ParseVectorFieldType(def)
				}
			}
		}
		out = append(out, col)
	}
	return out, nil
}

// StoredVectorDimensions returns the HNSW DIMENSION per table for the vector
// tables whose index exists. An empty map is a store without vector indexes
// yet (fresh).
func StoredVectorDimensions(ctx context.Context, exec Executor) (map[string]int, error) {
	cols, err := StoredVectorColumns(ctx, exec)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, c := range cols {
		if c.IndexDim > 0 {
			out[c.Table] = c.IndexDim
		}
	}
	return out, nil
}
