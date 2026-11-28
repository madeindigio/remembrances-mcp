package kb

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Logging rule for this file: counts, fixed codes and the KB-relative path
// only, never document content, front matter or metadata, and never the
// error of a storage call (it can embed record, org or scope ids).

// maxFileSize is the largest file the watcher indexes.
const maxFileSize = 500 * 1024

// outcome is what processFile did with one file.
type outcome int

const (
	outcomeIndexed   outcome = iota // written to storage
	outcomeUnchanged                // stored content hash matches
	outcomeSkipped                  // not indexable (too large, empty, outside the root)
	outcomeFailed                   // read, embed or write error
	outcomeRemoved                  // emptied file: its document was invalidated
)

type scanStats struct{ indexed, unchanged, skipped, removed, failed int }

func (s *scanStats) add(o outcome) {
	switch o {
	case outcomeIndexed:
		s.indexed++
	case outcomeUnchanged:
		s.unchanged++
	case outcomeSkipped:
		s.skipped++
	case outcomeRemoved:
		s.removed++
	default:
		s.failed++
	}
}

// legacyKeys returns the older key of a canonical path: before v17,
// kb_add_document("notes/x") stored the rows under "notes/x" and wrote the
// file "notes/x.md", so that row is the same document. It is invalidated when
// the file is indexed or deleted.
func legacyKeys(canonical string) []string {
	if base := strings.TrimSuffix(canonical, ".md"); base != canonical && base != "" {
		return []string{base}
	}
	return nil
}

// processFile indexes one file. known maps the canonical paths of the stored
// origin=file documents to their content hash (initial scan); nil means look
// the document up with GetKBDocument (single events).
//
// Rules:
//   - files over 500 KB are skipped;
//   - a file that is empty or whitespace only is not indexed; when it has an
//     origin=file document (it was emptied), that document is invalidated.
//     An editor creating a file usually writes it empty first: the event
//     debounce gives it the time to write the content;
//   - a file whose stored kb_doc row has the same content hash is skipped, so
//     re-processing a file a tool has just written (front matter rewrite) is
//     idempotent;
//   - a file without a kb_doc row (new, or only legacy chunk rows) is indexed,
//     so KBs written before v17 migrate on the next start;
//   - a file whose body is empty but has front matter is stored as a
//     document with no chunks: its metadata, tags and links stay queryable;
//   - doc_created_at is the file mtime only when storage has nothing at all
//     for the path (no kb_doc row of any origin, no legacy chunk rows);
//     otherwise it stays zero and storage keeps the stored date. A virtual
//     document the file replaces passes its caller metadata on.
func (w *Watcher) processFile(ctx context.Context, fullPath string, known map[string]string) outcome {
	rel := w.relativePath(fullPath)

	processingCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	startTime := time.Now()

	// The event names a path under the knowledge base; a symlink there is
	// followed only to a target inside it.
	resolved, err := pathguard.ReadPath(w.path, rel)
	if err != nil {
		slog.Warn("skipping kb file outside the knowledge base", "code", "kb_outside_root", "file", rel)
		return outcomeSkipped
	}
	info, err := os.Stat(resolved)
	if err != nil {
		slog.Warn("failed to stat kb file", "code", "kb_stat_failed", "file", rel, "error", err)
		return outcomeFailed
	}
	if info.Size() > maxFileSize {
		slog.Warn("skipping large kb file", "code", "kb_file_too_large", "file", rel, "bytes", info.Size(), "max", maxFileSize)
		return outcomeSkipped
	}
	content, err := pathguard.ReadRegularFile(resolved)
	if err != nil {
		slog.Warn("failed reading kb file", "code", "kb_read_failed", "file", rel, "error", err)
		return outcomeFailed
	}
	if len(content) > maxFileSize {
		slog.Warn("skipping large kb file", "code", "kb_file_too_large", "file", rel, "bytes", len(content), "max", maxFileSize)
		return outcomeSkipped
	}
	raw := string(content)
	empty := strings.TrimSpace(raw) == ""
	if empty && w.docs == nil {
		slog.Debug("skipping empty kb file", "file", rel)
		return outcomeSkipped
	}

	if w.docs == nil {
		return w.processLegacy(processingCtx, rel, raw, info.ModTime(), startTime)
	}

	canonical, err := kbmeta.CanonicalPath(rel)
	if err != nil {
		slog.Warn("skipping kb file with an invalid path", "code", "kb_invalid_path", "file", rel)
		return outcomeSkipped
	}
	if empty {
		return w.emptied(processingCtx, rel, canonical, known)
	}
	hash := kbindex.ContentHash(raw)

	// In the initial scan an unchanged file document is skipped without a
	// lookup. Any other file is looked up, to keep the metadata and the
	// creation date of what storage already has for the path.
	if known != nil {
		if stored, ok := known[canonical]; ok && stored == hash {
			return outcomeUnchanged
		}
	}
	// stored: storage has something for the path (or the lookup failed, in
	// which case the stored creation date must not be overridden either).
	stored := false
	var existingMeta map[string]interface{}
	doc, err := w.docs.GetKBDocument(processingCtx, canonical, legacyKeys(canonical)...)
	switch {
	case err != nil:
		slog.Warn("failed to read the stored kb document, reindexing", "code", "kb_get_failed", "file", rel)
		stored = true
	case doc != nil:
		stored = true
		if doc.Origin == kbmeta.OriginFile && doc.FilePath == canonical && doc.ContentHash == hash {
			return outcomeUnchanged
		}
		existingMeta = doc.Metadata
	default:
		stored = w.hasLegacyRows(processingCtx, rel, canonical)
	}

	// Caller metadata of the stored document (kb_add_document's metadata
	// argument) survives a re-index; front_matter_error is recomputed.
	var metadata map[string]interface{}
	if len(existingMeta) > 0 {
		metadata = make(map[string]interface{}, len(existingMeta))
		for k, v := range existingMeta {
			if k != "front_matter_error" {
				metadata[k] = v
			}
		}
	}

	res, err := kbindex.Build(processingCtx, w.embedder, raw, kbindex.Options{
		FilePath:     canonical,
		LegacyPaths:  legacyKeys(canonical),
		Origin:       kbmeta.OriginFile,
		Metadata:     metadata,
		FileModTime:  info.ModTime(),
		ChunkSize:    w.chunkSize,
		ChunkOverlap: w.chunkOverlap,
	})
	if err != nil {
		slog.Warn("failed building kb document", "code", "kb_build_failed", "file", rel, "error", err, "duration", time.Since(startTime))
		return outcomeFailed
	}
	// A new document without a front matter date was created, at the latest,
	// when the file was last written (ADR section 1). One storage already
	// has keeps its stored doc_created_at (zero DocCreatedAt).
	if !stored && res.Write.Doc.DocCreatedAt.IsZero() {
		res.Write.Doc.DocCreatedAt = info.ModTime().UTC()
	}

	if _, err := w.docs.SaveKBDocument(processingCtx, res.Write); err != nil {
		slog.Warn("failed saving kb document", "code", "kb_save_failed", "file", rel)
		return outcomeFailed
	}
	slog.Info("kb document synced", "file", rel, "bytes", len(content), "chunks", len(res.Write.Chunks),
		"warnings", len(res.Warnings), "duration", time.Since(startTime))
	return outcomeIndexed
}

