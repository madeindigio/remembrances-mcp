package team

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// ProviderID is the module id the team auth provider reports.
const ProviderID modules.ModuleID = "auth.team"

// NoTeamMessage is the body of the 503 a team mode server answers with until
// a team exists.
const NoTeamMessage = "Service Unavailable: team mode is on but no team exists yet; run `remembrances-mcp team init` on the server"

// Verifier is what the auth provider needs from the team service.
type Verifier interface {
	HasTeam(ctx context.Context) bool
	VerifyToken(ctx context.Context, raw string) (*Member, error)
}

// Authentication errors. Every one of them is answered with 401; the text is
// for the server log and never carries a secret.
var (
	ErrMissingBearer = errors.New("team: no bearer token")
	ErrNotTeamToken  = errors.New("team: bearer is not a team token")
)

// AuthProvider is the OSS team mode modules.HTTPAuthProvider.
//
// It follows the pattern Alchemai Mem uses: its Middleware verifies the bearer
// token and installs the fixed team principal in the request context, so
// rule 1 of transport.PrincipalMiddleware ("a principal already in the
// context wins") keeps it. Authenticate then reports the result the
// middleware already computed, so a token is verified once per request.
//
// It is fail closed: in team mode there is no other provider, so a request
// with no bearer, or with a bearer that is not a team token, is rejected
// rather than abstained on.
type AuthProvider struct {
	verifier Verifier
	logger   *slog.Logger
}

// NewAuthProvider builds the provider over a verifier, normally *Service.
func NewAuthProvider(v Verifier, logger *slog.Logger) *AuthProvider {
	if logger == nil {
		logger = slog.Default()
	}
	return &AuthProvider{verifier: v, logger: logger}
}

// ModuleInfo identifies the provider. It is not registered in the module
// registry: it is installed by the core when team mode is on, never loaded
// from configuration next to another provider.
func (p *AuthProvider) ModuleInfo() modules.ModuleInfo {
	return modules.ModuleInfo{
		ID:          ProviderID,
		Name:        "Team mode authentication",
		Description: "Authenticates rmt_ team tokens and runs every member as the shared team principal",
		Version:     "1.0.0",
		Author:      "Remembrances Team",
		License:     "MIT",
		New:         func() modules.Module { return &AuthProvider{logger: slog.Default()} },
	}
}

// authResult is what the middleware hands down to Authenticate.
type authResult struct {
	info *modules.AuthInfo
	err  error
}

type authResultKey struct{}

// Middleware gates on the existence of a team, verifies the bearer and, when
// it is valid, installs the team principal.
func (p *AuthProvider) Middleware() modules.HTTPMiddleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if p.verifier == nil || !p.verifier.HasTeam(ctx) {
				w.Header().Set("Retry-After", "30")
				http.Error(w, NoTeamMessage, http.StatusServiceUnavailable)
				return
			}

			info, m, err := p.verify(r)
			ctx = context.WithValue(ctx, authResultKey{}, &authResult{info: info, err: err})
			if err == nil {
				ctx = principal.NewContext(ctx, m.Principal())
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Authenticate reports the outcome of the bearer verification. When the
// provider's own middleware ran it reuses that outcome; otherwise it verifies
// the request itself.
func (p *AuthProvider) Authenticate(r *http.Request) (*modules.AuthInfo, error) {
	if res, ok := r.Context().Value(authResultKey{}).(*authResult); ok && res != nil {
		return res.info, res.err
	}
	info, _, err := p.verify(r)
	return info, err
}

// verify extracts and checks the bearer token. Only the token id ever reaches
// a log line.
func (p *AuthProvider) verify(r *http.Request) (*modules.AuthInfo, *Member, error) {
	raw, err := bearer(r)
	if err != nil {
		return nil, nil, err
	}
	if p.verifier == nil {
		return nil, nil, ErrNoTeam
	}
	m, err := p.verifier.VerifyToken(r.Context(), raw)
	if err != nil {
		return nil, nil, err
	}
	p.logger.Debug("Team token accepted", "token_id", m.TokenID, "path", r.URL.Path)
	return AuthInfoFor(m), m, nil
}

// AuthInfoFor renders a member as module AuthInfo. The metadata carries the
// tenancy claims under the keys transport.PrincipalMiddleware reads, so a
// principal derived from them is the same principal the middleware installs.
func AuthInfoFor(m *Member) *modules.AuthInfo {
	p := m.Principal()
	return &modules.AuthInfo{
		UserID: m.TokenID,
		Metadata: map[string]any{
			"org":         p.Org,
			"user":        p.User,
			"scopes":      append([]string(nil), p.Scopes...),
			"write_scope": p.WriteScope,
			"token_id":    m.TokenID,
			"team":        m.Team.Slug,
		},
	}
}

// bearer returns the team token of the Authorization header.
func bearer(r *http.Request) (string, error) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" {
		return "", ErrMissingBearer
	}
	scheme, value, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%w: Authorization is not a bearer credential", ErrMissingBearer)
	}
	value = strings.TrimSpace(value)
	if !LooksLikeToken(value) {
		return "", ErrNotTeamToken
	}
	return value, nil
}
