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
// it gets slower the smaller the caller's share is. Comparing every row
// depends only on how many the caller reads, and never misses one. Times with
// 1,024 dimensions on the embedded engine, exact against index:
//
//	rows read    of 20,140        of 100,140
//	 1,000                        30, 1,900 ms
//	 5,000       133, 114 ms      108, 613 ms
//	 8,400       159, 99 ms
//	12,000                        200, 442 ms
//
// (At 100,140 the index of the first two rows had M 12 and EFC 150; the one of
// the last, the current parameters, which took 348 ms with the old ones.)
//
// So the break-even grows with the store. 10,000 costs a small one some tens
// of milliseconds and saves a large one several hundred.
const DefaultExactSearchMaxRows = 10000

var exactSearchMaxRows atomic.Int64

func init() { exactSearchMaxRows.Store(DefaultExactSearchMaxRows) }

// SetExactSearchMaxRows changes DefaultExactSearchMaxRows for the process. 0
// or less always uses the index.
func SetExactSearchMaxRows(n int) { exactSearchMaxRows.Store(int64(n)) }

// VectorSearchPlan tells how a search reads for a caller that reads n live rows
// of a table, or a negative number when the count failed: it compares them all
// (exact), or asks the HNSW index for ef candidates. A module that writes its
// own search uses it to follow the same rule, with the same setting. The core
// does not count for a caller with more than 32 read scopes, so pass a negative
// number for one.
func VectorSearchPlan(n int) (exact bool, ef int) {
	if n < 0 {
		n = unknownRows
	}
	return compareAll(n), searchEF(n)
}

// vectorWhere renders the WHERE clause of a search for the k rows of table
// nearest to $param by field. The query must end in ORDER BY the similarity
// and LIMIT k. Both forms have the filter of t.where(); they differ in how they
// find the nearest rows: every readable one compared, or the HNSW index, which
// can miss some. A zero vector (a row without text) has no cosine and takes a
// place among the k of the index; compared one by one it ranks last.
func (s *SurrealDBStorage) vectorWhere(ctx context.Context, t *tenancy, table, field, param string, k int) string {
	n := s.readableRows(ctx, t, table)
	if compareAll(n) {
		return t.whereByScope()
	}
	return t.where(knnCondition(table, field, param, k, searchEF(n)))
}

// unknownRows is what readableRows answers when it cannot count.
const unknownRows = -1

// compareAll tells whether a caller that reads n rows gets them all compared.
func compareAll(n int) bool {
	most := exactSearchMaxRows.Load()
	return most > 0 && n != unknownRows && int64(n) <= most
}

// searchEF is how many candidates the HNSW index keeps for a caller that reads
// n rows. With too few it misses the rows that few others resemble, and the
// more rows there are the more it needs: for 140 Spanish texts among 100,000
// English ones, with 1,024 dimensions, it found 96.3% of the ten nearest with
// 500 (122 ms), 98.3% with 1,000 (172 ms) and 99.8% with 2,000 (272 ms).
func searchEF(n int) int {
	return min(max(n/100, knnEF), 4*knnEF)
}

// readableRows counts the live rows of table the caller reads, with the filter
// of the search. The scope index answers without reading the rows (1 to 3 ms
// in the same measurements). When the count fails, or the caller has too many
// scopes for that index, it is unknownRows: the search then uses the vector
// index, with the same filter.
func (s *SurrealDBStorage) readableRows(ctx context.Context, t *tenancy, table string) int {
	if len(t.p.ReadScopes()) > maxScopeBranches {
		return unknownRows
	}
	res, err := s.query(ctx, fmt.Sprintf("SELECT count() AS count FROM %s %s GROUP ALL", table, t.whereByScope()), t.params(nil))
	if err != nil || res == nil || len(*res) == 0 || (*res)[0].Status != "OK" {
		slog.Debug("could not count the readable rows, searching with the vector index", "table", table)
		return unknownRows
	}
	if len((*res)[0].Result) == 0 {
		return 0
	}
	n, err := ToInt((*res)[0].Result[0]["count"])
	if err != nil {
		return unknownRows
	}
	return n
}

// RebuildVectorIndexes defines again every vector index that was built with
// other parameters than the current ones, and returns how many. It is
// operator-run (`remembrances-mcp rebuild-indexes`); startup never calls it.
func (s *SurrealDBStorage) RebuildVectorIndexes(ctx context.Context, dryRun bool) (n int, memory int64, err error) {
	return migrations.RebuildVectorIndexes(ctx, s, dryRun)
}
