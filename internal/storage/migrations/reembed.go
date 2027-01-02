package migrations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Reembed modes: how a vector table is brought to a new width.
const (
	// ReembedModeEmbed re-embeds every row from the text the store keeps.
	ReembedModeEmbed = "reembed"
	// ReembedModeClear drops the vectors and leaves them to the code indexer.
	// Code symbols and chunks are embedded from text the indexer composes
	// from the source file, which the store does not keep in that form.
	ReembedModeClear = "clear"
	// ReembedModeDerived drops the rows at another width: they are derived
	// from another table's text (vector_pieces from vector_memories) and are
	// rebuilt by the pieces pass.
	ReembedModeDerived = "derived"
)

// Fixed reembed failure codes. Errors wrap them; the CLI prints the code and
// only prints the wrapped detail with --verbose.
var (
	ErrReembedEmbedFailed = errors.New("reembed-embed-failed")
	ErrReembedWidth       = errors.New("reembed-embedder-width")
	ErrReembedNoProgress  = errors.New("reembed-no-progress")
)

// ReembedFunc embeds texts read from table. It returns one vector per text.
// The caller chooses how each table is embedded (the events table is
// written with EmbedDocuments, the others with EmbedQuery).
type ReembedFunc func(ctx context.Context, table string, texts []string) ([][]float32, error)

// ReembedPiecesFunc returns the search-piece vectors of a text read from
// table (vector_memories or events), nil when the text fits one piece.
type ReembedPiecesFunc func(ctx context.Context, table, text string) ([][]float32, error)

// PieceCountFunc returns how many pieces the pieces pass would cut text
// into (0 when it fits one piece), without embedding anything. With it, a
// row whose stored piece count differs from the current cut (the piece size
// changed) is rebuilt; without it, a row with any piece at the target width
// counts as done.
type PieceCountFunc func(table, text string) int

// ReembedOptions configures Reembed.
type ReembedOptions struct {
	// Dimension is the target width. Required.
	Dimension int
	// BatchSize is how many rows are embedded per call; 0 means 32.
	BatchSize int
	// Embed is required for every table in ReembedModeEmbed.
	Embed ReembedFunc
	// Pieces and PieceSize drive the pieces pass (v18,
	// docs/adr/multi-piece-embeddings.md): every live memory and event
	// longer than PieceSize characters that has no pieces at Dimension gets
	// them. Either unset skips the pass.
	Pieces    ReembedPiecesFunc
	PieceSize int
	// PieceCount, when set, makes the pieces pass rebuild rows cut at
	// another piece size (see PieceCountFunc).
	PieceCount PieceCountFunc
}

// PieceTables are the tables whose long rows carry search pieces: the
// memories in vector_pieces, the events on the row.
var PieceTables = []string{"vector_memories", "events"}

// ReembedPiecesPlan is what the pieces pass would do to one table.
type ReembedPiecesPlan struct {
	Table string
	// Long is the number of live rows longer than the piece size, Pending
	// those without pieces at the target width.
	Long    int
	Pending int
}

// ReembedTablePlan is what reembed would do to one vector table.
type ReembedTablePlan struct {
	Table string
	Mode  string
	// Rows is the table's row count, Pending the rows whose vector is not at
	// the target width yet (for clear mode, rows that still carry a vector at
	// another width).
	Rows    int
	Pending int
	// IndexDim is the HNSW width defined now, 0 when the index is missing.
	IndexDim int
	// Done is true when the table is already at the target width: index,
	// field type and every row.
	Done bool
}

// ReembedPlan is the dry-run view of Reembed: counts only.
type ReembedPlan struct {
	Dimension int
	Tables    []ReembedTablePlan
	// CodeFiles is how many indexed code files would be marked for
	// re-indexing (their stored hash is cleared): all of them when a code
	// table has vectors to clear, else CodeFilesLost.
	CodeFiles int
	// CodeFilesLost is how many files have symbols, none of them with a
	// vector, and a stored hash, which makes the indexer skip them. A
	// reembed before v3.2 left them so when it stopped at the end, and so
	// does an embedder that failed while the file was indexed.
	CodeFilesLost int
	// CodeFilesWaiting is how many files are marked already and not indexed
	// again yet, CodeProjectsWaiting of how many projects.
	CodeFilesWaiting, CodeProjectsWaiting int
	lostCodeFiles                         []string
	// PieceSize is the piece size the plan counted with, 0 when the pieces
	// pass was not planned; Pieces is its per-table view.
	PieceSize int
	Pieces    []ReembedPiecesPlan
}

