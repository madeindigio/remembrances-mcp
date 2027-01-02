package migrations

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var hnswBuildRe = regexp.MustCompile(`(?i)\bEFC\s+(\d+)\s+M\s+(\d+)\b`)

// rebuildPoll is how often RebuildVectorIndexes asks whether an index is built.
const rebuildPoll = 200 * time.Millisecond

// RebuildVectorIndexes defines again, at the width it has, every vector index
// built with other parameters than hnswM and hnswEFC, and returns how many
// there are. With dryRun it only counts.
//
// The engine builds in the background and this waits, because a remote client
// gives up on one long statement. It also waits for an index that already has
// the current parameters, so that running it again after an interruption ends
// with every index built.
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
		if !ok {
			continue
		}
		m := hnswBuildRe.FindStringSubmatch(def)
		old := m == nil || m[1] != fmt.Sprint(hnswEFC) || m[2] != fmt.Sprint(hnswM)
		if old {
			n++
		}
		if dryRun {
			continue
		}
		if old {
			stmt := strings.Replace(hnswIndex(vi.Index, vi.Table, vi.Field, dim, true), "IF NOT EXISTS", "OVERWRITE", 1)
			if _, err := exec.Query(ctx, stmt, nil); err != nil {
				return n, fmt.Errorf("rebuild %s: %w", vi.Index, err)
			}
		}
		if err := waitForIndex(ctx, exec, vi.Index, vi.Table); err != nil {
			return n, err
		}
	}
	return n, nil
}

// waitForIndex returns when the engine has built index and tidied it up.
func waitForIndex(ctx context.Context, exec Executor, index, table string) error {
	for {
		rows, err := exec.Query(ctx, fmt.Sprintf("RETURN [{ b: (INFO FOR INDEX %s ON %s).building }];", index, table), nil)
		if err != nil {
			return fmt.Errorf("read the state of %s: %w", index, err)
		}
		var b map[string]interface{}
		if len(rows) > 0 {
			b, _ = rows[0]["b"].(map[string]interface{})
		}
		status, _ := b["status"].(string)
		if tidying, _ := b["compacting"].(bool); !tidying && (status == "ready" || status == "") {
			return nil
		}
		if status == "error" || status == "aborted" {
			return fmt.Errorf("rebuild %s: the engine reports %s", index, status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rebuildPoll):
		}
	}
}
