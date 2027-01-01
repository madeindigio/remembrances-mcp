//go:build surrealprobe

// This file carries the observations: constructs the SurrealDB 3.x to 4.x
// upgrade guide says changed, and the shapes of this code base that touch
// them. They are printed as OBS lines and never counted as failures, because
// their point is to show what each engine does so the report can compare
// majors side by side; the storage code is then fixed to work on both.
package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

type observation struct {
	Name   string
	Query  string
	Params map[string]interface{}
	// Show prints the rows (with their Go types) rather than only a count.
	Show bool
}

func riskyFixture() []string {
	return append(riskyBaseFixture(), riskyFilteredKNNFixture()...)
}

// riskyFilteredKNNFixture is an HNSW-indexed table whose 40 rows nearest the
// query fail the condition grp = 'mine' and whose 3 matching rows are farther
// away: the shape of a vector search whose nearest rows sit in a scope the
// caller cannot read, or were invalidated.
func riskyFilteredKNNFixture() []string {
	out := []string{
		`DEFINE TABLE IF NOT EXISTS risky_fknn SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE grp ON risky_fknn TYPE string`,
		`DEFINE FIELD OVERWRITE emb ON risky_fknn TYPE array<float, 4>`,
		`DEFINE INDEX IF NOT EXISTS idx_risky_fknn ON risky_fknn FIELDS emb HNSW DIMENSION 4 TYPE F32 DIST COSINE EFC 150 M 12`,
	}
	for i := 0; i < 40; i++ {
		out = append(out, fmt.Sprintf(`CREATE risky_fknn:o%02d SET grp = 'other', emb = [1.0, %.3f, 0.0, 0.0]`, i, 0.001*float64(i+1)))
	}
	for i := 0; i < 3; i++ {
		out = append(out, fmt.Sprintf(`CREATE risky_fknn:m%d SET grp = 'mine', emb = [1.0, %.1f, 0.0, 0.0]`, i, 0.5+0.5*float64(i)))
	}
	return out
}

func riskyBaseFixture() []string {
	return []string{
		`DEFINE TABLE IF NOT EXISTS risky_ent SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE name ON risky_ent TYPE string`,
		`CREATE risky_ent:alice SET name = 'Alice'`,
		`CREATE risky_ent:acme SET name = 'Acme: Corp'`,
		`CREATE risky_ent:⟨john-doe⟩ SET name = 'John Doe'`,

		`DEFINE ANALYZER OVERWRITE risky_analyzer TOKENIZERS blank, class FILTERS lowercase, snowball(english)`,
		`DEFINE TABLE IF NOT EXISTS risky_txt SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE content ON risky_txt TYPE string`,
		`DEFINE FIELD OVERWRITE embedding ON risky_txt TYPE array<float, 4>`,
		`DEFINE INDEX IF NOT EXISTS idx_risky_txt ON risky_txt FIELDS content FULLTEXT ANALYZER risky_analyzer BM25 HIGHLIGHTS`,
		`CREATE risky_txt:1 SET content = 'the quick brown fox jumps over the lazy dog', embedding = [1.0, 0.0, 0.0, 0.0]`,
		`CREATE risky_txt:2 SET content = 'a quick fox', embedding = [0.0, 1.0, 0.0, 0.0]`,
		`CREATE risky_txt:3 SET content = 'standup notes: we shipped the release, the fox was quick', embedding = [0.7, 0.7, 0.0, 0.0]`,
		`CREATE risky_txt:4 SET content = 'nothing relevant here at all', embedding = [0.0, 0.0, 1.0, 0.0]`,

		`DEFINE TABLE IF NOT EXISTS risky_knn SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE emb ON risky_knn TYPE array<float, 4>`,
		`CREATE risky_knn:1 SET emb = [0.1, 0.2, 0.3, 0.4]`,
		`CREATE risky_knn:2 SET emb = [0.4, 0.3, 0.2, 0.1]`,

		// Events with piece vectors on the row (v18): the best of the row
		// vector and the piece vectors is the event's similarity.
		`DEFINE TABLE IF NOT EXISTS risky_pcs SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE embedding ON risky_pcs TYPE array<float, 4>`,
		`DEFINE FIELD OVERWRITE piece_embeddings ON risky_pcs TYPE option<array<array<float>>>`,
		`CREATE risky_pcs:short SET embedding = [0.0, 1.0, 0.0, 0.0]`,
		`CREATE risky_pcs:long SET embedding = [0.0, 0.0, 1.0, 0.0], piece_embeddings = [[0.0, 0.0, 1.0, 0.0], [1.0, 0.1, 0.0, 0.0]]`,
		`CREATE risky_pcs:empty SET embedding = [0.5, 0.5, 0.0, 0.0], piece_embeddings = []`,

		// A vector table at width 4 with rows, for the reembed shapes.
		`DEFINE TABLE IF NOT EXISTS risky_re SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE embedding ON risky_re TYPE array<float, 4>`,
		`DEFINE INDEX IF NOT EXISTS idx_risky_re ON risky_re FIELDS embedding HNSW DIMENSION 4 TYPE F32 DIST COSINE EFC 150 M 12`,
		`CREATE risky_re:a SET embedding = [1.0, 0.0, 0.0, 0.0]`,
		`CREATE risky_re:b SET embedding = [0.0, 1.0, 0.0, 0.0]`,

		`DEFINE TABLE IF NOT EXISTS risky_dt SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE opt ON risky_dt TYPE option<datetime>`,
		`DEFINE FIELD OVERWRITE nul ON risky_dt TYPE datetime | null DEFAULT NULL`,
	}
}

