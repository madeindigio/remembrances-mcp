package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/modules"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// Invites over MCP and the HTTP API (B6).
//
// Members create invite codes with their team token; a newcomer redeems a
// code for a token of their own at POST /team/redeem, the one route of team
// mode that is not behind the team auth layer. The config switch
// team-invites decides whether members may create invites at all.

// InvitePolicy is the team-invites setting.
type InvitePolicy string

// Invite policies.
const (
	// InvitesMembers lets any team token create, list and revoke invites.
	InvitesMembers InvitePolicy = "members"
	// InvitesAdminCLI reserves invite management to the team CLI.
	InvitesAdminCLI InvitePolicy = "admin-cli"
)

// ParseInvitePolicy reads the team-invites setting; empty means members.
func ParseInvitePolicy(s string) (InvitePolicy, error) {
	switch InvitePolicy(strings.TrimSpace(s)) {
	case "", InvitesMembers:
		return InvitesMembers, nil
	case InvitesAdminCLI:
		return InvitesAdminCLI, nil
	default:
		return "", fmt.Errorf("team-invites must be %q or %q, got %q", InvitesMembers, InvitesAdminCLI, s)
	}
}

// Errors of the member invite surface.
var (
	ErrInvitesAdminOnly = errors.New("team: invites are managed with the team CLI on this server (team-invites: admin-cli)")
	ErrNotMember        = errors.New("team: this call needs a team token")
)

// DefaultMemberInviteTTL is the expiry of a member-created invite that names
// none: an invite is a bearer secret, so it should not live for ever by
// default.
const DefaultMemberInviteTTL = 7 * 24 * time.Hour

// MaxInviteUses caps max_uses on a member-created invite.
const MaxInviteUses = 1000

// MaxMemberInviteTTL caps how far ahead a member-created invite may expire.
// An invite outlives a revocation of its creator only until RevokeToken's
// cascade reaches it, and the cap keeps a forgotten one from lasting for
// years. Operator invites from the team CLI are not capped.
const MaxMemberInviteTTL = 30 * 24 * time.Hour

// memberTokenID returns the token id of the team member a context runs as.
// The principal is the one the team auth provider installed; anything else
// (the stdio local principal, a service principal) is not a member.
func (s *Service) memberTokenID(ctx context.Context) (string, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return "", err
	}
	p, ok := principal.FromContext(ctx)
	if !ok || p.Org != t.Org || p.IsService {
		return "", ErrNotMember
	}
	id, ok := strings.CutPrefix(p.User, "app_user:team_member_")
	if !ok || !validID(id) {
		return "", ErrNotMember
	}
	return id, nil
}

// MemberInvites is the member-facing invite API, shared by the MCP tools and
// the HTTP routes.
type MemberInvites struct {
	Service *Service
	Policy  InvitePolicy
}

func (m MemberInvites) check(ctx context.Context) (string, error) {
	if m.Policy == InvitesAdminCLI {
		return "", ErrInvitesAdminOnly
	}
	return m.Service.memberTokenID(ctx)
}

// Create mints an invite attributed to the calling member.
func (m MemberInvites) Create(ctx context.Context, maxUses int, expiresAt *time.Time) (*IssuedInvite, error) {
	member, err := m.check(ctx)
	if err != nil {
		return nil, err
	}
	if maxUses > MaxInviteUses {
		return nil, fmt.Errorf("team: max_uses is capped at %d", MaxInviteUses)
	}
	if expiresAt == nil {
		e := time.Now().Add(DefaultMemberInviteTTL).UTC()
		expiresAt = &e
	} else if !expiresAt.After(time.Now()) {
		return nil, errors.New("team: expires_at is in the past")
	} else if expiresAt.After(time.Now().Add(MaxMemberInviteTTL)) {
		return nil, fmt.Errorf("team: a member invite expires at most %d days ahead", int(MaxMemberInviteTTL.Hours()/24))
	}
	return m.Service.CreateInvite(ctx, InviteOptions{MaxUses: maxUses, ExpiresAt: expiresAt, CreatedBy: member})
}

// List lists the team's invites.
func (m MemberInvites) List(ctx context.Context) ([]InviteInfo, error) {
	if _, err := m.check(ctx); err != nil {
		return nil, err
	}
	return m.Service.ListInvites(ctx)
}

// Revoke revokes an invite. There are no roles in team mode, so any member
// may revoke any invite.
func (m MemberInvites) Revoke(ctx context.Context, id string) error {
	member, err := m.check(ctx)
	if err != nil {
		return err
	}
	if err := m.Service.RevokeInvite(ctx, id); err != nil {
		return err
	}
	slog.Info("Team invite revoked by a member", "invite_id", id, "by_token_id", member)
	return nil
}

// ---- MCP tools ----

// CreateInviteInput is the argument of team_create_invite.
type CreateInviteInput struct {
	MaxUses        int `json:"max_uses,omitempty" description:"How many people can redeem the code (default 1)"`
	ExpiresInHours int `json:"expires_in_hours,omitempty" description:"Hours until the code expires (default 168, one week)"`
}

