// Package indexer provides the main indexing service for code projects.
package indexer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/agnivade/levenshtein"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// ErrAnotherWatchActive is the answer when the single watch slot is held by
// another org. It names no project: which project another org watches is
// that org's business.
var ErrAnotherWatchActive = errors.New("another watch is active")

// ErrActivationInProgress is the answer to the caller's own second
// activation while its first is still building the watcher.
var ErrActivationInProgress = errors.New("a watch activation is already in progress")

// ErrActivationCancelled is returned to an activation whose reservation was
// cancelled (by a deactivation or a shutdown) while its watcher was built.
var ErrActivationCancelled = errors.New("watch activation was cancelled")

// WatcherManager manages a single active code watcher.
// Only ONE code project can be actively monitored at a time.
// This is a resource constraint to prevent system overload.
//
// The slot is shared by the whole process, so it records the org that
// holds it: only that org can stop or switch the watch, or see which
// project it is on. A per-org watcher is the post-v1 redesign.
type WatcherManager struct {
	// stateMu serialises each change of the slot together with the
	// database write that records it (UpdateProjectWatcher). It is always
	// taken before mu, and never held while a watcher is being built.
	stateMu       sync.Mutex
	mu            sync.RWMutex
	activeWatcher *CodeWatcher
	activeProject string
	activeOrg     string
	// An activation in flight holds a reservation: the slot is the
	// reserving org's while its watcher is built outside the lock. The
	// token tells the activation whether its reservation survived (a
	// Deactivate or Stop in between cancels it).
	reserved    bool
	reservedOrg string
	reservedFor string
	reservation uint64
	indexer     *Indexer
	storage     storage.FullStorage
}

// startCodeWatcher is StartCodeWatcher, as a variable so a test can hold the
// build open and observe the manager meanwhile.
var startCodeWatcher = StartCodeWatcher

// NewWatcherManager creates a new watcher manager.
func NewWatcherManager(indexer *Indexer, storage storage.FullStorage) *WatcherManager {
	return &WatcherManager{
		indexer: indexer,
		storage: storage,
	}
}

// findSimilarProject searches for a project by name similarity using Levenshtein distance.
// Returns the project if exactly one similar match is found with low distance, otherwise nil.
func (wm *WatcherManager) findSimilarProject(ctx context.Context, queryProjectID string) (*storage.CodeProject, error) {
	projects, err := wm.storage.ListCodeProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}

	const maxDistance = 3
	type match struct {
		project  storage.CodeProject
		distance int
	}

	var matches []match
	normalizedQuery := strings.ToLower(strings.TrimSpace(queryProjectID))

	for _, project := range projects {
		// Check by name similarity
		normalizedName := strings.ToLower(strings.TrimSpace(project.Name))
		distance := levenshtein.ComputeDistance(normalizedQuery, normalizedName)

		if distance <= maxDistance {
			matches = append(matches, match{project: project, distance: distance})
		}
	}

	// Return the project only if we have exactly one match
	if len(matches) == 1 {
		slog.Info("found similar project by name",
			"query", queryProjectID,
			"found_name", matches[0].project.Name,
			"found_id", matches[0].project.ProjectID,
			"distance", matches[0].distance)
		return &matches[0].project, nil
	}

	return nil, nil
}

// formatProjectsList creates a formatted string with available projects.
func (wm *WatcherManager) formatProjectsList(ctx context.Context) string {
	projects, err := wm.storage.ListCodeProjects(ctx)
	if err != nil {
		return ""
	}

	if len(projects) == 0 {
		return "No projects available"
	}

	var sb strings.Builder
	sb.WriteString("Available projects:\n")
	for _, p := range projects {
		sb.WriteString(fmt.Sprintf("  - Name: %s, ID: %s\n", p.Name, p.ProjectID))
	}
	return sb.String()
}