// Pending reports whether any table needs work.
func (p *ReembedPlan) Pending() bool {
	for _, t := range p.Tables {
		if !t.Done {
			return true
		}
	}
	for _, t := range p.Pieces {
		if t.Pending > 0 {
			return true
		}
	}
	return p.CodeFilesLost > 0
}

// clearsCode reports whether a code table has vectors to clear.
func (p *ReembedPlan) clearsCode() bool {
	for _, t := range p.Tables {
		if t.Mode == ReembedModeClear && t.Pending > 0 {
			return true
		}
	}
	return false
}

// ReembedReport is what Reembed did: counts only.
type ReembedReport struct {
	Reembedded map[string]int
	Cleared    map[string]int
	// CodeFilesReset is how many code files had their stored hash cleared so
	// the next code_index_project re-embeds them.
	CodeFilesReset int
	// CodeFilesWaiting is how many code files have no stored hash at the
	// end, whichever run cleared it, CodeProjectsWaiting of how many projects.
	CodeFilesWaiting, CodeProjectsWaiting int
	// TablesRebuilt is how many HNSW indexes were defined at the new width.
	TablesRebuilt int
	// Pieced is, per table, how many rows got search pieces.
	Pieced map[string]int
	// SkippedEmpty is, per table, how many rows have no text to embed (the
	// model refuses an empty text). They get a zero vector at the target
	// width, so they are not pending and the index can be defined; a zero
	// vector carries no meaning, as the empty text.
	SkippedEmpty map[string]int
}

// reembedSource says where a table's text lives and how to compose the text
// its vector was built from.
type reembedSource struct {
	mode string
	// columns are selected next to <string> id.
	columns string
	text    func(row map[string]interface{}) string
}

var reembedSources = map[string]reembedSource{
	"vector_memories": {mode: ReembedModeEmbed, columns: "content", text: func(r map[string]interface{}) string {
		return stringOf(r["content"])
	}},
	// The knowledge base indexer embeds each chunk as "title\n\nchunk" when
	// the document has a title (kbindex.embedChunks) and stores the chunk
	// text alone; v17 denormalises the title onto the chunk rows.
	"knowledge_base": {mode: ReembedModeEmbed, columns: "content, title", text: func(r map[string]interface{}) string {
		content := stringOf(r["content"])
		if title := stringOf(r["title"]); title != "" {
			return title + "\n\n" + content
		}
		return content
	}},
	"events": {mode: ReembedModeEmbed, columns: "content", text: func(r map[string]interface{}) string {
		return stringOf(r["content"])
	}},
	"code_symbols":    {mode: ReembedModeClear},
	"code_chunks":     {mode: ReembedModeClear},
	VectorPiecesTable: {mode: ReembedModeDerived},
}

func stringOf(v interface{}) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// pendingWhere selects rows whose vector is not at the target width. In
// clear mode a missing vector is fine (the indexer fills it); in embed mode
// it is pending.
func pendingWhere(mode string) string {
	if mode == ReembedModeClear {
		return "embedding != NONE AND array::len(embedding) != $dim"
	}
	return "array::len(embedding ?? []) != $dim"
}

// PlanReembed reports, per vector table, what Reembed would do at dim. It
// reads only. pieceSize > 0 also plans the pieces pass at that size.
func PlanReembed(ctx context.Context, exec Executor, dim, pieceSize int) (*ReembedPlan, error) {
	return PlanReembedCounted(ctx, exec, dim, pieceSize, nil)
}

