// Package storage provides code indexing storage operations for SurrealDB.
// This file contains project-related operations for code indexing.
package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// ===== PROJECT OPERATIONS =====

// ErrCodeProjectNotFound is the one answer for a code project the caller
// cannot use: one that does not exist, one in a scope the caller cannot read,
// and one that belongs to another org. The three are indistinguishable on
// purpose, so a refused write tells the caller nothing about who owns the id.
var ErrCodeProjectNotFound = errors.New("code project not found")

func codeProjectNotFound(projectID string) error {
	return fmt.Errorf("%w: %s", ErrCodeProjectNotFound, projectID)
}

// codeProjectTaken reports whether a row with this project_id exists anywhere
// in the datastore, whatever its tenant. It is deliberately unscoped and
// returns nothing but the boolean: code_projects.project_id is still unique
// across the whole datastore (to be re-scoped per org after v1), so an id
// held by another tenant cannot be created again and must not be written
// through.
func (s *SurrealDBStorage) codeProjectTaken(ctx context.Context, projectID string) (bool, error) {
	result, err := s.query(ctx, "SELECT id FROM code_projects WHERE project_id = $project_id LIMIT 1;",
		map[string]interface{}{"project_id": projectID})
	if err != nil {
		return false, fmt.Errorf("failed to check project: %w", err)
	}
	if result == nil || len(*result) == 0 {
		return false, nil
	}
	return len((*result)[0].Result) > 0, nil
}

// requireCodeProject resolves projectID under the caller's tenancy before a
// code_files, code_symbols or code_chunks write. Those tables are unique on
// project-qualified keys across the whole datastore, so a write under a
// project the caller cannot see would either collide with another tenant's
// row or plant rows under another tenant's id; both are refused here, with
// the same error a missing project gives.
func (s *SurrealDBStorage) requireCodeProject(ctx context.Context, t *tenancy, projectID string) error {
	query := fmt.Sprintf("SELECT id FROM code_projects %s LIMIT 1;", t.where("project_id = $project_id"))
	result, err := s.query(ctx, query, t.params(map[string]interface{}{"project_id": projectID}))
	if err != nil {
		return fmt.Errorf("failed to check project: %w", err)
	}
	if result == nil || len(*result) == 0 || len((*result)[0].Result) == 0 {
		return codeProjectNotFound(projectID)
	}
	return nil
}

// CreateCodeProject creates a code project, or updates it when the caller
// already owns one with this id.
//
// It used to be a single INSERT ... ON DUPLICATE KEY UPDATE. Because
// project_id is unique across the whole datastore, the duplicate it found
// could be another org's row, and the update then rewrote that org's
// root_path and name. Now an existing visible row is updated through the
// tenant predicate, a new id is created with a plain CREATE (the unique index
// guarantees it can never land on someone else's row), and an id held by a
// row the caller cannot see is refused with ErrCodeProjectNotFound, writing
// nothing.
func (s *SurrealDBStorage) CreateCodeProject(ctx context.Context, project *treesitter.CodeProject) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}
	slog.Debug("CreateCodeProject called", "project_id", project.ProjectID, "status", project.IndexingStatus)

	existing, err := s.GetCodeProject(ctx, project.ProjectID)
	if err != nil {
		return err
	}
	if existing != nil {
		return s.updateCodeProject(ctx, t, project)
	}
	taken, err := s.codeProjectTaken(ctx, project.ProjectID)
	if err != nil {
		return err
	}
	if taken {
		return codeProjectNotFound(project.ProjectID)
	}

	createErr := s.createCodeProject(ctx, t, project)
	if createErr == nil {
		return nil
	}

	// The CREATE lost a race for the id. If the winner is the caller's own
	// row (two indexing runs of the same project) this is an update; if it is
	// anyone else's, the answer is the same as for any foreign id, and the
	// database's own error, which names the conflicting record, is not
	// passed on.
	if existing, err := s.GetCodeProject(ctx, project.ProjectID); err == nil && existing != nil {
		return s.updateCodeProject(ctx, t, project)
	}
	if taken, err := s.codeProjectTaken(ctx, project.ProjectID); err == nil && taken {
		return codeProjectNotFound(project.ProjectID)
	}
	return fmt.Errorf("failed to create project: %w", createErr)
}

// codeProjectLanguageStats converts language_stats to a plain map. An empty
// map rather than nil, because SurrealDB refuses NULL for the field.
func codeProjectLanguageStats(project *treesitter.CodeProject) map[string]interface{} {
	langStats := make(map[string]interface{})
	for lang, count := range project.LanguageStats {
		langStats[string(lang)] = count
	}
	return langStats
}

