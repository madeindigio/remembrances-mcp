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

// byIDStorage is scopedStorage with real per-org project lookup: each org
// sees only its own projects, by id, and lists them for name matching.
type byIDStorage struct {
	*scopedStorage
	projects map[string]map[string]*storage.CodeProject // org -> id -> project
}

func newByIDStorage() *byIDStorage {
	return &byIDStorage{scopedStorage: newScopedStorage(), projects: map[string]map[string]*storage.CodeProject{}}
}

func (s *byIDStorage) add(org string, p *storage.CodeProject) {
	if s.projects[org] == nil {
		s.projects[org] = map[string]*storage.CodeProject{}
	}
	s.projects[org][p.ProjectID] = p
}

func (s *byIDStorage) GetCodeProject(ctx context.Context, projectID string) (*storage.CodeProject, error) {
	if err := s.record(ctx, "GetCodeProject"); err != nil {
		return nil, err
	}
	p, _ := principal.FromContext(ctx)
	return ownProject(s.projects[p.Org][projectID]), nil
}

func (s *byIDStorage) ListCodeProjects(ctx context.Context) ([]storage.CodeProject, error) {
	if err := s.record(ctx, "ListCodeProjects"); err != nil {
		return nil, err
	}
	p, _ := principal.FromContext(ctx)
	out := []storage.CodeProject{}
	for _, project := range s.projects[p.Org] {
		out = append(out, *project)
	}
	return out, nil
}

func watchedProject(t *testing.T, id, name string) *storage.CodeProject {
	return &storage.CodeProject{ProjectID: id, Name: name, RootPath: t.TempDir(), IndexingStatus: treesitter.IndexingStatusCompleted}
}

// TestABusySlotIsReportedOnlyForTheCallersOwnProject: with org a watching,
// org b asking for a project that does not exist (or is org a's) is told
// "not found"; only its own valid project learns that the slot is busy.
func TestABusySlotIsReportedOnlyForTheCallersOwnProject(t *testing.T) {
	requirePrincipalOn(t)
	st := newByIDStorage()
	st.add("org:acme", watchedProject(t, "proj_a", "alpha"))
	st.add("org:globex", watchedProject(t, "proj_b", "bravo"))
	wm := NewWatcherManager(NewIndexer(st, nil, DefaultIndexerConfig()), st)
	t.Cleanup(func() { _ = wm.Stop() })

	alice := principal.NewContext(context.Background(), testPrincipal())
	bob := principal.NewContext(context.Background(), otherOrgPrincipal())
	if _, _, err := wm.ActivateProject(alice, "proj_a"); err != nil {
		t.Fatalf("org a: %v", err)
	}

	for _, id := range []string{"proj_a", "no_such_project"} {
		_, _, err := wm.ActivateProject(bob, id)
		if err == nil || errors.Is(err, ErrAnotherWatchActive) || !strings.Contains(err.Error(), "project not found") {
			t.Errorf("org b asking for %q: %v, want the not-found answer", id, err)
		}
	}
	if _, _, err := wm.ActivateProject(bob, "proj_b"); !errors.Is(err, ErrAnotherWatchActive) {
		t.Errorf("org b asking for its own project: %v, want ErrAnotherWatchActive", err)
	}
	if got := wm.GetActiveProject(alice); got != "proj_a" {
		t.Errorf("org a's watch was disturbed: %q", got)
	}
}

// TestActivatingByNameThenByIDLeavesOneWatcher: the comparison with the
// active watch uses the resolved id, so naming a project one way and then
// the other never starts a second watcher, and switching projects stops the
// previous one with its fsnotify handles closed.
func TestActivatingByNameThenByIDLeavesOneWatcher(t *testing.T) {
	requirePrincipalOn(t)
	st := newByIDStorage()
	st.add("org:acme", watchedProject(t, "proj_1", "projname"))
	st.add("org:acme", watchedProject(t, "proj_2", "zzzzzzzzzz"))
	wm := NewWatcherManager(NewIndexer(st, nil, DefaultIndexerConfig()), st)
	t.Cleanup(func() { _ = wm.Stop() })
	alice := principal.NewContext(context.Background(), testPrincipal())

	if _, _, err := wm.ActivateProject(alice, "projname"); err != nil {
		t.Fatalf("activate by name: %v", err)
	}
	first := wm.activeWatcher
	if first == nil || wm.activeProject != "proj_1" {
		t.Fatalf("activation by name did not resolve to proj_1: %q", wm.activeProject)
	}
	if _, prev, err := wm.ActivateProject(alice, "proj_1"); err != nil || prev != "" {
		t.Fatalf("activate by id: prev=%q err=%v", prev, err)
	}
	if wm.activeWatcher != first || first.Stopped() {
		t.Fatal("activating the same project by id started a second watcher")
	}
	// And the other way round: by id first, then by name.
	if _, _, err := wm.ActivateProject(alice, "projname"); err != nil {
		t.Fatalf("activate by name again: %v", err)
	}
	if wm.activeWatcher != first || first.Stopped() {
		t.Fatal("activating the same project by name started a second watcher")
	}

	if _, prev, err := wm.ActivateProject(alice, "proj_2"); err != nil || prev != "proj_1" {
		t.Fatalf("switch: prev=%q err=%v", prev, err)
	}
	if !first.Stopped() || len(first.watcher.WatchList()) != 0 {
		t.Errorf("the previous watcher is still running: stopped=%v watching=%v", first.Stopped(), first.watcher.WatchList())
	}
	if wm.activeWatcher == nil || wm.activeWatcher == first || wm.activeWatcher.Stopped() {
		t.Error("the switch did not leave exactly one running watcher")
	}
}
