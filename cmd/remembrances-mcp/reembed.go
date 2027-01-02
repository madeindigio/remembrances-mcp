package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/madeindigio/remembrances-mcp/v2/internal/config"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

const reembedUsageHeader = `Usage: remembrances-mcp reembed [--dry-run] [--yes] [--verbose] [server flags]

Re-embeds the datastore at the width the configured embedding model
produces, for a store built with another model. The server refuses such a
store at startup (embedding-dimension-mismatch); this is the way out.
It also builds the vectors again when a GGUF model asks for another pooling
than they have (gguf-pooling-differs at startup); the server keeps the old
one until then.

It reads the same configuration as the server (--config, the standard
config file, GOMEM_* variables and the server flags): the datastore and the
embedding model to re-embed with.

  --dry-run     print what would be done, per table, and write nothing
  --yes         run without asking; required when stdin is not a terminal
  --verbose     on failure, print the full error, which can name records
  --batch-size  rows embedded per call (default 32)

Per vector table it drops the HNSW index, re-embeds every row from the text
the store keeps (memories, events and knowledge base chunks), then defines
the index at the new width. Long memories and events also get their search
pieces (one vector per piece, so a search finds them by their best-matching
piece); this runs at the same width too, for memories stored before v18,
and rebuilds the pieces of rows cut at another --chunk-size. Rows without
text (the model refuses an empty text) are skipped and counted; they hold
a zero vector. Code embeddings are not kept as text: they are
cleared and the indexed files are marked changed, so re-index each code
project (code_index_project) afterwards.

Stop every server that uses this datastore first. The run can be
interrupted and run again; it resumes where it stopped. Take a backup
first (surreal export): re-embedding replaces every stored vector.

Exit codes: 0 done (or nothing to do); 1 failed or refused; 2 bad usage;
3 the datastore is in use (is the server running?).
`

// reembedOptions are the reembed flags the core reads.
type reembedOptions struct {
	DryRun    bool
	Yes       bool
	Verbose   bool
	BatchSize int
	// Dimension is the GOMEM_EMBEDDING_DIMENSION override; 0 measures it.
	Dimension int
	// Pooling is how the GGUF models pool against the vectors of the store.
	Pooling poolingPlan
}

// runReembedCommand is the reembed subcommand: it loads the server
// configuration (so the same datastore and model are used), opens the store
// and the embedders, and runs reembedStore.
func runReembedCommand(ctx context.Context, args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			fmt.Fprint(os.Stderr, reembedUsageHeader)
			return repairExitOK
		}
	}
	// The storage layer logs migrations at info; the CLI's own output is
	// what the operator reads.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))

	dryRun := pflag.Bool("dry-run", false, "reembed: print what would be done and write nothing")
	yes := pflag.Bool("yes", false, "reembed: run without asking for confirmation")
	verbose := pflag.Bool("verbose", false, "reembed: print the full error on failure")
	batch := pflag.Int("batch-size", 32, "reembed: rows embedded per call")
	// config.Load parses os.Args with the server's flag set.
	os.Args = append([]string{os.Args[0]}, args...)
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "reembed: %v\n", err)
		return repairExitUsage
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
	embedded := cfg.SurrealDBURL == ""
	if embedded {
		if p, ok := embeddedStorePath(cfg.DbPath); ok && !hasDatastore(p) {
			fmt.Fprintf(os.Stderr, "no datastore at %s\n", p)
			return repairExitFailed
		}
	}
	if err := connectWithRetry(ctx, st, embedded); err != nil {
		if embedded && errors.Is(err, surrealembedded.ErrInitFailed) {
			fmt.Fprintf(os.Stderr, "the datastore at %s is in use (is the server running?); stop every server that uses it and run reembed again\n", cfg.DbPath)
			return repairExitInUse
		}
		reembedFailure(os.Stderr, *verbose, "connect-failed", err)
		return repairExitFailed
	}
	defer func() { _ = st.Close() }()

	pooling, err := planPooling(ctx, cfg, st)
	if err != nil {
		reembedFailure(os.Stderr, *verbose, "pooling-unreadable", err)
		return repairExitFailed
	}
	cfg.GGUFPooling, cfg.CodeGGUFPooling = pooling.want.Text, pooling.want.Code

	// Created after Connect, as the server does: Connect extracts the
	// embedded libraries a local model loads.
	emb, err := embedder.NewEmbedderFromMainConfig(cfg)
	if err != nil {
		reembedFailure(os.Stderr, *verbose, "embedder-failed", err)
		return repairExitFailed
	}
	// The pieces are cut as the server cuts them.
	embedder.ConfigurePieces(emb, cfg.GetChunkSize(), cfg.GetChunkOverlap())
	codeEmb, err := embedder.NewCodeEmbedderFromMainConfig(cfg)
	if err != nil {
		reembedFailure(os.Stderr, *verbose, "embedder-failed", err)
		return repairExitFailed
	}
	return reembedStore(ctx, st, emb, codeEmb, reembedOptions{
		DryRun: *dryRun, Yes: *yes, Verbose: *verbose, BatchSize: *batch, Dimension: cfg.GetEmbeddingDimension(),
		Pooling: pooling,
	}, os.Stdin, os.Stdout, os.Stderr)
}

