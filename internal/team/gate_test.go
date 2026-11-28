package team

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcptransport "github.com/ThinkInAIXYZ/go-mcp/transport"

	"github.com/madeindigio/remembrances-mcp/v2/internal/transport"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
)

// Guard (d): with team mode on and no team yet, MCP and the HTTP API answer
// 503 and only the health endpoint answers 200. These drive the real listener
// handlers with the team provider installed the way main installs it.

type routeProvider struct{}

func (routeProvider) ModuleInfo() modules.ModuleInfo {
	return modules.ModuleInfo{ID: "test.routes", New: func() modules.Module { return routeProvider{} }}
}
func (routeProvider) BasePath() string { return "/api" }
func (routeProvider) Routes() []modules.HTTPRoute {
	return []modules.HTTPRoute{{Method: http.MethodGet, Path: "/facts", Handler: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}}}
}

func TestNoTeamYetOnlyHealthAnswers(t *testing.T) {
	_, good, _ := newCredential(TokenPrefix)

	for _, hasTeam := range []bool{false, true} {
		v := &fakeVerifier{hasTeam: hasTeam, good: good, team: testTeam}
		provider := NewAuthProvider(v, nil)

		mcp, err := transport.NewMCPHTTPServer("127.0.0.1:0", transport.DefaultMCPEndpoint, mcptransport.Stateful, nil)
		if err != nil {
			t.Fatal(err)
		}
		mcp.SetAuthProviders([]modules.HTTPAuthProvider{provider})

		api := transport.NewHTTPTransport("127.0.0.1:0")
		if err := api.SetupMCPRoutes(nil); err != nil {
			t.Fatal(err)
		}
		api.RegisterModuleRoutes([]modules.HTTPEndpointProvider{routeProvider{}}, provider)

		wantGated := http.StatusServiceUnavailable
		if hasTeam {
			wantGated = http.StatusOK
		}

		cases := []struct {
			name    string
			handler http.Handler
			method  string
			path    string
			want    int
		}{
			{"mcp listener health", mcp.Handler(), http.MethodGet, "/health", http.StatusOK},
			{"http api health", api.Handler(), http.MethodGet, "/health", http.StatusOK},
			{"http api module route", api.Handler(), http.MethodGet, "/api/facts", wantGated},
		}
		if !hasTeam {
			// With a team the MCP endpoint goes on to go-mcp, which needs a
			// running server; the gated case is the one that matters here.
			cases = append(cases, struct {
				name    string
				handler http.Handler
				method  string
				path    string
				want    int
			}{"mcp endpoint", mcp.Handler(), http.MethodPost, "/mcp", http.StatusServiceUnavailable})
		}
		for _, c := range cases {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer "+good)
			rec := httptest.NewRecorder()
			c.handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("hasTeam=%v %s: %s %s = %d, want %d (%q)", hasTeam, c.name, c.method, c.path, rec.Code, c.want, rec.Body.String())
			}
			if rec.Code == http.StatusServiceUnavailable && !strings.Contains(rec.Body.String(), "team init") {
				t.Errorf("%s: the 503 does not say how to fix it: %q", c.name, rec.Body.String())
			}
		}
	}
}
