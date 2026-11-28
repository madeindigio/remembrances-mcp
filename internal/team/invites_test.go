package team

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"

	"github.com/madeindigio/remembrances-mcp/v2/internal/transport"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

func TestParseInvitePolicy(t *testing.T) {
	for in, want := range map[string]InvitePolicy{"": InvitesMembers, "members": InvitesMembers, "admin-cli": InvitesAdminCLI} {
		got, err := ParseInvitePolicy(in)
		if err != nil || got != want {
			t.Errorf("ParseInvitePolicy(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseInvitePolicy("everyone"); err == nil {
		t.Error("an unknown policy was accepted")
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	l := NewRateLimiter(5)
	l.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("1.2.3.4"); !ok {
			t.Fatalf("attempt %d refused within the burst", i+1)
		}
	}
	ok, wait := l.Allow("1.2.3.4")
	if ok || wait <= 0 || wait > 12*time.Second {
		t.Fatalf("sixth attempt: ok=%v wait=%v, want refused with a wait of about 12s", ok, wait)
	}
	if ok, _ := l.Allow("5.6.7.8"); !ok {
		t.Fatal("another IP shares the bucket")
	}
	now = now.Add(12 * time.Second)
	if ok, _ := l.Allow("1.2.3.4"); !ok {
		t.Fatal("a token was not refilled after 12s")
	}
	if ok, _ := l.Allow("1.2.3.4"); ok {
		t.Fatal("more than one token was refilled after 12s")
	}
	if NewRateLimiter(0).perMinute != 5 {
		t.Fatal("the default rate is not 5 per minute")
	}
}

func memberCtx(tokenID string) context.Context {
	return principal.NewContext(context.Background(), testTeam.Principal(tokenID))
}

func TestMemberInvitesRefusals(t *testing.T) {
	svc := fakeTeamService()
	id, _ := newID()

	cases := []struct {
		name   string
		policy InvitePolicy
		ctx    context.Context
		want   error
	}{
		{"admin-cli policy", InvitesAdminCLI, memberCtx(id), ErrInvitesAdminOnly},
		{"no principal", InvitesMembers, context.Background(), ErrNotMember},
		{"the stdio local principal", InvitesMembers, principal.NewContext(context.Background(), &principal.Principal{
			Org: "org:legacy", User: "app_user:legacy_local", WriteScope: "mem_scope:legacy_personal_local"}), ErrNotMember},
		{"a service principal of the team", InvitesMembers, principal.NewContext(context.Background(), testTeam.ServicePrincipal()), ErrNotMember},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := MemberInvites{Service: svc, Policy: c.policy}
			if _, err := m.Create(c.ctx, 1, nil); !errors.Is(err, c.want) {
				t.Errorf("Create: %v, want %v", err, c.want)
			}
			if _, err := m.List(c.ctx); !errors.Is(err, c.want) {
				t.Errorf("List: %v, want %v", err, c.want)
			}
			if err := m.Revoke(c.ctx, id); !errors.Is(err, c.want) {
				t.Errorf("Revoke: %v, want %v", err, c.want)
			}
		})
	}

	if got, err := svc.memberTokenID(memberCtx(id)); err != nil || got != id {
		t.Fatalf("memberTokenID of a member = %q, %v", got, err)
	}
	m := MemberInvites{Service: svc, Policy: InvitesMembers}
	if _, err := m.Create(memberCtx(id), MaxInviteUses+1, nil); err == nil {
		t.Error("max_uses above the cap was accepted")
	}
	past := time.Now().Add(-time.Hour)
	if _, err := m.Create(memberCtx(id), 1, &past); err == nil {
		t.Error("an expiry in the past was accepted")
	}
}

// apiWithTeamRoutesTrust is apiWithTeamRoutes with a trusted-proxies setting.
func apiWithTeamRoutesTrust(t *testing.T, trust *ProxyTrust, limiter *RateLimiter) http.Handler {
	t.Helper()
	api := transport.NewHTTPTransport("127.0.0.1:0")
	api.RegisterModuleRoutes([]modules.HTTPEndpointProvider{RedeemRoutes{Service: fakeTeamService(), Limiter: limiter, Proxies: trust}})
	return api.Handler()
}

