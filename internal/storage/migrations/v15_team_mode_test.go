package migrations

import (
	"strings"
	"testing"
)

// TestV15DefinesTheTeamTables checks the team mode DDL is complete and
// idempotent: every table and field the core reads is defined, the secret
// digests are UNIQUE, and no statement can fail on a re-run.
func TestV15DefinesTheTeamTables(t *testing.T) {
	stmts := StatementStrings(TeamMigrationVersion, DefaultEmbeddingDimension)
	joined := strings.Join(stmts, "\n")

	cases := []struct {
		name string
		want string
	}{
		{"team table", "DEFINE TABLE IF NOT EXISTS team SCHEMAFULL;"},
		{"team.name", "DEFINE FIELD OVERWRITE name ON team TYPE string;"},
		{"team.org", "DEFINE FIELD OVERWRITE org ON team TYPE record<org>;"},
		{"team.created_at", "created_at ON team TYPE datetime"},
		{"token table", "DEFINE TABLE IF NOT EXISTS team_token SCHEMAFULL;"},
		{"token.team", "team ON team_token TYPE record<team>"},
		{"token.label", "label ON team_token"},
		{"token.secret_hash", "secret_hash ON team_token TYPE string"},
		{"token.created_at", "created_at ON team_token"},
		{"token.last_used_at", "last_used_at ON team_token TYPE option<datetime>"},
		{"token.expires_at", "expires_at ON team_token TYPE option<datetime>"},
		{"token.revoked_at", "revoked_at ON team_token TYPE option<datetime>"},
		{"token.invite", "invite ON team_token TYPE option<record<team_invite>>"},
		{"token hash unique", "ON team_token FIELDS secret_hash UNIQUE"},
		{"invite table", "DEFINE TABLE IF NOT EXISTS team_invite SCHEMAFULL;"},
		{"invite.team", "team ON team_invite TYPE record<team>"},
		{"invite.code_hash", "code_hash ON team_invite TYPE string"},
		{"invite.max_uses", "max_uses ON team_invite TYPE int"},
		{"invite.uses", "uses ON team_invite TYPE int DEFAULT 0"},
		{"invite.expires_at", "expires_at ON team_invite TYPE option<datetime>"},
		{"invite.revoked_at", "revoked_at ON team_invite TYPE option<datetime>"},
		{"invite.created_by", "created_by ON team_invite"},
		{"invite.created_at", "created_at ON team_invite"},
		{"invite hash unique", "ON team_invite FIELDS code_hash UNIQUE"},
		{"team scope kind", "'team']"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(joined, c.want) {
				t.Errorf("v%d does not contain %q", TeamMigrationVersion, c.want)
			}
		})
	}

	for _, s := range stmts {
		if !strings.Contains(s, "IF NOT EXISTS") && !strings.Contains(s, "OVERWRITE") {
			t.Errorf("statement is not idempotent: %s", s)
		}
	}
}
