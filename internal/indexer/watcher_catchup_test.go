package indexer

import (
	"context"
	"errors"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// TestStoppingTheWatcherEndsItsCatchUp: the catch-up runs on the watcher's
// own context, which keeps the activating principal and is cancelled by
// Stop, so a stopped watch does no more indexing.
func TestStoppingTheWatcherEndsItsCatchUp(t *testing.T) {
	st := newScopedStorage()
	project := &storage.CodeProject{ProjectID: "p", RootPath: t.TempDir(), IndexingStatus: treesitter.IndexingStatusCompleted}
	ctx := principal.NewContext(context.Background(), testPrincipal())
	w, err := StartCodeWatcher(ctx, project, NewIndexer(st, nil, DefaultIndexerConfig()), st)
	if err != nil {
		t.Fatalf("StartCodeWatcher: %v", err)
	}

	if p, ok := principal.FromContext(w.Context()); !ok || p.User != "app_user:alice" {
		t.Fatalf("the watcher's context lost the activating principal: %v", p)
	}

	w.Stop()
	if !w.Stopped() {
		t.Fatal("Stop did not mark the watcher stopped")
	}
	err = w.ProcessOutdatedFiles(w.Context(), []OutdatedFile{{FilePath: "gone.go", Reason: "deleted"}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the catch-up of a stopped watcher returned %v, want context.Canceled", err)
	}
	if st.principalFor("DeleteCodeFile") != nil {
		t.Error("the catch-up of a stopped watcher still reached storage")
	}
}
