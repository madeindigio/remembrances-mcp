package indexer

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// TestTheCodeWatcherDoesNotFollowADirectorySymlinkCreatedWhileWatching:
// fsnotify follows a symlinked directory it is told to watch, so a link
// planted in a watched tree would extend the watch outside the root.
func TestTheCodeWatcherDoesNotFollowADirectorySymlinkCreatedWhileWatching(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st := newScopedStorage()
	project := &storage.CodeProject{ProjectID: "p", RootPath: root, IndexingStatus: treesitter.IndexingStatusCompleted}
	ctx := principal.NewContext(context.Background(), testPrincipal())
	w, err := StartCodeWatcher(ctx, project, NewIndexer(st, nil, DefaultIndexerConfig()), st)
	if err != nil {
		t.Fatalf("StartCodeWatcher: %v", err)
	}
	t.Cleanup(w.Stop)

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// A real directory created after the link: once it is watched, the
	// event for the link has been handled too.
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new real directory to be watched", func() bool {
		return slices.Contains(w.watcher.WatchList(), sub)
	})
	for _, p := range w.watcher.WatchList() {
		if p == filepath.Join(root, "link") || p == outside {
			t.Errorf("the watcher followed a directory symlink: watching %s", p)
		}
	}
}