// PlanReembedCounted is PlanReembed with the pieces pass counting rows whose
// stored piece count differs from count's cut as pending (nil: any piece at
// dim is done), as Reembed does with ReembedOptions.PieceCount.
func PlanReembedCounted(ctx context.Context, exec Executor, dim, pieceSize int, count PieceCountFunc) (*ReembedPlan, error) {
	if dim < 1 {
		return nil, fmt.Errorf("reembed: invalid dimension %d", dim)
	}
	cols, err := StoredVectorColumns(ctx, exec)
	if err != nil {
		return nil, err
	}
	plan := &ReembedPlan{Dimension: dim}
	for _, c := range cols {
		src := reembedSources[c.Table]
		tp := ReembedTablePlan{Table: c.Table, Mode: src.mode, IndexDim: c.IndexDim}
		if !c.Defined() {
			// The schema does not define this table: nothing to do.
			tp.Done = true
			plan.Tables = append(plan.Tables, tp)
			continue
		}
		if tp.Rows, err = countRows(ctx, exec, c.Table, "", dim); err != nil {
			return nil, err
		}
		if tp.Pending, err = countRows(ctx, exec, c.Table, pendingWhere(src.mode), dim); err != nil {
			return nil, err
		}
		wantOptional := !RequiredVectorFields[c.Table]
		tp.Done = tp.Pending == 0 && c.IndexDim == dim && c.FieldDim == dim && c.FieldOptional == wantOptional
		plan.Tables = append(plan.Tables, tp)
	}
	if plan.clearsCode() {
		if plan.CodeFiles, err = countRows(ctx, exec, "code_files", "file_hash != ''", dim); err != nil {
			return nil, err
		}
	} else {
		if plan.lostCodeFiles, err = lostCodeFiles(ctx, exec); err != nil {
			return nil, err
		}
		plan.CodeFilesLost = len(plan.lostCodeFiles)
		plan.CodeFiles = plan.CodeFilesLost
	}
	if plan.CodeFilesWaiting, plan.CodeProjectsWaiting, err = waitingCodeFiles(ctx, exec); err != nil {
		return nil, err
	}
	if pieceSize > 0 {
		plan.PieceSize = pieceSize
		for _, table := range PieceTables {
			pp, err := planPieces(ctx, exec, table, dim, pieceSize, count)
			if err != nil {
				return nil, err
			}
			plan.Pieces = append(plan.Pieces, pp)
		}
	}
	return plan, nil
}

// codeFile is what a code file is unique by. Its rows and its symbols can be of
// different scopes.
type codeFile struct{ project, path string }

func codeFileOf(r map[string]interface{}) codeFile {
	return codeFile{stringOf(r["project_id"]), stringOf(r["file_path"])}
}

// lostCodeFiles returns the record ids of the files ReembedPlan.CodeFilesLost
// counts. The indexer gives every symbol a vector, so such a file is never
// what it should be.
func lostCodeFiles(ctx context.Context, exec Executor) ([]string, error) {
	query := func(q string, params map[string]interface{}) ([]map[string]interface{}, error) {
		rows, err := exec.Query(ctx, q, params)
		if err != nil && !isMissingTableError(err) {
			return nil, fmt.Errorf("reembed: look for code files without vectors: %w", err)
		}
		return rows, nil
	}
	rows, err := query("SELECT project_id, file_path FROM code_symbols WHERE embedding = NONE GROUP BY project_id, file_path;", nil)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	without := make(map[codeFile]bool, len(rows))
	for _, r := range rows {
		without[codeFileOf(r)] = true
	}
	if rows, err = query("SELECT <string> id AS id, project_id, file_path FROM code_files WHERE file_hash != '';", nil); err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rows {
		f := codeFileOf(r)
		if !without[f] {
			continue
		}
		// Only these few are looked up, by the index of the files: reading all
		// the vectors of a large store takes long.
		with, err := query("SELECT id FROM code_symbols WHERE project_id = $project AND file_path = $path AND embedding != NONE LIMIT 1;",
			map[string]interface{}{"project": f.project, "path": f.path})
		if err != nil {
			return nil, err
		}
		if len(with) == 0 {
			ids = append(ids, stringOf(idOf(r)))
		}
	}
	return ids, nil
}

// markAllCodeFiles clears the stored hash of the code files, so that the
// indexer reads them again.
func markAllCodeFiles(ctx context.Context, exec Executor) (int, error) {
	n, err := countRows(ctx, exec, "code_files", "file_hash != ''", 0)
	if err != nil || n == 0 {
		return 0, err
	}
	if _, err := exec.Query(ctx, "UPDATE code_files SET file_hash = '' WHERE file_hash != '' RETURN NONE;", nil); err != nil {
		return 0, fmt.Errorf("reembed: mark code files for re-indexing: %w", err)
	}
	slog.Info("reembed: code files marked for re-indexing", "files", n)
	return n, nil
}

