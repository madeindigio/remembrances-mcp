package indexer

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// The code tools read, index, watch and rewrite directories on the server's
// own disk. In local mode (require_principal off) that disk is the user's and
// any directory is fair game, as it always was. In multi-tenant mode
// (require_principal on) a tenant must not be able to point them at an
// arbitrary server path, so a project root is accepted only inside one of the
// operator's code-tools-roots, and with none configured the tools are off.

// ErrCodeToolsDisabled is the fixed answer in multi-tenant mode when no
// code-tools-roots are configured.
var ErrCodeToolsDisabled = errors.New("code tools are disabled in multi-tenant mode; set code-tools-roots")

// ErrProjectRootNotAllowed is the one answer for a project root outside the
// configured roots. It is the same whether the path exists or not, so the
// refusal discloses nothing about the server's filesystem.
var ErrProjectRootNotAllowed = errors.New("project root is not allowed")

var codeToolsRoots atomic.Pointer[[]string]

// SetCodeToolsRoots installs the directories project roots must live under in
// multi-tenant mode. Entries that are not absolute are ignored with a
// warning: a relative root would depend on the server's working directory.
func SetCodeToolsRoots(roots []string) {
	clean := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !filepath.IsAbs(r) {
			slog.Warn("ignoring a code-tools-roots entry that is not an absolute path")
			continue
		}
		clean = append(clean, filepath.Clean(r))
	}
	codeToolsRoots.Store(&clean)
}

// CodeToolsRoots returns the configured roots.
func CodeToolsRoots() []string {
	if p := codeToolsRoots.Load(); p != nil {
		return append([]string(nil), (*p)...)
	}
	return nil
}

// CheckCodeToolsRoot decides whether the code tools may work on a project
// rooted at path. In local mode it always allows. In multi-tenant mode the
// path, with its symlinks evaluated, must be one of the configured roots or
// lie below one.
func CheckCodeToolsRoot(path string) error {
	if !storage.RequirePrincipal() {
		return nil
	}
	roots := CodeToolsRoots()
	if len(roots) == 0 {
		return ErrCodeToolsDisabled
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return ErrProjectRootNotAllowed
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// A missing path and an unreadable one answer like one outside.
		return ErrProjectRootNotAllowed
	}
	for _, root := range roots {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(realRoot, real)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return nil
		}
	}
	return ErrProjectRootNotAllowed
}
