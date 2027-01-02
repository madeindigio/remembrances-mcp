package team

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// Querier is the slice of the storage layer this package needs: the raw query
// entry point every storage implementation exposes. The team tables are not
// memory tables, so they are not subject to the tenancy predicates and need no
// principal in the context; the statements here are the whole access layer.
type Querier interface {
	Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error)
}

// Errors returned by the service. None of them ever carries a secret.
var (
	ErrNoTeam          = errors.New("team: no team exists yet; run `remembrances-mcp team init`")
	ErrTeamExists      = errors.New("team: a team already exists")
	ErrInvalidName     = errors.New("team: invalid team name")
	ErrInvalidToken    = errors.New("team: unknown token or wrong secret")
	ErrInvalidInvite   = errors.New("team: unknown invite or wrong code")
	ErrRevoked         = errors.New("team: credential is revoked")
	ErrExpired         = errors.New("team: credential is expired")
	ErrInviteExhausted = errors.New("team: invite has no uses left")
	ErrNotFound        = errors.New("team: not found")
)

// TouchInterval bounds how often last_used_at is written for one token, so a
// busy client costs at most one extra write per token per interval.
const TouchInterval = time.Minute

// noTeamRecheck bounds how often HasTeam asks the datastore while no team
// exists, so a server waiting for `team init` is not one query per request.
const noTeamRecheck = time.Second

// AdminCreator is the created_by value of an invite minted by the operator
// rather than by a member.
const AdminCreator = "admin-cli"

// Team is the single team of a team mode deployment.
type Team struct {
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Org   string `json:"org"`   // org record id, e.g. org:team_acme
	Scope string `json:"scope"` // mem_scope record id, e.g. mem_scope:team_acme
}

// MemberUser returns the app_user record id a member token is attributed to.
func (t *Team) MemberUser(tokenID string) string {
	return "app_user:team_member_" + tokenID
}

// Principal returns the fixed principal a member token runs as: the team org,
// the team scope as the only read scope and the write scope, and the member's
// app_user for attribution.
func (t *Team) Principal(tokenID string) *principal.Principal {
	return &principal.Principal{
		Org:        t.Org,
		User:       t.MemberUser(tokenID),
		Scopes:     []string{t.Scope},
		WriteScope: t.Scope,
	}
}

// ServicePrincipal is the identity the core's background work runs as in team
// mode, so documents the knowledge-base watcher indexes land in the team scope
// rather than in the legacy org nobody on the team can read.
func (t *Team) ServicePrincipal() *principal.Principal {
	return &principal.Principal{
		Org:        t.Org,
		Scopes:     []string{t.Scope},
		WriteScope: t.Scope,
		IsService:  true,
	}
}

// TokenInfo describes a member token. It never carries the secret or its hash.
type TokenInfo struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	Invite     string     `json:"invite,omitempty"`
}

