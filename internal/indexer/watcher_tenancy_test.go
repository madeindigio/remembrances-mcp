package indexer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// TestAnotherOrgCanNeitherStopSwitchNorSeeTheWatch: the watcher is one slot
// for the whole process. Org b must not be able to stop org a's watch, take
// the slot over, or learn which project it is on.
func TestAnotherOrgCanNeitherStopSwitchNorSeeTheWatch(t *testing.T) {
	requirePrincipalOn(t)

	st := newScopedStorage()
	project := func(id string) *storage.CodeProject {
		return &storage.CodeProject{ProjectID: id, Name: id, RootPath: t.TempDir(),
			IndexingStatus: treesitter.IndexingStatusCompleted}
	}
	wm := NewWatcherManager(NewIndexer(st, nil, DefaultIndexerConfig()), st)
	t.Cleanup(func() { _ = wm.Stop() })

	alice := principal.NewContext(context.Background(), testPrincipal())
	bob := principal.NewContext(context.Background(), otherOrgPrincipal())

	st.project = project("proj_a")
	if _, _, err := wm.ActivateProject(alice, "proj_a"); err != nil {
		t.Fatalf("org a cannot start its watch: %v", err)
	}

	// Switch: refused, whatever project org b names (even org a's own).
	st.project = project("proj_b")
	for _, id := range []string{"proj_b", "proj_a"} {
		_, prev, err := wm.ActivateProject(bob, id)
		if !errors.Is(err, ErrAnotherWatchActive) || prev != "" {
			t.Errorf("org b activating %s: prev=%q err=%v, want ErrAnotherWatchActive", id, prev, err)
		}
		if err != nil && strings.Contains(err.Error(), "proj_a") {
			t.Errorf("the refusal names org a's project: %v", err)
		}
	}

	// Stop: an explicit id is refused the same way for any id; an empty id
	// stops only the caller's own watch, which org b does not have.
	for _, id := range []string{"proj_a", "proj_b", "anything"} {
		if got, err := wm.DeactivateProject(bob, id); !errors.Is(err, ErrAnotherWatchActive) || got != "" {
			t.Errorf("org b deactivating %q: %q, %v", id, got, err)
		}
	}
	if got, err := wm.DeactivateProject(bob, ""); err != nil || got != "" {
		t.Errorf("org b's DeactivateProject(\"\") = %q, %v; want nothing stopped", got, err)
	}

	// See: org b learns nothing.
	if got := wm.GetActiveProject(bob); got != "" {
		t.Errorf("org b sees the active project %q", got)
	}
	if wm.IsProjectActive(bob, "proj_a") {
		t.Error("org b can confirm org a's watched project")
	}
	st.project = project("proj_a")
	if status, err := wm.GetProjectWatchStatus(bob, "proj_a"); err != nil || status.IsActive {
		t.Errorf("org b's watch status for org a's project: %+v (%v)", status, err)
	}
	if statuses, _ := wm.GetAllWatchStatus(bob); len(statuses) > 0 && statuses[0].IsActive {
		t.Errorf("org b's watch status list shows org a's watch: %+v", statuses)
	}

	// Org a still holds its watch, can switch it within its org and sees
	// the previous project, and can stop it.
	if got := wm.GetActiveProject(alice); got != "proj_a" {
		t.Fatalf("org a's watch was disturbed: active=%q", got)
	}
	st.project = project("proj_a2")
	if _, prev, err := wm.ActivateProject(alice, "proj_a2"); err != nil || prev != "proj_a" {
		t.Errorf("org a switching: prev=%q err=%v", prev, err)
	}
	if got, err := wm.DeactivateProject(alice, ""); err != nil || got != "proj_a2" {
		t.Errorf("org a stopping its own watch: %q, %v", got, err)
	}

	// The slot is free: org b may take it now.
	st.project = project("proj_b")
	if _, _, err := wm.ActivateProject(bob, "proj_b"); err != nil {
		t.Errorf("org b cannot use a free slot: %v", err)
	}
}