// markCodeFiles does it for the files with these record ids.
func markCodeFiles(ctx context.Context, exec Executor, ids []string) (int, error) {
	for n, id := range ids {
		if _, err := exec.Query(ctx, "UPDATE type::record($id) SET file_hash = '' RETURN NONE;", map[string]interface{}{"id": id}); err != nil {
			return n, fmt.Errorf("reembed: mark code files for re-indexing: %w", err)
		}
	}
	if len(ids) > 0 {
		slog.Info("reembed: code files without vectors marked for re-indexing", "files", len(ids))
	}
	return len(ids), nil
}

// waitingCodeFiles counts the files without a stored hash, and their projects.
func waitingCodeFiles(ctx context.Context, exec Executor) (files, projects int, err error) {
	rows, err := exec.Query(ctx, "SELECT project_id, count() AS n FROM code_files WHERE file_hash = '' GROUP BY project_id;", nil)
	if err != nil {
		if isMissingTableError(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, r := range rows {
		n, err := toInt(r["n"])
		if err != nil {
			return 0, 0, err
		}
		files += n
	}
	return files, len(rows), nil
}

func countRows(ctx context.Context, exec Executor, table, where string, dim int) (int, error) {
	q := fmt.Sprintf("SELECT count() AS n FROM %s", table)
	if where != "" {
		q += " WHERE " + where
	}
	rows, err := exec.Query(ctx, q+" GROUP ALL;", map[string]interface{}{"dim": dim})
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return toInt(rows[0]["n"])
}

// Reembed brings every vector table to opts.Dimension. Per table it removes
// the HNSW index, relaxes the embedding field to option<array<float, N>>,
// re-embeds (or, for the code tables, clears) every row whose vector is at
// another width, in id order and in batches, then restores the field type
// and defines the HNSW index at N. Every row is processed, superseded
// history included, because the index covers them all.
//
// It is resumable: a table already at N is skipped, and inside a table only
// rows not yet at N are read, so an interrupted run continues where it
// stopped. EmbeddingDimension() must already be opts.Dimension, so the
// schema statements render the same width.
//
// Logs carry table names and counts only.
func Reembed(ctx context.Context, exec Executor, opts ReembedOptions) (*ReembedReport, error) {
	dim := opts.Dimension
	if dim < 1 {
		return nil, fmt.Errorf("reembed: invalid dimension %d", dim)
	}
	if EmbeddingDimension() != dim {
		return nil, fmt.Errorf("reembed: the configured embedding dimension is %d, not %d", EmbeddingDimension(), dim)
	}
	batch := opts.BatchSize
	if batch <= 0 {
		batch = 32
	}
	pieceSize := opts.PieceSize
	if opts.Pieces == nil {
		pieceSize = 0
	}
	plan, err := PlanReembed(ctx, exec, dim, 0)
	if err != nil {
		return nil, err
	}
	report := &ReembedReport{Reembedded: map[string]int{}, Cleared: map[string]int{}, Pieced: map[string]int{},
		SkippedEmpty: map[string]int{}}
	level := CompatibilityLevel(ctx, exec)
	clearsCode, codeTouched := plan.clearsCode(), false
	if report.CodeFilesReset, err = markCodeFiles(ctx, exec, plan.lostCodeFiles); err != nil {
		return report, err
	}
	for _, tp := range plan.Tables {
		if tp.Done {
			continue
		}
		vi := vectorIndexFor(tp.Table)
		src := reembedSources[tp.Table]
		required := RequiredVectorFields[tp.Table]
		slog.Info("reembed: table started", "table", tp.Table, "mode", src.mode, "pending", tp.Pending)

		// Before the first vector goes, which relaxing the field can do: a run
		// that stops later would leave files without vectors that the indexer
		// skips.
		if src.mode == ReembedModeClear && !codeTouched {
			if clearsCode {
				if report.CodeFilesReset, err = markAllCodeFiles(ctx, exec); err != nil {
					return report, err
				}
			}
			codeTouched = true
		}

		if _, err := exec.Query(ctx, fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON TABLE %s;", vi.Index, vi.Table), nil); err != nil {
			return report, fmt.Errorf("reembed %s: remove index: %w", tp.Table, err)
		}
		// At compatibility level 4 the relaxed type is applied to the rows
		// too: a vector at another width becomes NONE, which is still
		// pending. A row already at N is kept, so a resumed run keeps its
		// progress.
		relax := reembedFieldStatement(ctx, exec, level, vi.Table, vi.Field, dim, true, "relax")
		if _, err := exec.Query(ctx, relax, nil); err != nil {
			return report, fmt.Errorf("reembed %s: relax field: %w", tp.Table, err)
		}

		switch src.mode {
		case ReembedModeDerived:
			// The pieces pass below rebuilds them at the new width.
			if _, err := exec.Query(ctx, fmt.Sprintf("DELETE %s WHERE %s RETURN NONE;",
				tp.Table, pendingWhere(ReembedModeEmbed)), map[string]interface{}{"dim": dim}); err != nil {
				return report, fmt.Errorf("reembed %s: drop derived rows: %w", tp.Table, err)
			}
			report.Cleared[tp.Table] = tp.Pending
		case ReembedModeClear:
			if _, err := exec.Query(ctx, fmt.Sprintf("UPDATE %s SET %s = NONE WHERE %s RETURN NONE;",
				tp.Table, vi.Field, pendingWhere(src.mode)), map[string]interface{}{"dim": dim}); err != nil {
				return report, fmt.Errorf("reembed %s: clear: %w", tp.Table, err)
			}
			report.Cleared[tp.Table] = tp.Pending
		default:
			if tp.Table == "events" {
				// Piece vectors at the old width would break the event
				// search; the pieces pass rebuilds them.
				if _, err := exec.Query(ctx, "UPDATE events SET "+EventPieceField+" = NONE WHERE "+eventPiecesStale+" RETURN NONE;",
					map[string]interface{}{"dim": dim}); err != nil {
					return report, fmt.Errorf("reembed %s: drop piece vectors: %w", tp.Table, err)
				}
			}
			n, skipped, err := reembedRows(ctx, exec, opts.Embed, tp.Table, src, dim, batch)
			report.Reembedded[tp.Table] = n
			if skipped > 0 {
				report.SkippedEmpty[tp.Table] = skipped
			}
			if err != nil {
				return report, err
			}
		}

		if required {
			restore := reembedFieldStatement(ctx, exec, level, vi.Table, vi.Field, dim, false, "require")
			if _, err := exec.Query(ctx, restore, nil); err != nil {
				return report, fmt.Errorf("reembed %s: restore field: %w", tp.Table, err)
			}
		}
		if _, err := exec.Query(ctx, hnswIndex(vi.Index, vi.Table, vi.Field, dim, false), nil); err != nil {
			return report, fmt.Errorf("reembed %s: define index: %w", tp.Table, err)
		}
		report.TablesRebuilt++
		slog.Info("reembed: table done", "table", tp.Table, "mode", src.mode,
			"reembedded", report.Reembedded[tp.Table], "cleared", report.Cleared[tp.Table],
			"skipped_empty", report.SkippedEmpty[tp.Table])
	}
	if codeTouched {
		// A server that was not stopped can have indexed files meanwhile, whose
		// vectors then went with the others.
		lost, err := lostCodeFiles(ctx, exec)
		if err != nil {
			return report, err
		}
		n, err := markCodeFiles(ctx, exec, lost)
		report.CodeFilesReset += n
		if err != nil {
			return report, err
		}
	}
	if report.CodeFilesWaiting, report.CodeProjectsWaiting, err = waitingCodeFiles(ctx, exec); err != nil {
		return report, err
	}
	if pieceSize > 0 {
		for _, table := range PieceTables {
			n, err := buildPieces(ctx, exec, opts.Pieces, opts.PieceCount, table, dim, pieceSize, batch)
			report.Pieced[table] = n
			if err != nil {
				return report, err
			}
			slog.Info("reembed: pieces done", "table", table, "rows", n)
		}
	}
	return report, nil
}

// eventPiecesStale selects events whose piece vectors are not at $dim.
const eventPiecesStale = EventPieceField + " != NONE AND array::len(" + EventPieceField + "[0] ?? []) != $dim"

// longLive selects the live rows longer than $size characters: the rows that
// have search pieces. string::len counts characters and the write path cuts
// pieces by bytes, so a short multi-byte text that has pieces when saved is
// not picked up here; saving it again rebuilds its pieces.
const longLive = "valid_to = NONE AND string::len(content) > $size"

// planPieces counts what the pieces pass would do to table.
func planPieces(ctx context.Context, exec Executor, table string, dim, size int, count PieceCountFunc) (ReembedPiecesPlan, error) {
	pp := ReembedPiecesPlan{Table: table}
	long, err := countLive(ctx, exec, table, longLive, map[string]interface{}{"dim": dim, "size": size})
	if err != nil {
		return pp, err
	}
	pp.Long = long
	if long == 0 {
		return pp, nil
	}
	visit := func(string, string) error {
		pp.Pending++
		return nil
	}
	if table == "events" {
		return pp, pendingEvents(ctx, exec, dim, size, 256, count, visit)
	}
	return pp, pendingMemories(ctx, exec, dim, size, 256, count, visit)
}

func countLive(ctx context.Context, exec Executor, table, where string, params map[string]interface{}) (int, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf("SELECT count() AS n FROM %s WHERE %s GROUP ALL;", table, where), params)
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return toInt(rows[0]["n"])
}

// pendingMemories calls visit, in id order, for every live memory longer
// than size characters that has no live piece at dim or, with count, whose
// stored piece count differs from count's cut.
func pendingMemories(ctx context.Context, exec Executor, dim, size, batch int, count PieceCountFunc, visit func(id, content string) error) error {
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		where := longLive
		params := map[string]interface{}{"size": size, "dim": dim}
		if after != "" {
			where += " AND id > type::record($after)"
			params["after"] = after
		}
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT <string> id AS id, content FROM vector_memories WHERE %s ORDER BY id LIMIT %d;", where, batch), params)
		if err != nil {
			return fmt.Errorf("reembed pieces: read memories: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = stringOf(idOf(r))
		}
		if ids[len(ids)-1] == after {
			return fmt.Errorf("reembed pieces: %w", ErrReembedNoProgress)
		}
		have, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT <string> memory AS memory, piece_count FROM %s WHERE valid_to = NONE AND array::len(embedding) = $dim AND memory IN $ids.map(|$s| type::record($s)) ORDER BY memory;",
			VectorPiecesTable), map[string]interface{}{"dim": dim, "ids": ids})
		if err != nil && !isMissingTableError(err) {
			return fmt.Errorf("reembed pieces: read pieces: %w", err)
		}
		stored := make(map[string]int, len(have))
		for _, h := range have {
			n, _ := toInt(h["piece_count"])
			stored[stringOf(h["memory"])] = n
		}
		for i, r := range rows {
			content := stringOf(r["content"])
			if n, ok := stored[ids[i]]; ok && !pieceCountStale(count, "vector_memories", content, n) {
				continue
			}
			if err := visit(ids[i], content); err != nil {
				return err
			}
		}
		after = ids[len(ids)-1]
	}
}

