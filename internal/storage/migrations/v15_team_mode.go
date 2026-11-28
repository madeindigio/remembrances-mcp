package migrations

import (
	"context"
	"log/slog"

	"github.com/surrealdb/surrealdb.go/v2"
)

// TeamMigrationVersion is the schema version that adds the OSS team mode
// tables (Stream B of docs/plans/surrealdb-4-and-team-mode.md).
//
// The plan reserves v16 for this migration and v15 for Stream A's engine
// migration. The runner (runMigrations) walks every version from the current
// one to the target and refuses an unknown version, so a v16 on a branch that
// has no v15 would fail every fresh datastore at v15. This branch therefore
// takes v15.
//
// Stream A (feat/surrealdb-4) also claims v15: whichever lands second renumbers.
const TeamMigrationVersion = 15

// V15TeamMode adds the team, team_token and team_invite tables and admits the
// 'team' scope kind.
type V15TeamMode struct {
	*MigrationBase
}

// NewV15TeamMode creates the v15 migration.
func NewV15TeamMode(db *surrealdb.DB) Migration {
	return &V15TeamMode{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V15TeamMode) Version() int { return TeamMigrationVersion }

// Description returns the migration description.
func (m *V15TeamMode) Description() string {
	return "Adding the OSS team mode tables: team, team_token and team_invite (v15)"
}

// Apply executes the migration.
func (m *V15TeamMode) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", TeamMigrationVersion, "description", m.Description())
	return m.ApplyElements(ctx, Statements(TeamMigrationVersion, EmbeddingDimension()))
}

// v15Statements renders the team mode DDL.
//
// The tables hold credentials, so two rules shape them:
//
//   - only SHA-256 digests of secrets are stored (secret_hash, code_hash), and
//     each digest is UNIQUE so a lookup can never match two rows;
//   - the token and invite ids are the record keys, which makes them unique by
//     construction and lets the verifier fetch a row by id without a scan.
//
// Every statement is IF NOT EXISTS or OVERWRITE, so a re-run is a no-op.
func v15Statements() []SchemaElement {
	return []SchemaElement{
		// mem_scope.kind gains 'team': the shared scope every team member
		// reads and writes. The v13 list is otherwise unchanged.
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE kind ON mem_scope TYPE string ASSERT $value IN ['personal', 'group', 'org', 'project', 'team'];`, OnTable: "mem_scope"},

		// team: one row per team. The record key is the team slug; org and
		// scope are the tenancy records the team principal points at.
		{Type: "table", Statement: `DEFINE TABLE IF NOT EXISTS team SCHEMAFULL;`, OnTable: "team"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE name ON team TYPE string;`, OnTable: "team"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE org ON team TYPE record<org>;`, OnTable: "team"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE scope ON team TYPE record<mem_scope>;`, OnTable: "team"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE created_at ON team TYPE datetime DEFAULT time::now() READONLY;`, OnTable: "team"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_name ON team FIELDS name UNIQUE;`, OnTable: "team"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_org ON team FIELDS org UNIQUE;`, OnTable: "team"},

		// team_token: one row per member token. The record key is the token
		// id, the public half of rmt_<id>_<secret>.
		{Type: "table", Statement: `DEFINE TABLE IF NOT EXISTS team_token SCHEMAFULL;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE team ON team_token TYPE record<team>;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE label ON team_token TYPE string DEFAULT '';`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE secret_hash ON team_token TYPE string;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE created_at ON team_token TYPE datetime DEFAULT time::now() READONLY;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE last_used_at ON team_token TYPE option<datetime>;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE expires_at ON team_token TYPE option<datetime>;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE revoked_at ON team_token TYPE option<datetime>;`, OnTable: "team_token"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE invite ON team_token TYPE option<record<team_invite>>;`, OnTable: "team_token"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_token_hash ON team_token FIELDS secret_hash UNIQUE;`, OnTable: "team_token"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_token_team ON team_token FIELDS team;`, OnTable: "team_token"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_token_invite ON team_token FIELDS invite;`, OnTable: "team_token"},

		// team_invite: one row per invite code. created_by is the token id of
		// the member who created it, or 'admin-cli'; never a secret.
		{Type: "table", Statement: `DEFINE TABLE IF NOT EXISTS team_invite SCHEMAFULL;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE team ON team_invite TYPE record<team>;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE code_hash ON team_invite TYPE string;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE max_uses ON team_invite TYPE int ASSERT $value >= 1;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE uses ON team_invite TYPE int DEFAULT 0 ASSERT $value >= 0;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE expires_at ON team_invite TYPE option<datetime>;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE revoked_at ON team_invite TYPE option<datetime>;`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE created_by ON team_invite TYPE string DEFAULT '';`, OnTable: "team_invite"},
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE created_at ON team_invite TYPE datetime DEFAULT time::now() READONLY;`, OnTable: "team_invite"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_invite_hash ON team_invite FIELDS code_hash UNIQUE;`, OnTable: "team_invite"},
		{Type: "index", Statement: `DEFINE INDEX IF NOT EXISTS idx_team_invite_team ON team_invite FIELDS team;`, OnTable: "team_invite"},
	}
}
