package migrations

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration v18: multi-piece embeddings for long memories and events
// (docs/adr/multi-piece-embeddings.md).
//
// A long free-text memory gets one vector per search piece next to its
// whole-text vector, so a search finds it by its best-matching piece instead
// of by a vector diluted over the whole text.
//
//   - vector_pieces holds the piece vectors of vector_memories rows, with the
//     tenant columns every content table carries, a link to the memory row
//     and an HNSW index at the configured width (it is in VectorIndexes, so
//     the dimension check and reembed cover it).
//   - events.piece_embeddings holds the piece vectors of an event on the row
//     itself: event search is already a full scan, and scoring the best of
//     the row vector and the piece vectors is one expression in that scan.
//
// It is DDL only: no existing row is rewritten. events.piece_embeddings is
// option<>, so at compatibility level 4 the runner's MIGRATE EXISTING ROWS
// clause uses FALLBACK NONE and leaves the stored rows as they are;
// vector_pieces is created empty. Existing long memories and events get
// pieces when they are saved again or through `remembrances-mcp reembed`.
//
// vector_pieces is not added to MemoryTables (the v13 backfill, repair and
// index set describe the tables that existed then), nor to the change feed:
// pieces are derived from the memory text, which the feed carries, and a
// consumer embeds with its own model anyway. Like kb_doc, it is named by
// VectorPiecesTable for the code that enumerates tenant tables.

// MemoryPiecesVersion is the schema version that adds memory pieces.
const MemoryPiecesVersion = 18

// ReembedMinVersion is the schema version from which Reembed can work and a
// vector column without its index is a reembed that stopped. It is the one of
// the first release with reembed. It stays when later versions come: a store
// that one of them finds half way needs reembed before its migrations.
const ReembedMinVersion = MemoryPiecesVersion

// VectorPiecesTable is the table of the piece vectors of vector_memories.
const VectorPiecesTable = "vector_pieces"

// EventPieceField is the events field holding the piece vectors of an event.
const EventPieceField = "piece_embeddings"

// V18MemoryPieces applies schema version 18.
type V18MemoryPieces struct {
	*MigrationBase
}

// NewV18MemoryPieces creates the v18 migration.
func NewV18MemoryPieces(db *surrealdb.DB) Migration {
	return &V18MemoryPieces{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V18MemoryPieces) Version() int { return MemoryPiecesVersion }

// Description returns the migration description.
func (m *V18MemoryPieces) Description() string {
	return "Adding the vector_pieces table and events.piece_embeddings for multi-piece embeddings (v18)"
}

// Apply executes the migration.
func (m *V18MemoryPieces) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", MemoryPiecesVersion, "description", m.Description())
	return m.ApplyVersion(ctx, MemoryPiecesVersion)
}

func v18Statements(dim int) []SchemaElement {
	const t = VectorPiecesTable
	field := func(name, typ string) SchemaElement {
		return SchemaElement{Type: "field", Statement: fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON %s TYPE %s;", name, t, typ), OnTable: t}
	}
	index := func(stmt string) SchemaElement {
		return SchemaElement{Type: "index", Statement: stmt, OnTable: t}
	}
	return []SchemaElement{
		{Type: "table", Statement: `DEFINE TABLE IF NOT EXISTS vector_pieces SCHEMAFULL;`, OnTable: t},

		// Tenant columns, as the memory row carries them after v13/v14. A
		// piece is written in the same statement as its memory, with the same
		// tenancy, and invalidated with it.
		field("org_id", "record<org>"),
		field("scope", "record<mem_scope>"),
		field("created_by", "option<record<app_user>>"),
		{Type: "field", Statement: objectField("source", t, "object", "{}"), OnTable: t},
		field("visibility", "string DEFAULT 'private' ASSERT $value IN ['private', 'group', 'org']"),
		field("valid_from", "datetime DEFAULT time::now()"),
		field("valid_to", "option<datetime>"),
		field("created_at", "datetime DEFAULT time::now()"),
		field("updated_at", "datetime DEFAULT time::now()"),
		field("version", "int DEFAULT 0"),

		// The piece.
		field("memory", "record<vector_memories>"),
		field("piece_index", "int"),
		field("piece_count", "int"),
		{Type: "field", Statement: vectorField("embedding", t, dim, false), OnTable: t},

		// The v13 index set every tenant table carries, the memory link and
		// the vector index.
		index(`DEFINE INDEX IF NOT EXISTS idx_vpiece_org_scope ON vector_pieces FIELDS org_id, scope;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_vpiece_org_creator ON vector_pieces FIELDS org_id, created_by;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_vpiece_org_version ON vector_pieces FIELDS org_id, version;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_vpiece_valid ON vector_pieces FIELDS org_id, scope, valid_to;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_vpiece_memory ON vector_pieces FIELDS memory;`),
		index(hnswIndex("idx_vpiece_embedding", t, "embedding", dim, false)),

		// Event pieces on the row. The element width is not part of the type:
		// storage pads every piece to the configured width as it does the row
		// vector, and reembed rebuilds the pieces with the rows.
		{Type: "field", Statement: `DEFINE FIELD OVERWRITE piece_embeddings ON events TYPE option<array<array<float>>>;`, OnTable: "events"},
	}
}