// pieceCountStale reports whether a row stored with n pieces at the target
// width must be rebuilt: count's cut gives another number of pieces. A text
// the cut no longer splits keeps its pieces (they still cover the whole
// text, and the write would find nothing to replace them with).
func pieceCountStale(count PieceCountFunc, table, content string, n int) bool {
	if count == nil {
		return false
	}
	want := count(table, content)
	return want > 0 && want != n
}

// pendingEvents calls visit, in id order, for every live event longer than
// size characters whose piece vectors are missing or not at dim or, with
// count, whose number of pieces differs from count's cut.
func pendingEvents(ctx context.Context, exec Executor, dim, size, batch int, count PieceCountFunc, visit func(id, content string) error) error {
	stale := EventPieceField + " = NONE OR array::len(" + EventPieceField + "[0] ?? []) != $dim"
	where := longLive + " AND (" + stale + ")"
	if count != nil {
		// Rows with pieces at dim are read too: their count is checked here.
		where = longLive
	}
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w := where
		params := map[string]interface{}{"size": size, "dim": dim}
		if after != "" {
			w += " AND id > type::record($after)"
			params["after"] = after
		}
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT <string> id AS id, content, (%s) AS stale, array::len(%s ?? []) AS pieces FROM events WHERE %s ORDER BY id LIMIT %d;",
			stale, EventPieceField, w, batch), params)
		if err != nil {
			return fmt.Errorf("reembed pieces events: read: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		last := ""
		for _, r := range rows {
			last = stringOf(idOf(r))
			content := stringOf(r["content"])
			if st, _ := r["stale"].(bool); !st {
				n, _ := toInt(r["pieces"])
				if !pieceCountStale(count, "events", content, n) {
					continue
				}
			}
			if err := visit(last, content); err != nil {
				return err
			}
		}
		if last == after {
			return fmt.Errorf("reembed pieces events: %w", ErrReembedNoProgress)
		}
		after = last
	}
}