// hasLegacyRows reports whether pre-v17 chunk rows exist for the file,
// under its canonical key, its relative path or its extensionless key. A
// lookup error counts as rows: the stored creation date must not be
// overridden on a guess.
func (w *Watcher) hasLegacyRows(ctx context.Context, rel, canonical string) bool {
	seen := map[string]bool{}
	for _, p := range append([]string{canonical, rel}, legacyKeys(canonical)...) {
		if seen[p] {
			continue
		}
		seen[p] = true
		d, err := w.storage.GetDocument(ctx, p)
		if err != nil {
			slog.Warn("failed to look up legacy kb rows", "code", "kb_legacy_get_failed", "file", rel)
			return true
		}
		if d != nil {
			return true
		}
	}
	return false
}

// emptied handles a file that is empty or whitespace only: its origin=file
// document, when it has one, is invalidated (with the legacy keys). A
// virtual document at the same path is not the file's and is kept.
func (w *Watcher) emptied(ctx context.Context, rel, canonical string, known map[string]string) outcome {
	if known != nil {
		if _, ok := known[canonical]; !ok {
			return outcomeSkipped
		}
	} else {
		doc, err := w.docs.GetKBDocument(ctx, canonical)
		if err != nil {
			slog.Warn("failed to read the stored kb document of an empty file", "code", "kb_get_failed", "file", rel)
			return outcomeFailed
		}
		if doc == nil || doc.Origin != kbmeta.OriginFile {
			return outcomeSkipped
		}
	}
	if _, err := w.docs.DeleteKBDocument(ctx, canonical, legacyKeys(canonical)...); err != nil {
		slog.Warn("failed to delete the document of an emptied file", "code", "kb_delete_failed", "file", rel)
		return outcomeFailed
	}
	slog.Info("document deleted after its file was emptied", "code", "kb_file_emptied", "file", rel)
	return outcomeRemoved
}

