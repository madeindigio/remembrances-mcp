// Package indexer provides the main indexing service for code projects.
package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// CodeWatcher watches a code project directory for file changes and triggers reindexing.
type CodeWatcher struct {
	projectID string
	rootPath  string
	indexer   *Indexer
	storage   storage.FullStorage
	watcher   *fsnotify.Watcher
	// ctx is the watcher's own context: the activating principal and the
	// other values of the activation, cancelled by Stop. Work done on the
	// watcher's behalf after activation runs on it, so Stop ends it.
	ctx     context.Context
	cancel  context.CancelFunc
	once    sync.Once
	stopped atomic.Bool
}

// Context returns the watcher's own context: it carries the activating
// principal and is cancelled when the watcher stops.
func (w *CodeWatcher) Context() context.Context { return w.ctx }

// Stopped reports whether Stop has run.
func (w *CodeWatcher) Stopped() bool { return w.stopped.Load() }

// StartCodeWatcher creates and starts a new code watcher for a project.
// It returns immediately after starting background goroutines for the initial scan and event loop.
func StartCodeWatcher(parentCtx context.Context, project *storage.CodeProject, indexer *Indexer, st storage.FullStorage) (*CodeWatcher, error) {
	if project == nil {
		return nil, nil
	}

	info, err := os.Stat(project.RootPath)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, os.ErrNotExist
	}

	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	// The watcher outlives the call that activated it, which is normally an
	// MCP tool call whose context is cancelled the moment the tool returns.
	// BackgroundContext drops that cancellation and keeps the activating
	// principal, so the watcher indexes as whoever asked for it; when nothing
	// asked (the boot-time auto-activation) it becomes the service principal
	// rather than running with no identity at all. Stop() is what ends it.
	ctx, cancel := context.WithCancel(storage.BackgroundContext(parentCtx))
	w := &CodeWatcher{
		projectID: project.ProjectID,
		rootPath:  project.RootPath,
		indexer:   indexer,
		storage:   st,
		watcher:   fw,
		ctx:       ctx,
		cancel:    cancel,
	}

	// Add the root directory (fsnotify is not recursive)
	// We will dynamically add subdirectories when Create events are detected
	if err := fw.Add(project.RootPath); err != nil {
		fw.Close()
		return nil, err
	}

	// Add all subdirectories recursively
	err = filepath.WalkDir(project.RootPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // Skip errors
		}
		if d.IsDir() && path != project.RootPath {
			// Skip excluded directories, including path-aware patterns such as
			// "docs/_build" or "**/generated/**".
			if w.shouldExcludePath(path, true) {
				return filepath.SkipDir
			}
			if !pathguard.WatchableDir(project.RootPath, path) {
				return filepath.SkipDir
			}
			if err := fw.Add(path); err != nil {
				slog.Warn("failed to watch subdirectory", "path", path, "error", err)
			}
		}
		return nil
	})
	if err != nil {
		fw.Close()
		return nil, err
	}

	// Start event loop
	go w.run(ctx)

	slog.Info("code watcher started", "project_id", project.ProjectID, "path", project.RootPath)
	return w, nil
}

// Stop stops the watcher (idempotent).
func (w *CodeWatcher) Stop() {
	if w == nil {
		return
	}
	w.once.Do(func() {
		w.stopped.Store(true)
		w.cancel()
		_ = w.watcher.Close()
		slog.Info("code watcher stopped", "project_id", w.projectID, "path", w.rootPath)
	})
}

// GetProjectID returns the project ID being watched.
func (w *CodeWatcher) GetProjectID() string {
	if w == nil {
		return ""
	}
	return w.projectID
}

// run processes watcher events and debounces rapid successive writes.
func (w *CodeWatcher) run(ctx context.Context) {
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

			// Handle new directories for recursive support
			// Lstat, not Stat: a symlink to a directory is not followed, and
			// a directory is watched only if it resolves inside the root.
			if evt.Op&fsnotify.Create == fsnotify.Create {
				info, err := os.Lstat(evt.Name)
				if err == nil && info.IsDir() {
					if !w.shouldExcludePath(evt.Name, true) && pathguard.WatchableDir(w.rootPath, evt.Name) {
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

			if w.shouldExcludePath(evt.Name, false) {
				continue
			}

			// Check if it's a code file
			if !w.isCodeFile(evt.Name) {
				continue
			}

			// Delete/Rename events -> remove from index
			if evt.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				rel := w.relativePath(evt.Name)
				if err := w.storage.DeleteCodeFile(ctx, w.projectID, rel); err != nil {
					slog.Warn("failed to delete code file after removal", "file", rel, "error", err)
				} else {
					slog.Info("code file removed from index", "file", rel)
				}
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
			slog.Warn("code watcher error", "error", err)

		case now := <-ticker.C:
			for file, t := range debounce {
				if now.Sub(t) > 300*time.Millisecond {
					w.processFile(ctx, file)
					delete(debounce, file)
				}
			}
		}
	}
}

// processFile reindexes a single file.
func (w *CodeWatcher) processFile(ctx context.Context, fullPath string) {
	rel := w.relativePath(fullPath)

	// Check file still exists
	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		slog.Debug("file no longer exists, skipping", "file", rel)
		return
	}
	if w.shouldExcludePath(fullPath, false) {
		slog.Debug("excluded file change ignored", "file", rel)
		return
	}

	startTime := time.Now()
	slog.Debug("processing code file change", "file", rel)

	// Use the indexer to reindex the file
	if err := w.indexer.ReindexFile(ctx, w.projectID, rel); err != nil {
		slog.Warn("failed to reindex code file", "file", rel, "error", err)
		return
	}

	slog.Info("code file reindexed", "file", rel, "duration", time.Since(startTime))
}