// memoryPiecesWrite replaces the pieces of the memory $id with $pieces, in
// one transaction, with the memory's own tenancy.
const memoryPiecesWrite = `BEGIN TRANSACTION;
LET $m = type::record($id);
DELETE ` + VectorPiecesTable + ` WHERE memory = $m RETURN NONE;
FOR $p IN $pieces {
	CREATE ` + VectorPiecesTable + ` CONTENT {
		org_id: $m.org_id,
		scope: $m.scope,
		created_by: $m.created_by,
		valid_from: time::now(),
		updated_at: time::now(),
		version: sequence::nextval('` + ChangeFeedSequence + `'),
		memory: $m,
		piece_index: $p.piece_index,
		piece_count: $piece_count,
		embedding: $p.embedding
	} RETURN NONE;
};
COMMIT TRANSACTION;`

// buildPieces gives every pending long row of table its search pieces. It is
// resumable: a row that has pieces at dim is not pending any more.
func buildPieces(ctx context.Context, exec Executor, pieces ReembedPiecesFunc, count PieceCountFunc, table string, dim, size, batch int) (int, error) {
	done := 0
	write := func(id, content string) error {
		vecs, err := pieces(ctx, table, content)
		if err != nil {
			return fmt.Errorf("reembed pieces %s: %w: %v", table, ErrReembedEmbedFailed, err)
		}
		if len(vecs) == 0 {
			return nil
		}
		rendered := make([][]float64, len(vecs))
		for i, v := range vecs {
			if len(v) != dim {
				return fmt.Errorf("reembed pieces %s: %w: the embedder returned %d values, the target is %d", table, ErrReembedWidth, len(v), dim)
			}
			f := make([]float64, dim)
			for j, x := range v {
				f[j] = float64(x)
			}
			rendered[i] = f
		}
		if table == "events" {
			if _, err := exec.Query(ctx, "UPDATE type::record($id) SET "+EventPieceField+" = $pieces RETURN NONE;",
				map[string]interface{}{"id": id, "pieces": rendered}); err != nil {
				return fmt.Errorf("reembed pieces %s: write: %w", table, err)
			}
		} else {
			params := make([]map[string]interface{}, len(rendered))
			for i, f := range rendered {
				params[i] = map[string]interface{}{"piece_index": i, "embedding": f}
			}
			if _, err := exec.Query(ctx, memoryPiecesWrite, map[string]interface{}{
				"id": id, "pieces": params, "piece_count": len(params)}); err != nil {
				return fmt.Errorf("reembed pieces %s: write: %w", table, err)
			}
		}
		done++
		return nil
	}

	if table == "events" {
		return done, pendingEvents(ctx, exec, dim, size, batch, count, write)
	}
	return done, pendingMemories(ctx, exec, dim, size, batch, count, write)
}

