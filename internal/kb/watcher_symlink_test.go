package kb

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestTheKnowledgeBaseWatcherDoesNotFollowADirectorySymlink, created while
// watching or already there at the initial scan.
func TestTheKnowledgeBaseWatcherDoesNotFollowADirectorySymlink(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "kb")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{dir, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "early-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	st := &scopedStorage{}
	w, err := StartWatcher(context.Background(), dir, st, fixedEmbedder{}, 200, 20)
	if err != nil {
		t.Fatalf("StartWatcher: %v", err)
	}
	t.Cleanup(w.Stop)

	if err := os.Symlink(outside, filepath.Join(dir, "late-link")); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(w.watcher.WatchList(), sub) {
		if time.Now().After(deadline) {
			t.Fatal("the new real directory was never watched")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range w.watcher.WatchList() {
		if p == filepath.Join(dir, "early-link") || p == filepath.Join(dir, "late-link") || p == outside {
			t.Errorf("the knowledge base watcher followed a directory symlink: watching %s", p)
		}
	}
}
