//go:build integration

package storage

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// withExactSearch runs the test with another limit for the exact search.
func withExactSearch(t *testing.T, n int) {
	t.Helper()
	SetExactSearchMaxRows(n)
	t.Cleanup(func() { SetExactSearchMaxRows(DefaultExactSearchMaxRows) })
}

// Both ways of searching, and the limit between them, answer each caller with
// the same rows, and never with one it cannot read or one that was deleted.
func TestExactAndIndexedSearchAgree(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(1))
	random := func() []float32 {
		v := make([]float32, EmbeddingDimension())
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return v
	}
	writers := map[string]*principal.Principal{"alice": tn.alice, "amy": tn.amy, "bob": tn.bob}
	owner := map[string]string{}
	for name, p := range writers {
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("%s-%d", name, i)
			owner[id] = name
			if err := tn.st.IndexVectorPieces(as(p), "", id, random(), [][]float32{random(), random()}, nil); err != nil {
				t.Fatal(err)
			}
			if err := tn.st.SaveDocument(as(p), id+".md", id, random(), nil); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 5; i++ {
			if err := tn.st.SaveDocument(as(p), fmt.Sprintf("%s-%d.md", name, i), fmt.Sprintf("%s-%d", name, i), random(), nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	readers := map[string]struct {
		p     *principal.Principal
		reads string
		rows  int
	}{
		"alice": {tn.alice, "alice", 40},
		"amy":   {tn.amy, "amy", 40},
		"nosy":  {tn.nosy, "alice amy", 80},
		"bob":   {tn.bob, "bob", 40},
	}
	for name, rd := range readers {
		for q := 0; q < 4; q++ {
			query := random()
			var want [2]string
			for i, limit := range []int{0, rd.rows - 1, rd.rows, DefaultExactSearchMaxRows} {
				withExactSearch(t, limit)
				n := tn.st.readableRows(ctx, &tenancy{p: rd.p}, "vector_memories")
				few := compareAll(n)
				if few != (limit >= rd.rows) || n != rd.rows {
					t.Fatalf("%s reads %d rows, limit %d: exact = %v", name, rd.rows, limit, few)
				}
				mem, err := tn.st.SearchSimilar(as(rd.p), "", query, 10)
				if err != nil {
					t.Fatal(err)
				}
				docs, err := tn.st.SearchDocuments(as(rd.p), query, 10)
				if err != nil {
					t.Fatal(err)
				}
				pieces, err := tn.st.searchVectorPieces(ctx, &tenancy{p: rd.p}, normalizeEmbedding(query), 200)
				if err != nil || len(pieces) != rd.rows {
					t.Errorf("%s, limit %d: pieces of %d memories, want %d (%v)", name, limit, len(pieces), rd.rows, err)
				}
				var got [2][]string
				for _, m := range mem {
					got[0] = append(got[0], m.Content)
				}
				for _, d := range docs {
					got[1] = append(got[1], d.Document.Content)
				}
				for k := range got {
					if len(got[k]) != 10 {
						t.Errorf("%s, limit %d: %d rows", name, limit, len(got[k]))
					}
					for _, id := range got[k] {
						if !strings.Contains(rd.reads, owner[id]) {
							t.Errorf("%s, limit %d: read %s", name, limit, id)
						}
					}
					if s := strings.Join(got[k], " "); i == 0 {
						want[k] = s
					} else if s != want[k] {
						t.Errorf("%s, limit %d: %s, want %s", name, limit, s, want[k])
					}
				}
			}
		}
	}
}

// When the rows cannot be counted the search uses the index, with its filter.
func TestUncountableRowsSearchWithTheIndex(t *testing.T) {
	tn := newTenants(t)
	c := &tenancy{p: tn.alice}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n := tn.st.readableRows(ctx, c, "no such table"); n != unknownRows || compareAll(n) {
		t.Error("a failed count chose the exact search")
	}
	where := tn.st.vectorWhere(ctx, c, "no such table", "embedding", "q", 5)
	if where != c.where(exactKNNCondition("embedding", "q", 5)) {
		t.Errorf("where = %s", where)
	}
}

// An index another version built is built again once, and searches the same.
func TestRebuildVectorIndexes(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	withExactSearch(t, 0)
	if n, _, err := tn.st.RebuildVectorIndexes(ctx, true); err != nil || n != 0 {
		t.Fatalf("a new store has %d old indexes (%v)", n, err)
	}
	old := fmt.Sprintf("DEFINE INDEX OVERWRITE idx_vector_embedding ON vector_memories FIELDS embedding HNSW DIMENSION %d TYPE F32 DIST COSINE EFC 150 M 12;", EmbeddingDimension())
	if _, err := tn.st.Query(ctx, old, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if err := tn.st.IndexVector(as(tn.alice), "", fmt.Sprintf("m%02d", i), knnEmb(0.01*float64(i+1)), nil); err != nil {
			t.Fatal(err)
		}
	}
	search := func() string {
		rs, err := tn.st.SearchSimilar(as(tn.alice), "", knnQuery(), 5)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rs {
			out = append(out, r.Content)
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	before := search()
	for i, want := range []int{1, 1, 0} {
		if n, _, err := tn.st.RebuildVectorIndexes(ctx, i == 0); err != nil || n != want {
			t.Fatalf("pass %d: %d indexes, want %d (%v)", i, n, want, err)
		}
		if got := search(); got != before || got != "m00 m01 m02 m03 m04" {
			t.Errorf("pass %d: %s, want %s", i, got, before)
		}
	}
	dims, err := migrations.StoredVectorDimensions(ctx, tn.st)
	if err != nil || dims["vector_memories"] != EmbeddingDimension() {
		t.Errorf("width %d after the rebuild (%v)", dims["vector_memories"], err)
	}
}
