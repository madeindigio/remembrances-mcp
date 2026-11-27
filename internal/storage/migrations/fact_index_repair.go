package migrations

import (
	"context"
	"fmt"
)

// LegacyFactIndex is the v1 fact index, UNIQUE (user_id, key) across the
// whole datastore. It blocks the second save of any key once the first row is
// a tombstone, and lets one org's key block another org's.
const LegacyFactIndex = "idx_kv_user_key"

// FactIndex is its replacement, scoped by tenant and validity.
const FactIndex = "idx_kv_scope_user_key"

// FactIndexStatement defines FactIndex. v14 and RepairFactIndex both use it,
// so a fresh store and a repaired one end with the same index.
const FactIndexStatement = `DEFINE INDEX IF NOT EXISTS ` + FactIndex +
	` ON kv_memories FIELDS org_id, scope, user_id, key, valid_to UNIQUE;`

// FactIndexRepairReport says what RepairFactIndex changed.
type FactIndexRepairReport struct {
	Defined       bool
	LegacyRemoved bool
}

// RepairFactIndex gives a store that reached v14 before the fact index was
// re-cut the same index pair v14 now defines: it builds FactIndex when it is
// missing, then drops LegacyFactIndex when it is present. It is idempotent and
// costs one INFO FOR TABLE when there is nothing to do.
func RepairFactIndex(ctx context.Context, exec Executor) (*FactIndexRepairReport, error) {
	report := &FactIndexRepairReport{}
	names, err := tableIndexNames(ctx, exec, "kv_memories")
	if err != nil {
		if isMissingTableError(err) {
			return report, nil
		}
		return nil, fmt.Errorf("failed to read the indexes of kv_memories: %w", err)
	}

	if !names[FactIndex] {
		if _, err := exec.Query(ctx, FactIndexStatement, nil); err != nil {
			return nil, fmt.Errorf("failed to define %s: %w", FactIndex, err)
		}
		report.Defined = true
	}
	if names[LegacyFactIndex] {
		if _, err := exec.Query(ctx, fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON kv_memories;", LegacyFactIndex), nil); err != nil {
			return nil, fmt.Errorf("failed to remove %s: %w", LegacyFactIndex, err)
		}
		report.LegacyRemoved = true
	}
	return report, nil
}