func observations() []observation {
	vecQ := []float64{0.1, 0.2, 0.3, 0.4}
	return []observation{
		// type::record on things that are and are not record ids.
		{Name: "type::record on a plain name", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "Alice"}, Show: true},
		{Name: "type::record on table:plain_key", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "entities:abc"}, Show: true},
		{Name: "type::record on table:key-with-hyphen", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "x:john-doe"}, Show: true},
		{Name: "type::record on a digit key", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "org:42"}, Show: true},
		{Name: "type::record on a name with a colon", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "Acme: Corp"}, Show: true},
		{Name: "type::record on the empty string", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": ""}, Show: true},
		{Name: "type::record(table, key) with a hyphenated key", Query: `RETURN type::record('x', $v)`, Params: map[string]interface{}{"v": "john-doe"}, Show: true},
		{Name: "type::record on an escaped key table:⟨key-with-hyphen⟩", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "x:⟨john-doe⟩"}, Show: true},
		{Name: "type::record on a legacy scope id", Query: `RETURN type::record($v)`, Params: map[string]interface{}{"v": "mem_scope:legacy_personal_john_doe"}, Show: true},

		// The entities id-or-name lookup this code base used until 4.x.
		{Name: "(id = type::record($e) OR name = $e) with a name", Query: `SELECT name FROM risky_ent WHERE (id = type::record($e) OR name = $e)`, Params: map[string]interface{}{"e": "Alice"}},
		{Name: "(id = type::record($e) OR name = $e) with a name containing ':'", Query: `SELECT name FROM risky_ent WHERE (id = type::record($e) OR name = $e)`, Params: map[string]interface{}{"e": "Acme: Corp"}},
		{Name: "(id = type::record($e) OR name = $e) with a record id", Query: `SELECT name FROM risky_ent WHERE (id = type::record($e) OR name = $e)`, Params: map[string]interface{}{"e": "risky_ent:alice"}},
		{Name: "(id = type::record($e) OR name = $e) with a hyphenated id", Query: `SELECT name FROM risky_ent WHERE (id = type::record($e) OR name = $e)`, Params: map[string]interface{}{"e": "risky_ent:john-doe"}},
		{Name: "id = type::record('risky_ent', $k) with a hyphenated key", Query: `SELECT name FROM risky_ent WHERE id = type::record('risky_ent', $k)`, Params: map[string]interface{}{"k": "john-doe"}},
		{Name: "the A2 lookup: (id = type::record('risky_ent', $k) OR name = $e)", Query: `SELECT name FROM risky_ent WHERE (id = type::record('risky_ent', $k) OR name = $e)`, Params: map[string]interface{}{"k": "john-doe", "e": "risky_ent:john-doe"}},
		{Name: "name = $e alone with a name containing ':'", Query: `SELECT name FROM risky_ent WHERE name = $e`, Params: map[string]interface{}{"e": "Acme: Corp"}},

		// BM25 and search::score, the events search shapes.
		{Name: "BM25 search::score text-only (events shape)", Query: `SELECT record::id(id) AS id, search::score(1) AS relevance FROM risky_txt WHERE content @1@ $q ORDER BY relevance DESC`, Params: map[string]interface{}{"q": "quick fox"}, Show: true},
		{Name: "BM25 text-only, any term (events shape)", Query: `SELECT record::id(id) AS id, search::score(1) AS relevance FROM risky_txt WHERE content @1,OR@ $q ORDER BY relevance DESC, id`, Params: map[string]interface{}{"q": "quick zarquon"}, Show: true},
		{Name: "BM25 + cosine hybrid (events shape)", Query: `SELECT record::id(id) AS id, (search::score(1) * 0.5 + vector::similarity::cosine(embedding, $e) * 0.5) AS relevance FROM risky_txt WHERE (content @1@ $q OR vector::similarity::cosine(embedding, $e) > 0.3) ORDER BY relevance DESC`, Params: map[string]interface{}{"q": "quick fox", "e": []float64{1, 0, 0, 0}}, Show: true},
		{Name: "BM25 single-term score", Query: `SELECT record::id(id) AS id, search::score(1) AS s FROM risky_txt WHERE content @1@ 'fox' ORDER BY s DESC`, Show: true},

		// INFO FOR DB, which migrations/migration.go parses.
		{Name: "INFO FOR DB top-level keys", Query: `RETURN object::keys((INFO FOR DB))`, Show: true},
		{Name: "INFO FOR DB tables entry", Query: `RETURN (INFO FOR DB).tables.risky_txt`, Show: true},
		{Name: "INFO FOR TABLE top-level keys", Query: `RETURN object::keys((INFO FOR TABLE risky_txt))`, Show: true},

		// RELATE, UPSERT and RETURN inside a transaction.
		{Name: "RELATE between two records", Query: `RELATE risky_ent:alice->risky_rel->risky_ent:acme SET w = 1`},
		{Name: "RELATE then read the edge", Query: `SELECT record::id(in) AS i, record::id(out) AS o FROM risky_rel`, Show: true},
		{Name: "UPSERT ... WHERE matching nothing, first run", Query: `UPSERT risky_up SET k = 'x', n = 1 WHERE k = 'x'`},
		{Name: "UPSERT ... WHERE matching nothing, second run", Query: `UPSERT risky_up SET k = 'x', n = 2 WHERE k = 'x'`},
		{Name: "rows after the two UPSERT WHERE runs", Query: `SELECT k, n FROM risky_up`, Show: true},
		{Name: "UPSERT on a record id", Query: `UPSERT risky_up:fixed SET k = 'y'`},
		{Name: "RETURN inside BEGIN..COMMIT", Query: "BEGIN TRANSACTION;\nCREATE risky_tx:1 SET n = 1;\nRETURN 'early';\nCREATE risky_tx:2 SET n = 2;\nCOMMIT TRANSACTION;", Show: true},
		{Name: "rows after RETURN inside a transaction", Query: `SELECT VALUE record::id(id) FROM risky_tx ORDER BY id`, Show: true},

		// KNN without an HNSW index, the storage layer's own spelling, and a
		// filtered KNN whose nearest rows the condition removes.
		{Name: fmt.Sprintf("KNN <|k,%d|> on a field without HNSW", storage.KNNEF), Query: fmt.Sprintf(`SELECT record::id(id) AS id FROM risky_knn WHERE emb <|2,%d|> $q`, storage.KNNEF), Params: map[string]interface{}{"q": vecQ}},
		{Name: "KNN <|k,COSINE|> brute force on a field without HNSW", Query: `SELECT record::id(id) AS id FROM risky_knn WHERE emb <|2,COSINE|> $q`, Params: map[string]interface{}{"q": vecQ}},
		{Name: fmt.Sprintf("KNN <|k,%d|> on an HNSW field (probe_vec)", storage.KNNEF), Query: fmt.Sprintf(`SELECT id FROM probe_vec WHERE emb <|2,%d|> $q`, storage.KNNEF), Params: map[string]interface{}{"q": vecQ}},
		{Name: fmt.Sprintf("filtered KNN <|3,%d|> with the nearest rows failing the condition (expect m0 m1 m2)", storage.KNNEF), Query: fmt.Sprintf(`SELECT record::id(id) AS id, vector::similarity::cosine(emb, $q) AS s FROM risky_fknn WHERE grp = 'mine' AND emb <|3,%d|> $q ORDER BY s DESC, id`, storage.KNNEF), Params: map[string]interface{}{"q": []float64{1, 0, 0, 0}}, Show: true},
		{Name: "filtered KNN <|3,COSINE|> with the nearest rows failing the condition (the storage spelling, expect m0 m1 m2)", Query: `SELECT record::id(id) AS id, vector::similarity::cosine(emb, $q) AS s FROM risky_fknn WHERE grp = 'mine' AND emb <|3,COSINE|> $q ORDER BY s DESC, id`, Params: map[string]interface{}{"q": []float64{1, 0, 0, 0}}, Show: true},
		{Name: "brute-force cosine ORDER BY (no KNN operator)", Query: `SELECT record::id(id) AS id, vector::similarity::cosine(emb, $q) AS s FROM risky_knn ORDER BY s DESC LIMIT 2`, Params: map[string]interface{}{"q": vecQ}, Show: true},

		// Events piece scoring (v18): expect long first (its second piece),
		// then empty, then short.
		{Name: "max over row vector and piece vectors (events v18 shape)", Query: `SELECT record::id(id) AS id, math::max(array::concat([vector::similarity::cosine(embedding, $q)], array::map(piece_embeddings ?? [], |$e| vector::similarity::cosine($e, $q)))) AS s FROM risky_pcs ORDER BY s DESC, id`, Params: map[string]interface{}{"q": []float64{1, 0, 0, 0}}, Show: true},
		{Name: "the same max in a WHERE clause (events hybrid filter)", Query: `SELECT record::id(id) AS id FROM risky_pcs WHERE math::max(array::concat([vector::similarity::cosine(embedding, $q)], array::map(piece_embeddings ?? [], |$e| vector::similarity::cosine($e, $q)))) > 0.9 ORDER BY id`, Params: map[string]interface{}{"q": []float64{1, 0, 0, 0}}, Show: true},
		{Name: "record links IN a mapped list of id strings (vector pieces join)", Query: `SELECT record::id(id) AS id FROM risky_pcs WHERE id IN $ids.map(|$s| type::record($s)) ORDER BY id`, Params: map[string]interface{}{"ids": []string{"risky_pcs:long", "risky_pcs:short"}}, Show: true},

		// reembed (cmd/remembrances-mcp/reembed.go, migrations/reembed.go):
		// drop the index, relax the field to option<> at the new width with
		// MIGRATE EXISTING ROWS (rows at the old width become NONE), write a
		// row, require the type again with a zero-vector fallback, define the
		// index at the new width. Expect every step OK and a = [0,0,1], b = NONE
		// before the require step re-types it.
		{Name: "reembed: REMOVE INDEX IF EXISTS ... ON TABLE", Query: `REMOVE INDEX IF EXISTS idx_risky_re ON TABLE risky_re`},
		{Name: "reembed: relax to option<array<float, 3>> MIGRATE EXISTING ROWS", Query: `DEFINE FIELD OVERWRITE embedding ON risky_re TYPE option<array<float, 3>> MIGRATE EXISTING ROWS AS reembed_risky_re_embedding_3_relax USING $value FALLBACK NONE`},
		{Name: "reembed: rows after the relax (expect NONE)", Query: `SELECT record::id(id) AS id, embedding FROM risky_re ORDER BY id`, Show: true},
		{Name: "reembed: write a row at the new width", Query: `UPDATE risky_re:a SET embedding = [0.0, 0.0, 1.0] RETURN NONE`},
		{Name: "reembed: pending rows by array::len(embedding ?? [])", Query: `SELECT VALUE record::id(id) FROM risky_re WHERE array::len(embedding ?? []) != 3 ORDER BY id`, Show: true},
		{Name: "reembed: drop derived rows at another width (DELETE ... WHERE)", Query: `DELETE risky_re WHERE array::len(embedding ?? []) != 3 RETURN NONE`},
		{Name: "reembed: require array<float, 3> MIGRATE EXISTING ROWS, zero fallback", Query: `DEFINE FIELD OVERWRITE embedding ON risky_re TYPE array<float, 3> MIGRATE EXISTING ROWS AS reembed_risky_re_embedding_3_require USING $value FALLBACK [0.0f,0.0f,0.0f]`},
		{Name: "reembed: define the HNSW index at the new width", Query: `DEFINE INDEX IF NOT EXISTS idx_risky_re ON risky_re FIELDS embedding HNSW DIMENSION 3 TYPE F32 DIST COSINE EFC 150 M 12`},
		{Name: "reembed: rows at the end (expect a only)", Query: `SELECT record::id(id) AS id, embedding FROM risky_re ORDER BY id`, Show: true},
		// The pieces pass writes the memory's tenancy from a record id.
		{Name: "reembed pieces: field of a record through LET $m = type::record($id)", Query: "LET $m = type::record($id);\nRETURN $m.name;", Params: map[string]interface{}{"id": "risky_ent:alice"}, Show: true},

		// Order without ORDER BY.
		{Name: "SELECT without ORDER BY (record id order)", Query: `SELECT VALUE record::id(id) FROM risky_txt`, Show: true},

		// NONE versus NULL on datetime fields.
		{Name: "option<datetime> set to NONE", Query: `CREATE risky_dt:none SET opt = NONE`},
		{Name: "option<datetime> set to NULL", Query: `CREATE risky_dt:null SET opt = NULL`},
		{Name: "option<datetime> bound to a nil parameter", Query: `CREATE risky_dt:nilparam SET opt = $v`, Params: map[string]interface{}{"v": nil}},
		{Name: "option<datetime> bound to a zero time.Time", Query: `CREATE risky_dt:zero SET opt = $v`, Params: map[string]interface{}{"v": time.Time{}}},
		{Name: "option<datetime> bound to a real time.Time", Query: `CREATE risky_dt:real SET opt = $v`, Params: map[string]interface{}{"v": time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}},
		{Name: "datetime | null set to NONE", Query: `CREATE risky_dt:nulnone SET nul = NONE`},
		{Name: "option<datetime> read back as = NONE", Query: `SELECT VALUE record::id(id) FROM risky_dt WHERE opt = NONE ORDER BY id`, Show: true},
		{Name: "option<datetime> read back as = NULL", Query: `SELECT VALUE record::id(id) FROM risky_dt WHERE opt = NULL ORDER BY id`, Show: true},

		// Durations and the decoded Go kinds of numbers.
		{Name: "a time.Duration parameter", Query: `RETURN [type::is_duration($d), type::is_int($d), $d]`, Params: map[string]interface{}{"d": 90 * time.Minute}, Show: true},
		{Name: "a duration literal", Query: `RETURN [1h30m]`, Show: true},
		{Name: "numeric kinds decoded into any", Query: `RETURN [1, 200, 70000, 5000000000, -3, 1.5, 0.1f, 1dec]`, Show: true},
		{Name: "a datetime decoded into any", Query: `RETURN [time::now()]`, Show: true},
		{Name: "a record id decoded into any", Query: `RETURN [risky_ent:alice]`, Show: true},

		// Statement shapes the guide says are now refused.
		{Name: "LET binding a protected name ($session)", Query: "LET $session = 1;\nRETURN $session;"},
		{Name: "LET binding a protected name ($auth)", Query: "LET $auth = 1;\nRETURN $auth;"},
		{Name: "LET binding $batch (v13 backfill)", Query: "LET $batch = 1;\nRETURN $batch;"},
		{Name: "a repeated DEFINE TABLE clause", Query: `DEFINE TABLE risky_dup SCHEMAFULL SCHEMAFULL`},
	}
}

