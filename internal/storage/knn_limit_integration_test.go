//go:build integration

package storage

import (
	"context"
	"fmt"
	"math"
	"sort"
	"testing"
)

// The vector reads must honour `limit` however many nearer rows the tenancy
// and valid_to conditions remove. With selective extra conditions the HNSW
// operator `<|k,ef|>` returns fewer than k rows on SurrealDB 4.0.1 (see
// exactKNNCondition); with the tenancy and valid_to equalities alone it
// returned exactly k rows in exact order, embedded and remote, even with
// hundreds of nearer rows unreadable or invalidated. These tests are the
// regression guard for that, against the real engine (embedded by default,
// remote with SURREALDB_URL set).

// knnLimit is the limit every search below asks for.
const knnLimit = 5

// knnRow is one fixture row: its content (or file path) and its angle to the
// query vector, so its cosine similarity is cos(theta).
type knnRow struct {
	name  string
	theta float64
}

// knnEmb is the unit vector at angle theta from knnQuery, in the plane of the
// first two axes. Distinct angles give distinct similarities, so the exact
// ranking has no ties.
func knnEmb(theta float64) []float32 {
	out := make([]float32, EmbeddingDimension())
	out[0] = float32(math.Cos(theta))
	out[1] = float32(math.Sin(theta))
	return out
}

func knnQuery() []float32 { return knnEmb(0) }

// knnFixture is the data set: 300 rows nearest the query in scope a1 (which
// amy cannot read), 50 more in org b, 20 invalidated rows in amy's scope a2
// nearer than her live ones, and her 7 live rows.
type knnFixture struct {
	hidden, otherOrg, dead, live []knnRow
}

func newKNNFixture(prefix string) knnFixture {
	var f knnFixture
	for i := 0; i < 300; i++ {
		f.hidden = append(f.hidden, knnRow{fmt.Sprintf("%s hidden %03d", prefix, i), 0.001 * float64(i+1)})
	}
	for i := 0; i < 50; i++ {
		f.otherOrg = append(f.otherOrg, knnRow{fmt.Sprintf("%s other org %02d", prefix, i), 0.0005 * float64(i+1)})
	}
	for i := 0; i < 20; i++ {
		f.dead = append(f.dead, knnRow{fmt.Sprintf("%s dead %02d", prefix, i), 0.4 + 0.01*float64(i)})
	}
	// Inserted out of rank order, so a result in insertion order is wrong.
	for i, theta := range []float64{1.3, 0.7, 1.1, 0.8, 1.2, 0.9, 1.0} {
		f.live = append(f.live, knnRow{fmt.Sprintf("%s live %d", prefix, i), theta})
	}
	return f
}

// reference is the exact ranking of the rows amy may read: her live rows by
// cosine similarity, best first, cut at knnLimit.
func (f knnFixture) reference() []knnRow {
	ref := append([]knnRow(nil), f.live...)
	sort.Slice(ref, func(i, j int) bool { return math.Cos(ref[i].theta) > math.Cos(ref[j].theta) })
	return ref[:knnLimit]
}

func (f knnFixture) liveNames() map[string]bool {
	out := map[string]bool{}
	for _, r := range f.live {
		out[r.name] = true
	}
	return out
}

// checkKNNResult asserts that got (names and similarities, in result order)
// is exactly the reference ranking.
func checkKNNResult(t *testing.T, what string, f knnFixture, names []string, sims []float64) {
	t.Helper()
	ref := f.reference()
	live := f.liveNames()
	if len(names) != knnLimit {
		t.Errorf("%s: got %d rows, want exactly %d: %v", what, len(names), knnLimit, names)
	}
	for i, n := range names {
		if !live[n] {
			t.Errorf("%s: row %d is %q, not one of the caller's live rows", what, i, n)
		}
	}
	for i := 0; i < len(ref) && i < len(names); i++ {
		if names[i] != ref[i].name {
			t.Errorf("%s: rank %d is %q, the exact ranking has %q (got %v)", what, i, names[i], ref[i].name, names)
			break
		}
		if want := math.Cos(ref[i].theta); math.Abs(sims[i]-want) > 1e-4 {
			t.Errorf("%s: rank %d similarity %.6f, want %.6f", what, i, sims[i], want)
		}
	}
}

