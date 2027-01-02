package migrations

import (
	"context"
	"fmt"
	"strings"
)

// Vector columns.
//
// A column of type array<float, N> makes the engine define a field for its
// elements too, and then every UPDATE of a row, whatever it changes, goes
// through all of them. For piece_embeddings the time grows faster than the
// size: 50 pieces took 10 s, and 100 did not fit in the 30 s of a remote call.
//
// So the type is any, which defines no other field, and an ASSERT does what the
// type did. It has no closure, because the engine refuses one unless a root user
// defined the field (v19). The one difference is that an integer or a decimal
// stays what it is where it was made a float (storage.ToFloat64 reads both).

// vectorField renders an embedding field: exactly dim numbers, or NONE when it
// is optional. The engine skips the ASSERT of a missing value, so a required
// field gets an empty array then, which is refused.
func vectorField(field, table string, dim int, optional bool) string {
	check := fmt.Sprintf("type::is_array($value) AND array::len($value) = %d AND vector::magnitude($value) != NONE", dim)
	if optional {
		check = "ASSERT $value = NONE OR (" + check + ")"
	} else {
		check = "DEFAULT ALWAYS [] ASSERT " + check
	}
	return fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON %s TYPE any %s;", field, table, check)
}

// relaxedVectorField renders the field while reembed changes the width of the
// rows, when they have the old one, the new one or none.
func relaxedVectorField(field, table string) string {
	return fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON %s TYPE any;", field, table)
}

// eventPieceField renders events.piece_embeddings: arrays of numbers, or NONE.
// The width is not checked: storage pads every piece to the configured one, and
// reembed rebuilds the pieces with the rows.
func eventPieceField() string {
	return "DEFINE FIELD OVERWRITE " + EventPieceField + " ON events TYPE any ASSERT $value = NONE OR " +
		"(type::is_array($value) AND $value[WHERE !type::is_array($this)] = [] AND vector::magnitude(array::flatten($value)) != NONE);"
}

// RedefineTypedVectorColumns gives the typed ones of cols the form of
// vectorField, at the width they have. No release migrates to them any more,
// but a reembed by one from before v20 leaves them in a newer store. It is DDL
// only, as vectorFieldStatements. It returns the tables where it failed, and not
// the error, which can quote a row.
func RedefineTypedVectorColumns(ctx context.Context, exec Executor, cols []VectorColumn) (failed []string) {
	for _, c := range cols {
		if !c.Typed {
			continue
		}
		field := vectorIndexFor(c.Table).Field
		if _, err := exec.Query(ctx, vectorField(field, c.Table, c.FieldDim, !RequiredVectorFields[c.Table]), nil); err != nil {
			failed = append(failed, c.Table)
		}
	}
	return failed
}

// vectorFieldStatements defines every vector column again, for a store that has
// the typed ones. It is DDL only: rows and indexes stay as they are.
func vectorFieldStatements(dim int) []SchemaElement {
	var out []SchemaElement
	add := func(table string, statements ...string) {
		for _, s := range statements {
			out = append(out, SchemaElement{Type: "field", Statement: s, OnTable: table})
		}
	}
	// The engine removes the fields of the elements with the type. The removal
	// is for one that does not.
	remove := func(field, table string) string {
		return fmt.Sprintf("REMOVE FIELD IF EXISTS %s ON %s;", field, table)
	}
	for _, v := range VectorIndexes {
		add(v.Table, vectorField(v.Field, v.Table, dim, !RequiredVectorFields[v.Table]), remove(v.Field+".*", v.Table))
	}
	add("events", eventPieceField(), remove(EventPieceField+strings.Repeat(".*", 2), "events"), remove(EventPieceField+".*", "events"))
	return out
}
