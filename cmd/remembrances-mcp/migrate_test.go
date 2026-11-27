package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// TestMigrateFailsWhenARepairFailed asserts `migrate` exits 1 and prints
// only the fixed degraded codes when a startup repair failed.
func TestMigrateFailsWhenARepairFailed(t *testing.T) {
	t.Cleanup(storage.ClearDegraded)
	storage.ClearDegraded()

	var out bytes.Buffer
	if code := degradedExit(&out); code != 0 || out.Len() != 0 {
		t.Fatalf("a clean run must exit 0 silently, got %d %q", code, out.String())
	}
	storage.MarkDegraded(storage.DegradedV13Repair)
	if code := degradedExit(&out); code != 1 {
		t.Errorf("a failed repair must exit 1, got %d", code)
	}
	if !strings.Contains(out.String(), "degraded: v13-repair") {
		t.Errorf("the codes must be printed, got %q", out.String())
	}
}
