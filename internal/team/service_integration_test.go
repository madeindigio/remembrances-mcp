//go:build integration

package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// The team mode acceptance tests, against the real engine.
//
//	LD_LIBRARY_PATH=internal/embedded/libs/linux/amd64/cpu \
//	  go test -tags integration ./internal/team/...
//
// Setting SURREALDB_URL runs them against a remote SurrealDB 3.x instead, the
// same switch the storage suite uses.

func newIntegrationStorage(t *testing.T) *storage.SurrealDBStorage {
	t.Helper()
	cfg := &storage.ConnectionConfig{
		Namespace:       "itest",
		Database:        fmt.Sprintf("team%d", time.Now().UnixNano()),
		UseEmbeddedLibs: true,
		Timeout:         60 * time.Second,
	}
	if url := os.Getenv("SURREALDB_URL"); url != "" {
		cfg.URL = url
		cfg.Username = envOr("SURREALDB_USER", "root")
		cfg.Password = envOr("SURREALDB_PASS", "root")
	} else {
		cfg.DBPath = "memory"
	}
	st := storage.NewSurrealDBStorage(cfg)
	if err := st.Connect(context.Background()); err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.InitializeSchema(context.Background()); err != nil {
		t.Fatalf("schema initialisation failed: %v", err)
	}
	return st
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func newTeamService(t *testing.T) (*Service, *storage.SurrealDBStorage) {
	t.Helper()
	st := newIntegrationStorage(t)
	svc := NewService(st)
	if _, err := svc.Init(context.Background(), "Acme Corp"); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return svc, st
}

func TestInitCreatesTheTeamOnceAndItsTenancyRecords(t *testing.T) {
	ctx := context.Background()
	st := newIntegrationStorage(t)
	svc := NewService(st)

	if svc.HasTeam(ctx) {
		t.Fatal("HasTeam is true on an empty datastore")
	}
	if _, err := svc.Team(ctx); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("Team on an empty datastore: %v", err)
	}
	if _, err := svc.IssueToken(ctx, "x", nil); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("IssueToken without a team: %v", err)
	}

	team, err := svc.Init(ctx, "Acme Corp")
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if team.Org != "org:team_acme_corp" || team.Scope != "mem_scope:team_acme_corp" {
		t.Fatalf("unexpected team records: %+v", team)
	}
	if _, err := svc.Init(ctx, "Other"); !errors.Is(err, ErrTeamExists) {
		t.Fatalf("second Init: %v", err)
	}

	// A fresh service (a restart) finds the team.
	again := NewService(st)
	if !again.HasTeam(ctx) {
		t.Fatal("a restarted service does not see the team")
	}
	got, err := again.Team(ctx)
	if err != nil || *got != *team {
		t.Fatalf("restarted Team() = %+v, %v; want %+v", got, err, team)
	}

	rows, err := st.Query(ctx, `SELECT kind, <string>org AS org FROM mem_scope:team_acme_corp;`, nil)
	if err != nil || len(rows) != 1 || rows[0]["kind"] != "team" || rows[0]["org"] != team.Org {
		t.Fatalf("team scope record: %v, %v", rows, err)
	}
	if err := team.Principal("abc").Validate(); err == nil {
		// "abc" is fine as a record key; the point is the shape is valid.
	} else {
		t.Fatalf("team principal does not validate: %v", err)
	}
}

func TestTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	svc, st := newTeamService(t)

	issued, err := svc.IssueToken(ctx, "alice laptop", nil)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if !strings.HasPrefix(issued.Token, TokenPrefix+issued.Info.ID+"_") {
		t.Fatalf("token %q does not carry its id", TokenID(issued.Token))
	}

	// Only the digest is stored.
	rows, err := st.Query(ctx, `SELECT * FROM type::record($t);`, map[string]interface{}{"t": "team_token:" + issued.Info.ID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("reading the token row: %v %v", rows, err)
	}
	for k, v := range rows[0] {
		if s, ok := v.(string); ok && strings.Contains(issued.Token, s) && len(s) > 20 {
			t.Errorf("column %s stores the secret", k)
		}
	}

	expired := time.Now().Add(-time.Hour)
	expiredTok, err := svc.IssueToken(ctx, "old", &expired)
	if err != nil {
		t.Fatalf("IssueToken with expiry: %v", err)
	}
	future := time.Now().Add(time.Hour)
	futureTok, err := svc.IssueToken(ctx, "temp", &future)
	if err != nil {
		t.Fatalf("IssueToken with future expiry: %v", err)
	}
	revoked, err := svc.IssueToken(ctx, "gone", nil)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if err := svc.RevokeToken(ctx, revoked.Info.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if err := svc.RevokeToken(ctx, revoked.Info.ID); err != nil {
		t.Fatalf("second RevokeToken must be a no-op: %v", err)
	}

	// A wrong secret on a real id.
	wrong := TokenPrefix + issued.Info.ID + "_" + strings.Repeat("A", 43)
	// A well-formed token whose id does not exist.
	unknown, _, _ := newCredential(TokenPrefix)
	_, unknownRaw, _ := newCredential(TokenPrefix)
	_ = unknown

	cases := []struct {
		name  string
		token string
		want  error
	}{
		{"valid", issued.Token, nil},
		{"valid with future expiry", futureTok.Token, nil},
		{"wrong secret", wrong, ErrInvalidToken},
		{"unknown id", unknownRaw, ErrInvalidToken},
		{"malformed", "rmt_nope", ErrMalformed},
		{"not a team token", "Bearer something", ErrMalformed},
		{"revoked", revoked.Token, ErrRevoked},
		{"expired", expiredTok.Token, ErrExpired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, err := svc.VerifyToken(ctx, c.token)
			if c.want == nil {
				if err != nil {
					t.Fatalf("VerifyToken: %v", err)
				}
				if m.Team.Slug != "acme_corp" {
					t.Fatalf("member of the wrong team: %+v", m.Team)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), c.token[min(len(c.token), 12):]) && len(c.token) > 30 {
				t.Fatalf("error text leaks the secret: %v", err)
			}
		})
	}

	if err := svc.RevokeToken(ctx, "aaaaaaaaaaaaaaaa"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking an unknown token: %v", err)
	}

	list, err := svc.ListTokens(ctx)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(list) != 4 {
		t.Fatalf("ListTokens returned %d tokens, want 4", len(list))
	}
	byID := map[string]TokenInfo{}
	for _, info := range list {
		byID[info.ID] = info
	}
	if byID[revoked.Info.ID].RevokedAt == nil {
		t.Error("the revoked token is not listed as revoked")
	}
	if byID[expiredTok.Info.ID].ExpiresAt == nil {
		t.Error("the expiring token is listed without its expiry")
	}
	if byID[issued.Info.ID].LastUsedAt == nil {
		t.Error("a verified token has no last_used_at")
	}
	if byID[issued.Info.ID].CreatedAt.IsZero() {
		t.Error("created_at is not read back")
	}

	// The member's app_user exists, attributed to the token id.
	rows, err = st.Query(ctx, `SELECT subject, <string>org AS org FROM type::record($u);`,
		map[string]interface{}{"u": "app_user:team_member_" + issued.Info.ID})
	if err != nil || len(rows) != 1 || rows[0]["subject"] != issued.Info.ID {
		t.Fatalf("member app_user: %v, %v", rows, err)
	}
}