// apiWithTeamRoutes registers the team routes exactly as main does.
func apiWithTeamRoutes(t *testing.T, svc *Service, policy InvitePolicy, v Verifier, limiter *RateLimiter) http.Handler {
	t.Helper()
	api := transport.NewHTTPTransport("127.0.0.1:0")
	if err := api.SetupMCPRoutes(nil); err != nil {
		t.Fatal(err)
	}
	provider := NewAuthProvider(v, nil)
	api.RegisterModuleRoutes([]modules.HTTPEndpointProvider{InviteRoutes{Invites: MemberInvites{Service: svc, Policy: policy}}}, provider)
	api.RegisterModuleRoutes([]modules.HTTPEndpointProvider{RedeemRoutes{Service: svc, Limiter: limiter}})
	return api.Handler()
}

func TestTeamRoutesAuthAndPolicy(t *testing.T) {
	_, good, _ := newCredential(TokenPrefix)
	v := &fakeVerifier{hasTeam: true, good: good, team: testTeam}

	cases := []struct {
		name   string
		policy InvitePolicy
		path   string
		auth   string
		body   string
		want   int
	}{
		{"create without a token", InvitesMembers, "/team/invites", "", "{}", http.StatusUnauthorized},
		{"create under admin-cli", InvitesAdminCLI, "/team/invites", "Bearer " + good, "{}", http.StatusForbidden},
		{"redeem needs no token", InvitesMembers, "/team/redeem", "", `{"code":"rmi_nope"}`, http.StatusBadRequest},
		{"redeem with a bad body", InvitesMembers, "/team/redeem", "", `not json`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := apiWithTeamRoutes(t, fakeTeamService(), c.policy, v, NewRateLimiter(100))
			req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, c.want, rec.Body.String())
			}
		})
	}
}

func TestRedeemIsRateLimitedPerIP(t *testing.T) {
	v := &fakeVerifier{hasTeam: true, team: testTeam}
	h := apiWithTeamRoutes(t, fakeTeamService(), InvitesMembers, v, NewRateLimiter(3))

	post := func(ip string) int {
		req := httptest.NewRequest(http.MethodPost, "/team/redeem", strings.NewReader(`{"code":"rmi_x"}`))
		req.RemoteAddr = ip + ":40000"
		req.Header.Set("X-Forwarded-For", "9.9.9.9") // must be ignored
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Error("a 429 without Retry-After")
		}
		return rec.Code
	}
	for i := 0; i < 3; i++ {
		if got := post("10.0.0.1"); got != http.StatusBadRequest {
			t.Fatalf("attempt %d: %d", i+1, got)
		}
	}
	if got := post("10.0.0.1"); got != http.StatusTooManyRequests {
		t.Fatalf("fourth attempt: %d, want 429", got)
	}
	if got := post("10.0.0.2"); got != http.StatusBadRequest {
		t.Fatalf("another IP: %d, want 400", got)
	}
}

func TestTeamToolsUnderAdminCLI(t *testing.T) {
	m := MemberInvites{Service: fakeTeamService(), Policy: InvitesAdminCLI}
	tools, err := m.Tools()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, d := range tools {
		names[d.Tool.Name] = true
		args, _ := json.Marshal(map[string]string{"id": "aaaaaaaaaaaaaaaa"})
		_, err := d.Handler(memberCtx("aaaaaaaaaaaaaaaa"), &protocol.CallToolRequest{Name: d.Tool.Name, RawArguments: args})
		if !errors.Is(err, ErrInvitesAdminOnly) {
			t.Errorf("%s under admin-cli: %v", d.Tool.Name, err)
		}
	}
	for _, n := range []string{"team_create_invite", "team_list_invites", "team_revoke_invite"} {
		if !names[n] {
			t.Errorf("tool %s is missing", n)
		}
	}
}