// processLegacy is the pre-v17 write, for a storage without the document
// store: the whole text as chunks, skipped when the stored last_modified is
// not older than the file.
func (w *Watcher) processLegacy(ctx context.Context, rel, raw string, modTime time.Time, startTime time.Time) outcome {
	existing, err := w.storage.GetDocument(ctx, rel)
	if err == nil && existing != nil {
		if lastModStr, ok := existing.Metadata["last_modified"].(string); ok {
			if lastMod, err := time.Parse(time.RFC3339, lastModStr); err == nil &&
				!modTime.Truncate(time.Second).After(lastMod.Truncate(time.Second)) {
				return outcomeUnchanged
			}
		}
	}

	chunks, embeddings, err := embedder.EmbedTextChunksWithOverlap(ctx, w.embedder, raw, w.chunkSize, w.chunkOverlap)
	if err != nil {
		slog.Warn("failed embedding kb file", "code", "kb_build_failed", "file", rel, "error", err, "duration", time.Since(startTime))
		return outcomeFailed
	}
	metadata := map[string]interface{}{
		"source":        "watcher",
		"total_size":    len(raw),
		"last_modified": modTime.Format(time.RFC3339),
	}
	if err := w.storage.SaveDocumentChunks(ctx, rel, chunks, embeddings, metadata); err != nil {
		slog.Warn("failed saving kb document chunks", "code", "kb_save_failed", "file", rel)
		return outcomeFailed
	}
	slog.Info("kb document synced", "file", rel, "bytes", len(raw), "chunks", len(chunks), "duration", time.Since(startTime))
	return outcomeIndexed
}

// removeFile invalidates the document of a removed file, with its legacy
// chunk rows and its pre-v17 extensionless key.
func (w *Watcher) removeFile(ctx context.Context, fullPath string) {
	rel := w.relativePath(fullPath)
	if w.docs == nil {
		if err := w.storage.DeleteDocument(ctx, rel); err != nil {
			slog.Warn("failed to delete document after file removal", "code", "kb_delete_failed", "file", rel)
			return
		}
		slog.Info("document deleted after file removal", "file", rel)
		return
	}
	canonical, err := kbmeta.CanonicalPath(rel)
	if err != nil {
		slog.Warn("ignoring removal of a kb file with an invalid path", "code", "kb_invalid_path", "file", rel)
		return
	}
	alt := legacyKeys(canonical)
	if rel != canonical {
		alt = append(alt, rel)
	}
	deleted, err := w.docs.DeleteKBDocument(ctx, canonical, alt...)
	if err != nil {
		slog.Warn("failed to delete document after file removal", "code", "kb_delete_failed", "file", rel)
		return
	}
	if deleted {
		slog.Info("document deleted after file removal", "file", rel)
	}
}

// reconcile invalidates the stored origin=file documents whose file is gone
// (deleted while the server was down). It never touches virtual documents
// (ListKBFileDocuments lists origin=file only) and does nothing when the KB
// root could not be read or holds no .md file: an unmounted or emptied disk
// must not wipe the KB. A path is deleted only when it is a canonical path
// inside the root and stat reports it missing; any other stat error keeps it.
func (w *Watcher) reconcile(ctx context.Context, known map[string]string, files int, rootErr error) {
	switch {
	case known == nil:
		slog.Warn("kb reconciliation skipped", "code", "kb_reconcile_no_list")
		return
	case rootErr != nil:
		slog.Warn("kb reconciliation skipped", "code", "kb_reconcile_root_unreadable")
		return
	case files == 0:
		slog.Warn("kb reconciliation skipped", "code", "kb_reconcile_no_files", "stored", len(known))
		return
	}
	if info, err := os.Stat(w.path); err != nil || !info.IsDir() {
		slog.Warn("kb reconciliation skipped", "code", "kb_reconcile_root_unreadable")
		return
	}

	var deleted, kept, foreign, failed int
	for p := range known {
		if ctx.Err() != nil {
			return
		}
		if c, err := kbmeta.CanonicalPath(p); err != nil || c != p {
			foreign++
			continue
		}
		_, err := os.Lstat(filepath.Join(w.path, filepath.FromSlash(p)))
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			kept++
			continue
		}
		if _, err := w.docs.DeleteKBDocument(ctx, p, legacyKeys(p)...); err != nil {
			failed++
			continue
		}
		deleted++
	}
	slog.Info("kb reconciliation completed", "stored", len(known), "deleted", deleted, "kept", kept,
		"skipped_paths", foreign, "failed", failed)
}

func (w *Watcher) relativePath(full string) string {
	rel, err := filepath.Rel(w.path, full)
	if err != nil {
		return filepath.Base(full)
	}
	// Normalize path separator to '/' for consistency with existing tools
	return filepath.ToSlash(rel)
}
