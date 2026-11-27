package indexer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// holdBuild makes the next watcher builds wait for release, and reports each
// build start on started.
func holdBuild(t *testing.T) (started chan struct{}, release chan error, built chan *CodeWatcher) {
	t.Helper()
	started, release, built = make(chan struct{}, 4), make(chan error, 4), make(chan *CodeWatcher, 4)
	previous := startCodeWatcher
	startCodeWatcher = func(ctx context.Context, p *storage.CodeProject, idx *Indexer, st storage.FullStorage) (*CodeWatcher, error) {
		started <- struct{}{}
		if err := <-release; err != nil {
			return nil, err
		}
		w, err := StartCodeWatcher(ctx, p, idx, st)
		built <- w
		return w, err
	}
	t.Cleanup(func() { startCodeWatcher = previous })
	return
}

func promptly(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked while a watcher was being built", what)
	}
}

// TestTheWatcherIsBuiltOutsideTheLock: while a watcher is being built the
// manager answers other calls, the reservation keeps the slot the
// activating org's, a deactivation cancels it (the built watcher is stopped,
// not published), and a failed build releases the slot.
func TestTheWatcherIsBuiltOutsideTheLock(t *testing.T) {
	requirePrincipalOn(t)
	st := newByIDStorage()
	st.add("org:acme", watchedProject(t, "proj_a", "alpha"))
	st.add("org:globex", watchedProject(t, "proj_b", "bravo"))
	wm := NewWatcherManager(NewIndexer(st, nil, DefaultIndexerConfig()), st)
	t.Cleanup(func() { _ = wm.Stop() })
	alice := principal.NewContext(context.Background(), testPrincipal())
	bob := principal.NewContext(context.Background(), otherOrgPrincipal())

	started, release, built := holdBuild(t)

	// Cancelled while building.
	result := make(chan error, 1)
	go func() { _, _, err := wm.ActivateProject(alice, "proj_a"); result <- err }()
	<-started
	promptly(t, "GetActiveProject", func() { _ = wm.GetActiveProject(alice) })
	promptly(t, "another org's activation", func() {
		if _, _, err := wm.ActivateProject(bob, "proj_b"); !errors.Is(err, ErrAnotherWatchActive) {
			t.Errorf("another org during the reservation: %v", err)
		}
	})
	promptly(t, "the caller's second activation", func() {
		if _, _, err := wm.ActivateProject(alice, "proj_a"); !errors.Is(err, ErrActivationInProgress) {
			t.Errorf("a second activation during the reservation: %v", err)
		}
	})
	promptly(t, "DeactivateProject", func() {
		if got, err := wm.DeactivateProject(alice, ""); err != nil || got != "proj_a" {
			t.Errorf("deactivating during the reservation: %q, %v", got, err)
		}
	})
	release <- nil
	if err := <-result; !errors.Is(err, ErrActivationCancelled) {
		t.Fatalf("the cancelled activation returned %v", err)
	}
	if w := <-built; w == nil || !w.Stopped() {
		t.Error("the watcher built for a cancelled activation was not stopped")
	}
	if wm.GetActiveProject(alice) != "" || wm.activeWatcher != nil {
		t.Error("a cancelled activation was published")
	}

	// A failed build rolls the reservation back: the slot is free.
	go func() { _, _, err := wm.ActivateProject(alice, "proj_a"); result <- err }()
	<-started
	release <- errors.New("boom")
	if err := <-result; err == nil {
		t.Fatal("a failed build reported success")
	}
	go func() { _, _, err := wm.ActivateProject(bob, "proj_b"); result <- err }()
	<-started
	release <- nil
	if err := <-result; err != nil {
		t.Fatalf("the slot was not released after a failed build: %v", err)
	}
	<-built
	if wm.GetActiveProject(bob) != "proj_b" {
		t.Error("the successful activation was not published")
	}
}
