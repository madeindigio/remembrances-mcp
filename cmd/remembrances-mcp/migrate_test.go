package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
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
	storage.MarkDegraded(storage.DegradedNewerSchema)
	if code := degradedExit(&out); code != 0 || out.Len() != 0 {
		t.Errorf("a newer schema is no failure: got %d %q", code, out.String())
	}
	storage.MarkDegraded(storage.DegradedFactIndexRepair)
	if code := degradedExit(&out); code != 1 || !strings.Contains(out.String(), "degraded: fact-index-repair\n") {
		t.Errorf("a failed repair in a newer schema must exit 1, got %d %q", code, out.String())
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

// TestRepairV13RefusesAPathWithoutADatastore asserts a dry run (or a repair)
// against a --db-path that holds no datastore refuses before opening it, so
// it never creates one: a missing path, an empty directory, and a directory
// without the engine's files.
func TestRepairV13RefusesAPathWithoutADatastore(t *testing.T) {
	base := t.TempDir()
	missing := base + "/does-not-exist.db"
	empty := base + "/empty.db"
	other := base + "/other.db"
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other+"/notes.txt", []byte("not a store"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		args []string
	}{
		{missing, []string{"--db-path", missing, "--dry-run"}},
		{missing, []string{"--db-path", "surrealkv://" + missing, "--dry-run"}},
		{missing, []string{"--db-path", missing, "--yes"}},
		{empty, []string{"--db-path", empty, "--dry-run"}},
		{other, []string{"--db-path", "rocksdb://" + other, "--dry-run"}},
	} {
		var out, errOut bytes.Buffer
		code := runRepairV13(context.Background(), c.args, strings.NewReader(""), &out, &errOut)
		if code != 1 || !strings.Contains(errOut.String(), "no datastore at "+c.path) {
			t.Errorf("%v: expected exit 1 and \"no datastore at\", got %d %q", c.args, code, errOut.String())
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("a store was created at %s", missing)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Errorf("files were written into the empty directory: %v", entries)
	}

	// The markers the 3.2 engine writes.
	rocks, kv := base+"/rocks.db", base+"/kv.db"
	_ = os.MkdirAll(rocks, 0o755)
	_ = os.WriteFile(rocks+"/CURRENT", []byte("MANIFEST-000005\n"), 0o644)
	_ = os.MkdirAll(kv+"/manifest", 0o755)
	if !hasDatastore(rocks) || !hasDatastore(kv) {
		t.Error("a RocksDB CURRENT file or a SurrealKV manifest directory marks a datastore")
	}
}

// TestRepairV13UsageErrorsExitTwo follows the Go flag convention.
func TestRepairV13UsageErrorsExitTwo(t *testing.T) {
	for _, args := range [][]string{{"--no-such-flag"}, {"--dry-run"}} {
		var out, errOut bytes.Buffer
		if code := runRepairV13(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 2 {
			t.Errorf("%v: expected exit 2, got %d", args, code)
		}
	}
}

func TestReembedAsksForWhatIsLeft(t *testing.T) {
	plan := &migrations.ReembedPlan{Tables: []migrations.ReembedTablePlan{{Table: "events", Done: true}}}
	if got := reembedQuestion(plan); got != "Migrate the schema now?" {
		t.Error(got)
	}
	plan.Tables[0].Done = false
	if got := reembedQuestion(plan); got != "Re-embed now?" {
		t.Error(got)
	}
}