// InviteInfo describes an invite. It never carries the code or its hash.
type InviteInfo struct {
	ID        string     `json:"id"`
	MaxUses   int        `json:"max_uses"`
	Uses      int        `json:"uses"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// IssuedToken is a freshly minted token. Token is the only copy of the secret
// that will ever exist; the caller hands it to the member and drops it.
type IssuedToken struct {
	Token string    `json:"token"`
	Info  TokenInfo `json:"info"`
}

// IssuedInvite is a freshly minted invite. Code is the only copy of the secret.
type IssuedInvite struct {
	Code string     `json:"code"`
	Info InviteInfo `json:"info"`
}

// Member is the result of a successful token verification.
type Member struct {
	TokenID string
	Label   string
	Team    *Team
}

// Principal returns the principal the member runs as.
func (m *Member) Principal() *principal.Principal { return m.Team.Principal(m.TokenID) }

// Service is the team mode core: team, tokens and invites.
type Service struct {
	db  Querier
	now func() time.Time

	team          atomic.Pointer[Team]
	noTeamCheckMu sync.Mutex
	noTeamChecked time.Time

	touched sync.Map // token id -> time.Time of the last last_used_at write
	members sync.Map // token id -> struct{}: app_user materialised
}

// NewService builds the service over a storage querier.
func NewService(db Querier) *Service {
	return &Service{db: db, now: time.Now}
}

// Init creates the team, its org and its scope. It refuses when a team exists:
// a deployment has exactly one.
func (s *Service) Init(ctx context.Context, name string) (*Team, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return nil, ErrInvalidName
	}
	if _, err := s.lookupTeam(ctx); err == nil {
		return nil, ErrTeamExists
	} else if !errors.Is(err, ErrNoTeam) {
		return nil, err
	}

	slug := migrations.Slug(name)
	t := &Team{
		Slug:  slug,
		Name:  name,
		Org:   "org:team_" + slug,
		Scope: "mem_scope:team_" + slug,
	}
	stmt := `
BEGIN TRANSACTION;
UPSERT type::record($org) SET name = $org_name, status = 'active';
UPSERT type::record($scope) SET org = type::record($org), kind = 'team', label = $scope_label;
CREATE type::record($team) SET name = $name, org = type::record($org), scope = type::record($scope);
COMMIT TRANSACTION;`
	_, err := s.db.Query(ctx, stmt, map[string]interface{}{
		"org":         t.Org,
		"org_name":    "team/" + slug,
		"scope":       t.Scope,
		"scope_label": "team/" + slug,
		"team":        "team:" + slug,
		"name":        name,
	})
	if err != nil {
		return nil, fmt.Errorf("team: creating team: %w", err)
	}
	got, err := s.lookupTeam(ctx)
	if err != nil {
		return nil, fmt.Errorf("team: the team was not created: %w", err)
	}
	if got.Slug != t.Slug {
		return nil, ErrTeamExists
	}
	return got, nil
}

// Team returns the deployment's team, or ErrNoTeam.
func (s *Service) Team(ctx context.Context) (*Team, error) {
	if t := s.team.Load(); t != nil {
		return t, nil
	}
	return s.lookupTeam(ctx)
}

// HasTeam reports whether a team exists. Once one is found the answer is
// cached for the life of the process; while none exists the datastore is asked
// at most once per noTeamRecheck.
func (s *Service) HasTeam(ctx context.Context) bool {
	if s.team.Load() != nil {
		return true
	}
	s.noTeamCheckMu.Lock()
	defer s.noTeamCheckMu.Unlock()
	if s.team.Load() != nil {
		return true
	}
	if !s.noTeamChecked.IsZero() && s.now().Sub(s.noTeamChecked) < noTeamRecheck {
		return false
	}
	s.noTeamChecked = s.now()
	_, err := s.lookupTeam(ctx)
	return err == nil
}

func (s *Service) lookupTeam(ctx context.Context) (*Team, error) {
	rows, err := s.db.Query(ctx,
		`SELECT record::id(id) AS slug, name, <string>org AS org, <string>scope AS scope, created_at FROM team ORDER BY created_at ASC LIMIT 1;`, nil)
	if err != nil {
		return nil, fmt.Errorf("team: reading team: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrNoTeam
	}
	r := rows[0]
	t := &Team{
		Slug:  str(r["slug"]),
		Name:  str(r["name"]),
		Org:   str(r["org"]),
		Scope: str(r["scope"]),
	}
	if t.Slug == "" || t.Org == "" || t.Scope == "" {
		return nil, fmt.Errorf("team: team record is incomplete")
	}
	s.team.Store(t)
	return t, nil
}

// IssueToken mints a member token. A nil expiresAt means the token does not
// expire; it can still be revoked.
func (s *Service) IssueToken(ctx context.Context, label string, expiresAt *time.Time) (*IssuedToken, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}
	c, raw, err := newCredential(TokenPrefix)
	if err != nil {
		return nil, err
	}
	label = strings.TrimSpace(label)

	stmt := "BEGIN TRANSACTION;\n" +
		tokenCreateStatement(expiresAt != nil, false) +
		memberUpsertStatement +
		"COMMIT TRANSACTION;"
	params := map[string]interface{}{
		"token_rec":   "team_token:" + c.id,
		"team":        "team:" + t.Slug,
		"label":       label,
		"secret_hash": hashSecret(c.secret),
		"org":         t.Org,
		"user":        t.MemberUser(c.id),
		"subject":     c.id,
	}
	if expiresAt != nil {
		params["expires_at"] = expiresAt.UTC().Format(time.RFC3339Nano)
	}
	if _, err := s.db.Query(ctx, stmt, params); err != nil {
		return nil, fmt.Errorf("team: issuing token %s: %w", c.id, err)
	}
	if err := s.confirm(ctx, "team_token:"+c.id); err != nil {
		return nil, fmt.Errorf("team: issuing token %s: %w", c.id, err)
	}
	s.members.Store(c.id, struct{}{})
	slog.Info("Team token issued", "token_id", c.id, "label", label)

	info := TokenInfo{ID: c.id, Label: label, CreatedAt: s.now().UTC()}
	if expiresAt != nil {
		e := expiresAt.UTC()
		info.ExpiresAt = &e
	}
	return &IssuedToken{Token: raw, Info: info}, nil
}

// tokenCreateStatement renders the CREATE of a token row. NONE and NULL are
// different values in 3.x and an option<datetime> refuses NULL, so an absent
// expiry is left out of the statement rather than bound as null.
func tokenCreateStatement(withExpiry, withInvite bool) string {
	fields := []string{
		"team: type::record($team)",
		"label: $label",
		"secret_hash: $secret_hash",
	}
	if withExpiry {
		fields = append(fields, "expires_at: <datetime>$expires_at")
	}
	if withInvite {
		fields = append(fields, "invite: type::record($invite)")
	}
	return "CREATE type::record($token_rec) CONTENT { " + strings.Join(fields, ", ") + " };\n"
}

// memberUpsertStatement materialises the app_user a token is attributed to.
// It mirrors ensureLegacyPrincipal: SurrealDB stores a link to a missing
// record happily, but anything that resolves the user later would find
// nothing.
const memberUpsertStatement = "UPSERT type::record($user) SET org = type::record($org), subject = $subject, display_name = $label, active = true, is_org_admin = false;\n"

// VerifyToken checks a member token and returns the member it belongs to. The
// error says why a token was refused (unknown, wrong secret, revoked,
// expired); callers answer 401 for all of them alike.
func (s *Service) VerifyToken(ctx context.Context, raw string) (*Member, error) {
	c, err := parseCredential(TokenPrefix, raw)
	if err != nil {
		return nil, err
	}
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.Query(ctx, `SELECT label, secret_hash, <string>team AS team, expires_at, revoked_at, last_used_at FROM type::record($token_rec);`,
		map[string]interface{}{"token_rec": "team_token:" + c.id})
	if err != nil {
		return nil, fmt.Errorf("team: reading token %s: %w", c.id, err)
	}
	if len(rows) == 0 {
		secretMatches(c.secret, "")
		return nil, fmt.Errorf("%w (token_id=%s)", ErrInvalidToken, c.id)
	}
	r := rows[0]
	if !secretMatches(c.secret, str(r["secret_hash"])) {
		return nil, fmt.Errorf("%w (token_id=%s)", ErrInvalidToken, c.id)
	}
	if str(r["team"]) != "team:"+t.Slug {
		return nil, fmt.Errorf("%w (token_id=%s belongs to another team)", ErrInvalidToken, c.id)
	}
	if ts(r["revoked_at"]) != nil {
		return nil, fmt.Errorf("%w (token_id=%s)", ErrRevoked, c.id)
	}
	if e := ts(r["expires_at"]); e != nil && !s.now().Before(*e) {
		return nil, fmt.Errorf("%w (token_id=%s)", ErrExpired, c.id)
	}

	m := &Member{TokenID: c.id, Label: str(r["label"]), Team: t}
	s.ensureMember(ctx, m)
	s.touch(ctx, c.id, ts(r["last_used_at"]))
	return m, nil
}

// ensureMember materialises the member's app_user once per process, for
// tokens created before this process started or by another one.
func (s *Service) ensureMember(ctx context.Context, m *Member) {
	if _, done := s.members.Load(m.TokenID); done {
		return
	}
	_, err := s.db.Query(ctx, memberUpsertStatement, map[string]interface{}{
		"user":    m.Team.MemberUser(m.TokenID),
		"org":     m.Team.Org,
		"subject": m.TokenID,
		"label":   m.Label,
	})
	if err != nil {
		slog.Debug("could not materialise the team member", "token_id", m.TokenID, "error", err)
		return
	}
	s.members.Store(m.TokenID, struct{}{})
}

// touch records last_used_at at most once per TouchInterval per token. The
// stored value seeds the throttle, so a restart does not rewrite every token
// on its first request. Failures are logged: authentication must not fail
// because a bookkeeping write did.
func (s *Service) touch(ctx context.Context, tokenID string, stored *time.Time) {
	now := s.now()
	if v, ok := s.touched.Load(tokenID); ok {
		if now.Sub(v.(time.Time)) < TouchInterval {
			return
		}
	} else if stored != nil && now.Sub(*stored) < TouchInterval {
		s.touched.Store(tokenID, *stored)
		return
	}
	s.touched.Store(tokenID, now)
	_, err := s.db.Query(ctx, `UPDATE type::record($token_rec) SET last_used_at = <datetime>$now;`,
		map[string]interface{}{"token_rec": "team_token:" + tokenID, "now": now.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		slog.Debug("could not record team token use", "token_id", tokenID, "error", err)
	}
}

// RevokeToken revokes a member token, and with it everything the member
// could still use to get back in: the invites the token created, and the
// tokens redeemed from those invites, recursively. Without the cascade a
// member about to be revoked could mint a long-lived invite and redeem it
// for a fresh token afterwards. Revoking an already revoked token is a no-op;
// an unknown id is ErrNotFound.
func (s *Service) RevokeToken(ctx context.Context, tokenID string) error {
	if err := s.revoke(ctx, "team_token", tokenID); err != nil {
		return err
	}
	invites, tokens, err := s.revokeDescendants(ctx, tokenID)
	if invites > 0 || tokens > 0 {
		slog.Info("Team credentials revoked with their creator", "token_id", tokenID,
			"invites", invites, "tokens", tokens)
	}
	return err
}

// revokeDescendants revokes the invites created by tokenID and the tokens
// redeemed from them, then repeats for each of those tokens. The seen set
// bounds the walk on any cycle.
func (s *Service) revokeDescendants(ctx context.Context, tokenID string) (invites, tokens int, err error) {
	seen := map[string]bool{tokenID: true}
	queue := []string{tokenID}
	for len(queue) > 0 {
		creator := queue[0]
		queue = queue[1:]
		rows, qerr := s.db.Query(ctx,
			`SELECT record::id(id) AS id FROM team_invite WHERE created_by = $creator;`,
			map[string]interface{}{"creator": creator})
		if qerr != nil {
			return invites, tokens, fmt.Errorf("team: listing the invites of token %s: %w", creator, qerr)
		}
		for _, r := range rows {
			inviteID := str(r["id"])
			if inviteID == "" {
				continue
			}
			if _, qerr := s.db.Query(ctx,
				`UPDATE type::record($rec) SET revoked_at = time::now() WHERE revoked_at = NONE;`,
				map[string]interface{}{"rec": "team_invite:" + inviteID}); qerr != nil {
				return invites, tokens, fmt.Errorf("team: revoking invite %s: %w", inviteID, qerr)
			}
			invites++
			redeemed, qerr := s.db.Query(ctx,
				`SELECT record::id(id) AS id FROM team_token WHERE invite = type::record($invite);`,
				map[string]interface{}{"invite": "team_invite:" + inviteID})
			if qerr != nil {
				return invites, tokens, fmt.Errorf("team: listing the tokens of invite %s: %w", inviteID, qerr)
			}
			for _, t := range redeemed {
				id := str(t["id"])
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				if _, qerr := s.db.Query(ctx,
					`UPDATE type::record($rec) SET revoked_at = time::now() WHERE revoked_at = NONE;`,
					map[string]interface{}{"rec": "team_token:" + id}); qerr != nil {
					return invites, tokens, fmt.Errorf("team: revoking token %s: %w", id, qerr)
				}
				tokens++
				queue = append(queue, id)
			}
		}
	}
	return invites, tokens, nil
}

// RevokeInvite revokes an invite, so it can no longer be redeemed. Tokens
// already redeemed from it stay valid.
func (s *Service) RevokeInvite(ctx context.Context, inviteID string) error {
	return s.revoke(ctx, "team_invite", inviteID)
}

func (s *Service) revoke(ctx context.Context, table, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	rows, err := s.db.Query(ctx, `SELECT revoked_at FROM type::record($rec);`,
		map[string]interface{}{"rec": table + ":" + id})
	if err != nil {
		return fmt.Errorf("team: reading %s %s: %w", table, id, err)
	}
	if len(rows) == 0 {
		return ErrNotFound
	}
	if ts(rows[0]["revoked_at"]) != nil {
		return nil
	}
	if _, err := s.db.Query(ctx, `UPDATE type::record($rec) SET revoked_at = time::now() WHERE revoked_at = NONE;`,
		map[string]interface{}{"rec": table + ":" + id}); err != nil {
		return fmt.Errorf("team: revoking %s %s: %w", table, id, err)
	}
	slog.Info("Team credential revoked", "table", table, "id", id)
	return nil
}

// ListTokens lists the team's member tokens, oldest first. Hashes and secrets
// are never selected.
func (s *Service) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx,
		`SELECT record::id(id) AS id, label, created_at, last_used_at, expires_at, revoked_at, (IF invite != NONE { record::id(invite) } ELSE { '' }) AS invite FROM team_token WHERE team = type::record($team);`,
		map[string]interface{}{"team": "team:" + t.Slug})
	if err != nil {
		return nil, fmt.Errorf("team: listing tokens: %w", err)
	}
	out := make([]TokenInfo, 0, len(rows))
	for _, r := range rows {
		info := TokenInfo{
			ID:         str(r["id"]),
			Label:      str(r["label"]),
			LastUsedAt: ts(r["last_used_at"]),
			ExpiresAt:  ts(r["expires_at"]),
			RevokedAt:  ts(r["revoked_at"]),
			Invite:     str(r["invite"]),
		}
		if c := ts(r["created_at"]); c != nil {
			info.CreatedAt = *c
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// InviteOptions configures CreateInvite.
type InviteOptions struct {
	// MaxUses is how many tokens the code can be redeemed for; 0 means 1.
	MaxUses int
	// ExpiresAt is when the code stops being redeemable; nil means never.
	ExpiresAt *time.Time
	// CreatedBy is the token id of the member who created the invite, or
	// AdminCreator. It is never a secret. Empty means AdminCreator.
	CreatedBy string
}

// CreateInvite mints an invite code.
func (s *Service) CreateInvite(ctx context.Context, opts InviteOptions) (*IssuedInvite, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}
	if opts.MaxUses <= 0 {
		opts.MaxUses = 1
	}
	if opts.CreatedBy == "" {
		opts.CreatedBy = AdminCreator
	}
	c, raw, err := newCredential(InvitePrefix)
	if err != nil {
		return nil, err
	}

	fields := []string{
		"team: type::record($team)",
		"code_hash: $code_hash",
		"max_uses: $max_uses",
		"uses: 0",
		"created_by: $created_by",
	}
	params := map[string]interface{}{
		"invite":     "team_invite:" + c.id,
		"team":       "team:" + t.Slug,
		"code_hash":  hashSecret(c.secret),
		"max_uses":   opts.MaxUses,
		"created_by": opts.CreatedBy,
	}
	if opts.ExpiresAt != nil {
		fields = append(fields, "expires_at: <datetime>$expires_at")
		params["expires_at"] = opts.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	stmt := "CREATE type::record($invite) CONTENT { " + strings.Join(fields, ", ") + " };"
	if _, err := s.db.Query(ctx, stmt, params); err != nil {
		return nil, fmt.Errorf("team: creating invite %s: %w", c.id, err)
	}
	if err := s.confirm(ctx, "team_invite:"+c.id); err != nil {
		return nil, fmt.Errorf("team: creating invite %s: %w", c.id, err)
	}
	slog.Info("Team invite created", "invite_id", c.id, "max_uses", opts.MaxUses, "created_by", opts.CreatedBy)

	info := InviteInfo{ID: c.id, MaxUses: opts.MaxUses, CreatedBy: opts.CreatedBy, CreatedAt: s.now().UTC()}
	if opts.ExpiresAt != nil {
		e := opts.ExpiresAt.UTC()
		info.ExpiresAt = &e
	}
	return &IssuedInvite{Code: raw, Info: info}, nil
}

// ListInvites lists the team's invites, oldest first. Hashes and codes are
// never selected.
func (s *Service) ListInvites(ctx context.Context) ([]InviteInfo, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx,
		`SELECT record::id(id) AS id, max_uses, uses, created_by, created_at, expires_at, revoked_at FROM team_invite WHERE team = type::record($team);`,
		map[string]interface{}{"team": "team:" + t.Slug})
	if err != nil {
		return nil, fmt.Errorf("team: listing invites: %w", err)
	}
	out := make([]InviteInfo, 0, len(rows))
	for _, r := range rows {
		info := InviteInfo{
			ID:        str(r["id"]),
			MaxUses:   num(r["max_uses"]),
			Uses:      num(r["uses"]),
			CreatedBy: str(r["created_by"]),
			ExpiresAt: ts(r["expires_at"]),
			RevokedAt: ts(r["revoked_at"]),
		}
		if c := ts(r["created_at"]); c != nil {
			info.CreatedAt = *c
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// redeemStatement is the whole redemption, in one transaction.
//
// The conditional UPDATE is the guard: it increments uses only when the
// invite is not revoked, not expired and still has a use left, and the THROW
// aborts the transaction, token included, when it matched nothing. Two
// concurrent redemptions of the last use conflict on the invite row; the
// storage layer replays the loser (RetryOnWriteConflict), whose replay then
// finds uses = max_uses and throws. So a code is never spent twice, whatever
// the interleaving.
func redeemStatement(withExpiry bool) string {
	return "BEGIN TRANSACTION;\n" +
		"LET $spent = (UPDATE type::record($invite) SET uses += 1 WHERE revoked_at = NONE AND (expires_at = NONE OR expires_at > time::now()) AND uses < max_uses AND code_hash = $code_hash RETURN AFTER);\n" +
		"IF array::len($spent) = 0 { THROW '" + redeemRefusedMarker + "' };\n" +
		tokenCreateStatement(withExpiry, true) +
		memberUpsertStatement +
		"COMMIT TRANSACTION;"
}

// redeemRefusedMarker is the THROW message of a refused redemption.
const redeemRefusedMarker = "team_invite_not_redeemable"

// RedeemInvite spends one use of an invite code and mints a member token for
// it. The token label defaults to "invite <id>".
func (s *Service) RedeemInvite(ctx context.Context, code, label string) (*IssuedToken, error) {
	ic, err := parseCredential(InvitePrefix, code)
	if err != nil {
		return nil, err
	}
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}

	// The pre-check gives a precise error and does the constant-time
	// comparison; the transaction below is what actually guards the spend.
	if err := s.checkInvite(ctx, ic, t); err != nil {
		return nil, err
	}

	tc, raw, err := newCredential(TokenPrefix)
	if err != nil {
		return nil, err
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = "invite " + ic.id
	}
	params := map[string]interface{}{
		"invite":      "team_invite:" + ic.id,
		"code_hash":   hashSecret(ic.secret),
		"token_rec":   "team_token:" + tc.id,
		"team":        "team:" + t.Slug,
		"label":       label,
		"secret_hash": hashSecret(tc.secret),
		"org":         t.Org,
		"user":        t.MemberUser(tc.id),
		"subject":     tc.id,
	}
	_, err = s.db.Query(ctx, redeemStatement(false), params)
	if err != nil && !strings.Contains(err.Error(), redeemRefusedMarker) {
		return nil, fmt.Errorf("team: redeeming invite %s: %w", ic.id, err)
	}
	// The token and the spent use commit together or not at all, so the token
	// row is the proof the spend happened. It is checked rather than inferred
	// from a nil error because the embedded engine wrapper does not surface a
	// THROW raised inside a multi-statement transaction: the transaction is
	// cancelled, but the call returns no error.
	if err != nil || s.confirm(ctx, "team_token:"+tc.id) != nil {
		// Lost a race, or the invite changed since the pre-check: say why.
		if cerr := s.checkInvite(ctx, ic, t); cerr != nil {
			return nil, cerr
		}
		return nil, fmt.Errorf("%w (invite_id=%s)", ErrInviteExhausted, ic.id)
	}
	s.members.Store(tc.id, struct{}{})
	slog.Info("Team invite redeemed", "invite_id", ic.id, "token_id", tc.id)

	return &IssuedToken{Token: raw, Info: TokenInfo{
		ID: tc.id, Label: label, CreatedAt: s.now().UTC(), Invite: ic.id,
	}}, nil
}

// errNotCommitted reports a write whose row is not there afterwards.
var errNotCommitted = errors.New("the write was not committed")

// confirm checks that a record exists. Every multi-statement write here is
// confirmed this way, because the embedded engine wrapper reports success for
// a transaction the engine cancelled.
//
// Known bug: the embedded wrapper drops THROW inside BEGIN..COMMIT, see
// feat/surrealdb-4 in surrealdb-embedded. Keep this read-back until that fix
// ships in the prebuilt library, and keep it afterwards for remote engines
// that report a cancelled transaction ambiguously.
func (s *Service) confirm(ctx context.Context, rec string) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM type::record($rec);`, map[string]interface{}{"rec": rec})
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errNotCommitted
	}
	return nil
}

