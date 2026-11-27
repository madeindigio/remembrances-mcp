package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
)

// TestModuleRoutesCarryTheirProvenance: a module route call must carry where
// it came from, so the code tools never take a network call for a local one.
func TestModuleRoutesCarryTheirProvenance(t *testing.T) {
	var got *requestinfo.Info
	tr := NewHTTPTransport(":0")
	tr.RegisterModuleRoutes([]modules.HTTPEndpointProvider{&endpointProvider{
		id:       "test.http.provenance",
		basePath: "/api/prov",
		routes: []modules.HTTPRoute{{Method: http.MethodGet, Path: "/x", Handler: func(w http.ResponseWriter, r *http.Request) {
			got, _ = requestinfo.FromContext(r.Context())
		}}},
	}})

	for addr, loopback := range map[string]bool{"203.0.113.9:4000": false, "127.0.0.1:4000": true} {
		got = nil
		req := httptest.NewRequest(http.MethodGet, "/api/prov/x", nil)
		req.RemoteAddr = addr
		tr.Handler().ServeHTTP(httptest.NewRecorder(), req)
		if got == nil {
			t.Fatalf("%s: the module route saw no request info", addr)
		}
		if got.FromLoopback() != loopback {
			t.Errorf("%s: FromLoopback() = %v, want %v", addr, got.FromLoopback(), loopback)
		}
	}
}

// TestInstallingAnAuthProviderEndsLocalHTTPCalls: registering module routes
// with an authentication provider marks HTTP callers as tenants.
func TestInstallingAnAuthProviderEndsLocalHTTPCalls(t *testing.T) {
	prev := requestinfo.HTTPAuthActive()
	t.Cleanup(func() { requestinfo.SetHTTPAuthActive(prev) })
	requestinfo.SetHTTPAuthActive(false)

	tr := NewHTTPTransport(":0")
	tr.RegisterModuleRoutes(nil)
	if requestinfo.HTTPAuthActive() {
		t.Fatal("registering routes without a provider marked auth active")
	}
	tr.RegisterModuleRoutes(nil, &authProvider{id: "test.auth.provenance"})
	if !requestinfo.HTTPAuthActive() {
		t.Fatal("an auth provider did not mark HTTP callers as tenants")
	}
	info := &requestinfo.Info{RemoteAddr: "127.0.0.1:1"}
	if info.LocalCall() {
		t.Error("a loopback call counts as local with an auth provider installed")
	}
}

// TestModuleRoutesOverwriteAnyCarriedRequestInfo: request info a middleware
// put in the context is replaced by the transport's own, from the request.
func TestModuleRoutesOverwriteAnyCarriedRequestInfo(t *testing.T) {
	var got *requestinfo.Info
	tr := NewHTTPTransport(":0")
	tr.RegisterModuleRoutes([]modules.HTTPEndpointProvider{&endpointProvider{
		id:       "test.http.overwrite",
		basePath: "/api/ow",
		routes: []modules.HTTPRoute{{Method: http.MethodGet, Path: "/x", Handler: func(w http.ResponseWriter, r *http.Request) {
			got, _ = requestinfo.FromContext(r.Context())
		}}},
	}})
	req := httptest.NewRequest(http.MethodGet, "/api/ow/x", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	forged := &requestinfo.Info{RemoteAddr: "127.0.0.1:1", Host: "localhost"}
	req = req.WithContext(requestinfo.NewContext(req.Context(), forged))
	tr.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if got == nil || got == forged || got.RemoteAddr != "203.0.113.9:4000" {
		t.Errorf("the module route kept a carried request info: %+v", got)
	}
}
