package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/pflag"

	"github.com/madeindigio/remembrances-mcp/v2/internal/config"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
)

const rebuildIndexesUsage = `Usage: remembrances-mcp rebuild-indexes [--dry-run] [--verbose] [server flags]

Builds the vector indexes again with the parameters this version uses for a
new datastore. They find more of the memories that few others resemble, for
example the ones in a language most of the datastore is not in. It is
optional: every search works with the indexes an older version built.

It reads the same configuration as the server. It changes the indexes only,
never a memory, and can be interrupted and run again.

  --dry-run   print how many indexes would be built again and how much memory
              that needs, and write nothing
  --verbose   on failure, print the full error

It needs time and memory on the machine that runs the datastore: 100,000
memories of 1,024 dimensions took about two minutes and 2.4 GB more memory,
and 20,000 took five seconds and 300 MB. A datastore on disk can take twice
that memory. It prints an estimate of the memory
before it starts; use --dry-run to see only that.

Stop every server that uses this datastore first.

Exit codes: 0 done (or nothing to do); 1 failed; 2 bad usage; 3 the datastore
is in use (is the server running?).
`

// runRebuildIndexes is the rebuild-indexes subcommand. It prints counts only.
func runRebuildIndexes(ctx context.Context, args []string, out, errOut io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			fmt.Fprint(errOut, rebuildIndexesUsage)
			return repairExitOK
		}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(errOut, &slog.HandlerOptions{Level: slog.LevelWarn})))
	dryRun := pflag.Bool("dry-run", false, "rebuild-indexes: print what would be done and write nothing")
	verbose := pflag.Bool("verbose", false, "rebuild-indexes: print the full error on failure")
	// config.Load parses os.Args with the server's flag set.
	os.Args = append([]string{os.Args[0]}, args...)
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(errOut, "rebuild-indexes: %v\n", err)
		return repairExitUsage
	}
	fail := func(code string, err error) int {
		if *verbose {
			code = fmt.Sprintf("%s: %v", code, err)
		}
		fmt.Fprintf(errOut, "rebuild-indexes failed: %s\n", code)
		return repairExitFailed
	}
	embedded := cfg.SurrealDBURL == ""
	if embedded {
		if p, ok := embeddedStorePath(cfg.DbPath); ok && !hasDatastore(p) {
			fmt.Fprintf(errOut, "no datastore at %s\n", p)
			return repairExitFailed
		}
	}
	st := storage.NewSurrealDBStorage(&storage.ConnectionConfig{
		URL:             cfg.SurrealDBURL,
		Username:        cfg.SurrealDBUser,
		Password:        cfg.SurrealDBPass,
		DBPath:          cfg.DbPath,
		Namespace:       cfg.GetSurrealDBNamespace(),
		Database:        cfg.GetSurrealDBDatabase(),
		UseEmbeddedLibs: cfg.UseEmbeddedLibs,
		EmbeddedLibsDir: cfg.EmbeddedLibsDir,
		Timeout:         30 * time.Second,
	})
	if err := connectWithRetry(ctx, st, embedded); err != nil {
		if embedded && errors.Is(err, surrealembedded.ErrInitFailed) {
			fmt.Fprintf(errOut, "the datastore at %s is in use (is the server running?); stop every server that uses it and run rebuild-indexes again\n", cfg.DbPath)
			return repairExitInUse
		}
		return fail("connect-failed", err)
	}
	defer func() { _ = st.Close() }()
	return rebuildIndexes(ctx, st, *dryRun, out, fail)
}

func rebuildIndexes(ctx context.Context, st *storage.SurrealDBStorage, dryRun bool, out io.Writer, fail func(string, error) int) int {
	start := time.Now()
	n, memory, err := st.RebuildVectorIndexes(ctx, true)
	if err == nil && n > 0 {
		fmt.Fprintf(out, "Building %d vector indexes needs about %d MB more memory, or twice that for a datastore on disk, on the machine that runs it.\n", n, memory>>20+1)
		if !dryRun {
			n, _, err = st.RebuildVectorIndexes(ctx, false)
		}
	}
	switch {
	case err != nil:
		return fail("rebuild-failed", err)
	case n == 0:
		fmt.Fprintln(out, "Nothing to do: no vector index was built with older parameters.")
	case dryRun:
		fmt.Fprintf(out, "%d vector indexes would be built again. Nothing was written.\n", n)
	default:
		fmt.Fprintf(out, "%d vector indexes built again in %s.\n", n, time.Since(start).Round(time.Second))
	}
	return repairExitOK
}
