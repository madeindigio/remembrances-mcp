package indexer

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// TestTheBootRestoreHonoursTheCurrentRoots: a stored watch is restored at
// start-up as the service principal, which the per-caller rule treats as
// local. In a multi-tenant deployment its root is held to the operator's
// current code-tools-roots instead, and a skipped restore is logged with a
// code and a count only. A local deployment is unchanged.
func TestTheBootRestoreHonoursTheCurrentRoots(t *testing.T) {
	allowed, inside, outside, _, _ := rootsFixture(t)
	legacyOrg := storage.LocalPrincipal().Org

	var logs bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })
	prevAuth := requestinfo.HTTPAuthActive()
	t.Cleanup(func() { requestinfo.SetHTTPAuthActive(prevAuth) })
	requestinfo.SetHTTPAuthActive(false)
	prevRequire := storage.RequirePrincipal()
	t.Cleanup(func() { storage.SetRequirePrincipal(prevRequire) })

	boot := func(t *testing.T, root string) *WatcherManager {
		t.Helper()
		st := newByIDStorage()
		p := watchedProject(t, "proj_boot", "boot")
		p.RootPath = root
		p.WatcherEnabled = true
		st.add(legacyOrg, p)
		wm := NewWatcherManager(NewIndexer(st, nil, DefaultIndexerConfig()), st)
		t.Cleanup(func() { _ = wm.Stop() })
		if err := wm.AutoActivateOnStartup(context.Background()); err != nil {
			t.Fatalf("AutoActivateOnStartup: %v", err)
		}
		return wm
	}
	active := func(wm *WatcherManager) bool {
		return wm.GetActiveProject(storage.ServiceContext(context.Background())) == "proj_boot"
	}

	t.Run("multi-tenant, inside the roots", func(t *testing.T) {
		storage.SetRequirePrincipal(true)
		withCodeToolsRoots(t, allowed)
		if !active(boot(t, inside)) {
			t.Error("a stored watch inside the roots was not restored")
		}
	})
	t.Run("multi-tenant, outside the roots", func(t *testing.T) {
		storage.SetRequirePrincipal(true)
		withCodeToolsRoots(t, allowed)
		logs.Reset()
		if active(boot(t, outside)) {
			t.Error("a stored watch outside the current roots was restored")
		}
		out := logs.String()
		if !strings.Contains(out, "code=outside_code_tools_roots") || !strings.Contains(out, "count=1") {
			t.Errorf("the skip was not logged with its code and count: %q", out)
		}
		if strings.Contains(out, "proj_boot") || strings.Contains(out, outside) {
			t.Errorf("the skip log names the project or its path: %q", out)
		}
	})
	t.Run("multi-tenant through an auth provider, no roots", func(t *testing.T) {
		storage.SetRequirePrincipal(false)
		requestinfo.SetHTTPAuthActive(true)
		t.Cleanup(func() { requestinfo.SetHTTPAuthActive(false) })
		withCodeToolsRoots(t)
		logs.Reset()
		if active(boot(t, inside)) {
			t.Error("a stored watch was restored with the code tools disabled")
		}
		if !strings.Contains(logs.String(), "code=code_tools_disabled") {
			t.Errorf("the skip was not logged as code_tools_disabled: %q", logs.String())
		}
	})
	t.Run("local deployment unchanged", func(t *testing.T) {
		storage.SetRequirePrincipal(false)
		withCodeToolsRoots(t)
		if !active(boot(t, outside)) {
			t.Error("a local deployment no longer restores its stored watch")
		}
	})
}