// checkInvite reads an invite and reports why it cannot be redeemed, or nil.
func (s *Service) checkInvite(ctx context.Context, ic credential, t *Team) error {
	rows, err := s.db.Query(ctx,
		`SELECT code_hash, <string>team AS team, max_uses, uses, expires_at, revoked_at FROM type::record($invite);`,
		map[string]interface{}{"invite": "team_invite:" + ic.id})
	if err != nil {
		return fmt.Errorf("team: reading invite %s: %w", ic.id, err)
	}
	if len(rows) == 0 {
		secretMatches(ic.secret, "")
		return fmt.Errorf("%w (invite_id=%s)", ErrInvalidInvite, ic.id)
	}
	r := rows[0]
	if !secretMatches(ic.secret, str(r["code_hash"])) || str(r["team"]) != "team:"+t.Slug {
		return fmt.Errorf("%w (invite_id=%s)", ErrInvalidInvite, ic.id)
	}
	if ts(r["revoked_at"]) != nil {
		return fmt.Errorf("%w (invite_id=%s)", ErrRevoked, ic.id)
	}
	if e := ts(r["expires_at"]); e != nil && !s.now().Before(*e) {
		return fmt.Errorf("%w (invite_id=%s)", ErrExpired, ic.id)
	}
	if num(r["uses"]) >= num(r["max_uses"]) {
		return fmt.Errorf("%w (invite_id=%s)", ErrInviteExhausted, ic.id)
	}
	return nil
}