// isCodeFile checks if the file is a supported code file based on extension.
func (w *CodeWatcher) isCodeFile(path string) bool {
	// filepath.Ext returns ".go"; GetLanguageByExtension expects "go"
	ext := strings.TrimPrefix(filepath.Ext(path), ".")
	if ext == "" {
		return false
	}

	// Use treesitter to determine if this extension is supported
	_, ok := treesitter.GetLanguageByExtension(ext)
	return ok
}

// shouldExcludePath checks whether a file or directory should be excluded using
// the scanner's full path-aware exclusion logic.
func (w *CodeWatcher) shouldExcludePath(fullPath string, isDir bool) bool {
	scanner := w.indexer.GetScanner()
	if scanner == nil {
		return false
	}
	rel := w.relativePath(fullPath)
	if rel == "." || rel == "" {
		return false
	}
	return scanner.ShouldExclude(fullPath, rel, isDir)
}

// relativePath returns the path relative to the project root.
func (w *CodeWatcher) relativePath(full string) string {
	rel, err := filepath.Rel(w.rootPath, full)
	if err != nil {
		return filepath.Base(full)
	}
	// Normalize path separator to '/' for consistency
	return filepath.ToSlash(rel)
}

// OutdatedFile represents a file that needs reindexing.
type OutdatedFile struct {
	FilePath string // Relative path from project root
	Reason   string // "modified", "new", "deleted"
	AbsPath  string // Absolute path on disk
}

// ScanOutdatedFiles scans the project for files that need reindexing.
// It compares file hashes with stored hashes and detects new/deleted files.
func (w *CodeWatcher) ScanOutdatedFiles(ctx context.Context) ([]OutdatedFile, error) {
	var outdated []OutdatedFile

	// Get all indexed files from database
	indexedFiles, err := w.storage.ListCodeFiles(ctx, w.projectID)
	if err != nil {
		return nil, err
	}

	// Build a map of indexed files by path
	indexedMap := make(map[string]string) // path -> hash
	for _, f := range indexedFiles {
		indexedMap[f.FilePath] = f.FileHash
	}

	// Scan filesystem for code files
	filesOnDisk := make(map[string]bool)

	err = filepath.WalkDir(w.rootPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // Skip errors
		}

		if d.IsDir() {
			if w.shouldExcludePath(path, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if w.shouldExcludePath(path, false) {
			return nil
		}

		// Check if it's a code file
		if !w.isCodeFile(path) {
			return nil
		}

		// Only regular files (or symlinks to one) are opened: a FIFO named
		// x.go would block the scan forever. Hashing a symlink reads its
		// target, and one that escapes the root is not a file of this
		// project.
		if !pathguard.IsRegularEntry(d, path) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 && !pathguard.ContainedTarget(w.rootPath, path) {
			return nil
		}

		rel := w.relativePath(path)
		filesOnDisk[rel] = true

		// Calculate current hash
		currentHash, err := w.calculateHash(path)
		if err != nil {
			slog.Warn("failed to calculate hash", "file", rel, "error", err)
			return nil
		}

		// Check if file is indexed
		storedHash, exists := indexedMap[rel]
		if !exists {
			// New file
			outdated = append(outdated, OutdatedFile{
				FilePath: rel,
				Reason:   "new",
				AbsPath:  path,
			})
		} else if storedHash != currentHash {
			// Modified file
			outdated = append(outdated, OutdatedFile{
				FilePath: rel,
				Reason:   "modified",
				AbsPath:  path,
			})
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	// Check for deleted files (in index but not on disk)
	for indexedPath := range indexedMap {
		if !filesOnDisk[indexedPath] {
			outdated = append(outdated, OutdatedFile{
				FilePath: indexedPath,
				Reason:   "deleted",
				AbsPath:  filepath.Join(w.rootPath, indexedPath),
			})
		}
	}

	return outdated, nil
}

// ProcessOutdatedFiles processes a list of outdated files.
// It reindexes modified/new files and removes deleted files from the index.
func (w *CodeWatcher) ProcessOutdatedFiles(ctx context.Context, files []OutdatedFile) error {
	for _, f := range files {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		switch f.Reason {
		case "deleted":
			if err := w.storage.DeleteCodeFile(ctx, w.projectID, f.FilePath); err != nil {
				slog.Warn("failed to delete file from index", "file", f.FilePath, "error", err)
			} else {
				slog.Info("deleted file removed from index", "file", f.FilePath)
			}
		case "new", "modified":
			if err := w.indexer.ReindexFile(ctx, w.projectID, f.FilePath); err != nil {
				slog.Warn("failed to reindex file", "file", f.FilePath, "reason", f.Reason, "error", err)
			} else {
				slog.Info("file reindexed", "file", f.FilePath, "reason", f.Reason)
			}
		}
	}
	return nil
}

// calculateHash computes SHA-256 hash of file content.
func (w *CodeWatcher) calculateHash(path string) (string, error) {
	file, err := pathguard.OpenRegular(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}