func vectorIndexFor(table string) struct{ Table, Index, Field string } {
	for _, vi := range VectorIndexes {
		if vi.Table == table {
			return struct{ Table, Index, Field string }{vi.Table, vi.Index, vi.Field}
		}
	}
	return struct{ Table, Index, Field string }{table, "", "embedding"}
}

// reembedRows re-embeds the rows of table whose vector is not at dim, in id
// order, batch rows at a time. Rows written drop out of the pending filter;
// the id cursor guards against a row that does not. A row without text (the
// model refuses an empty text) is not embedded: it gets a zero vector at dim
// and is counted in skipped.
func reembedRows(ctx context.Context, exec Executor, embed ReembedFunc, table string, src reembedSource, dim, batch int) (done, skipped int, err error) {
	if embed == nil {
		return 0, 0, fmt.Errorf("reembed %s: no embedder", table)
	}
	write := func(id string, f []float64) error {
		if _, err := exec.Query(ctx, "UPDATE type::record($id) SET embedding = $embedding RETURN NONE;",
			map[string]interface{}{"id": id, "embedding": f}); err != nil {
			return fmt.Errorf("reembed %s: write: %w", table, err)
		}
		return nil
	}
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return done, skipped, err
		}
		where := pendingWhere(src.mode)
		params := map[string]interface{}{"dim": dim}
		if after != "" {
			where += " AND id > type::record($after)"
			params["after"] = after
		}
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT <string> id AS id, %s FROM %s WHERE %s ORDER BY id LIMIT %d;",
			src.columns, table, where, batch), params)
		if err != nil {
			return done, skipped, fmt.Errorf("reembed %s: read: %w", table, err)
		}
		if len(rows) == 0 {
			return done, skipped, nil
		}
		var ids, texts, emptyIDs []string
		for _, r := range rows {
			id := stringOf(idOf(r))
			if text := src.text(r); strings.TrimSpace(text) != "" {
				ids = append(ids, id)
				texts = append(texts, text)
			} else {
				emptyIDs = append(emptyIDs, id)
			}
		}
		last := stringOf(idOf(rows[len(rows)-1]))
		if last == after {
			return done, skipped, fmt.Errorf("reembed %s: %w", table, ErrReembedNoProgress)
		}
		if len(emptyIDs) > 0 {
			zero := make([]float64, dim)
			for _, id := range emptyIDs {
				if err := write(id, zero); err != nil {
					return done, skipped, err
				}
				skipped++
			}
		}
		if len(texts) > 0 {
			vecs, err := embed(ctx, table, texts)
			if err != nil {
				return done, skipped, fmt.Errorf("reembed %s: %w: %v", table, ErrReembedEmbedFailed, err)
			}
			if len(vecs) != len(texts) {
				return done, skipped, fmt.Errorf("reembed %s: %w: %d vectors for %d texts", table, ErrReembedEmbedFailed, len(vecs), len(texts))
			}
			for i, v := range vecs {
				if len(v) != dim {
					return done, skipped, fmt.Errorf("reembed %s: %w: the embedder returned %d values, the target is %d", table, ErrReembedWidth, len(v), dim)
				}
				f := make([]float64, dim)
				for j, x := range v {
					f[j] = float64(x)
				}
				if err := write(ids[i], f); err != nil {
					return done, skipped, err
				}
				done++
			}
		}
		after = last
	}
}