// str reads a string column.
func str(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return ""
	}
}

// num reads an integer column, whatever numeric type the backend decoded.
func num(v interface{}) int {
	switch x := v.(type) {
	case int:
		return x
	case int8:
		return int(x)
	case int16:
		return int(x)
	case int32:
		return int(x)
	case int64:
		return int(x)
	case uint:
		return int(x)
	case uint8:
		return int(x)
	case uint16:
		return int(x)
	case uint32:
		return int(x)
	case uint64:
		return int(x)
	case float32:
		return int(x)
	case float64:
		return int(x)
	default:
		return 0
	}
}

// ts reads an optional datetime column. The embedded backend returns ISO
// strings and the remote SDK its own datetime type, so both are accepted.
func ts(v interface{}) *time.Time {
	switch x := v.(type) {
	case time.Time:
		if x.IsZero() {
			return nil
		}
		u := x.UTC()
		return &u
	case *time.Time:
		if x == nil || x.IsZero() {
			return nil
		}
		u := x.UTC()
		return &u
	case interface{ UTC() time.Time }:
		// The remote SDK's models.CustomDateTime embeds a time.Time. Its
		// IsZero has a pointer receiver, so only UTC is asked for here.
		u := x.UTC()
		if u.IsZero() {
			return nil
		}
		return &u
	case string:
		x = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(x, "d'"), "'"))
		if x == "" || x == "NONE" {
			return nil
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, x); err == nil {
				u := t.UTC()
				return &u
			}
		}
		return nil
	default:
		return nil
	}
}