// reembedStore is the reembed command on an open store. codeEmb is the
// distinct code embedder, nil when none is configured. out gets the plan and
// the result (table names and counts only), errOut the messages.
func reembedStore(ctx context.Context, st *storage.SurrealDBStorage, emb, codeEmb embedder.Embedder,
	o reembedOptions, stdin io.Reader, out, errOut io.Writer) int {
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		reembedFailure(errOut, o.Verbose, "schema-version-unreadable", err)
		return repairExitFailed
	}
	if version < storage.TargetSchemaVersion {
		fmt.Fprintf(errOut, "the datastore is at schema version %d; run remembrances-mcp migrate first (it brings it to %d at the store's own width)\n",
			version, storage.TargetSchemaVersion)
		return repairExitFailed
	}

	dim, _, err := resolveEmbeddingDimension(ctx, o.Dimension, emb, codeEmb, nil)
	if err != nil {
		code := codeEmbeddingDimensionProbeFailed
		if errors.Is(err, storage.ErrEmbeddingDimensionMismatch) {
			code = storage.CodeEmbeddingDimensionMismatch
		}
		reembedFailure(errOut, o.Verbose, code, err)
		return repairExitFailed
	}
	storage.SetEmbeddingDimension(dim)

	pieceSize := embedder.PieceSizeOf(emb)
	pieceCount := reembedPieceCountFunc(emb)
	plan, err := st.PlanReembedCounted(ctx, dim, pieceSize, pieceCount)
	if err != nil {
		reembedFailure(errOut, o.Verbose, "plan-failed", err)
		return repairExitFailed
	}
	printReembedPlan(out, plan)
	repool := o.Pooling.differs() || o.Pooling.state.Rebuilding()
	if repool {
		if o.Pooling.state.Rebuilding() {
			fmt.Fprintln(out, "  pooling: an earlier run did not finish; this one goes on.")
		} else {
			fmt.Fprintf(out, "  pooling: %s. Those vectors are all built again, whatever the table above counts.\n", o.Pooling.notice())
		}
	}
	if !repool && !plan.Pending() {
		fmt.Fprintf(out, "Nothing to re-embed: every vector table is at %d and every long memory and event has its pieces.\n", dim)
		return repairExitOK
	}
	if o.DryRun {
		fmt.Fprintln(out, "Nothing was written. Re-run without --dry-run to apply.")
		return repairExitOK
	}
	if !o.Yes {
		if !isTerminal(stdin) {
			fmt.Fprintln(errOut, "stdin is not a terminal: pass --yes to run reembed")
			return repairExitFailed
		}
		fmt.Fprint(out, "Stop every server that uses this datastore and take a backup first. Re-embed now? [y/N] ")
		answer, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Not applied.")
			return repairExitFailed
		}
	}

	if repool {
		if err := st.ClearForPooling(ctx, dim, o.Pooling.want, o.Pooling.text, o.Pooling.code); err != nil {
			reembedFailure(errOut, o.Verbose, "pooling-clear-failed", err)
			fmt.Fprintln(errOut, "It can be run again: it resumes where it stopped.")
			return repairExitFailed
		}
	}

	report, err := st.Reembed(ctx, migrations.ReembedOptions{
		Dimension:  dim,
		BatchSize:  o.BatchSize,
		Embed:      reembedFunc(emb),
		Pieces:     reembedPiecesFunc(emb),
		PieceSize:  pieceSize,
		PieceCount: pieceCount,
	})
	if err != nil {
		printReembedReport(out, report)
		code := "reembed-failed"
		for _, known := range []error{migrations.ErrReembedEmbedFailed, migrations.ErrReembedWidth, migrations.ErrReembedNoProgress} {
			if errors.Is(err, known) {
				code = known.Error()
			}
		}
		reembedFailure(errOut, o.Verbose, code, err)
		fmt.Fprintln(errOut, "It can be run again: it resumes where it stopped.")
		return repairExitFailed
	}
	printReembedReport(out, report)
	if err := st.CheckEmbeddingDimension(ctx); err != nil {
		reembedFailure(errOut, o.Verbose, storage.CodeReembedIncomplete, err)
		return repairExitFailed
	}
	newText, newCode := o.Pooling.text || o.Pooling.state.RebuildText, o.Pooling.code || o.Pooling.state.RebuildCode
	recodeNeeded := newCode
	for _, t := range plan.Tables {
		newText = newText || (!t.Done && t.Mode == migrations.ReembedModeEmbed)
		newCode = newCode || (!t.Done && t.Mode == migrations.ReembedModeClear)
	}
	if rec := o.Pooling.record(o.Pooling.want, newText, newCode); repool || rec.Pooling != o.Pooling.state.Pooling {
		if err := st.WritePooling(ctx, rec); err != nil {
			reembedFailure(errOut, o.Verbose, "pooling-record-failed", err)
			return repairExitFailed
		}
	}
	fmt.Fprintf(out, "The store is at %d dimensions.\n", dim)
	if recodeNeeded || cleared(report) {
		fmt.Fprintln(out, "Code embeddings were cleared: re-index each code project (code_index_project) to rebuild them.")
	}
	return repairExitOK
}