func TestLastUsedIsThrottled(t *testing.T) {
	ctx := context.Background()
	svc, st := newTeamService(t)
	issued, err := svc.IssueToken(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}

	clock := time.Now()
	svc.now = func() time.Time { return clock }

	read := func() string {
		rows, err := st.Query(ctx, `SELECT <string>last_used_at AS at FROM type::record($t);`,
			map[string]interface{}{"t": "team_token:" + issued.Info.ID})
		if err != nil || len(rows) != 1 {
			t.Fatalf("reading last_used_at: %v %v", rows, err)
		}
		s, _ := rows[0]["at"].(string)
		return s
	}

	if _, err := svc.VerifyToken(ctx, issued.Token); err != nil {
		t.Fatal(err)
	}
	first := read()
	if first == "" {
		t.Fatal("first use did not record last_used_at")
	}
	clock = clock.Add(10 * time.Second)
	if _, err := svc.VerifyToken(ctx, issued.Token); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != first {
		t.Fatalf("last_used_at was rewritten within the interval: %s -> %s", first, got)
	}
	clock = clock.Add(TouchInterval)
	if _, err := svc.VerifyToken(ctx, issued.Token); err != nil {
		t.Fatal(err)
	}
	if got := read(); got == first {
		t.Fatal("last_used_at was not rewritten after the interval")
	}
}