// AdoptTables are the memory tables --adopt-legacy copies into the team
// scope. The graph edge tables are left out because their in and out links
// point at the original rows and would have to be remapped, and the code_*
// tables because their uniqueness is keyed by project id across the whole
// datastore; re-index a project in team mode instead. kb_doc (v17) is copied
// with knowledge_base so an adopted document keeps its tags, links and status
// rather than turning into a legacy chunk-only document. vector_pieces (v18)
// is copied after vector_memories with its memory link pointed at the
// memory's team copy, so an adopted long memory keeps its piece vectors
// (docs/adr/multi-piece-embeddings.md); events carry theirs on the row.
var AdoptTables = []string{"kv_memories", "vector_memories", migrations.VectorPiecesTable, "knowledge_base", "kb_doc", "events", "entities"}

// adoptRemap lists, per table, the record links a team copy must point at
// the team copy of the linked row rather than at the legacy original. The
// linked table is adopted first (AdoptTables order) with the same key shape.
var adoptRemap = map[string]string{
	migrations.VectorPiecesTable: "\n\t\t\tmemory: type::record('vector_memories', 'adopt_' + <string>record::id($row.memory)),",
}

// adoptKey renders the deterministic record key of a row's team copy. It is
// what makes adoption idempotent: a row whose copy exists is skipped.
const adoptKey = "type::record('%[1]s', 'adopt_' + <string>record::id(%[2]s))"

