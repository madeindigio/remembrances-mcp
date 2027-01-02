package migrations

import (
	"context"
	"log/slog"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration v19: grant.perms is defined again, without a closure.
//
// v13 defined it with one until v3.1.1. SurrealDB 4 refuses every write to the
// table then, unless a root user of a remote server defined the field: the
// embedded engine and a user of the database are refused. v13 is corrected for
// a new datastore, and this corrects the ones that exist. It is DDL only, and
// the new expression accepts and refuses the same values.

// GrantPermsVersion is the schema version that defines grant.perms again.
const GrantPermsVersion = 19

// grantPermsField defines grant.perms, for v13 and v19.
const grantPermsField = "DEFINE FIELD OVERWRITE perms ON `grant` TYPE array<string> ASSERT $value ALLINSIDE ['read', 'write', 'delete', 'share'];"

// V19GrantPerms applies schema version 19.
type V19GrantPerms struct {
	*MigrationBase
}

// NewV19GrantPerms creates the v19 migration.
func NewV19GrantPerms(db *surrealdb.DB) Migration {
	return &V19GrantPerms{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V19GrantPerms) Version() int { return GrantPermsVersion }

// Description returns the migration description.
func (m *V19GrantPerms) Description() string {
	return "Defining grant.perms without a closure (v19)"
}

// Apply executes the migration.
func (m *V19GrantPerms) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", GrantPermsVersion, "description", m.Description())
	return m.ApplyVersion(ctx, GrantPermsVersion)
}

func v19Statements() []SchemaElement {
	return []SchemaElement{{Type: "field", Statement: grantPermsField, OnTable: "grant"}}
}
