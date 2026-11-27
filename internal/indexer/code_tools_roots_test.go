package indexer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// rootsFixture: base/allowed/proj (a project inside the allowed root),
// base/elsewhere/proj (outside), base/allowed/escape -> base/elsewhere/proj,
// and base/allowed-link -> base/allowed (the configured root seen through a
// symlink).
func rootsFixture(t *testing.T) (allowed, inside, outside, escape, allowedLink string) {
	t.Helper()
	base := t.TempDir()
	allowed = filepath.Join(base, "allowed")
	inside = filepath.Join(allowed, "proj")
	outside = filepath.Join(base, "elsewhere", "proj")
	for _, d := range []string{inside, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	escape = filepath.Join(allowed, "escape")
	allowedLink = filepath.Join(base, "allowed-link")
	if err := os.Symlink(outside, escape); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(allowed, allowedLink); err != nil {
		t.Fatal(err)
	}
	return
}

func multiTenant(t *testing.T, roots ...string) {
	t.Helper()
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(true)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	withCodeToolsRoots(t, roots...)
}

func TestCodeToolsRootsInMultiTenantMode(t *testing.T) {
	allowed, inside, outside, escape, allowedLink := rootsFixture(t)
	ctx := principal.NewContext(context.Background(), testPrincipal())

	t.Run("empty list disables the tools", func(t *testing.T) {
		multiTenant(t)
		for _, p := range []string{inside, outside} {
			if err := CheckCodeToolsRoot(ctx, p); !errors.Is(err, ErrCodeToolsDisabled) {
				t.Errorf("CheckCodeToolsRoot(%s) = %v, want ErrCodeToolsDisabled", p, err)
			}
		}
		if ErrCodeToolsDisabled.Error() != "code tools are disabled in multi-tenant mode; set code-tools-roots" {
			t.Errorf("the disabled message changed: %q", ErrCodeToolsDisabled)
		}
	})

	t.Run("allowlist", func(t *testing.T) {
		multiTenant(t, allowed)
		for _, p := range []string{allowed, inside, filepath.Join(allowedLink, "proj")} {
			if err := CheckCodeToolsRoot(ctx, p); err != nil {
				t.Errorf("CheckCodeToolsRoot(%s) = %v, want allowed", p, err)
			}
		}
		refused := []string{outside, escape, filepath.Join(allowed, "..", "elsewhere", "proj"),
			filepath.Join(allowed, "missing"), "/definitely/not/there", filepath.Dir(allowed)}
		for _, p := range refused {
			if err := CheckCodeToolsRoot(ctx, p); !errors.Is(err, ErrProjectRootNotAllowed) {
				t.Errorf("CheckCodeToolsRoot(%s) = %v, want ErrProjectRootNotAllowed", p, err)
			}
		}
	})

	t.Run("a configured root seen through a symlink", func(t *testing.T) {
		multiTenant(t, allowedLink)
		if err := CheckCodeToolsRoot(ctx, inside); err != nil {
			t.Errorf("a project under the resolved root was refused: %v", err)
		}
		if err := CheckCodeToolsRoot(ctx, outside); !errors.Is(err, ErrProjectRootNotAllowed) {
			t.Errorf("outside was allowed: %v", err)
		}
	})

	t.Run("relative roots are ignored", func(t *testing.T) {
		multiTenant(t, "relative/dir")
		if len(CodeToolsRoots()) != 0 {
			t.Errorf("a relative root was kept: %v", CodeToolsRoots())
		}
	})
}

func TestCodeToolsRootsDoNotApplyToTheLocalUser(t *testing.T) {
	_, inside, outside, escape, _ := rootsFixture(t)
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(false)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	withCodeToolsRoots(t) // empty: would disable the tools for anyone else

	local := map[string]context.Context{
		"no principal":          context.Background(),
		"local principal":       principal.NewContext(context.Background(), storage.LocalPrincipal()),
		"legacy user principal": principal.NewContext(context.Background(), storage.PrincipalForUser("someone")),
		"default service":       storage.ServiceContext(context.Background()),
	}
	for name, ctx := range local {
		for _, p := range []string{inside, outside, escape, "/definitely/not/there"} {
			if err := CheckCodeToolsRoot(ctx, p); err != nil {
				t.Errorf("%s: refused %s: %v", name, p, err)
			}
		}
	}
}

// TestATokenPrincipalIsConfinedWithRequirePrincipalOff is the blocker of the
// delta review: the transport installs a tenant's token principal even with
// require_principal off, and that tenant must not reach arbitrary paths.
func TestATokenPrincipalIsConfinedWithRequirePrincipalOff(t *testing.T) {
	allowed, inside, outside, _, _ := rootsFixture(t)
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(false)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	tenant := principal.NewContext(context.Background(), testPrincipal())

	withCodeToolsRoots(t)
	if err := CheckCodeToolsRoot(tenant, inside); !errors.Is(err, ErrCodeToolsDisabled) {
		t.Errorf("a tenant with no roots configured: %v, want ErrCodeToolsDisabled", err)
	}
	withCodeToolsRoots(t, allowed)
	if err := CheckCodeToolsRoot(tenant, outside); !errors.Is(err, ErrProjectRootNotAllowed) {
		t.Errorf("a tenant outside the roots: %v", err)
	}
	if err := CheckCodeToolsRoot(tenant, inside); err != nil {
		t.Errorf("a tenant inside the roots: %v", err)
	}

	// No principal with require_principal on: enforced, nothing is stat'ed
	// before storage refuses the call.
	storage.SetRequirePrincipal(true)
	if err := CheckCodeToolsRoot(context.Background(), outside); !errors.Is(err, ErrProjectRootNotAllowed) {
		t.Errorf("an anonymous caller in multi-tenant mode: %v", err)
	}
}

// Each entry point refuses a root outside the allowlist, and answers the
// same for a path that exists and one that does not.
func TestCodeToolEntryPointsEnforceTheRoots(t *testing.T) {
	allowed, inside, outside, _, _ := rootsFixture(t)
	multiTenant(t, allowed)
	ctx := principal.NewContext(context.Background(), testPrincipal())

	st := newScopedStorage()
	jm := NewJobManager(st, nil, DefaultIndexerConfig(), JobManagerConfig{MaxConcurrentJobs: 0, QueueSize: 4})
	t.Cleanup(jm.Stop)

	_, errExisting := jm.SubmitJob(ctx, outside, "x")
	_, errMissing := jm.SubmitJob(ctx, filepath.Join(outside, "nope"), "x")
	if !errors.Is(errExisting, ErrProjectRootNotAllowed) || errExisting.Error() != errMissing.Error() {
		t.Errorf("SubmitJob outside: %v / %v, want one generic refusal", errExisting, errMissing)
	}
	if _, err := jm.SubmitJob(ctx, inside, "x"); err != nil {
		t.Errorf("SubmitJob inside: %v", err)
	}

	idx := jm.GetIndexer()
	_, errExisting = idx.IndexProject(ctx, outside, "x")
	_, errMissing = idx.IndexProject(ctx, filepath.Join(outside, "nope"), "x")
	if !errors.Is(errExisting, ErrProjectRootNotAllowed) || errExisting.Error() != errMissing.Error() {
		t.Errorf("IndexProject outside: %v / %v, want one generic refusal", errExisting, errMissing)
	}
	if st.principalFor("CreateCodeProject") != nil {
		t.Error("a refused IndexProject reached storage")
	}

	st.project = &storage.CodeProject{ProjectID: "p", RootPath: outside, IndexingStatus: treesitter.IndexingStatusCompleted}
	if err := idx.ReindexFile(ctx, "p", "main.go"); !errors.Is(err, ErrProjectRootNotAllowed) {
		t.Errorf("ReindexFile under an outside root: %v", err)
	}
	wm := NewWatcherManager(idx, st)
	t.Cleanup(func() { _ = wm.Stop() })
	if _, _, err := wm.ActivateProject(ctx, "p"); !errors.Is(err, ErrProjectRootNotAllowed) {
		t.Errorf("ActivateProject under an outside root: %v", err)
	}
	if wm.GetActiveProject(ctx) != "" {
		t.Error("a refused activation left a watch running")
	}
}
