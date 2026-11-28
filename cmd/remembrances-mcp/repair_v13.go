package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
)

// repair-v13 exit codes.
const (
	repairExitOK      = 0
	repairExitFailed  = 1 // the repair failed or was refused, or the store could not be opened
	repairExitUsage   = 2 // bad flags or usage (the Go flag convention)
	repairExitInUse   = 3 // the datastore is in use by a server, or another process is repairing
	repairUsageHeader = `Usage: remembrances-mcp repair-v13 [--dry-run] [--yes] [datastore flags]

Recovers memories that v2.4.0 hid. Its v13 upgrade left some legacy rows
without an organisation or scope, so every read skipped them. They were never
deleted. This command attributes them to the legacy scopes v13 would have
given them: personal to their old user_id, or org-wide when they had none.

  --dry-run   print what would be repaired, per table and target scope, and
              write nothing
  --yes       run without asking; required when stdin is not a terminal
  --verbose   on failure, print the full error, which can name legacy
              labels, orgs and record ids

Stop every server that writes to this datastore first, embedded or remote:
a repair while servers are running is not supported. An embedded store also
allows one process at a time, so it cannot even be opened while a server
holds it. The repair can be interrupted and run again; it resumes where it
stopped.

Exit codes: 0 done (or nothing to do); 1 failed, refused, no datastore at
--db-path, or the datastore could not be opened (for example an outdated
store); 2 bad flags or usage; 3 the datastore is in use (is the server
running?) or another process is repairing (retry later).

Flags:
`
)

