package team

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNewCredentialRoundTrips(t *testing.T) {
	for _, prefix := range []string{TokenPrefix, InvitePrefix} {
		c, raw, err := newCredential(prefix)
		if err != nil {
			t.Fatalf("newCredential: %v", err)
		}
		if !strings.HasPrefix(raw, prefix+c.id+"_") {
			t.Fatalf("%q does not start with %q", raw, prefix+c.id+"_")
		}
		if !validID(c.id) {
			t.Fatalf("id %q is not valid", c.id)
		}
		got, err := parseCredential(prefix, raw)
		if err != nil {
			t.Fatalf("parseCredential(%q): %v", prefix, err)
		}
		if got != c {
			t.Fatalf("round trip changed the credential")
		}
		if len(c.secret) != 43 {
			t.Fatalf("secret is %d chars, want 43 (32 bytes base64url)", len(c.secret))
		}
	}
}

func TestCredentialsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		c, _, err := newCredential(TokenPrefix)
		if err != nil {
			t.Fatal(err)
		}
		if seen[c.id] || seen[c.secret] {
			t.Fatal("duplicate id or secret")
		}
		seen[c.id], seen[c.secret] = true, true
	}
}

func TestParseCredentialRejectsMalformedInput(t *testing.T) {
	c, raw, _ := newCredential(TokenPrefix)
	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"wrong prefix", "rmi_" + strings.TrimPrefix(raw, TokenPrefix)},
		{"no secret", TokenPrefix + c.id},
		{"empty secret", TokenPrefix + c.id + "_"},
		{"short secret", TokenPrefix + c.id + "_abc"},
		{"bad id charset", TokenPrefix + strings.ToUpper(c.id) + "_" + c.secret},
		{"short id", TokenPrefix + c.id[:5] + "_" + c.secret},
		{"id with injection", TokenPrefix + "abc;DELETE_" + c.secret},
		{"secret not base64url", TokenPrefix + c.id + "_" + strings.Repeat("!", 43)},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.e30.x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseCredential(TokenPrefix, tc.in); !errors.Is(err, ErrMalformed) {
				t.Fatalf("parseCredential(%q) = %v, want ErrMalformed", tc.in, err)
			}
		})
	}
}

