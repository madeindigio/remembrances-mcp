package migrations

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration v17: knowledge-base document metadata
// (docs/adr/kb-document-metadata.md, section 1).
//
// It adds the kb_doc table, one live row per document and scope, and six
// optional denormalised fields on the knowledge_base chunk rows so that the
// search filters run inside the KNN query. It is DDL only: no existing row is
// rewritten. Every new knowledge_base field is option<>, so at compatibility
// level 4 the runner's MIGRATE EXISTING ROWS clause uses FALLBACK NONE, which
// leaves the stored rows as they are; kb_doc is created empty.
//
// kb_doc is deliberately not added to MemoryTables: that list drives the v13
// backfill, the v13 repair and the v14 index set, which describe the history
// of the tables that existed then. kb_doc carries the same tenant columns,
// defined here, and KBDocTable names it for the code that enumerates tenant
// tables.

// KBDocVersion is the schema version that adds kb_doc.
const KBDocVersion = 17

// KBDocTable is the knowledge-base document table.
const KBDocTable = "kb_doc"

// KBDocStatuses are the values kb_doc.status admits.
var KBDocStatuses = []string{"active", "draft", "outdated", "superseded"}

// KBDocOrigins are the values kb_doc.origin admits.
var KBDocOrigins = []string{"file", "virtual"}

// V17KBDoc applies schema version 17.
type V17KBDoc struct {
	*MigrationBase
}

// NewV17KBDoc creates the v17 migration.
func NewV17KBDoc(db *surrealdb.DB) Migration {
	return &V17KBDoc{MigrationBase: NewMigrationBase(db)}
}

// Version returns the migration version.
func (m *V17KBDoc) Version() int { return KBDocVersion }

// Description returns the migration description.
func (m *V17KBDoc) Description() string {
	return "Adding the kb_doc document table and the denormalised knowledge_base metadata fields (v17)"
}

// Apply executes the migration.
func (m *V17KBDoc) Apply(ctx context.Context, db *surrealdb.DB) error {
	slog.Info("Applying migration", "version", KBDocVersion, "description", m.Description())
	return m.ApplyVersion(ctx, KBDocVersion)
}

func quotedList(values []string) string {
	out := ""
	for i, v := range values {
		if i > 0 {
			out += ", "
		}
		out += "'" + v + "'"
	}
	return out
}

func v17Statements() []SchemaElement {
	const t = KBDocTable
	field := func(name, typ string) SchemaElement {
		return SchemaElement{Type: "field", Statement: fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON %s TYPE %s;", name, t, typ), OnTable: t}
	}
	index := func(stmt string) SchemaElement {
		return SchemaElement{Type: "index", Statement: stmt, OnTable: t}
	}
	kbField := func(name, typ string) SchemaElement {
		return SchemaElement{Type: "field", Statement: fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON knowledge_base TYPE %s;", name, typ), OnTable: "knowledge_base"}
	}

	out := []SchemaElement{
		{Type: "table", Statement: `DEFINE TABLE IF NOT EXISTS kb_doc SCHEMAFULL;`, OnTable: t},

		// Tenant columns, as knowledge_base carries them after v13/v14
		// (org_id and scope already tightened). superseded_by is not the v13
		// record link here: on a document it is the path or slug of the newer
		// document (ADR section 7).
		field("org_id", "record<org>"),
		field("scope", "record<mem_scope>"),
		field("created_by", "option<record<app_user>>"),
		field("updated_by", "option<record<app_user>>"),
		{Type: "field", Statement: objectField("source", t, "object", "{}"), OnTable: t},
		field("visibility", "string DEFAULT 'private' ASSERT $value IN ['private', 'group', 'org']"),
		field("valid_from", "datetime DEFAULT time::now()"),
		field("valid_to", "option<datetime>"),
		field("created_at", "datetime DEFAULT time::now()"),
		field("updated_at", "datetime DEFAULT time::now()"),
		field("version", "int DEFAULT 0"),

		// The document.
		field("file_path", "string"),
		field("slug", "string DEFAULT ''"),
		field("slugs", "array<string> DEFAULT []"),
		field("title", "option<string>"),
		field("tags", "array<string> DEFAULT []"),
		field("tag_index", "array<string> DEFAULT []"),
		field("aliases", "array<string> DEFAULT []"),
		field("status", fmt.Sprintf("string DEFAULT 'active' ASSERT $value IN [%s]", quotedList(KBDocStatuses))),
		field("superseded_by", "option<string>"),
		field("valid_until", "option<datetime>"),
		field("review_by", "option<datetime>"),
		field("outdated_by", "option<record<app_user>>"),
		field("outdated_at", "option<datetime>"),
		field("outdated_reason", "option<string>"),
		field("doc_created_at", "datetime"),
		field("doc_updated_at", "datetime"),
		field("origin", fmt.Sprintf("string DEFAULT 'virtual' ASSERT $value IN [%s]", quotedList(KBDocOrigins))),
		{Type: "field", Statement: objectField("front_matter", t, "object", "{}"), OnTable: t},
		{Type: "field", Statement: objectField("metadata", t, "object", "{}"), OnTable: t},
		field("content", "string DEFAULT ''"),
		field("content_hash", "string DEFAULT ''"),
		field("links", "array<object> DEFAULT []"),
		field("links[*].target_raw", "string DEFAULT ''"),
		field("links[*].target_slug", "string DEFAULT ''"),
		field("links[*].heading", "option<string>"),
		field("links[*].label", "option<string>"),
		field("links[*].position", "int DEFAULT 0"),
		field("link_slugs", "array<string> DEFAULT []"),
		field("chunk_count", "int DEFAULT 0"),

		// The v13 index set every tenant table carries, then the ADR's.
		// Like idx_kb_scope_path, the unique key ends in valid_to so that
		// tombstones do not block a re-save (see the v14 note on NONE).
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_org_scope ON kb_doc FIELDS org_id, scope;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_org_creator ON kb_doc FIELDS org_id, created_by;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_org_version ON kb_doc FIELDS org_id, version;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_valid ON kb_doc FIELDS org_id, scope, valid_to;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_scope_path ON kb_doc FIELDS org_id, scope, file_path, valid_to UNIQUE;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_slugs ON kb_doc FIELDS slugs;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_link_slugs ON kb_doc FIELDS link_slugs;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_tag_index ON kb_doc FIELDS tag_index;`),
		index(`DEFINE INDEX IF NOT EXISTS idx_kbdoc_updated ON kb_doc FIELDS org_id, scope, doc_updated_at;`),

		// The denormalised chunk fields. Legacy chunk rows keep NONE.
		kbField("tag_index", "option<array<string>>"),
		kbField("status", "option<string>"),
		kbField("valid_until", "option<datetime>"),
		kbField("doc_created_at", "option<datetime>"),
		kbField("doc_updated_at", "option<datetime>"),
		kbField("title", "option<string>"),
	}
	return out
}