// adoptFilter selects the legacy rows --adopt-legacy copies. By default that
// is what the local single-user path reads: its personal scope and the
// unassigned scope. The personal scopes of the other legacy user_id labels
// (an HTTP deployment that told users apart by user_id) are private to each
// label, and copying them into the shared team scope would show every
// member's memory to every token holder, so they are copied only when
// allUsers is set.
func adoptFilter(allUsers bool) (string, map[string]interface{}) {
	params := map[string]interface{}{"legacy": migrations.LegacyOrgID}
	where := "org_id = type::record($legacy) AND valid_to = NONE"
	if !allUsers {
		local := storage.LocalPrincipal()
		scopes := append([]string{local.WriteScope}, local.Scopes...)
		where += " AND <string>scope IN $scopes"
		params["scopes"] = scopes
	}
	return where, params
}

// AdoptLegacyPlan counts, per table, the live rows of the legacy org that
// AdoptLegacy would copy and that have no team copy yet. Nothing is written.
func (s *Service) AdoptLegacyPlan(ctx context.Context, allUsers bool) (map[string]int, error) {
	if _, err := s.Team(ctx); err != nil {
		return nil, err
	}
	where, params := adoptFilter(allUsers)
	out := make(map[string]int, len(AdoptTables))
	for _, table := range AdoptTables {
		q := fmt.Sprintf("SELECT count() AS n FROM %[1]s WHERE "+where+" AND !record::exists("+adoptKey+") GROUP ALL;",
			table, "id")
		rows, err := s.db.Query(ctx, q, params)
		if err != nil {
			return nil, fmt.Errorf("team: counting legacy rows of %s: %w", table, err)
		}
		n := 0
		if len(rows) > 0 {
			n = num(rows[0]["n"])
		}
		out[table] = n
	}
	return out, nil
}