func probeObservations(db backend) {
	for _, stmt := range riskyFixture() {
		if _, err := db.Query(stmt, nil); err != nil {
			fmt.Printf("ERR  fixture %-70s -> %s\n", truncate(stmt, 70), firstLine(err.Error()))
		}
	}
	for _, o := range observations() {
		rows, err := db.Query(o.Query, o.Params)
		if err != nil {
			fmt.Printf("OBS  %-62s -> ERR %s\n", truncate(o.Name, 62), truncate(firstLine(err.Error()), 160))
			continue
		}
		if o.Show {
			fmt.Printf("OBS  %-62s -> OK %d rows: %s\n", truncate(o.Name, 62), len(rows), truncate(describe(rows), 400))
			continue
		}
		fmt.Printf("OBS  %-62s -> OK %d rows\n", truncate(o.Name, 62), len(rows))
	}
}

// describe renders a value with the Go type of every leaf, so a report shows
// both what the engine returned and how the client decoded it.
func describe(v interface{}) string {
	switch x := v.(type) {
	case []interface{}:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = describe(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]interface{}:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + describe(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case map[interface{}]interface{}:
		m := make(map[string]interface{}, len(x))
		for k, e := range x {
			m[fmt.Sprint(k)] = e
		}
		return describe(m)
	case string:
		return fmt.Sprintf("%q", x)
	default:
		return fmt.Sprintf("%v(%T)", x, x)
	}
}