// reembedFunc embeds the way each table was written: events with
// EmbedDocuments, memories and knowledge base chunks with EmbedQuery.
func reembedFunc(emb embedder.Embedder) migrations.ReembedFunc {
	return func(ctx context.Context, table string, texts []string) ([][]float32, error) {
		if table == "events" {
			return emb.EmbedDocuments(ctx, texts)
		}
		out := make([][]float32, len(texts))
		for i, t := range texts {
			v, err := emb.EmbedQuery(ctx, t)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
}

// reembedPiecesFunc builds the search pieces the way the write paths do:
// events with EmbedDocuments, memories with EmbedQuery.
func reembedPiecesFunc(emb embedder.Embedder) migrations.ReembedPiecesFunc {
	return func(ctx context.Context, table, text string) ([][]float32, error) {
		return embedder.EmbedPieces(ctx, emb, text, table != "events")
	}
}

// reembedPieceCountFunc counts the pieces the write paths would cut a text
// into, so rows cut at another --chunk-size are rebuilt.
func reembedPieceCountFunc(emb embedder.Embedder) migrations.PieceCountFunc {
	return func(_ string, text string) int {
		return embedder.PieceCountOf(emb, text)
	}
}

func cleared(r *migrations.ReembedReport) bool {
	if r == nil {
		return false
	}
	for table, n := range r.Cleared {
		if n > 0 && strings.HasPrefix(table, "code_") {
			return true
		}
	}
	return r.CodeFilesReset > 0
}

// printReembedPlan prints the plan: table names and counts only.
func printReembedPlan(w io.Writer, p *migrations.ReembedPlan) {
	fmt.Fprintf(w, "reembed plan (target width %d)\n", p.Dimension)
	for _, t := range p.Tables {
		state := "pending"
		if t.Done {
			state = "done"
		}
		index := "missing"
		if t.IndexDim > 0 {
			index = fmt.Sprint(t.IndexDim)
		}
		fmt.Fprintf(w, "  %-16s %-8s %-8s index %-8s rows %d, to process %d\n", t.Table, t.Mode, state, index, t.Rows, t.Pending)
	}
	if p.CodeFiles > 0 {
		fmt.Fprintf(w, "  code files to mark for re-indexing: %d\n", p.CodeFiles)
	}
	for _, pp := range p.Pieces {
		fmt.Fprintf(w, "  %-16s pieces   long rows %d, without pieces %d (piece size %d)\n", pp.Table, pp.Long, pp.Pending, p.PieceSize)
	}
}

// printReembedReport prints what was done: table names and counts only.
func printReembedReport(w io.Writer, r *migrations.ReembedReport) {
	if r == nil {
		return
	}
	re, cl := 0, 0
	for _, n := range r.Reembedded {
		re += n
	}
	for _, n := range r.Cleared {
		cl += n
	}
	pc := 0
	for _, n := range r.Pieced {
		pc += n
	}
	fmt.Fprintf(w, "Re-embedded %d rows, cleared %d code or derived vectors, marked %d code files for re-indexing, rebuilt %d indexes, built pieces for %d long rows.\n",
		re, cl, r.CodeFilesReset, r.TablesRebuilt, pc)
	sk := 0
	for _, n := range r.SkippedEmpty {
		sk += n
	}
	if sk > 0 {
		fmt.Fprintf(w, "Skipped %d rows without text (reason: empty-text); they hold a zero vector and match no search.\n", sk)
	}
}

// reembedFailure prints a fixed failure code and, only with --verbose, the
// full error, which can name records.
func reembedFailure(w io.Writer, verbose bool, code string, err error) {
	if verbose {
		fmt.Fprintf(w, "reembed failed: %s: %v\n", code, err)
		return
	}
	fmt.Fprintf(w, "reembed failed: %s (details: run with --verbose)\n", code)
}
