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
	return s.projects[p.Org][projectID], nil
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