func (s *SurrealDBStorage) createCodeProject(ctx context.Context, t *tenancy, project *treesitter.CodeProject) error {
	fields := t.contentFields() + `project_id: $project_id,
			name: $name,
			root_path: $root_path,
			language_stats: $language_stats,
			indexing_status: $indexing_status,
			watcher_enabled: false`

	params := t.params(map[string]interface{}{
		"project_id":      project.ProjectID,
		"name":            project.Name,
		"root_path":       project.RootPath,
		"language_stats":  codeProjectLanguageStats(project),
		"indexing_status": string(project.IndexingStatus),
	})

	// The remote server refuses NULL for an option<datetime> without a
	// DEFAULT, so last_indexed_at is omitted rather than sent empty.
	if project.LastIndexedAt != nil {
		fields += `,
			last_indexed_at: $last_indexed_at`
		params["last_indexed_at"] = *project.LastIndexedAt
	}

	query := fmt.Sprintf("CREATE code_projects CONTENT {\n\t\t\t%s\n\t\t};", fields)
	if _, err := s.query(ctx, query, params); err != nil {
		return err
	}
	return nil
}

// updateCodeProject rewrites a project the caller can see. watcher_enabled is
// left alone: it is owned by UpdateProjectWatcher.
func (s *SurrealDBStorage) updateCodeProject(ctx context.Context, t *tenancy, project *treesitter.CodeProject) error {
	assignments := `name = $name,
			root_path = $root_path,
			language_stats = $language_stats,
			indexing_status = $indexing_status`

	params := t.params(map[string]interface{}{
		"project_id":      project.ProjectID,
		"name":            project.Name,
		"root_path":       project.RootPath,
		"language_stats":  codeProjectLanguageStats(project),
		"indexing_status": string(project.IndexingStatus),
	})
	if project.LastIndexedAt != nil {
		assignments += `,
			last_indexed_at = $last_indexed_at`
		params["last_indexed_at"] = *project.LastIndexedAt
	}

	query := fmt.Sprintf("UPDATE code_projects SET\n\t\t\t%s%s\n\t\t%s;",
		t.updateSet(), assignments, t.where("project_id = $project_id"))
	if _, err := s.query(ctx, query, params); err != nil {
		return fmt.Errorf("failed to update project: %w", err)
	}
	return nil
}

// GetCodeProject retrieves a code project by ID
func (s *SurrealDBStorage) GetCodeProject(ctx context.Context, projectID string) (*CodeProject, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_projects %s ORDER BY updated_at DESC LIMIT 1;", t.where("project_id = $project_id"))
	params := t.params(map[string]interface{}{"project_id": projectID})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to get project: %w", err)
	}

	projects, err := decodeResult[CodeProject](result)
	if err != nil {
		return nil, fmt.Errorf("failed to decode project: %w", err)
	}

	if len(projects) == 0 {
		return nil, nil
	}

	return &projects[0], nil
}

// ListCodeProjects lists all code projects
func (s *SurrealDBStorage) ListCodeProjects(ctx context.Context) ([]CodeProject, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_projects %s ORDER BY name ASC;", t.where())

	result, err := s.query(ctx, query, t.params(nil))
	if err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}

	return decodeResult[CodeProject](result)
}

// UpdateProjectStatus updates the indexing status of a project
func (s *SurrealDBStorage) UpdateProjectStatus(ctx context.Context, projectID string, status treesitter.IndexingStatus) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	query := fmt.Sprintf(`
		UPDATE code_projects SET
			%sindexing_status = $status
		%s;
	`, t.updateSet(), t.where("project_id = $project_id"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"status":     string(status),
	})

	_, err = s.query(ctx, query, params)
	return err
}

// UpdateProjectWatcher updates the watcher_enabled field of a project
func (s *SurrealDBStorage) UpdateProjectWatcher(ctx context.Context, projectID string, enabled bool) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	query := fmt.Sprintf(`
		UPDATE code_projects SET
			%swatcher_enabled = $enabled
		%s;
	`, t.updateSet(), t.where("project_id = $project_id"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"enabled":    enabled,
	})

	_, err = s.query(ctx, query, params)
	return err
}

// DeleteCodeProject deletes a project and all its files and symbols
// DeleteCodeProject removes a project and everything indexed under it.
//
// This is the one place the storage layer still deletes rather than
// invalidates: a code index is a derived artefact, rebuilt from the working
// tree on demand, so there is nothing for a sync consumer to mirror and
// keeping every stale symbol for ever would dwarf the memory tables. The
// tenant predicate still applies, so a caller can only delete its own index.
func (s *SurrealDBStorage) DeleteCodeProject(ctx context.Context, projectID string) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	// Delete in order: chunks, symbols, files, jobs, project
	queries := []string{
		fmt.Sprintf("DELETE FROM code_chunks %s;", t.whereAny("project_id = $project_id")),
		fmt.Sprintf("DELETE FROM code_symbols %s;", t.whereAny("project_id = $project_id")),
		fmt.Sprintf("DELETE FROM code_files %s;", t.whereAny("project_id = $project_id")),
		fmt.Sprintf("DELETE FROM code_indexing_jobs %s;", t.whereAny("project_id = $project_id")),
		fmt.Sprintf("DELETE FROM code_projects %s;", t.whereAny("project_id = $project_id")),
	}
	params := t.params(map[string]interface{}{"project_id": projectID})

	for _, query := range queries {
		if _, err := s.query(ctx, query, params); err != nil {
			return fmt.Errorf("failed to delete project resources: %w", err)
		}
	}

	return nil
}
