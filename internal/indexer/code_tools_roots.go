package indexer

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// The code tools read, index, watch and rewrite directories on the server's
// own disk. For the local user (stdio, or a loopback call on the legacy
// single-user identity) that disk is theirs and any directory is fair game,
// as it always was. For anyone else (a tenant authenticated by a token, or
// any call from another machine) a project root is accepted only inside one
// of the operator's code-tools-roots, and with none configured the tools are
// off.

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

// CheckCodeToolsRoot decides whether the code tools may work, for the caller
// in ctx, on a project rooted at path.
//
// The decision is keyed on the caller, not on the require_principal switch:
// the transport installs a token principal for an authenticated tenant even
// with the switch off, and that tenant must not reach arbitrary server paths
// either. The check is skipped only for the local user, decided by
// provenance (see isLocalCaller): not over HTTP from another machine, and a
// principal that is absent or minted by the legacy path. Every other caller
// needs the path, with its symlinks evaluated, to be one of the configured
// roots or to lie below one.
func CheckCodeToolsRoot(ctx context.Context, path string) error {
	if isLocalCaller(ctx) {
		return nil
	}
	return checkRoots(path)
}

// multiTenantDeployment reports whether this process serves tenants: the
// legacy no-principal path is closed, an HTTP authentication provider is
// installed, or the operator installed a service principal of its own (one
// not built by the legacy path).
func multiTenantDeployment() bool {
	return storage.RequirePrincipal() || requestinfo.HTTPAuthActive() || !storage.ServicePrincipal().FromLegacyPath()
}

// CheckCodeToolsRootAtBoot is the check for work restored at start-up, such
// as re-activating a stored watch. That work runs as the service principal,
// which the per-caller rule would treat as local, so it is judged by the
// deployment instead: in a multi-tenant deployment a stored project root is
// held to the operator's current code-tools-roots; in a local one nothing
// changes.
func CheckCodeToolsRootAtBoot(path string) error {
	if !multiTenantDeployment() {
		return nil
	}
	return checkRoots(path)
}

// checkRoots holds path to the configured roots.
func checkRoots(path string) error {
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

// isLocalCaller reports whether ctx is the single local user's. It is decided
// by provenance, never by what a principal claims:
//
//  1. the call did not come over HTTP from another machine: there is no
//     request in the context (stdio, background work), or the peer is a
//     loopback address with no forwarding header and no HTTP authentication
//     provider is installed (requestinfo.Info.LocalCall);
//  2. and the principal is absent, or was minted by the core's legacy path
//     (principal.FromLegacyPath). A principal decoded from a token never is,
//     even one naming org:legacy, and a legacy user label received over the
//     network fails the first condition.
//
// A context with no principal while require_principal is on is not local:
// storage refuses it anyway, and nothing should touch the path before that.
func isLocalCaller(ctx context.Context) bool {
	if info, ok := requestinfo.FromContext(ctx); ok && !info.LocalCall() {
		return false
	}
	p, ok := principal.FromContext(ctx)
	if !ok {
		return !storage.RequirePrincipal()
	}
	return p.FromLegacyPath()
}
