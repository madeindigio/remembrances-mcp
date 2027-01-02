package migrations

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

var hnswBuildRe = regexp.MustCompile(`(?i)\bEFC\s+(\d+)\s+M\s+(\d+)\b`)

// RebuildVectorIndexes defines again, at the width it has, every vector index
// built with other parameters than hnswM and hnswEFC, and returns how many
// there are. With dryRun it only counts. The definition is replaced in one
// statement, so an interrupted run leaves the old index in place and the
// command can be run again.
func RebuildVectorIndexes(ctx context.Context, exec Executor, dryRun bool) (int, error) {
	n := 0
	for _, vi := range VectorIndexes {
		rows, err := exec.Query(ctx, fmt.Sprintf("RETURN [{ idx: (INFO FOR TABLE %s).indexes }];", vi.Table), nil)
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return n, fmt.Errorf("read the %s indexes: %w", vi.Table, err)
		}
		if len(rows) == 0 {
			continue
		}
		defs, _ := rows[0]["idx"].(map[string]interface{})
		def, _ := defs[vi.Index].(string)
		dim, ok := ParseHNSWDimension(def)
		m := hnswBuildRe.FindStringSubmatch(def)
		if !ok || (m != nil && m[1] == fmt.Sprint(hnswEFC) && m[2] == fmt.Sprint(hnswM)) {
			continue
		}
		n++
		if dryRun {
			continue
		}
		stmt := strings.Replace(hnswIndex(vi.Index, vi.Table, vi.Field, dim, false), "IF NOT EXISTS", "OVERWRITE", 1)
		if _, err := exec.Query(ctx, stmt, nil); err != nil {
			return n, fmt.Errorf("rebuild %s: %w", vi.Index, err)
		}
	}
	return n, nil
}
