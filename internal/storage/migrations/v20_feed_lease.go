package migrations

import (
	"context"
	"log/slog"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration v20: the long writes that the change feed waits for
// (internal/storage/feed_lease.go), and vector columns that do not make each
// UPDATE slow (vector_fields.go). It is DDL only. The new table is empty while
// nobody writes.

// FeedLeaseVersion is the schema version that adds feed_lease.
const FeedLeaseVersion = 20

// FeedLeaseTable holds one row for each long write that runs. The write
// deletes it, and no feed delivers it.
const FeedLeaseTable = "feed_lease"

// V20FeedLease applies schema version 20.
type V20FeedLease struct {
	*MigrationBase
}

// NewV20FeedLease creates the v20 migration.
func NewV20FeedLease(db *surrealdb.DB) Migration {
	return &V20FeedLease{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V20FeedLease) Version() int { return FeedLeaseVersion }

// Description returns the migration description.
func (m *V20FeedLease) Description() string {
	return "Adding the feed_lease table and defining the vector columns again (v20)"
}

// Apply executes the migration.
func (m *V20FeedLease) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", FeedLeaseVersion, "description", m.Description())
	return m.ApplyVersion(ctx, FeedLeaseVersion)
}

func v20Statements(dim int) []SchemaElement {
	out := []SchemaElement{{Type: "table", Statement: "DEFINE TABLE IF NOT EXISTS feed_lease SCHEMAFULL;", OnTable: FeedLeaseTable}}
	for _, field := range []string{
		"org_id ON feed_lease TYPE record<org>",
		// Where the write changes rows.
		"scopes ON feed_lease TYPE array<record<mem_scope>>",
		// Every version of the write is higher.
		"floor ON feed_lease TYPE int",
		"expires_at ON feed_lease TYPE datetime",
	} {
		out = append(out, SchemaElement{Type: "field", Statement: "DEFINE FIELD OVERWRITE " + field + ";", OnTable: FeedLeaseTable})
	}
	return append(out, vectorFieldStatements(dim)...)
}