func TestVectorSearchHonoursLimitUnderFilters(t *testing.T) {
	withExactSearch(t, 0) // the index, whatever the fixture holds
	tn := newTenants(t)
	st := tn.st
	f := newKNNFixture("vec")

	index := func(ctx context.Context, rows []knnRow) {
		t.Helper()
		for _, r := range rows {
			if err := st.IndexVector(ctx, "", r.name, knnEmb(r.theta), nil); err != nil {
				t.Fatalf("index %q: %v", r.name, err)
			}
		}
	}
	index(as(tn.alice), f.hidden)
	index(as(tn.bob), f.otherOrg)
	index(as(tn.amy), f.dead)
	index(as(tn.amy), f.live)

	amy := as(tn.amy)
	res, err := st.query(amy, `SELECT record::id(id) AS key FROM vector_memories WHERE string::starts_with(content, 'vec dead ') ORDER BY id`, nil)
	if err != nil {
		t.Fatalf("listing the rows to invalidate: %v", err)
	}
	keys := knnStringRows(t, res)
	if len(keys) != len(f.dead) {
		t.Fatalf("found %d rows to invalidate, want %d", len(keys), len(f.dead))
	}
	for _, k := range keys {
		if err := st.DeleteVector(amy, "vector_memories:"+k, ""); err != nil {
			t.Fatalf("invalidate: %v", err)
		}
	}

	got, err := st.SearchSimilar(amy, "", knnQuery(), knnLimit)
	if err != nil {
		t.Fatalf("SearchSimilar: %v", err)
	}
	names, sims := vectorNamesSims(got)
	checkKNNResult(t, "SearchSimilar", f, names, sims)

	hy, err := st.HybridSearch(amy, "", knnQuery(), nil, knnLimit)
	if err != nil {
		t.Fatalf("HybridSearch: %v", err)
	}
	names, sims = vectorNamesSims(hy.VectorResults)
	checkKNNResult(t, "HybridSearch vector leg", f, names, sims)
}

func TestDocumentSearchHonoursLimitUnderFilters(t *testing.T) {
	withExactSearch(t, 0) // the index, whatever the fixture holds
	tn := newTenants(t)
	st := tn.st
	f := newKNNFixture("doc")

	save := func(ctx context.Context, rows []knnRow) {
		t.Helper()
		for _, r := range rows {
			if err := st.SaveDocument(ctx, r.name, "content of "+r.name, knnEmb(r.theta), nil); err != nil {
				t.Fatalf("save %q: %v", r.name, err)
			}
		}
	}
	save(as(tn.alice), f.hidden)
	save(as(tn.bob), f.otherOrg)
	save(as(tn.amy), f.dead)
	save(as(tn.amy), f.live)

	amy := as(tn.amy)
	for _, r := range f.dead {
		if err := st.DeleteDocument(amy, r.name); err != nil {
			t.Fatalf("invalidate %q: %v", r.name, err)
		}
	}

	got, err := st.SearchDocuments(amy, knnQuery(), knnLimit)
	if err != nil {
		t.Fatalf("SearchDocuments: %v", err)
	}
	var names []string
	var sims []float64
	for _, d := range got {
		if d.Document == nil {
			t.Fatalf("SearchDocuments returned a result with no document")
		}
		names = append(names, d.Document.FilePath)
		sims = append(sims, d.Similarity)
	}
	checkKNNResult(t, "SearchDocuments", f, names, sims)
}

func vectorNamesSims(rs []VectorResult) ([]string, []float64) {
	var names []string
	var sims []float64
	for _, r := range rs {
		names = append(names, r.Content)
		sims = append(sims, r.Similarity)
	}
	return names, sims
}

// knnStringRows reads the string column key of a query result.
func knnStringRows(t *testing.T, res *[]QueryResult) []string {
	t.Helper()
	if res == nil || len(*res) == 0 {
		return nil
	}
	var out []string
	for _, row := range (*res)[0].Result {
		s, ok := row["key"].(string)
		if !ok {
			t.Fatalf("unexpected key %T", row["key"])
		}
		out = append(out, s)
	}
	return out
}
