package main

import (
	"bytes"
	"errors"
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

	storage.ClearDegraded()
	out.Reset()
	storage.MarkDegraded(storage.DegradedV13RepairCheckFailed)
	if code := degradedExit(&out); code != 1 || !strings.Contains(out.String(), "v13-repair-check-failed") {
		t.Errorf("a failed check must exit 1 with its code, got %d %q", code, out.String())
	}
}

// TestInstructionsCarryTheRepairNotice asserts the MCP instructions end with
// the startup notice when startup found work or could not check, and only
// then, and that the notice carries a count and never an identifier.
func TestInstructionsCarryTheRepairNotice(t *testing.T) {
	t.Cleanup(storage.ClearDegraded)
	storage.ClearDegraded()
	if got := withStartupNotices("base"); got != "base" {
		t.Errorf("a healthy start must not change the instructions, got %q", got)
	}
	storage.MarkDegraded(storage.DegradedV13RepairNeeded)
	if got := withStartupNotices("base"); got != "base\n\nThe v13 memory repair has unfinished steps: run remembrances-mcp repair-v13 --dry-run" {
		t.Errorf("unexpected instructions %q", got)
	}
	storage.ClearDegraded()
	storage.MarkDegraded(storage.DegradedV13RepairCheckFailed)
	if got := withStartupNotices("base"); got != "base\n\nCould not check for hidden memories; see the log" {
		t.Errorf("a failed check must say so and not claim hidden memories, got %q", got)
	}
}

// TestRepairFailuresPrintAFixedCodeUnlessVerbose asserts the raw error,
// which can name labels, orgs and records, reaches stderr only on --verbose.
func TestRepairFailuresPrintAFixedCodeUnlessVerbose(t *testing.T) {
	err := errors.New("app_user:legacy_alice exists and belongs to org \"org:a\"")
	var quiet, loud bytes.Buffer
	reportFailure(&quiet, false, "repair-failed", err)
	reportFailure(&loud, true, "repair-failed", err)
	if strings.Contains(quiet.String(), "alice") || !strings.Contains(quiet.String(), "repair-failed (details: run with --verbose)") {
		t.Errorf("without --verbose only the code may be printed, got %q", quiet.String())
	}
	if !strings.Contains(loud.String(), "legacy_alice") {
		t.Errorf("--verbose must print the full error, got %q", loud.String())
	}
}