// RevokeInviteInput is the argument of team_revoke_invite.
type RevokeInviteInput struct {
	ID string `json:"id" description:"The invite id, as team_list_invites shows it" required:"true"`
}

// ListInvitesInput is the (empty) argument of team_list_invites.
type ListInvitesInput struct{}

// Tools returns the team mode MCP tools. They are registered only when team
// mode is on.
func (m MemberInvites) Tools() ([]modules.ToolDefinition, error) {
	create, err := protocol.NewTool("team_create_invite",
		"Create a single-use (or N-use) invite code that lets a new member join this team's shared memory. "+
			"The code is shown once: hand it to the person, who redeems it with POST /team/redeem for a token of their own.",
		CreateInviteInput{})
	if err != nil {
		return nil, err
	}
	list, err := protocol.NewTool("team_list_invites", "List this team's invite codes: id, uses, creator, expiry, status. Codes themselves are never shown.", ListInvitesInput{})
	if err != nil {
		return nil, err
	}
	revoke, err := protocol.NewTool("team_revoke_invite", "Revoke an invite code so it can no longer be redeemed. Tokens already redeemed with it stay valid.", RevokeInviteInput{})
	if err != nil {
		return nil, err
	}
	return []modules.ToolDefinition{
		{Tool: create, Handler: m.createTool},
		{Tool: list, Handler: m.listTool},
		{Tool: revoke, Handler: m.revokeTool},
	}, nil
}

func textResult(s string) *protocol.CallToolResult {
	return protocol.NewCallToolResult([]protocol.Content{&protocol.TextContent{Type: "text", Text: s}}, false)
}

