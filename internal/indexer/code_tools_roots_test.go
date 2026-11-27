package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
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

// TestTheLocalCallerIsDecidedByProvenance: "local" means the call did not
// come over HTTP from another machine AND its principal is absent or minted
// by the legacy path. What a principal claims never makes it local.
func TestTheLocalCallerIsDecidedByProvenance(t *testing.T) {
	_, _, outside, _, _ := rootsFixture(t)
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(false)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	withCodeToolsRoots(t) // empty: every non-local caller is disabled

	over := func(addr string, header http.Header) func(context.Context) context.Context {
		return func(ctx context.Context) context.Context {
			return requestinfo.NewContext(ctx, &requestinfo.Info{RemoteAddr: addr, Host: "localhost:3000", Header: header})
		}
	}
	none := func(ctx context.Context) context.Context { return ctx }
	as := func(p *principal.Principal) context.Context {
		return principal.NewContext(context.Background(), p)
	}
	tokenLegacy := &principal.Principal{Org: storage.LocalPrincipal().Org, User: storage.LocalPrincipal().User,
		WriteScope: storage.LocalPrincipal().WriteScope, Scopes: storage.LocalPrincipal().Scopes, LegacyUserID: "local"}

	cases := []struct {
		name  string
		ctx   context.Context
		local bool
	}{
		{"stdio, legacy principal", none(as(storage.LocalPrincipal())), true},
		{"stdio, no principal", none(context.Background()), true},
		{"background, default service principal", storage.ServiceContext(context.Background()), true},
		{"loopback HTTP, no auth", over("127.0.0.1:50000", nil)(context.Background()), true},
		{"loopback HTTP, legacy principal", over("[::1]:50000", nil)(as(storage.LocalPrincipal())), true},
		{"loopback 127/8", over("127.4.5.6:1", nil)(context.Background()), true},
		{"non-loopback HTTP, no auth", over("10.0.0.5:50000", nil)(context.Background()), false},
		{"non-loopback HTTP, legacy principal", over("192.0.2.10:443", nil)(as(storage.LocalPrincipal())), false},
		{"non-loopback HTTP, user_id local", over("192.0.2.10:443", nil)(as(storage.PrincipalForUser("local"))), false},
		{"loopback through a proxy", over("127.0.0.1:50000", http.Header{"X-Forwarded-For": {"198.51.100.7"}})(context.Background()), false},
		{"loopback, Forwarded header", over("127.0.0.1:50000", http.Header{"Forwarded": {"for=198.51.100.7"}})(context.Background()), false},
		{"loopback, X-Real-IP header", over("127.0.0.1:50000", http.Header{"X-Real-Ip": {"198.51.100.7"}})(context.Background()), false},
		{"unparseable peer", over("somewhere", nil)(context.Background()), false},
		{"token claiming org:legacy, stdio", none(as(tokenLegacy)), false},
		{"token claiming org:legacy, loopback", over("127.0.0.1:1", nil)(as(tokenLegacy)), false},
		{"tenant token", none(as(testPrincipal())), false},
	}
	for _, c := range cases {
		err := CheckCodeToolsRoot(c.ctx, outside)
		if c.local && err != nil {
			t.Errorf("%s: confined (%v), want the local user's unconfined access", c.name, err)
		}
		if !c.local && !errors.Is(err, ErrCodeToolsDisabled) {
			t.Errorf("%s: %v, want confined (ErrCodeToolsDisabled with no roots)", c.name, err)
		}
	}

	// A user_id of "local" reproduces the local principal exactly, flag
	// included; a decoded copy of it does not carry the flag.
	if !storage.PrincipalForUser("local").FromLegacyPath() || tokenLegacy.FromLegacyPath() {
		t.Error("the legacy-path flag is not set by the legacy path only")
	}
	raw, _ := json.Marshal(storage.LocalPrincipal())
	var decoded principal.Principal
	_ = json.Unmarshal(raw, &decoded)
	if decoded.FromLegacyPath() {
		t.Error("a principal decoded from JSON carries the legacy-path flag")
	}
}

// TestNoHTTPCallerIsLocalWhenAnAuthProviderIsInstalled: with team mode, Mem
// or any module authentication provider installed, HTTP callers are tenants,
// even on a plain loopback connection. stdio stays local.
func TestNoHTTPCallerIsLocalWhenAnAuthProviderIsInstalled(t *testing.T) {
	_, _, outside, _, _ := rootsFixture(t)
	previous := storage.RequirePrincipal()
	storage.SetRequirePrincipal(false)
	t.Cleanup(func() { storage.SetRequirePrincipal(previous) })
	withCodeToolsRoots(t)
	prevAuth := requestinfo.HTTPAuthActive()
	t.Cleanup(func() { requestinfo.SetHTTPAuthActive(prevAuth) })

	loopback := requestinfo.NewContext(context.Background(), &requestinfo.Info{RemoteAddr: "127.0.0.1:50000", Host: "127.0.0.1:3000"})

	requestinfo.SetHTTPAuthActive(false)
	if err := CheckCodeToolsRoot(loopback, outside); err != nil {
		t.Errorf("plain loopback with no auth provider was confined: %v", err)
	}
	requestinfo.SetHTTPAuthActive(true)
	if err := CheckCodeToolsRoot(loopback, outside); !errors.Is(err, ErrCodeToolsDisabled) {
		t.Errorf("plain loopback with an auth provider installed: %v, want confined", err)
	}
	if err := CheckCodeToolsRoot(principal.NewContext(context.Background(), storage.LocalPrincipal()), outside); err != nil {
		t.Errorf("stdio with an auth provider installed was confined: %v", err)
	}
}