// ActivateProject starts monitoring a code project.
// If another project is already being monitored, it will be deactivated first.
// Returns the number of outdated files found during initial scan.
//
// The slot is taken under the lock; the scan for outdated files walks and
// hashes the whole tree and runs after the lock is released, so a large
// project (or a slow filesystem) does not stall every other watch call.
func (wm *WatcherManager) ActivateProject(ctx context.Context, projectID string) (int, string, error) {
	watcher, projectID, previousProject, err := wm.takeSlot(ctx, projectID)
	if err != nil || watcher == nil {
		return 0, previousProject, err
	}

	// Scan for outdated files
	outdatedFiles, err := watcher.ScanOutdatedFiles(ctx)
	if err != nil {
		slog.Warn("failed to scan for outdated files", "project_id", projectID, "error", err)
		return 0, previousProject, nil
	}

	// Process outdated files in background.
	//
	// The catch-up runs on the watcher's own context: it outlives this call
	// and keeps the activating principal (the defect this once had was
	// context.Background(), which lost it), and it is cancelled when the
	// watcher stops, so deactivating or switching the watch ends the
	// catch-up instead of leaving it indexing a project nobody watches.
	if len(outdatedFiles) > 0 {
		catchUpCtx := watcher.Context()
		go func() {
			if err := watcher.ProcessOutdatedFiles(catchUpCtx, outdatedFiles); err != nil {
				slog.Warn("failed to process outdated files", "project_id", projectID, "error", err)
			}
		}()
	}

	slog.Info("project watch activated",
		"project_id", projectID,
		"previous_project", previousProject,
		"outdated_files", len(outdatedFiles))

	return len(outdatedFiles), previousProject, nil
}

// resolveWatchProject finds the caller's project by id, or by a unique close
// name. It runs as the caller, so another org's project is not found, and an
// unknown project gets the not-found answer before anything about the watch
// slot is said.
func (wm *WatcherManager) resolveWatchProject(ctx context.Context, projectID string) (*storage.CodeProject, error) {
	project, err := wm.storage.GetCodeProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("failed to get project: %w", err)
	}
	if project != nil {
		return project, nil
	}

	// If project not found by ID, try to find by name similarity
	similarProject, err := wm.findSimilarProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("failed to search for similar projects: %w", err)
	}
	if similarProject == nil {
		// No similar project found, return error with available projects list
		projectsList := wm.formatProjectsList(ctx)
		return nil, fmt.Errorf("project not found: %s\n\n%s", projectID, projectsList)
	}
	slog.Info("activating similar project instead",
		"requested", projectID,
		"activating", similarProject.ProjectID,
		"name", similarProject.Name)
	// Read again by id: the list does not say whether the caller may write it.
	project, err = wm.storage.GetCodeProject(ctx, similarProject.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("failed to get project: %w", err)
	}
	if project == nil {
		return nil, fmt.Errorf("project not found: %s", similarProject.ProjectID)
	}
	return project, nil
}

