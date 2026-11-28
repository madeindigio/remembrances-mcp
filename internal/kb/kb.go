// Package kb provides utilities to automatically watch a knowledge base directory
// and synchronize markdown (.md) documents with the database generating embeddings on each change.
package kb

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Watcher controls monitoring of the knowledge base directory.
type Watcher struct {
	path         string
	storage      storage.Storage
	docs         storage.KBDocumentStore // nil: legacy chunk-only store
	embedder     embedder.Embedder
	watcher      *fsnotify.Watcher
	cancel       context.CancelFunc
	once         sync.Once
	chunkSize    int
	chunkOverlap int
}

// StartWatcher starts a watcher if path is non-empty and exists. Returns nil if path is empty.
func StartWatcher(parentCtx context.Context, path string, st storage.Storage, emb embedder.Embedder, chunkSize, chunkOverlap int) (*Watcher, error) {
	if path == "" {
		return nil, nil
	}
	if err := os.MkdirAll(path, 0755); err != nil {
		return nil, err
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("knowledge base path is not a directory")
	}

	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	// The watcher has no user: it is the process synchronising a directory it
	// owns. It does have a tenant and a scope, so it runs under the explicit
	// service principal derived once here and passed down to every goroutine
	// below, instead of reaching storage with no identity and relying on the
	// legacy fallback (RM-2, RM-10). Cancellation still comes from parentCtx,
	// because the watcher must stop when the process does.
	ctx, cancel := context.WithCancel(storage.ServiceContext(parentCtx))

	// The document store (kb_doc, schema v17) is optional on the storage
	// interface. Without it the watcher falls back to the chunk-only write
	// it used before v17: no front matter, tags, links or reconciliation.
	docs, _ := st.(storage.KBDocumentStore)
	if docs == nil {
		slog.Warn("kb watcher storage has no document store, using legacy chunk writes", "code", "kb_legacy_store")
	}
	w := &Watcher{
		path:         path,
		storage:      st,
		docs:         docs,
		embedder:     emb,
		watcher:      fw,
		cancel:       cancel,
		chunkSize:    chunkSize,
		chunkOverlap: chunkOverlap,
	}

	// Add only the root directory (fsnotify is not recursive). We will dynamically add subdirectories
	// when Create events for new directories are detected.
	if err := fw.Add(path); err != nil {
		fw.Close()
		return nil, err
	}

	// Initial indexing of the files already present.
	go w.initialScan(ctx)
	// Event loop.
	go w.run(ctx)
	slog.Info("knowledge base watcher started", "path", path)
	return w, nil
}

// Stop stops the watcher (idempotent).
func (w *Watcher) Stop() {
	if w == nil {
		return
	}
	w.once.Do(func() {
		w.cancel()
		_ = w.watcher.Close()
		slog.Info("knowledge base watcher stopped", "path", w.path)
	})
}

// initialScan indexes the .md files already present, then reconciles the
// stored origin=file documents whose file is gone. Files are processed
// sequentially: GGUF embedders can use a lot of memory per call.
func (w *Watcher) initialScan(ctx context.Context) {
	slog.Info("starting initial knowledge base scan", "path", w.path)

	files, rootErr := w.walk()
	slog.Info("initial scan found files", "count", len(files))

	var known map[string]string
	if w.docs != nil {
		var err error
		known, err = w.docs.ListKBFileDocuments(ctx)
		if err != nil {
			// Without the list every file is checked with GetKBDocument.
			slog.Warn("kb watcher could not list stored documents", "code", "kb_list_failed", "error", err)
			known = nil
		}
		w.reconcile(ctx, known, len(files), rootErr)
	}

	var stats scanStats
	for i, file := range files {
		select {
		case <-ctx.Done():
			slog.Info("initial scan cancelled", "processed", i, "total", len(files))
			return
		default:
		}
		stats.add(w.processFile(ctx, file, known))
	}

	slog.Info("initial knowledge base scan completed",
		"files", len(files), "indexed", stats.indexed, "unchanged", stats.unchanged,
		"skipped", stats.skipped, "failed", stats.failed)
}

// walk collects the regular .md files under the KB root and watches every
// subdirectory (fsnotify is not recursive). rootErr is set when the root
// itself could not be read.
func (w *Watcher) walk() (files []string, rootErr error) {
	err := filepath.WalkDir(w.path, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == w.path {
				rootErr = err
				return err
			}
			slog.Warn("initial scan error", "path", path, "error", err)
			return nil
		}
		if d.IsDir() {
			if path != w.path {
				if !pathguard.WatchableDir(w.path, path) {
					return filepath.SkipDir
				}
				if err := w.watcher.Add(path); err != nil {
					slog.Warn("failed to watch subdirectory", "path", path, "error", err)
				}
			}
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".md") && pathguard.IsRegularEntry(d, path) {
			files = append(files, path)
		}
		return nil
	})
	if rootErr == nil && err != nil {
		rootErr = err
	}
	return files, rootErr
}

// run processes watcher events and debounces rapid successive writes.
func (w *Watcher) run(ctx context.Context) {
	debounce := make(map[string]time.Time)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			// Add new directories for recursive support
			// Lstat, not Stat: a symlink to a directory is not followed, and
			// a directory is watched only if it resolves inside the base.
			if evt.Op&fsnotify.Create == fsnotify.Create {
				info, err := os.Lstat(evt.Name)
				if err == nil && info.IsDir() {
					if pathguard.WatchableDir(w.path, evt.Name) {
						if err := w.watcher.Add(evt.Name); err != nil {
							slog.Warn("failed to add new directory to watcher", "dir", evt.Name, "error", err)
						}
					}
					continue
				}
				if pathguard.IsSymlinkedDir(evt.Name) {
					continue
				}
			}
			if !strings.HasSuffix(strings.ToLower(evt.Name), ".md") {
				continue
			}
			// Delete / rename events -> remove from DB, unless the file is
			// already back (an editor that saves by renaming over it): then
			// it is reprocessed, which the content hash makes cheap.
			if evt.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				if _, err := os.Lstat(evt.Name); err == nil {
					debounce[evt.Name] = time.Now()
					continue
				}
				delete(debounce, evt.Name)
				w.removeFile(ctx, evt.Name)
				continue
			}
			// Create or Write => schedule for debounced processing
			if evt.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				debounce[evt.Name] = time.Now()
			}
		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			slog.Warn("watcher error", "error", err)
		case now := <-ticker.C:
			for file, t := range debounce {
				if now.Sub(t) > 300*time.Millisecond {
					w.processFile(ctx, file, nil)
					delete(debounce, file)
				}
			}
		}
	}
}
