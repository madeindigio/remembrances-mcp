package modules

import (
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/requestinfo"
)

// TestAuthMiddlewareMarksHTTPCallersAsTenants: building the authentication
// layer with any provider marks the process, so no HTTP call is taken for
// the local user; building it with none leaves the flag as it was.
func TestAuthMiddlewareMarksHTTPCallersAsTenants(t *testing.T) {
	prev := requestinfo.HTTPAuthActive()
	t.Cleanup(func() { requestinfo.SetHTTPAuthActive(prev) })
	requestinfo.SetHTTPAuthActive(false)

	_ = AuthMiddleware(nil, nil)
	if requestinfo.HTTPAuthActive() {
		t.Fatal("an authentication layer with no provider marked HTTP auth active")
	}
	_ = AuthMiddleware([]HTTPAuthProvider{&authModule{id: "test.auth.mark"}}, nil)
	if !requestinfo.HTTPAuthActive() {
		t.Fatal("an authentication layer with a provider did not mark HTTP auth active")
	}
	// It is never turned back off by building a layer without providers.
	_ = AuthMiddleware(nil, nil)
	if !requestinfo.HTTPAuthActive() {
		t.Fatal("a later layer with no provider cleared the flag")
	}
}