// runRepairV13 is the repair-v13 subcommand. stdin decides whether it may
// ask for confirmation; out and errOut receive the plan and the messages.
func runRepairV13(ctx context.Context, args []string, stdin io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("repair-v13", flag.ContinueOnError)
	fs.SetOutput(errOut)
	dbPath := fs.String("db-path", "", "embedded datastore path")
	url := fs.String("surrealdb-url", "", "remote SurrealDB URL")
	user := fs.String("surrealdb-user", "root", "remote SurrealDB user")
	pass := fs.String("surrealdb-pass", "root", "remote SurrealDB password")
	namespace := fs.String("surrealdb-namespace", "test", "SurrealDB namespace")
	database := fs.String("surrealdb-database", "test", "SurrealDB database")
	dimension := fs.Int("embedding-dimension", 0, "embedding vector width for rebuilt indexes (default: the width the store was built at)")
	dryRun := fs.Bool("dry-run", false, "print what would be repaired and write nothing")
	yes := fs.Bool("yes", false, "run without asking for confirmation")
	verbose := fs.Bool("verbose", false, "print the full error on failure (it can name legacy labels, orgs and records)")
	fs.Usage = func() {
		fmt.Fprint(errOut, repairUsageHeader)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return repairExitOK
		}
		return repairExitUsage
	}
	if *dbPath == "" && *url == "" {
		fmt.Fprintln(errOut, "either --db-path or --surrealdb-url must be provided")
		return repairExitUsage
	}
	// A dry run must never create a store, and a repair must not run against
	// a path that holds none: the embedded engine creates a store on open, so
	// refuse a path without one (missing, an empty directory, or a directory
	// without the engine's files) before opening it.
	if *url == "" {
		if p, ok := embeddedStorePath(*dbPath); ok && !hasDatastore(p) {
			fmt.Fprintf(errOut, "no datastore at %s\n", p)
			return repairExitFailed
		}
	}
	st := storage.NewSurrealDBStorage(&storage.ConnectionConfig{
		URL:             *url,
		Username:        *user,
		Password:        *pass,
		DBPath:          *dbPath,
		Namespace:       *namespace,
		Database:        *database,
		UseEmbeddedLibs: true,
		Timeout:         30 * time.Second,
	})
	if err := connectWithRetry(ctx, st, *url == ""); err != nil {
		if *url == "" && errors.Is(err, surrealembedded.ErrInitFailed) {
			// The store exists (checked above) and the engine's open keeps
			// failing after the retries: the embedded engine allows one
			// process at a time, and this is how its lock refusal surfaces.
			fmt.Fprintf(errOut, "the datastore at %s is in use (is the server running?); stop every server that uses it and run repair-v13 again\n", *dbPath)
			if *verbose {
				fmt.Fprintf(errOut, "details: %v\n", err)
			}
			return repairExitInUse
		}
		// Anything else, including a store too old for this engine.
		code := "connect-failed"
		if errors.Is(err, storage.ErrOutdatedDatastore) {
			code = "outdated-datastore"
		}
		reportFailure(errOut, *verbose, code, err)
		return repairExitFailed
	}
	defer func() { _ = st.Close() }()

	// Indexes the repair rebuilds are rendered at the store's own width.
	if _, err := adoptStoreDimension(ctx, st, *dimension); err != nil {
		reportFailure(errOut, *verbose, storage.CodeEmbeddingDimensionMismatch, err)
		return repairExitFailed
	}
	if *dimension > 0 {
		if err := st.CheckEmbeddingDimension(ctx); err != nil {
			reportFailure(errOut, *verbose, storage.CodeEmbeddingDimensionMismatch, err)
			return repairExitFailed
		}
	}

	version, err := st.SchemaVersion(ctx)
	if err != nil {
		reportFailure(errOut, *verbose, "schema-version-unreadable", err)
		return repairExitFailed
	}
	if version < storage.TargetSchemaVersion {
		fmt.Fprintf(errOut, "the datastore is at schema version %d; run remembrances-mcp migrate first (it brings it to %d)\n",
			version, storage.TargetSchemaVersion)
		return repairExitFailed
	}

	plan, err := st.PlanV13Repair(ctx)
	if err != nil {
		reportFailure(errOut, *verbose, "plan-failed", err)
		return repairExitFailed
	}
	printRepairPlan(out, plan)

	if *dryRun {
		fmt.Fprintln(out, "Nothing was written. Re-run without --dry-run to apply.")
		return repairExitOK
	}
	if !plan.Repairable() {
		if len(plan.Quarantined) > 0 {
			fmt.Fprintln(out, "Nothing the repair can change: the hidden rows above belong to quarantined labels and need manual attention.")
		} else {
			fmt.Fprintln(out, "Nothing to repair.")
		}
		return repairExitOK
	}
	if !*yes {
		if !isTerminal(stdin) {
			fmt.Fprintln(errOut, "stdin is not a terminal: pass --yes to run the repair")
			return repairExitFailed
		}
		fmt.Fprint(out, "Stop every server that writes to this datastore first. Apply this repair? [y/N] ")
		answer, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Not applied.")
			return repairExitFailed
		}
	}

	// The fact index re-cut, when still owed, runs inside RepairV13 under
	// the same lease as every other write.
	report, err := st.RepairV13(ctx)
	if err != nil {
		reportFailure(errOut, *verbose, "repair-failed", err)
		fmt.Fprintln(errOut, "It can be run again: it resumes where it stopped.")
		return repairExitFailed
	}
	if report.Busy {
		fmt.Fprintln(errOut, "another process is repairing this datastore; retry later")
		return repairExitInUse
	}
	recovered := 0
	for _, n := range report.StrandedRows {
		recovered += n
	}
	fmt.Fprintf(out, "Repaired: %d rows recovered, %d principals created, %d facts and %d documents superseded, %d indexes rebuilt.\n",
		recovered, report.PrincipalsCreated, report.SupersededFacts, report.SupersededDocuments, len(report.IndexesRebuilt))
	if report.FactIndexRecut {
		fmt.Fprintln(out, "The fact index was re-cut.")
	}
	if len(report.Quarantined) > 0 {
		fmt.Fprintf(out, "%d labels were left untouched (quarantined); see the plan above.\n", len(report.Quarantined))
	}
	return repairExitOK
}

// reportFailure prints a fixed failure code and, only with --verbose, the
// full error: an error can name legacy labels, orgs and record ids, so it is
// shown only when the operator asks for it.
func reportFailure(w io.Writer, verbose bool, code string, err error) {
	if verbose {
		fmt.Fprintf(w, "repair-v13 failed: %s: %v\n", code, err)
		return
	}
	fmt.Fprintf(w, "repair-v13 failed: %s (details: run with --verbose)\n", code)
}

