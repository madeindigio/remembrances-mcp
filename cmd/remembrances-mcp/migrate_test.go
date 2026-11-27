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

	storage.ClearDegraded()
	out.Reset()
	storage.MarkDegraded(storage.DegradedV13RepairNeeded)
	if code := degradedExit(&out); code != 0 || !strings.Contains(out.String(), "repair-v13 --dry-run") {
		t.Errorf("a pending repair is a notice, not a failure: got %d %q", code, out.String())
	}
}

// TestInstructionsCarryTheRepairNotice asserts the MCP instructions end with
// the repair notice when startup found hidden memories, and only then.
func TestInstructionsCarryTheRepairNotice(t *testing.T) {
	t.Cleanup(storage.ClearDegraded)
	storage.ClearDegraded()
	if got := withStartupNotices("base"); got != "base" {
		t.Errorf("a healthy start must not change the instructions, got %q", got)
	}
	storage.MarkDegraded(storage.DegradedV13RepairNeeded)
	if got := withStartupNotices("base"); got != "base\n\n"+storage.V13RepairNotice {
		t.Errorf("the instructions must end with the notice, got %q", got)
	}
}