// takeSlot does the locked half of ActivateProject: it resolves the
// caller's project, checks ownership of the slot, stops the caller's
// previous watch and starts the new one. A nil watcher with a nil error
// means the project was already active.
func (wm *WatcherManager) takeSlot(ctx context.Context, requested string) (*CodeWatcher, string, string, error) {
	org := callerOrg(ctx)

	// The caller's own project is resolved first: an unknown one gets the
	// not-found answer, and only a valid project of the caller's learns that
	// the slot is busy. The single slot cannot help revealing that much.
	project, err := wm.resolveWatchProject(ctx, requested)
	if err != nil {
		return nil, requested, "", err
	}
	projectID := project.ProjectID

	// A watch writes to the index. One that cannot would hold the only slot
	// and leave the project's owner without it.
	if !project.Writable {
		return nil, projectID, "", storage.ErrReadOnlyScope
	}

	if err := CheckCodeToolsRoot(ctx, project.RootPath); err != nil {
		return nil, projectID, "", err
	}

	// Check if project is properly indexed (not pending or failed)
	if project.IndexingStatus == "pending" || project.IndexingStatus == "failed" {
		return nil, projectID, "", fmt.Errorf("project is not properly indexed (status: %s)", project.IndexingStatus)
	}

	// Reserve the slot under the lock. Building the watcher walks the whole
	// tree to register its directories, so it runs after the lock is
	// released; the reservation keeps the slot the caller's meanwhile.
	//
	// stateMu, taken before mu, spans each state change and the database
	// write that records it, so the stored watcher flags change in the same
	// order as the live watcher does.
	wm.stateMu.Lock()
	wm.mu.Lock()
	if (wm.activeWatcher != nil && wm.activeOrg != org) || (wm.reserved && wm.reservedOrg != org) {
		wm.mu.Unlock()
		wm.stateMu.Unlock()
		return nil, projectID, "", ErrAnotherWatchActive
	}
	if wm.reserved {
		wm.mu.Unlock()
		wm.stateMu.Unlock()
		return nil, projectID, "", ErrActivationInProgress
	}

	// Check if the same project is already active
	if wm.activeProject == projectID && wm.activeWatcher != nil {
		wm.mu.Unlock()
		wm.stateMu.Unlock()
		return nil, projectID, "", nil // Already active
	}

	// Stop the caller's current watcher before a new one replaces it. The
	// same project was answered above, so this is always a switch; the
	// condition is unconditional so that no path can leave two watchers.
	var previousProject string
	if wm.activeWatcher != nil {
		previousProject = wm.activeProject
		wm.activeWatcher.Stop()
		wm.activeWatcher = nil
		wm.activeProject = ""
		wm.activeOrg = ""
	}
	wm.reservation++
	token := wm.reservation
	wm.reserved, wm.reservedOrg, wm.reservedFor = true, org, projectID
	wm.mu.Unlock()

	if previousProject != "" {
		if err := wm.storage.UpdateProjectWatcher(ctx, previousProject, false); err != nil {
			slog.Warn("failed to update previous project watcher status", "project_id", previousProject, "error", err)
		}
	}
	wm.stateMu.Unlock()

	// Build the watcher, outside the lock.
	watcher, err := startCodeWatcher(ctx, project, wm.indexer, wm.storage)

	// Publish, or roll the reservation back.
	wm.stateMu.Lock()
	defer wm.stateMu.Unlock()
	wm.mu.Lock()
	if !wm.reserved || wm.reservation != token {
		// Cancelled while the watcher was being built.
		wm.mu.Unlock()
		if watcher != nil {
			watcher.Stop()
		}
		return nil, projectID, previousProject, ErrActivationCancelled
	}
	wm.reserved, wm.reservedOrg, wm.reservedFor = false, "", ""
	if err != nil {
		wm.mu.Unlock()
		return nil, projectID, previousProject, fmt.Errorf("failed to start watcher: %w", err)
	}
	wm.activeWatcher = watcher
	wm.activeProject = projectID
	wm.activeOrg = org
	wm.mu.Unlock()

	// Update project watcher status in storage
	if err := wm.storage.UpdateProjectWatcher(ctx, projectID, true); err != nil {
		slog.Warn("failed to update project watcher status", "project_id", projectID, "error", err)
	}

	return watcher, projectID, previousProject, nil
}

// DeactivateProject stops monitoring a specific project.
// If projectID is empty, it deactivates the current active project.
func (wm *WatcherManager) DeactivateProject(ctx context.Context, projectID string) (string, error) {
	org := callerOrg(ctx)

	wm.stateMu.Lock()
	defer wm.stateMu.Unlock()
	wm.mu.Lock()
	defer wm.mu.Unlock()

	// An activation of the caller's still being built is cancelled: its
	// watcher is stopped as soon as it is ready instead of being published.
	if wm.reserved && wm.reservedOrg == org && (projectID == "" || projectID == wm.reservedFor) {
		cancelled := wm.reservedFor
		wm.reserved, wm.reservedOrg, wm.reservedFor = false, "", ""
		return cancelled, nil
	}
	if wm.reserved && wm.reservedOrg != org && projectID != "" {
		return "", ErrAnotherWatchActive
	}

	ownsSlot := wm.activeWatcher != nil && wm.activeOrg == org

	// If no project specified, deactivate the caller's own watch, if any.
	if projectID == "" {
		if !ownsSlot {
			return "", nil // Nothing of the caller's to deactivate
		}
		projectID = wm.activeProject
	}

	if projectID == "" {
		return "", nil // Nothing to deactivate
	}

	// Another org's watch is neither stopped nor confirmed, whatever id was
	// asked for.
	if wm.activeWatcher != nil && !ownsSlot {
		return "", ErrAnotherWatchActive
	}

	// Check if this is the active project
	if wm.activeProject != projectID {
		return "", fmt.Errorf("project %s is not being watched", projectID)
	}

	deactivatedProject := wm.activeProject

	// Stop the watcher
	if wm.activeWatcher != nil {
		wm.activeWatcher.Stop()
		wm.activeWatcher = nil
	}
	wm.activeProject = ""
	wm.activeOrg = ""

	// Update project watcher status in storage
	if err := wm.storage.UpdateProjectWatcher(ctx, deactivatedProject, false); err != nil {
		slog.Warn("failed to update project watcher status", "project_id", deactivatedProject, "error", err)
	}

	slog.Info("project watch deactivated", "project_id", deactivatedProject)

	return deactivatedProject, nil
}

