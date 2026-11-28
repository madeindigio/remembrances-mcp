//go:build unix

package indexer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// within fails the test if fn does not return in time: opening a FIFO for
// reading blocks until a writer appears, which is the hang this guards.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s blocked: a FIFO was opened", what)
	}
}

func fifoProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "x.go"), 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	return root
}

func TestScannersNeverOpenAFIFO(t *testing.T) {
	root := fifoProject(t)

	within(t, "FileScanner.Scan", func() {
		result, err := NewFileScanner().Scan(root)
		if err != nil {
			t.Errorf("Scan: %v", err)
			return
		}
		for _, f := range result.Files {
			if f.RelPath == "x.go" {
				t.Error("the scanner indexed a FIFO")
			}
		}
		if result.SkippedReason["not_regular"] != 1 {
			t.Errorf("skip reasons %v, want one not_regular", result.SkippedReason)
		}
	})

	st := newScopedStorage()
	st.project = &storage.CodeProject{ProjectID: "p", RootPath: root, IndexingStatus: treesitter.IndexingStatusCompleted}
	ctx := principal.NewContext(context.Background(), storage.LocalPrincipal())
	w, err := StartCodeWatcher(ctx, st.project, NewIndexer(st, nil, DefaultIndexerConfig()), st)
	if err != nil {
		t.Fatalf("StartCodeWatcher: %v", err)
	}
	t.Cleanup(w.Stop)
	within(t, "CodeWatcher.ScanOutdatedFiles", func() {
		outdated, err := w.ScanOutdatedFiles(ctx)
		if err != nil {
			t.Errorf("ScanOutdatedFiles: %v", err)
		}
		for _, f := range outdated {
			if f.FilePath == "x.go" {
				t.Error("the outdated scan listed a FIFO")
			}
		}
	})

	idx := NewIndexer(st, nil, DefaultIndexerConfig())
	within(t, "ReindexFile", func() {
		if err := idx.ReindexFile(ctx, "p", "x.go"); err == nil {
			t.Error("ReindexFile accepted a FIFO")
		}
	})

	within(t, "pathguard.ReadRegularFile", func() {
		if _, err := pathguard.ReadRegularFile(filepath.Join(root, "x.go")); !errors.Is(err, pathguard.ErrNotRegular) {
			t.Errorf("ReadRegularFile on a FIFO: %v", err)
		}
	})
}
