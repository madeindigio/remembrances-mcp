package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// DefaultExactSearchMaxRows is how many rows a caller may read for a vector
// search to compare all of them instead of using the HNSW index.
//
// The index finds candidates in the whole table and filters them by scope, so
// it gets slower the smaller the caller's share is, and comparing every row
// gets slower the larger it is. With 20,140 memories (768 and 1,024
// dimensions, embedded engine) the exact search took about 6 ms for 200 rows
// against 600 ms for the index, and 70 to 130 ms for 5,000 rows against 100 to
// 140 ms. The exact search also never misses a row.
const DefaultExactSearchMaxRows = 5000

var exactSearchMaxRows atomic.Int64

func init() { exactSearchMaxRows.Store(DefaultExactSearchMaxRows) }

// SetExactSearchMaxRows changes DefaultExactSearchMaxRows for the process. 0
// or less always uses the index.
func SetExactSearchMaxRows(n int) { exactSearchMaxRows.Store(int64(n)) }

// vectorWhere renders the WHERE clause of a search for the k rows of table
// nearest to $param by field. The query must end in ORDER BY the similarity
// and LIMIT k. Both forms have the filter of t.where(); they differ in how they
// find the nearest rows: every readable one compared, or the HNSW index, which
// can miss some. A zero vector (a row without text) has no cosine and takes a
// place among the k of the index; compared one by one it ranks last.
func (s *SurrealDBStorage) vectorWhere(ctx context.Context, t *tenancy, table, field, param string, k int) string {
	if s.fewReadableRows(ctx, t, table) {
		return t.whereByScope()
	}
	return t.where(knnCondition(table, field, param, k))
}

// fewReadableRows tells whether the caller reads at most exactSearchMaxRows
// live rows of table. The count uses the filter of the search and is answered
// by the scope index without reading the rows (about 1 ms for 5,000). When it
// fails, or the caller has too many scopes for that index, the answer is no:
// the search then uses the vector index, with the same filter.
func (s *SurrealDBStorage) fewReadableRows(ctx context.Context, t *tenancy, table string) bool {
	most := exactSearchMaxRows.Load()
	if most <= 0 || len(t.p.ReadScopes()) > maxScopeBranches {
		return false
	}
	res, err := s.query(ctx, fmt.Sprintf("SELECT count() AS count FROM %s %s GROUP ALL", table, t.whereByScope()), t.params(nil))
	if err != nil || res == nil || len(*res) == 0 || (*res)[0].Status != "OK" {
		slog.Debug("could not count the readable rows, searching with the vector index", "table", table)
		return false
	}
	if len((*res)[0].Result) == 0 {
		return true
	}
	n, err := ToInt((*res)[0].Result[0]["count"])
	return err == nil && int64(n) <= most
}

// RebuildVectorIndexes defines again every vector index that was built with
// other parameters than the current ones, and returns how many. It is
// operator-run (`remembrances-mcp rebuild-indexes`); startup never calls it.
func (s *SurrealDBStorage) RebuildVectorIndexes(ctx context.Context, dryRun bool) (int, error) {
	return migrations.RebuildVectorIndexes(ctx, s, dryRun)
}