// reembedFieldStatement renders the embedding field type at dim. At
// compatibility level 4 a SCHEMAFULL table with rows refuses a type change
// without MIGRATE EXISTING ROWS. Relaxing to option<...> falls back to NONE
// (a vector at the old width is dropped and stays pending). Requiring the
// type again needs a constant of the sized type as the fallback, N zeros;
// it is never used, because every row is at N by then. The migration name
// carries the width and the phase, so a resumed run reuses its own name with
// the same transform, as the engine requires, and a later reembed to
// another width gets a new one.
func reembedFieldStatement(ctx context.Context, exec Executor, level int, table, field string, dim int, optional bool, phase string) string {
	stmt := vectorField(field, table, dim, optional)
	if level < MigrateRowsLevel {
		return stmt
	}
	rows, err := exec.Query(ctx, fmt.Sprintf("SELECT id FROM %s LIMIT 1;", table), nil)
	if err != nil || len(rows) == 0 {
		return stmt
	}
	fallback := "NONE"
	if !optional {
		zeros := make([]string, dim)
		for i := range zeros {
			zeros[i] = "0.0f"
		}
		fallback = "[" + strings.Join(zeros, ",") + "]"
	}
	name := fmt.Sprintf("reembed_%s_%s_%d_%s", migrationIdent(table), migrationIdent(field), dim, phase)
	return strings.TrimSuffix(stmt, ";") + fmt.Sprintf(" MIGRATE EXISTING ROWS AS %s USING $value FALLBACK %s;", name, fallback)
}
