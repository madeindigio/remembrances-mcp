//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// typedVectorFields defines the vector columns as v1 to v19 did. The tables
// must be empty.
func typedVectorFields(t *testing.T, st *SurrealDBStorage) {
	t.Helper()
	for _, v := range migrations.VectorIndexes {
		typ := fmt.Sprintf("array<float, %d>", EmbeddingDimension())
		if !migrations.RequiredVectorFields[v.Table] {
			typ = "option<" + typ + ">"
		}
		raw(t, st, fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON %s TYPE %s", v.Field, v.Table, typ))
	}
	raw(t, st, "DEFINE FIELD OVERWRITE piece_embeddings ON events TYPE option<array<array<float>>>")
	raw(t, st, "UPSERT schema_version:current SET version = 19")
}

// noisyVec is a vector without round numbers, like those of a model.
func noisyVec(r *rand.Rand) []float32 {
	out := make([]float32, EmbeddingDimension())
	for i := range out {
		out[i] = float32(r.NormFloat64())
	}
	return out
}

// fillVectors writes rows with a vector in every table that has them.
func fillVectors(t *testing.T, st *SurrealDBStorage, ctx context.Context, r *rand.Rand, n int) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.CreateCodeProject(ctx, codeProjectFixture()))
	for i := range n {
		pieces := [][]float32{noisyVec(r), noisyVec(r), noisyVec(r)}
		name := fmt.Sprint("row ", i)
		must(st.IndexVectorPieces(ctx, "", name, noisyVec(r), pieces, nil))
		must(st.SaveDocument(ctx, name, name, noisyVec(r), nil))
		_, _, err := st.SaveEventPieces(ctx, "", "s", name, noisyVec(r), pieces, nil)
		must(err)
		symbol := &treesitter.CodeSymbol{ProjectID: "proj", FilePath: "main.go", Language: "go", SymbolType: "function",
			Name: name, NamePath: name, StartLine: i, EndLine: i, SourceCode: name, Embedding: noisyVec(r)}
		must(st.SaveCodeSymbol(ctx, symbol))
		must(st.SaveCodeChunk(ctx, &CodeChunk{SymbolID: name, ProjectID: "proj", FilePath: "main.go", ChunkCount: 1, Content: name,
			SymbolName: name, SymbolType: "function", Language: "go", Embedding: noisyVec(r)}))
	}
}

// definitions renders the fields and indexes of the vector tables.
func definitions(t *testing.T, st *SurrealDBStorage) (fields, indexes map[string]interface{}) {
	t.Helper()
	fields, indexes = map[string]interface{}{}, map[string]interface{}{}
	for _, v := range migrations.VectorIndexes {
		info := raw(t, st, "RETURN [(INFO FOR TABLE "+v.Table+")]")[0]
		for name, def := range getMap(info, "fields") {
			fields[v.Table+"."+name] = def
		}
		for name, def := range getMap(info, "indexes") {
			indexes[v.Table+"."+name] = def
		}
	}
	return fields, indexes
}