func TestInviteRedemption(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTeamService(t)

	past := time.Now().Add(-time.Minute)

	mk := func(t *testing.T, opts InviteOptions) *IssuedInvite {
		t.Helper()
		inv, err := svc.CreateInvite(ctx, opts)
		if err != nil {
			t.Fatalf("CreateInvite: %v", err)
		}
		return inv
	}

	t.Run("success then exhausted", func(t *testing.T) {
		inv := mk(t, InviteOptions{MaxUses: 2, CreatedBy: "zzzzzzzzzzzzzzzz"})
		for i := 0; i < 2; i++ {
			tok, err := svc.RedeemInvite(ctx, inv.Code, "")
			if err != nil {
				t.Fatalf("redeem %d: %v", i, err)
			}
			m, err := svc.VerifyToken(ctx, tok.Token)
			if err != nil {
				t.Fatalf("the redeemed token does not verify: %v", err)
			}
			if m.Label != "invite "+inv.Info.ID {
				t.Errorf("default label = %q", m.Label)
			}
		}
		if _, err := svc.RedeemInvite(ctx, inv.Code, ""); !errors.Is(err, ErrInviteExhausted) {
			t.Fatalf("third redeem: %v", err)
		}
	})

	t.Run("expired", func(t *testing.T) {
		inv := mk(t, InviteOptions{ExpiresAt: &past})
		if _, err := svc.RedeemInvite(ctx, inv.Code, ""); !errors.Is(err, ErrExpired) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("revoked", func(t *testing.T) {
		inv := mk(t, InviteOptions{})
		if err := svc.RevokeInvite(ctx, inv.Info.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RedeemInvite(ctx, inv.Code, ""); !errors.Is(err, ErrRevoked) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("wrong code", func(t *testing.T) {
		inv := mk(t, InviteOptions{})
		bad := InvitePrefix + inv.Info.ID + "_" + strings.Repeat("B", 43)
		if _, err := svc.RedeemInvite(ctx, bad, ""); !errors.Is(err, ErrInvalidInvite) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("the transaction itself refuses an exhausted invite", func(t *testing.T) {
		// Skip the pre-check: run the statement directly against an invite
		// that is already spent, which is what the loser of a race sees.
		inv := mk(t, InviteOptions{MaxUses: 1})
		if _, err := svc.RedeemInvite(ctx, inv.Code, ""); err != nil {
			t.Fatal(err)
		}
		ic, _ := parseCredential(InvitePrefix, inv.Code)
		tc, _, _ := newCredential(TokenPrefix)
		team, _ := svc.Team(ctx)
		_, err := svc.db.Query(ctx, redeemStatement(false), map[string]interface{}{
			"invite": "team_invite:" + ic.id, "code_hash": hashSecret(ic.secret),
			"token_rec": "team_token:" + tc.id, "team": "team:" + team.Slug, "label": "x",
			"secret_hash": hashSecret(tc.secret), "org": team.Org,
			"user": team.MemberUser(tc.id), "subject": tc.id,
		})
		// The remote engine reports the THROW; the embedded wrapper swallows
		// it. Either way nothing may have been committed.
		if err != nil && !strings.Contains(err.Error(), redeemRefusedMarker) {
			t.Fatalf("the transaction failed for another reason: %v", err)
		}
		rows, err := svc.db.Query(ctx, `SELECT id FROM type::record($t);`, map[string]interface{}{"t": "team_token:" + tc.id})
		if err != nil || len(rows) != 0 {
			t.Fatalf("a refused redemption left a token behind: %v %v", rows, err)
		}
		rows, err = svc.db.Query(ctx, `SELECT uses FROM type::record($i);`, map[string]interface{}{"i": "team_invite:" + ic.id})
		if err != nil || len(rows) != 1 || num(rows[0]["uses"]) != 1 {
			t.Fatalf("a refused redemption spent a use: %v %v", rows, err)
		}
	})

	invites, err := svc.ListInvites(ctx)
	if err != nil {
		t.Fatalf("ListInvites: %v", err)
	}
	if len(invites) != 5 {
		t.Fatalf("ListInvites returned %d, want 5", len(invites))
	}
	for _, inv := range invites {
		if inv.CreatedBy == "" {
			t.Errorf("invite %s has no created_by", inv.ID)
		}
	}
}

// TestConcurrentRedeemSpendsOnce is the double-spend test: many concurrent
// redemptions of a single-use code yield exactly one token.
func TestConcurrentRedeemSpendsOnce(t *testing.T) {
	ctx := context.Background()
	svc, st := newTeamService(t)
	inv, err := svc.CreateInvite(ctx, InviteOptions{MaxUses: 1})
	if err != nil {
		t.Fatal(err)
	}

	const n = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	var failures []error
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.RedeemInvite(ctx, inv.Code, "")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
			} else {
				failures = append(failures, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if successes != 1 {
		t.Fatalf("%d concurrent redemptions succeeded, want exactly 1 (failures: %v)", successes, failures)
	}
	for _, err := range failures {
		if !errors.Is(err, ErrInviteExhausted) {
			t.Errorf("a losing redemption failed with %v, want ErrInviteExhausted", err)
		}
	}
	rows, err := st.Query(ctx, `SELECT count() AS n FROM team_token WHERE invite = type::record($i) GROUP ALL;`,
		map[string]interface{}{"i": "team_invite:" + inv.Info.ID})
	if err != nil || len(rows) != 1 || num(rows[0]["n"]) != 1 {
		t.Fatalf("tokens minted from the invite: %v, %v", rows, err)
	}
	rows, err = st.Query(ctx, `SELECT uses FROM type::record($i);`, map[string]interface{}{"i": "team_invite:" + inv.Info.ID})
	if err != nil || len(rows) != 1 || num(rows[0]["uses"]) != 1 {
		t.Fatalf("invite uses: %v, %v", rows, err)
	}
}

// TestTeamPrincipalWritesAreSharedAcrossMembers proves the point of team
// mode: what one member writes, another reads, and the legacy org does not.
func TestTeamPrincipalWritesAreSharedAcrossMembers(t *testing.T) {
	ctx := context.Background()
	svc, st := newTeamService(t)
	a, _ := svc.IssueToken(ctx, "a", nil)
	b, _ := svc.IssueToken(ctx, "b", nil)
	ma, err := svc.VerifyToken(ctx, a.Token)
	if err != nil {
		t.Fatal(err)
	}
	mb, err := svc.VerifyToken(ctx, b.Token)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.SaveFact(principal.NewContext(ctx, ma.Principal()), "", "colour", "green"); err != nil {
		t.Fatalf("SaveFact as member a: %v", err)
	}
	got, err := st.GetFact(principal.NewContext(ctx, mb.Principal()), "", "colour")
	if err != nil || got != "green" {
		t.Fatalf("member b reads %v, %v; want green", got, err)
	}
	if v, _ := st.GetFact(principal.NewContext(ctx, storage.LocalPrincipal()), "", "colour"); v != nil {
		t.Fatalf("the legacy local principal sees the team's fact: %v", v)
	}
}

func TestAdoptLegacyCopiesOnceAndLeavesTheOriginals(t *testing.T) {
	ctx := context.Background()
	svc, st := newTeamService(t)

	// Legacy data: the local user's two facts, and another legacy label's
	// fact with the same key, in that label's own personal scope.
	if err := st.SaveFact(ctx, "", "colour", "green"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveFact(ctx, "", "pet", "cat"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveFact(ctx, "eve", "colour", "red"); err != nil {
		t.Fatal(err)
	}
	// A v17 document: its kb_doc row is adopted with its chunk.
	if _, err := st.SaveKBDocument(ctx, storage.KBDocWrite{
		Doc:        storage.KBDoc{FilePath: "notes/a.md", Tags: []string{"x"}, Content: "body"},
		Chunks:     []string{"body"},
		Embeddings: [][]float32{make([]float32, storage.EmbeddingDimension())},
	}); err != nil {
		t.Fatal(err)
	}

	// By default only the local user's memory is copied: eve's personal
	// scope is private to her label.
	plan, err := svc.AdoptLegacyPlan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan["kv_memories"] != 2 {
		t.Fatalf("plan = %v, want the local user's 2 facts", plan)
	}
	copied, err := svc.AdoptLegacy(ctx, false)
	if err != nil {
		t.Fatalf("AdoptLegacy: %v", err)
	}
	if copied["kv_memories"] != 2 || copied["kb_doc"] != 1 || copied["knowledge_base"] != 1 {
		t.Fatalf("copied = %v", copied)
	}
	again, err := svc.AdoptLegacy(ctx, false)
	if err != nil {
		t.Fatalf("second AdoptLegacy: %v", err)
	}
	for table, n := range again {
		if n != 0 {
			t.Errorf("second run copied %d rows of %s", n, table)
		}
	}

	// Asked for explicitly, the other labels' memory follows.
	all, err := svc.AdoptLegacyPlan(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if all["kv_memories"] != 1 {
		t.Fatalf("all-users plan = %v, want eve's 1 fact", all)
	}
	if copied, err := svc.AdoptLegacy(ctx, true); err != nil || copied["kv_memories"] != 1 {
		t.Fatalf("AdoptLegacy(all users) = %v, %v", copied, err)
	}

	team, _ := svc.Team(ctx)
	count := func(org string) int {
		rows, err := st.Query(ctx, `SELECT count() AS n FROM kv_memories WHERE org_id = type::record($o) GROUP ALL;`, map[string]interface{}{"o": org})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			return 0
		}
		return num(rows[0]["n"])
	}
	if n := count(team.Org); n != 3 {
		t.Errorf("team org holds %d facts, want 3", n)
	}
	if n := count("org:legacy"); n != 3 {
		t.Errorf("legacy org holds %d facts, want the 3 originals", n)
	}

	// A member reads an adopted fact.
	tok, _ := svc.IssueToken(ctx, "m", nil)
	m, _ := svc.VerifyToken(ctx, tok.Token)
	got, err := st.GetFact(principal.NewContext(ctx, m.Principal()), "", "pet")
	if err != nil || got != "cat" {
		t.Fatalf("member reads %v, %v; want cat", got, err)
	}
	doc, err := st.GetKBDocument(principal.NewContext(ctx, m.Principal()), "notes/a.md")
	if err != nil || doc == nil || len(doc.Tags) != 1 || doc.Tags[0] != "x" {
		t.Fatalf("member reads the adopted kb document as %+v, %v", doc, err)
	}
}

// TestInviteFlowOverHTTP is the B6 acceptance test against the real engine:
// a member creates an invite over POST /team/invites, a newcomer redeems it
// at POST /team/redeem, the new token works, and every refusal of the code
// looks the same.
func TestInviteFlowOverHTTP(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTeamService(t)
	member, _ := svc.IssueToken(ctx, "alice", nil)
	h := apiWithTeamRoutes(t, svc, InvitesMembers, svc, NewRateLimiter(100))

	do := func(path, auth, body string) (int, map[string]interface{}) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, out := do("/team/invites", member.Token, `{"max_uses":1}`)
	if code != http.StatusCreated {
		t.Fatalf("create invite: %d %v", code, out)
	}
	inviteCode, _ := out["code"].(string)
	inv, _ := out["invite"].(map[string]interface{})
	if inv["created_by"] != member.Info.ID {
		t.Fatalf("created_by = %v, want the member's token id", inv["created_by"])
	}

	code, out = do("/team/redeem", "", `{"code":"`+inviteCode+`","label":"bob"}`)
	if code != http.StatusCreated {
		t.Fatalf("redeem: %d %v", code, out)
	}
	newToken, _ := out["token"].(string)
	if m, err := svc.VerifyToken(ctx, newToken); err != nil || m.Label != "bob" {
		t.Fatalf("the redeemed token: %v, %v", m, err)
	}

	// Exhausted, unknown, malformed, expired and revoked codes: one answer.
	_, unknown, _ := newCredential(InvitePrefix)
	past := time.Now().Add(-time.Minute)
	expired, _ := svc.CreateInvite(ctx, InviteOptions{ExpiresAt: &past})
	revoked, _ := svc.CreateInvite(ctx, InviteOptions{})
	_ = svc.RevokeInvite(ctx, revoked.Info.ID)
	var bodies []string
	for _, c := range []string{inviteCode, unknown, "rmi_garbage", expired.Code, revoked.Code} {
		code, out := do("/team/redeem", "", `{"code":"`+c+`"}`)
		if code != http.StatusBadRequest {
			t.Fatalf("refused code answered %d", code)
		}
		b, _ := json.Marshal(out)
		bodies = append(bodies, string(b))
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Fatalf("refusals differ: %v", bodies)
		}
	}
}

// TestRevokingAMemberRevokesWhatItCouldUseToComeBack checks the revocation
// cascade: a member's invites, the tokens redeemed from them, and in turn
// their invites stop working with it, while unrelated members keep theirs.
func TestRevokingAMemberRevokesWhatItCouldUseToComeBack(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTeamService(t)

	leaving, err := svc.IssueToken(ctx, "leaving", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.IssueToken(ctx, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := svc.CreateInvite(ctx, InviteOptions{MaxUses: 5, CreatedBy: leaving.Info.ID})
	if err != nil {
		t.Fatal(err)
	}
	spare, err := svc.CreateInvite(ctx, InviteOptions{MaxUses: 5, CreatedBy: leaving.Info.ID})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.RedeemInvite(ctx, inv.Code, "second identity")
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	grandchild, err := svc.CreateInvite(ctx, InviteOptions{MaxUses: 5, CreatedBy: second.Info.ID})
	if err != nil {
		t.Fatal(err)
	}
	otherInv, err := svc.CreateInvite(ctx, InviteOptions{MaxUses: 5, CreatedBy: other.Info.ID})
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.RevokeToken(ctx, leaving.Info.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	for name, tok := range map[string]string{"leaving": leaving.Token, "redeemed": second.Token} {
		if _, err := svc.VerifyToken(ctx, tok); err == nil {
			t.Errorf("the %s token still verifies after the revocation", name)
		}
	}
	for name, code := range map[string]string{"spare": spare.Code, "grandchild": grandchild.Code} {
		if _, err := svc.RedeemInvite(ctx, code, "x"); err == nil {
			t.Errorf("the %s invite still redeems after the revocation", name)
		}
	}
	if _, err := svc.VerifyToken(ctx, other.Token); err != nil {
		t.Errorf("an unrelated member lost access: %v", err)
	}
	if _, err := svc.RedeemInvite(ctx, otherInv.Code, "y"); err != nil {
		t.Errorf("an unrelated member's invite stopped working: %v", err)
	}
}
