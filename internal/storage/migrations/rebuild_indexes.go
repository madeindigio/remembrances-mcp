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

// rebuildBytesPerValue is how much more memory the engine needs while it builds
// an index, for each number in its vectors: measured with 100,140 rows, 23
// bytes with 1,024 dimensions and 24 with 768; with 20,140 rows, 15. That was an
// engine in memory: one on disk also caches what it reads, and took 32 to 50.
const rebuildBytesPerValue = 24

// RebuildVectorIndexes defines again, at the width it has, every vector index
// built with other parameters than hnswM and hnswEFC, and returns how many
// there are. With dryRun it only counts, and estimates how many bytes of memory
// the engine needs to build them.
//
// The engine builds in the background and this waits, because a remote client
// gives up on one long statement. An index whose build did not finish counts
// as old whatever its parameters: an embedded engine that was killed does not
// go on with it. So running this again after an interruption ends with every
// index built.
func RebuildVectorIndexes(ctx context.Context, exec Executor, dryRun bool) (n int, memory int64, err error) {
	for _, vi := range VectorIndexes {
		rows, err := exec.Query(ctx, fmt.Sprintf("RETURN [{ idx: (INFO FOR TABLE %s).indexes }];", vi.Table), nil)
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return n, memory, fmt.Errorf("read the %s indexes: %w", vi.Table, err)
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
		status, _, err := indexState(ctx, exec, vi.Index, vi.Table)
		if err != nil {
			return n, memory, err
		}
		old := m == nil || m[1] != fmt.Sprint(hnswEFC) || m[2] != fmt.Sprint(hnswM) || (status != "" && status != "ready")
		if old {
			n++
		}
		if dryRun && old {
			rows, err := exec.Query(ctx, fmt.Sprintf("SELECT count() AS count FROM %s GROUP ALL;", vi.Table), nil)
			if err != nil {
				return n, memory, fmt.Errorf("count %s: %w", vi.Table, err)
			}
			if len(rows) > 0 {
				count, err := toInt(rows[0]["count"])
				if err != nil {
					return n, memory, fmt.Errorf("count %s: %w", vi.Table, err)
				}
				memory += int64(count) * int64(dim) * rebuildBytesPerValue
			}
		}
		if dryRun {
			continue
		}
		if old {
			stmt := strings.Replace(hnswIndex(vi.Index, vi.Table, vi.Field, dim, true), "IF NOT EXISTS", "OVERWRITE", 1)
			if _, err := exec.Query(ctx, stmt, nil); err != nil {
				return n, memory, fmt.Errorf("rebuild %s: %w", vi.Index, err)
			}
		}
		if err := waitForIndex(ctx, exec, vi.Index, vi.Table); err != nil {
			return n, memory, err
		}
	}
	return n, memory, nil
}

// indexState reads the build status of an index, "" when the engine has none
// to tell, and whether it is still tidying the index up.
func indexState(ctx context.Context, exec Executor, index, table string) (status string, tidying bool, err error) {
	rows, err := exec.Query(ctx, fmt.Sprintf("RETURN [{ b: (INFO FOR INDEX %s ON %s).building }];", index, table), nil)
	if err != nil {
		return "", false, fmt.Errorf("read the state of %s: %w", index, err)
	}
	if len(rows) > 0 {
		if b, ok := rows[0]["b"].(map[string]interface{}); ok {
			status, _ = b["status"].(string)
			tidying, _ = b["compacting"].(bool)
		}
	}
	return status, tidying, nil
}

// waitForIndex returns when the engine has built index and tidied it up.
func waitForIndex(ctx context.Context, exec Executor, index, table string) error {
	for {
		status, tidying, err := indexState(ctx, exec, index, table)
		switch {
		case err != nil:
			return err
		case status == "error" || status == "aborted":
			return fmt.Errorf("rebuild %s: the engine reports %s", index, status)
		case !tidying && (status == "ready" || status == ""):
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rebuildPoll):
		}
	}
}