// AdoptLegacy copies, never moves, the live rows of the legacy org that
// adoptFilter selects into the team scope. The originals are untouched, so the stdio local user keeps
// seeing them. Each copy gets a deterministic id, so a second run copies only
// what appeared since the first. It returns the number of rows copied per
// table.
func (s *Service) AdoptLegacy(ctx context.Context, allUsers bool) (map[string]int, error) {
	t, err := s.Team(ctx)
	if err != nil {
		return nil, err
	}
	where, params := adoptFilter(allUsers)
	params["org"] = t.Org
	params["scope"] = t.Scope
	before, err := s.AdoptLegacyPlan(ctx, allUsers)
	if err != nil {
		return nil, err
	}
	for _, table := range AdoptTables {
		if before[table] == 0 {
			continue
		}
		q := fmt.Sprintf(`FOR $row IN (SELECT * FROM %[1]s WHERE `+where+`) {
	LET $nid = `+adoptKey+`;
	IF !record::exists($nid) {
		CREATE $nid CONTENT object::extend(object::remove($row, 'id'), {`+adoptRemap[table]+`
			org_id: type::record($org),
			scope: type::record($scope),
			version: sequence::nextval('`+migrations.ChangeFeedSequence+`'),
			updated_at: time::now()
		});
	};
};`, table, "$row.id")
		err := storage.WithFeedLease(ctx, func(ctx context.Context, stmt string, params map[string]interface{}) error {
			_, err := s.db.Query(ctx, stmt, params)
			return err
		}, t.Org, []string{t.Scope}, func(lease storage.FeedLease) error {
			for name, value := range lease.Params {
				params[name] = value
			}
			_, err := s.db.Query(ctx, "{ "+lease.Guard+"; "+q+" RETURN []; };", params)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("team: adopting legacy rows of %s: %w", table, err)
		}
	}
	after, err := s.AdoptLegacyPlan(ctx, allUsers)
	if err != nil {
		return nil, err
	}
	copied := make(map[string]int, len(AdoptTables))
	for _, table := range AdoptTables {
		copied[table] = before[table] - after[table]
		if after[table] != 0 {
			return copied, fmt.Errorf("team: %d legacy rows of %s were not copied", after[table], table)
		}
	}
	slog.Info("Legacy memory adopted into the team scope", "team", t.Slug, "copied", copied)
	return copied, nil
}