func (m MemberInvites) createTool(ctx context.Context, req *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var in CreateInviteInput
	if len(req.RawArguments) > 0 {
		if err := json.Unmarshal(req.RawArguments, &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	var exp *time.Time
	if in.ExpiresInHours > 0 {
		e := time.Now().Add(time.Duration(in.ExpiresInHours) * time.Hour).UTC()
		exp = &e
	}
	inv, err := m.Create(ctx, in.MaxUses, exp)
	if err != nil {
		return nil, err
	}
	return textResult(fmt.Sprintf("Invite %s created: %d use(s), expires %s.\nCode (shown once): %s\nRedeem with: POST /team/redeem {\"code\": \"<code>\", \"label\": \"<who>\"}",
		inv.Info.ID, inv.Info.MaxUses, inv.Info.ExpiresAt.Format(time.RFC3339), inv.Code)), nil
}

func (m MemberInvites) listTool(ctx context.Context, _ *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	invites, err := m.List(ctx)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(invites, "", "  ")
	if err != nil {
		return nil, err
	}
	return textResult(string(b)), nil
}

func (m MemberInvites) revokeTool(ctx context.Context, req *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var in RevokeInviteInput
	if err := json.Unmarshal(req.RawArguments, &in); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := m.Revoke(ctx, strings.TrimSpace(in.ID)); err != nil {
		return nil, err
	}
	return textResult("Invite " + in.ID + " revoked."), nil
}

// ---- HTTP routes ----

// InviteRoutes serves POST /team/invites. It is registered behind the team
// auth layer.
type InviteRoutes struct {
	Invites MemberInvites
}

// ModuleInfo identifies the routes in the API document.
func (InviteRoutes) ModuleInfo() modules.ModuleInfo {
	return modules.ModuleInfo{ID: "team.invites", Name: "Team invites", New: func() modules.Module { return InviteRoutes{} }}
}

// BasePath is /team.
func (InviteRoutes) BasePath() string { return "/team" }

// Routes lists the authenticated team routes.
func (r InviteRoutes) Routes() []modules.HTTPRoute {
	return []modules.HTTPRoute{{
		Method:      http.MethodPost,
		Path:        "/invites",
		Handler:     r.create,
		Description: "Create an invite code for the team (team token required; 403 when team-invites is admin-cli)",
	}}
}

// createInviteBody is the body of POST /team/invites.
type createInviteBody struct {
	MaxUses   int        `json:"max_uses"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func (r InviteRoutes) create(w http.ResponseWriter, req *http.Request) {
	var body createInviteBody
	if req.Body != nil && req.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	inv, err := r.Invites.Create(req.Context(), body.MaxUses, body.ExpiresAt)
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]interface{}{"code": inv.Code, "invite": inv.Info})
	case errors.Is(err, ErrInvitesAdminOnly), errors.Is(err, ErrNotMember):
		writeJSONError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrNoTeam):
		writeJSONError(w, http.StatusServiceUnavailable, NoTeamMessage)
	default:
		slog.Warn("Team invite creation failed", "error", err)
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}

// RedeemRoutes serves POST /team/redeem. It is the one team mode route
// registered without the team auth layer: a newcomer has no token yet. It is
// rate limited per client IP, and every refusal of a code gets the same
// answer, so the endpoint does not reveal whether a code exists, has
// expired, was revoked or is used up.
type RedeemRoutes struct {
	Service *Service
	Limiter *RateLimiter
	// Proxies decides when X-Forwarded-For is believed. Nil trusts no one.
	Proxies *ProxyTrust
}

// ModuleInfo identifies the route in the API document.
func (RedeemRoutes) ModuleInfo() modules.ModuleInfo {
	return modules.ModuleInfo{ID: "team.redeem", Name: "Team invite redemption", New: func() modules.Module { return RedeemRoutes{} }}
}

// BasePath is /team.
func (RedeemRoutes) BasePath() string { return "/team" }

// Routes lists the unauthenticated team route.
func (r RedeemRoutes) Routes() []modules.HTTPRoute {
	return []modules.HTTPRoute{{
		Method:      http.MethodPost,
		Path:        "/redeem",
		Handler:     r.redeem,
		Description: "Redeem an invite code for a team token (unauthenticated, rate limited; the token is returned once)",
	}}
}

// redeemBody is the body of POST /team/redeem.
type redeemBody struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// redeemRefused is the single answer to every refused code.
const redeemRefused = "invalid or unusable invite code"

func (r RedeemRoutes) redeem(w http.ResponseWriter, req *http.Request) {
	if r.Limiter != nil {
		if ok, wait := r.Limiter.Allow(RateKey(r.Proxies.ClientIP(req))); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			writeJSONError(w, http.StatusTooManyRequests, "too many attempts; retry later")
			return
		}
	}
	var body redeemBody
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	label := strings.TrimSpace(body.Label)
	if len(label) > 128 {
		label = label[:128]
	}
	tok, err := r.Service.RedeemInvite(req.Context(), body.Code, label)
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]interface{}{"token": tok.Token, "token_id": tok.Info.ID})
	case errors.Is(err, ErrNoTeam):
		writeJSONError(w, http.StatusServiceUnavailable, NoTeamMessage)
	case errors.Is(err, ErrMalformed), errors.Is(err, ErrInvalidInvite), errors.Is(err, ErrRevoked),
		errors.Is(err, ErrExpired), errors.Is(err, ErrInviteExhausted):
		// The log may say why; the caller may not.
		slog.Info("Team invite redemption refused", "invite_id", inviteIDOf(body.Code), "reason", err)
		writeJSONError(w, http.StatusBadRequest, redeemRefused)
	default:
		slog.Warn("Team invite redemption failed", "invite_id", inviteIDOf(body.Code), "error", err)
		writeJSONError(w, http.StatusInternalServerError, "redemption failed")
	}
}

// inviteIDOf returns the public id of an invite code, or "" when malformed.
func inviteIDOf(code string) string {
	c, err := parseCredential(InvitePrefix, code)
	if err != nil {
		return ""
	}
	return c.id
}

// peerIP is the address of the connection's direct peer.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := parseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// ---- rate limiting ----

// RateLimiter is a per-key token bucket: each key holds up to perMinute
// tokens and regains them at perMinute per minute.
type RateLimiter struct {
	perMinute float64
	now       func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	calls   int
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewRateLimiter builds a limiter; perMinute <= 0 means the default of 5.
func NewRateLimiter(perMinute int) *RateLimiter {
	if perMinute <= 0 {
		perMinute = 5
	}
	return &RateLimiter{perMinute: float64(perMinute), now: time.Now, buckets: map[string]*bucket{}}
}

// MaxRateBuckets bounds the limiter's memory. Past it, stale buckets are
// dropped at once, and a new key is refused until one frees up: the redeem
// endpoint then answers 429 for a minute rather than letting a flood of
// source addresses grow the map without limit.
const MaxRateBuckets = 65536

// RateKey is the limiter key of a client address: the address itself for
// IPv4, and its /64 for IPv6, since one end site routinely holds a whole /64
// and would otherwise get a fresh bucket per address.
func RateKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Is4() || addr.Is4In6() {
		return ip
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// Allow spends one token of key's bucket. When none is left it reports how
// long until one is.
func (l *RateLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	l.calls++
	if l.calls%1024 == 0 {
		// A full bucket is the same as no bucket: drop them.
		for k, b := range l.buckets {
			if now.Sub(b.last) > time.Minute {
				delete(l.buckets, k)
			}
		}
	}

	b, ok := l.buckets[key]
	if !ok && len(l.buckets) >= MaxRateBuckets {
		for k, old := range l.buckets {
			if now.Sub(old.last) > time.Minute {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) >= MaxRateBuckets {
			return false, time.Minute
		}
	}
	if !ok {
		b = &bucket{tokens: l.perMinute, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Minutes() * l.perMinute
	if b.tokens > l.perMinute {
		b.tokens = l.perMinute
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / l.perMinute * float64(time.Minute))
	return false, wait
}