// embeddedStorePath returns the filesystem path an embedded --db-path names,
// and false for the in-memory store, which has none.
func embeddedStorePath(dbPath string) (string, bool) {
	p := strings.TrimSpace(dbPath)
	if p == "" || p == "memory" || p == "memory://" {
		return "", false
	}
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+len("://"):]
	}
	return p, p != ""
}

// hasDatastore reports whether path holds an embedded datastore the 3.2
// engine wrote: RocksDB (a plain path or rocksdb://) keeps a CURRENT file,
// SurrealKV (surrealkv://) a manifest directory. A missing path, an empty
// directory or one without either is not a datastore.
func hasDatastore(path string) bool {
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return false
	}
	if info, err := os.Stat(filepath.Join(path, "CURRENT")); err == nil && !info.IsDir() {
		return true
	}
	if info, err := os.Stat(filepath.Join(path, "manifest")); err == nil && info.IsDir() {
		return true
	}
	return false
}

// connectWithRetry connects, retrying an embedded open for a couple of
// seconds: the embedded engine releases its store asynchronously after a
// close, so a server that has just stopped can still hold it for a moment.
func connectWithRetry(ctx context.Context, st *storage.SurrealDBStorage, embedded bool) error {
	attempts := 1
	if embedded {
		attempts = 10
	}
	var err error
	for i := 0; i < attempts; i++ {
		if err = st.Connect(ctx); err == nil {
			return nil
		}
		if i < attempts-1 {
			time.Sleep(250 * time.Millisecond)
		}
	}
	return err
}

// printRepairPlan prints the plan: counts, labels and table names only.
func printRepairPlan(w io.Writer, p *migrations.V13RepairPlan) {
	cutoff := p.Cutoff
	if cutoff == "" {
		cutoff = "not recorded yet (the first repair run records its start time)"
	}
	fmt.Fprintf(w, "v13 repair plan (rows created before %s)\n", cutoff)
	if p.Total() == 0 {
		fmt.Fprintln(w, "  hidden rows to recover: none")
	} else {
		fmt.Fprintf(w, "  hidden rows to recover: %d\n", p.Total())
		for _, table := range p.SortedTables() {
			for _, scope := range sortedKeys(p.Rows[table]) {
				fmt.Fprintf(w, "    %-20s -> %-40s %d\n", table, scope, p.Rows[table][scope])
			}
		}
	}
	if len(p.Quarantined) > 0 {
		fmt.Fprintln(w, "  labels left untouched (quarantined):")
		for _, uid := range sortedKeys(p.Quarantined) {
			fmt.Fprintf(w, "    %-32s %d rows: %s\n", uid, p.Quarantined[uid], p.QuarantineReasons[uid])
		}
	}
	for _, table := range sortedKeys(p.LeftAfterCutoff) {
		fmt.Fprintf(w, "  left alone, created after the cutoff: %s %d\n", table, p.LeftAfterCutoff[table])
	}
	if p.Detailed {
		fmt.Fprintf(w, "  facts superseded by a newer save of the same key: %d\n", p.WouldSupersedeFacts)
		fmt.Fprintf(w, "  documents superseded by a newer save of the same path: %d\n", p.WouldSupersedeDocuments)
		fmt.Fprintf(w, "  duplicate vectors invalidated: %d\n", p.WouldDeduplicateVectors)
	}
	for _, step := range p.PendingSteps {
		fmt.Fprintf(w, "  pending from an interrupted run: %s\n", step)
	}
	for _, index := range p.MissingIndexes {
		fmt.Fprintf(w, "  missing index to rebuild: %s\n", index)
	}
	switch {
	case p.FactIndexDefine && p.FactIndexRemoveLegacy:
		fmt.Fprintf(w, "  fact index: define %s and remove %s\n", migrations.FactIndex, migrations.LegacyFactIndex)
	case p.FactIndexDefine:
		fmt.Fprintf(w, "  fact index: define %s\n", migrations.FactIndex)
	case p.FactIndexRemoveLegacy:
		fmt.Fprintf(w, "  fact index: remove %s\n", migrations.LegacyFactIndex)
	default:
		fmt.Fprintln(w, "  fact index: up to date")
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// isTerminal reports whether r is an interactive terminal.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