// What a vector column took and refused with the types, it takes and refuses
// without them.
func TestVectorColumnsRefuseTheSame(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	typedVectorFields(t, st)
	r := rand.New(rand.NewSource(1))
	fillVectors(t, st, ctx, r, 1)
	good := make([]interface{}, EmbeddingDimension())
	for i, x := range noisyVec(r) {
		good[i] = float64(x)
	}
	with := func(x interface{}) []interface{} {
		out := append([]interface{}(nil), good...)
		out[7] = x
		return out
	}
	integers := make([]interface{}, len(good))
	for i := range integers {
		integers[i] = i % 3
	}
	values := map[string]interface{}{
		"good": good, "integers": integers, "one integer": with(2), "short": good[1:], "long": append(with(1.5), 1.5), "empty": []interface{}{},
		"text inside": with("x"), "number as text": with("1.5"), "null inside": with(nil), "bool inside": with(true), "array inside": with([]interface{}{1.5}),
		"object inside": with(map[string]interface{}{"a": 1}), "text": "abc", "number": 5, "null": nil, "object": map[string]interface{}{"a": 1},
	}
	pieces := map[string]interface{}{
		"good": []interface{}{good, good}, "integers": []interface{}{integers}, "no pieces": []interface{}{}, "numbers": []interface{}{1.5, 2.5}, "one vector": good,
		"text inside": []interface{}{good, with("x")}, "null inside": []interface{}{with(nil)}, "null piece": []interface{}{nil}, "array inside": []interface{}{with([]interface{}{1.5})},
		"text": "abc", "texts": []interface{}{"abc"}, "null": nil, "object": map[string]interface{}{"a": 1},
		"vector and number": []interface{}{good, 1.5}, "vector and null": []interface{}{good, nil}, "null and vector": []interface{}{nil, good},
	}
	try := func() map[string]bool {
		out := map[string]bool{}
		column := func(table, field string, values map[string]interface{}) {
			for name, value := range values {
				_, err := st.query(ctx, fmt.Sprintf("UPDATE %s SET %s = $v RETURN NONE", table, field), map[string]interface{}{"v": value})
				out[table+"."+field+" "+name] = err == nil
			}
			_, err := st.query(ctx, fmt.Sprintf("UPDATE %s SET %s = NONE RETURN NONE", table, field), nil)
			out[table+"."+field+" none"] = err == nil
			_, err = st.query(ctx, fmt.Sprintf("UPDATE %s UNSET %s RETURN NONE", table, field), nil)
			out[table+"."+field+" left out"] = err == nil
		}
		for _, v := range migrations.VectorIndexes {
			column(v.Table, v.Field, values)
		}
		column("events", "piece_embeddings", pieces)
		return out
	}
	before := try()
	if !before["events.embedding good"] || before["events.embedding short"] || before["events.embedding none"] || !before["code_symbols.embedding none"] || before["events.piece_embeddings numbers"] {
		t.Fatalf("fixture: %v", before)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	after := try()
	for name, ok := range before {
		if after[name] != ok {
			t.Errorf("%s: accepted %v, and %v with the types", name, after[name], ok)
		}
	}
	t.Logf("%d values", len(before))
}

// A store with rows gets the new columns without touching rows or indexes, and
// searches find the same.
func TestVectorColumnsOfAStoreWithRows(t *testing.T) {
	for _, level := range []int{4, 3} {
		t.Run(fmt.Sprint("compatibility ", level), func(t *testing.T) {
			tn := newTenantsAt(t, level)
			ctx, st := as(tn.alice), tn.st
			typedVectorFields(t, st)
			r := rand.New(rand.NewSource(1))
			fillVectors(t, st, ctx, r, 30)
			queries := [][]float32{noisyVec(r), noisyVec(r), noisyVec(r)}
			rows := func() string {
				var out []string
				for _, v := range migrations.VectorIndexes {
					for _, row := range raw(t, st, "SELECT * FROM "+v.Table+" ORDER BY id") {
						for _, x := range row[v.Field].([]interface{}) {
							if _, ok := x.(float64); !ok {
								t.Fatalf("%s: read as %T", v.Table, x)
							}
						}
						out = append(out, fmt.Sprint(row))
					}
				}
				return strings.Join(out, "\n")
			}
			search := func() []string {
				var out []string
				for _, q := range queries {
					vectors, err := st.SearchSimilar(ctx, "", q, 10)
					if err != nil {
						t.Fatal(err)
					}
					for _, v := range vectors {
						out = append(out, fmt.Sprintf("vector %s %v", v.Content, v.Similarity))
					}
					documents, err := st.SearchDocuments(ctx, q, 10)
					if err != nil {
						t.Fatal(err)
					}
					for _, d := range documents {
						out = append(out, fmt.Sprintf("document %s %v", d.Document.Content, d.Similarity))
					}
					events, err := st.SearchEvents(ctx, EventSearchParams{Embedding: q, Limit: 10})
					if err != nil {
						t.Fatal(err)
					}
					for _, e := range events {
						out = append(out, fmt.Sprintf("event %s %v", e.Event.Content, e.Relevance))
					}
					for _, v := range migrations.VectorIndexes {
						for _, knn := range []string{"<|10,COSINE|>", fmt.Sprintf("<|10,%d|>", knnEF)} {
							result, err := st.query(ctx, fmt.Sprintf("SELECT id, vector::similarity::cosine(%s, $q) AS s FROM %s WHERE %s %s $q ORDER BY s DESC, id", v.Field, v.Table, v.Field, knn), map[string]interface{}{"q": normalizeEmbedding(q)})
							if err != nil || len((*result)[0].Result) != 10 {
								t.Fatalf("%s %s: %v", v.Table, knn, err)
							}
							out = append(out, fmt.Sprint(v.Table, knn, (*result)[0].Result))
						}
					}
				}
				return out
			}
			rowsBefore, searchBefore := rows(), search()
			fieldsBefore, indexesBefore := definitions(t, st)
			if err := st.InitializeSchema(ctx); err != nil {
				t.Fatal(err)
			}
			fields, indexes := definitions(t, st)
			if !reflect.DeepEqual(indexes, indexesBefore) {
				t.Errorf("the indexes changed:\n%v\n%v", indexesBefore, indexes)
			}
			var changed []string
			for name := range fieldsBefore {
				if fields[name] != fieldsBefore[name] {
					changed = append(changed, name)
				}
			}
			for name := range fields {
				if strings.Contains(name, "embedding") && strings.Contains(name, "*") {
					t.Errorf("%s is still defined", name)
				}
			}
			sort.Strings(changed)
			t.Logf("changed: %v", changed)
			if rows() != rowsBefore {
				t.Error("the rows changed")
			}
			if got := search(); !reflect.DeepEqual(got, searchBefore) {
				t.Errorf("other results:\n%v\n%v", searchBefore, got)
			}
			// The same once the rows were written again.
			for _, v := range migrations.VectorIndexes {
				raw(t, st, fmt.Sprintf("UPDATE %s SET %s = %s.map(|$x| $x) RETURN NONE", v.Table, v.Field, v.Field))
			}
			if got := search(); !reflect.DeepEqual(got, searchBefore) {
				t.Errorf("other results after an update:\n%v\n%v", searchBefore, got)
			}
			if err := st.CheckEmbeddingDimension(ctx); err != nil {
				t.Error(err)
			}
			if plan, err := st.PlanReembed(ctx, EmbeddingDimension(), 0); err != nil || plan.Pending() {
				t.Errorf("there is nothing to reembed: %+v %v", plan, err)
			}
		})
	}
}

// 100 pieces did not fit in the time of a remote call.
func TestEventWithManyPiecesCanBeDeleted(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	r := rand.New(rand.NewSource(1))
	pieces := make([][]float32, 100)
	for i := range pieces {
		pieces[i] = noisyVec(r)
	}
	id, _, err := st.SaveEventPieces(ctx, "", "s", "long", noisyVec(r), pieces, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := st.DeleteEvent(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %v", took)
	}
	if rows := raw(t, st, "SELECT id FROM events WHERE valid_to = NONE"); len(rows) != 0 {
		t.Errorf("%v", rows)
	}
}

// A user of the database, without rights on the server, defines the schema and
// writes the columns.
func TestVectorColumnsWithoutARootUser(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	if st.useEmbedded {
		t.Skip("the embedded engine has no users, and none of its statements runs as root")
	}
	raw(t, st, "DEFINE USER plain ON DATABASE PASSWORD 'plain' ROLES OWNER")
	if _, err := st.db.SignIn(ctx, map[string]interface{}{"NS": st.config.Namespace, "DB": st.config.Database, "user": "plain", "pass": "plain"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.query(ctx, "DEFINE NAMESPACE other", nil); err == nil {
		t.Fatal("fixture: this user has rights on the server")
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	fillVectors(t, st, ctx, r, 2)
	for _, v := range migrations.VectorIndexes {
		raw(t, st, "UPDATE "+v.Table+" SET updated_at = time::now() RETURN NONE")
	}
	if found, err := st.SearchSimilar(ctx, "", noisyVec(r), 5); err != nil || len(found) != 2 {
		t.Errorf("%v %v", found, err)
	}
}

// Reembed finishes a store that stopped half way with the typed columns.
func TestReembedFinishesAStoreWithTypedColumns(t *testing.T) {
	withDimension(t, 32)
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	typedVectorFields(t, st)
	r := rand.New(rand.NewSource(1))
	fillVectors(t, st, ctx, r, 3)
	// The first table as it was left: no index, the new width, and one row done.
	raw(t, st, "REMOVE INDEX idx_vector_embedding ON vector_memories")
	raw(t, st, "DEFINE FIELD OVERWRITE embedding ON vector_memories TYPE option<array<float, 16>> MIGRATE EXISTING ROWS AS relax USING $value FALLBACK NONE")
	SetEmbeddingDimension(16)
	if _, err := st.query(ctx, "UPDATE (SELECT VALUE id FROM vector_memories LIMIT 1) SET embedding = $v", map[string]interface{}{"v": normalizeEmbedding(noisyVec(r))}); err != nil {
		t.Fatal(err)
	}
	if err := st.InitializeSchema(ctx); !errors.Is(err, ErrEmbeddingDimensionMismatch) {
		t.Fatalf("got %v", err)
	}
	embed := func(_ context.Context, _ string, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i := range out {
			out[i] = noisyVec(r)
		}
		return out, nil
	}
	report, err := st.Reembed(ctx, migrations.ReembedOptions{Dimension: 16, Embed: embed})
	if err != nil {
		t.Fatal(err)
	}
	if report.Reembedded["vector_memories"] != 2 || report.Reembedded["events"] != 3 || report.Reembedded["knowledge_base"] != 3 {
		t.Errorf("%+v", report)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if plan, err := st.PlanReembed(ctx, 16, 0); err != nil || plan.Pending() {
		t.Errorf("%+v %v", plan, err)
	}
	if found, err := st.SearchSimilar(ctx, "", noisyVec(r), 5); err != nil || len(found) != 3 {
		t.Errorf("%v %v", found, err)
	}
	if _, err := st.query(ctx, "UPDATE events SET embedding = [1.5] RETURN NONE", nil); err == nil {
		t.Error("the width is not checked")
	}
}

// A release from before v20 opens a newer store, and its reembed defines the
// typed columns again. The next start puts that right.
func TestTypedColumnsInANewStoreAreDefinedAgain(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	want, _ := definitions(t, st)
	typedVectorFields(t, st)
	raw(t, st, fmt.Sprintf("UPSERT schema_version:current SET version = %d", migrations.TargetVersion))
	raw(t, st, strings.TrimSuffix(migrationsPieceField(t), ";"))
	fillVectors(t, st, ctx, rand.New(rand.NewSource(1)), 3)
	_, indexes := definitions(t, st)
	rows := func() string {
		var out []string
		for _, v := range migrations.VectorIndexes {
			out = append(out, fmt.Sprint(raw(t, st, "SELECT * FROM "+v.Table+" ORDER BY id")))
		}
		return strings.Join(out, "\n")
	}
	before := rows()
	for range 2 {
		if err := st.InitializeSchema(ctx); err != nil {
			t.Fatal(err)
		}
		if cols, err := st.VectorColumns(ctx); err != nil || slices.ContainsFunc(cols, func(c migrations.VectorColumn) bool { return c.Typed }) {
			t.Errorf("typed columns are left: %+v %v", cols, err)
		}
		fields, indexesAfter := definitions(t, st)
		if !reflect.DeepEqual(fields, want) {
			t.Errorf("got %v\nwant %v", fields, want)
		}
		if !reflect.DeepEqual(indexesAfter, indexes) || rows() != before {
			t.Error("the rows or the indexes changed")
		}
	}
}

// migrationsPieceField is the statement of events.piece_embeddings, which
// reembed never defines.
func migrationsPieceField(t *testing.T) string {
	t.Helper()
	for _, e := range migrations.Statements(migrations.MemoryPiecesVersion, EmbeddingDimension()) {
		if strings.Contains(e.Statement, " piece_embeddings ON events ") {
			return e.Statement
		}
	}
	t.Fatal("no statement defines the column")
	return ""
}

// The typed columns made a float of a decimal, and now it stays one. Searches
// find the same as with floats.
func TestSearchesReadDecimals(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	r := rand.New(rand.NewSource(1))
	fillVectors(t, st, ctx, r, 6)
	q := noisyVec(r)
	search := func() map[string]float64 {
		t.Helper()
		out := map[string]float64{}
		vectors, err := st.SearchSimilar(ctx, "", q, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vectors {
			out["vector "+v.Content] = v.Similarity
		}
		documents, err := st.SearchDocuments(ctx, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range documents {
			out["document "+d.Document.Content] = d.Similarity
		}
		events, err := st.SearchEvents(ctx, EventSearchParams{Embedding: q, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			out["event "+e.Event.Content] = e.Relevance
		}
		hybrid, err := st.HybridSearch(ctx, "", q, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range hybrid.VectorResults {
			out["hybrid "+v.Content] = v.Similarity
		}
		kb, err := st.SearchKBDocuments(ctx, KBSearchQuery{Embedding: q})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range kb {
			out["kb "+d.Content] = d.Similarity
		}
		symbols, err := st.SearchSymbolsBySimilarity(ctx, "proj", q, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range symbols {
			out["symbol "+s.Symbol.Name] = s.Similarity
		}
		chunks, err := st.SearchChunksBySimilarity(ctx, "proj", q, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range chunks {
			out["chunk "+c.Chunk.Content] = c.Similarity
		}

		// What only reads the rows returns the vector.
		first := func(how string, v []float32) {
			t.Helper()
			if len(v) != EmbeddingDimension() {
				t.Fatalf("%s: a vector of %d", how, len(v))
			}
			out[how] = float64(v[0])
		}
		byFile, err := st.FindSymbolsByFile(ctx, "proj", "main.go")
		if err != nil || len(byFile) != 6 {
			t.Fatal(len(byFile), err)
		}
		for _, s := range byFile {
			first("by file "+s.Name, s.Embedding)
		}
		byName, err := st.FindSymbolsByName(ctx, "proj", "row 0", nil, 10)
		if err != nil || len(byName) != 1 {
			t.Fatal(len(byName), err)
		}
		first("by name", byName[0].Embedding)
		symbol, err := st.GetCodeSymbol(ctx, "proj", "row 0")
		if err != nil || symbol == nil {
			t.Fatal(symbol, err)
		}
		first("by path", symbol.Embedding)
		if symbol, err = st.GetCodeSymbolByID(ctx, "proj", symbol.ID); err != nil || symbol == nil {
			t.Fatal(symbol, err)
		}
		first("by id", symbol.Embedding)
		ofSymbol, err := st.GetChunksBySymbol(ctx, "row 0")
		if err != nil || len(ofSymbol) != 1 {
			t.Fatal(len(ofSymbol), err)
		}
		first("chunk of the symbol", ofSymbol[0].Embedding)
		return out
	}
	for _, value := range []string{"1.5", "-0.123456789", "79228162514264337593543950335"} {
		for _, every := range []bool{false, true} {
			set := func(suffix string) {
				v := fmt.Sprintf("array::concat([%s%s], array::slice(embedding, 1))", value, suffix)
				if every {
					v = fmt.Sprintf("array::concat([%s%s], array::slice(embedding, 1).map(|$x| <%s> $x))", value, suffix, map[string]string{"dec": "decimal", "f": "float"}[suffix])
				}
				for _, table := range []string{"vector_memories", "vector_pieces", "knowledge_base", "events", "code_symbols", "code_chunks"} {
					raw(t, st, "UPDATE (SELECT VALUE id FROM "+table+" ORDER BY created_at LIMIT 3) SET embedding = "+v+" RETURN NONE")
				}
				raw(t, st, "UPDATE events SET piece_embeddings = [embedding] RETURN NONE")
			}
			set("f")
			want := search()
			set("dec")
			got := search()
			if len(want) != 52 || len(got) != len(want) {
				t.Errorf("%s, every element %v: %v, want %v", value, every, got, want)
			}
			for name := range want {
				if d := got[name] - want[name]; d > 1e-9 || d < -1e-9 {
					t.Errorf("%s, every element %v, %s: %v, want %v", value, every, name, got[name], want[name])
				}
			}
		}
	}
}

// A failure to define the columns again does not stop the start, and the log
// has a fixed reason and the table, not what the engine says.
func TestTypedColumnsThatStayAreLogged(t *testing.T) {
	tn := newTenants(t)
	typedVectorFields(t, tn.st)
	cols, err := tn.st.VectorColumns(as(tn.alice))
	if err != nil {
		t.Fatal(err)
	}
	failed := migrations.RedefineTypedVectorColumns(as(tn.alice), failingExec{}, cols)
	if len(failed) != len(migrations.VectorIndexes) || failed[0] != "vector_memories" {
		t.Error(failed)
	}
}

type failingExec struct{}

func (failingExec) Query(context.Context, string, map[string]interface{}) ([]map[string]interface{}, error) {
	return nil, errors.New("secret")
}
