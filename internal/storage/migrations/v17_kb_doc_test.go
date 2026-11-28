package migrations

import (
	"fmt"
	"strings"
	"testing"
)

// TestV17DefinesTheKBDocTable checks the v17 DDL against the ADR's field
// list (docs/adr/kb-document-metadata.md, section 1).
func TestV17DefinesTheKBDocTable(t *testing.T) {
	stmts := StatementStrings(KBDocVersion, DefaultEmbeddingDimension)
	joined := strings.Join(stmts, "\n")

	if !strings.Contains(joined, "DEFINE TABLE IF NOT EXISTS kb_doc SCHEMAFULL;") {
		t.Fatal("v17 does not define kb_doc SCHEMAFULL")
	}
	fields := map[string]string{
		"org_id":              "record<org>",
		"scope":               "record<mem_scope>",
		"created_by":          "option<record<app_user>>",
		"updated_by":          "option<record<app_user>>",
		"valid_from":          "datetime",
		"valid_to":            "option<datetime>",
		"version":             "int",
		"updated_at":          "datetime",
		"file_path":           "string",
		"slug":                "string",
		"slugs":               "array<string>",
		"title":               "option<string>",
		"tags":                "array<string>",
		"tag_index":           "array<string>",
		"aliases":             "array<string>",
		"status":              "string DEFAULT 'active' ASSERT $value IN ['active', 'draft', 'outdated', 'superseded']",
		"superseded_by":       "option<string>",
		"valid_until":         "option<datetime>",
		"review_by":           "option<datetime>",
		"outdated_by":         "option<record<app_user>>",
		"outdated_at":         "option<datetime>",
		"outdated_reason":     "option<string>",
		"doc_created_at":      "datetime",
		"doc_updated_at":      "datetime",
		"origin":              "string DEFAULT 'virtual' ASSERT $value IN ['file', 'virtual']",
		"front_matter":        "object FLEXIBLE",
		"metadata":            "object FLEXIBLE",
		"content":             "string",
		"content_hash":        "string",
		"links":               "array<object>",
		"links[*].target_raw": "string",
		"link_slugs":          "array<string>",
		"chunk_count":         "int",
	}
	for f, typ := range fields {
		needle := fmt.Sprintf("DEFINE FIELD OVERWRITE %s ON kb_doc TYPE %s", f, typ)
		if !strings.Contains(joined, needle) {
			t.Errorf("v17 is missing %q", needle)
		}
	}
	for _, idx := range []string{
		"ON kb_doc FIELDS org_id, scope, file_path, valid_to UNIQUE;",
		"ON kb_doc FIELDS slugs;",
		"ON kb_doc FIELDS link_slugs;",
		"ON kb_doc FIELDS tag_index;",
		"ON kb_doc FIELDS org_id, scope, doc_updated_at;",
		"idx_kbdoc_org_scope ON kb_doc FIELDS org_id, scope;",
		"idx_kbdoc_org_version ON kb_doc FIELDS org_id, version;",
		"idx_kbdoc_valid ON kb_doc FIELDS org_id, scope, valid_to;",
	} {
		if !strings.Contains(joined, idx) {
			t.Errorf("v17 is missing the index %q", idx)
		}
	}
	for _, s := range stmts {
		if !strings.Contains(s, "IF NOT EXISTS") && !strings.Contains(s, "OVERWRITE") {
			t.Errorf("statement is not idempotent: %s", s)
		}
	}
}

// TestV17KnowledgeBaseFieldsLeaveExistingRowsAlone: every field v17 adds to
// the populated knowledge_base table is optional, so at compatibility level
// 4 the rewrite migrates existing rows with FALLBACK NONE and no row changes.
func TestV17KnowledgeBaseFieldsLeaveExistingRowsAlone(t *testing.T) {
	seen := 0
	for _, e := range Statements(KBDocVersion, DefaultEmbeddingDimension) {
		if e.OnTable != "knowledge_base" {
			continue
		}
		if e.Type != "field" {
			t.Errorf("v17 changes knowledge_base with a %s statement: %s", e.Type, e.Statement)
			continue
		}
		seen++
		if !strings.Contains(e.Statement, "TYPE option<") {
			t.Errorf("knowledge_base field is not optional: %s", e.Statement)
		}
		if got := ForCompatibility(e.Statement, KBDocVersion, 4); !strings.HasSuffix(got, "FALLBACK NONE;") {
			t.Errorf("level-4 rewrite of %s = %s", e.Statement, got)
		}
	}
	if seen != 6 {
		t.Errorf("v17 adds %d knowledge_base fields, want 6", seen)
	}
}

// TestV17FieldsAreRewritableAtLevel4: kb_doc is created empty, but a re-run
// of v17 on a populated kb_doc goes through the level-4 rewrite, which needs
// a constant fallback for every field.
func TestV17FieldsAreRewritableAtLevel4(t *testing.T) {
	for _, s := range StatementStrings(KBDocVersion, DefaultEmbeddingDimension) {
		if !strings.HasPrefix(s, "DEFINE FIELD") {
			continue
		}
		if got := ForCompatibility(s, KBDocVersion, 4); got == s {
			t.Errorf("no level-4 fallback for %s", s)
		}
	}
}

// TestKBDocIsNotAMemoryTable: MemoryTables drives the v13 backfill and
// repair, which must not learn about a table that did not exist then.
func TestKBDocIsNotAMemoryTable(t *testing.T) {
	for _, tbl := range MemoryTables {
		if tbl == KBDocTable {
			t.Fatal("kb_doc must not be in MemoryTables")
		}
	}
}
