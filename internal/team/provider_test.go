package team

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/transport"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// fakeVerifier accepts exactly one token.
type fakeVerifier struct {
	hasTeam bool
	good    string
	refuse  error
	team    *Team
	calls   int
}

func (f *fakeVerifier) HasTeam(context.Context) bool { return f.hasTeam }

func (f *fakeVerifier) VerifyToken(_ context.Context, raw string) (*Member, error) {
	f.calls++
	if raw == f.good {
		return &Member{TokenID: TokenID(raw), Label: "alice", Team: f.team}, nil
	}
	if f.refuse != nil {
		return nil, f.refuse
	}
	return nil, ErrInvalidToken
}

var testTeam = &Team{Slug: "acme", Name: "Acme", Org: "org:team_acme", Scope: "mem_scope:team_acme"}

// chain builds the exact stack the MCP endpoint and module routes use: the
// module auth layer, then the principal layer, then the handler.
func chain(p modules.HTTPAuthProvider, logger *slog.Logger, h http.Handler) http.Handler {
	return modules.AuthMiddleware([]modules.HTTPAuthProvider{p}, logger)(transport.PrincipalMiddleware(logger)(h))
}

func TestAuthProviderStatusCodes(t *testing.T) {
	_, good, _ := newCredential(TokenPrefix)
	_, other, _ := newCredential(TokenPrefix)

	cases := []struct {
		name    string
		hasTeam bool
		header  string
		refuse  error
		want    int
	}{
		{"valid token", true, "Bearer " + good, nil, http.StatusOK},
		{"lowercase scheme", true, "bearer " + good, nil, http.StatusOK},
		{"wrong token", true, "Bearer " + other, nil, http.StatusUnauthorized},
		{"revoked token", true, "Bearer " + other, ErrRevoked, http.StatusUnauthorized},
		{"expired token", true, "Bearer " + other, ErrExpired, http.StatusUnauthorized},
		{"no header", true, "", nil, http.StatusUnauthorized},
		{"basic auth", true, "Basic dXNlcjpwYXNz", nil, http.StatusUnauthorized},
		{"non-team bearer", true, "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig", nil, http.StatusUnauthorized},
		{"no team yet, valid token", false, "Bearer " + good, nil, http.StatusServiceUnavailable},
		{"no team yet, no header", false, "", nil, http.StatusServiceUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := &fakeVerifier{hasTeam: c.hasTeam, good: good, refuse: c.refuse, team: testTeam}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			h := chain(NewAuthProvider(v, logger), logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, c.want, rec.Body.String())
			}
			if c.want == http.StatusServiceUnavailable && !strings.Contains(rec.Body.String(), "remembrances-mcp team init") {
				t.Errorf("the 503 does not point at team init: %q", rec.Body.String())
			}
			if c.want == http.StatusOK && v.calls != 1 {
				t.Errorf("the token was verified %d times, want once", v.calls)
			}
			for _, secret := range []string{good, other} {
				parsed, _ := parseCredential(TokenPrefix, secret)
				if strings.Contains(logs.String(), parsed.secret) {
					t.Fatalf("a secret reached the log:\n%s", logs.String())
				}
			}
		})
	}
}

func TestAuthProviderInstallsExactlyTheTeamPrincipal(t *testing.T) {
	_, good, _ := newCredential(TokenPrefix)
	v := &fakeVerifier{hasTeam: true, good: good, team: testTeam}

	var got *principal.Principal
	var info *modules.AuthInfo
	h := chain(NewAuthProvider(v, nil), nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = principal.FromContext(r.Context())
		info, _ = modules.AuthInfoFromContext(r.Context())
	}))

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+good)
	h.ServeHTTP(httptest.NewRecorder(), req)

	want := &principal.Principal{
		Org:        "org:team_acme",
		User:       "app_user:team_member_" + TokenID(good),
		Scopes:     []string{"mem_scope:team_acme"},
		WriteScope: "mem_scope:team_acme",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("principal = %+v, want %+v", got, want)
	}
	if got.IsAdmin || got.IsService {
		t.Fatal("a member must not be admin or service")
	}
	if info == nil || info.UserID != TokenID(good) || info.Metadata["org"] != want.Org || info.Metadata["write_scope"] != want.WriteScope {
		t.Fatalf("auth info = %+v", info)
	}
}

func TestPrincipalDerivedFromClaimsMatchesTheInstalledOne(t *testing.T) {
	// Without the provider's middleware, PrincipalMiddleware falls back to the
	// claims. Both paths must agree, so a caller wiring only Authenticate gets
	// the same identity.
	_, good, _ := newCredential(TokenPrefix)
	p := NewAuthProvider(&fakeVerifier{hasTeam: true, good: good, team: testTeam}, nil)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+good)
	info, err := p.Authenticate(req)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}

	var got *principal.Principal
	h := transport.PrincipalMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = principal.FromContext(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), req.WithContext(modules.ContextWithAuthInfo(req.Context(), info)))

	want := testTeam.Principal(TokenID(good))
	want.LegacyUserID = TokenID(good)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("derived principal = %+v, want %+v", got, want)
	}
}

func TestBearerParsing(t *testing.T) {
	_, good, _ := newCredential(TokenPrefix)
	cases := []struct {
		header string
		want   error
	}{
		{"Bearer " + good, nil},
		{"Bearer   " + good + "  ", nil},
		{"", ErrMissingBearer},
		{"Bearer", ErrMissingBearer},
		{"Token " + good, ErrMissingBearer},
		{"Bearer abc", ErrNotTeamToken},
		{"Bearer rmi_" + strings.TrimPrefix(good, TokenPrefix), ErrNotTeamToken},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.header != "" {
			req.Header.Set("Authorization", c.header)
		}
		_, err := bearer(req)
		if !errors.Is(err, c.want) && !(c.want == nil && err == nil) {
			t.Errorf("bearer(%q) = %v, want %v", c.header, err, c.want)
		}
	}
}