func TestSecretMatches(t *testing.T) {
	c, _, _ := newCredential(TokenPrefix)
	stored := hashSecret(c.secret)

	if stored == c.secret || strings.Contains(stored, c.secret) {
		t.Fatal("the stored digest contains the secret")
	}
	if len(stored) != 64 {
		t.Fatalf("digest is %d hex chars, want 64", len(stored))
	}

	other, _, _ := newCredential(TokenPrefix)
	cases := []struct {
		name   string
		secret string
		stored string
		want   bool
	}{
		{"right secret", c.secret, stored, true},
		{"wrong secret", other.secret, stored, false},
		{"empty stored hash", c.secret, "", false},
		{"stored value is the secret itself", c.secret, c.secret, false},
		{"truncated hash", c.secret, stored[:32], false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := secretMatches(tc.secret, tc.stored); got != tc.want {
				t.Fatalf("secretMatches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTokenIDNeverReturnsTheSecret(t *testing.T) {
	c, raw, _ := newCredential(TokenPrefix)
	if got := TokenID(raw); got != c.id {
		t.Fatalf("TokenID = %q, want %q", got, c.id)
	}
	if got := TokenID("rmt_garbage"); got != "" {
		t.Fatalf("TokenID of a malformed token = %q", got)
	}
}

// fakeDB answers the handful of statements VerifyToken and lookupTeam issue,
// so the verification rules are covered without an engine. The real engine
// tests are in service_integration_test.go.
type fakeDB struct {
	team    map[string]interface{}
	tokens  map[string]map[string]interface{}
	updates []string
}

func (f *fakeDB) Query(_ context.Context, q string, params map[string]interface{}) ([]map[string]interface{}, error) {
	switch {
	case strings.Contains(q, "FROM team ORDER BY"):
		if f.team == nil {
			return nil, nil
		}
		return []map[string]interface{}{f.team}, nil
	case strings.HasPrefix(q, "SELECT") && strings.Contains(q, "$token_rec"):
		row, ok := f.tokens[params["token_rec"].(string)]
		if !ok {
			return nil, nil
		}
		return []map[string]interface{}{row}, nil
	default:
		f.updates = append(f.updates, q)
		return nil, nil
	}
}

func TestVerifyTokenRules(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	mk := func(extra map[string]interface{}) (string, map[string]interface{}) {
		c, raw, _ := newCredential(TokenPrefix)
		row := map[string]interface{}{
			"label":       "x",
			"secret_hash": hashSecret(c.secret),
			"team":        "team:acme",
		}
		for k, v := range extra {
			row[k] = v
		}
		return raw, row
	}

	valid, validRow := mk(nil)
	revoked, revokedRow := mk(map[string]interface{}{"revoked_at": now.Add(-time.Hour).Format(time.RFC3339)})
	expired, expiredRow := mk(map[string]interface{}{"expires_at": now.Add(-time.Second).Format(time.RFC3339)})
	future, futureRow := mk(map[string]interface{}{"expires_at": now.Add(time.Hour).Format(time.RFC3339)})
	foreign, foreignRow := mk(map[string]interface{}{"team": "team:other"})
	unknown, _ := mk(nil)

	db := &fakeDB{
		team: map[string]interface{}{"slug": "acme", "name": "Acme", "org": "org:team_acme", "scope": "mem_scope:team_acme"},
		tokens: map[string]map[string]interface{}{
			"team_token:" + TokenID(valid):   validRow,
			"team_token:" + TokenID(revoked): revokedRow,
			"team_token:" + TokenID(expired): expiredRow,
			"team_token:" + TokenID(future):  futureRow,
			"team_token:" + TokenID(foreign): foreignRow,
		},
	}
	svc := NewService(db)
	svc.now = func() time.Time { return now }

	wrongSecret := TokenPrefix + TokenID(valid) + "_" + strings.Repeat("A", 43)

	cases := []struct {
		name  string
		token string
		want  error
	}{
		{"valid", valid, nil},
		{"valid until later", future, nil},
		{"wrong secret", wrongSecret, ErrInvalidToken},
		{"unknown id", unknown, ErrInvalidToken},
		{"another team's token", foreign, ErrInvalidToken},
		{"revoked", revoked, ErrRevoked},
		{"expired", expired, ErrExpired},
		{"malformed", "rmt_x", ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := svc.VerifyToken(context.Background(), tc.token)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("VerifyToken: %v", err)
				}
				p := m.Principal()
				if p.Org != "org:team_acme" || p.WriteScope != "mem_scope:team_acme" ||
					len(p.Scopes) != 1 || p.Scopes[0] != "mem_scope:team_acme" ||
					p.User != "app_user:team_member_"+TokenID(tc.token) {
					t.Fatalf("unexpected principal %+v", p)
				}
				if err := p.Validate(); err != nil {
					t.Fatalf("principal does not validate: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if parsed, perr := parseCredential(TokenPrefix, tc.token); perr == nil && strings.Contains(err.Error(), parsed.secret) {
				t.Fatalf("the error leaks the secret: %v", err)
			}
		})
	}
}

func TestVerifyTokenWithoutATeam(t *testing.T) {
	svc := NewService(&fakeDB{})
	_, raw, _ := newCredential(TokenPrefix)
	if _, err := svc.VerifyToken(context.Background(), raw); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("got %v, want ErrNoTeam", err)
	}
	if svc.HasTeam(context.Background()) {
		t.Fatal("HasTeam is true with no team")
	}
}

func TestTouchIsThrottled(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	db := &fakeDB{}
	svc := NewService(db)
	svc.now = func() time.Time { return now }

	svc.touch(context.Background(), "id1", nil)
	svc.touch(context.Background(), "id1", nil)
	if len(db.updates) != 1 {
		t.Fatalf("%d writes within the interval, want 1", len(db.updates))
	}
	now = now.Add(TouchInterval)
	svc.touch(context.Background(), "id1", nil)
	if len(db.updates) != 2 {
		t.Fatalf("%d writes after the interval, want 2", len(db.updates))
	}

	// A recent stored value seeds the throttle: no write after a restart.
	recent := now.Add(-time.Second)
	svc.touch(context.Background(), "id2", &recent)
	if len(db.updates) != 2 {
		t.Fatalf("a recently used token was rewritten on first sight")
	}
}

func TestRedeemStatementIsOneGuardedTransaction(t *testing.T) {
	stmt := redeemStatement(false)
	for _, want := range []string{
		"BEGIN TRANSACTION;",
		"uses += 1",
		"revoked_at = NONE",
		"expires_at = NONE OR expires_at > time::now()",
		"uses < max_uses",
		"code_hash = $code_hash",
		"THROW '" + redeemRefusedMarker + "'",
		"CREATE type::record($token_rec)",
		"invite: type::record($invite)",
		"COMMIT TRANSACTION;",
	} {
		if !strings.Contains(stmt, want) {
			t.Errorf("redeem statement lacks %q", want)
		}
	}
	if strings.Index(stmt, "THROW") > strings.Index(stmt, "CREATE") {
		t.Error("the token is created before the guard is checked")
	}
}