// DeactivateCurrent stops monitoring the current active project.
func (wm *WatcherManager) DeactivateCurrent(ctx context.Context) (string, error) {
	return wm.DeactivateProject(ctx, "")
}

// GetActiveProject returns the ID of the currently watched project, or ""
// when nothing is watched or the watch belongs to another org.
func (wm *WatcherManager) GetActiveProject(ctx context.Context) string {
	org := callerOrg(ctx)
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	return wm.visibleActiveProject(org)
}

// visibleActiveProject is GetActiveProject with the lock held.
func (wm *WatcherManager) visibleActiveProject(org string) string {
	if wm.activeWatcher == nil || org == "" || wm.activeOrg != org {
		return ""
	}
	return wm.activeProject
}

// IsProjectActive returns true if the specified project is currently being
// watched for the caller's org.
func (wm *WatcherManager) IsProjectActive(ctx context.Context, projectID string) bool {
	return projectID != "" && wm.GetActiveProject(ctx) == projectID
}

// Stop stops any active watcher and cleans up resources.
// This should be called on application shutdown.
func (wm *WatcherManager) Stop() error {
	wm.mu.Lock()
	defer wm.mu.Unlock()

	if wm.activeWatcher != nil {
		wm.activeWatcher.Stop()
		wm.activeWatcher = nil
	}
	wm.activeProject = ""
	wm.activeOrg = ""
	wm.reserved, wm.reservedOrg, wm.reservedFor = false, "", ""

	slog.Info("watcher manager stopped")
	return nil
}

// AutoActivateOnStartup looks for any project with WatcherEnabled=true
// and activates monitoring for it. Should be called at application startup.
func (wm *WatcherManager) AutoActivateOnStartup(ctx context.Context) error {
	// Boot-time work: nobody asked for it, so it runs as the service
	// principal. Without this the very first storage call fails closed once
	// require_principal is on, and a server with a watched project would
	// refuse to start.
	ctx = storage.ServiceContext(ctx)

	projects, err := wm.storage.ListCodeProjects(ctx)
	if err != nil {
		return fmt.Errorf("failed to list projects: %w", err)
	}

	skipped := map[string]int{}
	defer func() {
		for code, n := range skipped {
			slog.Warn("stored code watch not restored at startup", "code", code, "count", n)
		}
	}()

	for _, project := range projects {
		if project.WatcherEnabled {
			// The stored root is held to the operator's current roots: the
			// list may have changed since the watch was started.
			if err := CheckCodeToolsRootAtBoot(project.RootPath); err != nil {
				code := "outside_code_tools_roots"
				if errors.Is(err, ErrCodeToolsDisabled) {
					code = "code_tools_disabled"
				}
				skipped[code]++
				continue
			}
			slog.Info("auto-activating watcher for project", "project_id", project.ProjectID)
			_, _, err := wm.ActivateProject(ctx, project.ProjectID)
			if err != nil {
				slog.Warn("failed to auto-activate watcher",
					"project_id", project.ProjectID,
					"error", err)
				// Continue, don't fail startup for this
				continue
			}
			// Only activate one project (the first one found with WatcherEnabled)
			break
		}
	}

	return nil
}

// GetWatchStatus returns the watch status for a project or all projects.
type WatchStatus struct {
	ProjectID      string `json:"project_id"`
	WatcherEnabled bool   `json:"watcher_enabled"`
	IsActive       bool   `json:"is_active"`
}

// GetProjectWatchStatus returns the watch status for a specific project.
func (wm *WatcherManager) GetProjectWatchStatus(ctx context.Context, projectID string) (*WatchStatus, error) {
	project, err := wm.storage.GetCodeProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}

	isActive := wm.IsProjectActive(ctx, projectID)

	return &WatchStatus{
		ProjectID:      project.ProjectID,
		WatcherEnabled: project.WatcherEnabled,
		IsActive:       isActive,
	}, nil
}

// GetAllWatchStatus returns the watch status for all projects.
func (wm *WatcherManager) GetAllWatchStatus(ctx context.Context) ([]WatchStatus, error) {
	projects, err := wm.storage.ListCodeProjects(ctx)
	if err != nil {
		return nil, err
	}

	activeProject := wm.GetActiveProject(ctx)

	statuses := make([]WatchStatus, len(projects))
	for i, project := range projects {
		statuses[i] = WatchStatus{
			ProjectID:      project.ProjectID,
			WatcherEnabled: project.WatcherEnabled,
			IsActive:       project.ProjectID == activeProject,
		}
	}

	return statuses, nil
}
