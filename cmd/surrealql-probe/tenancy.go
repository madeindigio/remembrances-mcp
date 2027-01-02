//go:build surrealprobe

// This file carries the tenancy probes: every clause internal/storage/tenancy.go
// builds, rendered by the storage package itself (storage.RenderTenancy and
// storage.LegacyPrincipalStatement) rather than copied by hand, executed
// against real rows. Each case asserts a row count, because the failure this
// exists to catch is a predicate that still parses on a new engine major but
// selects different rows: on a tenancy clause that is a data-isolation bug.
package main

import (
	"fmt"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// tenancyFixture defines a memory-shaped table with the exact tenant columns
// the v13 schema puts on every memory table, plus the sequence contentFields
// draws versions from. It reuses the orgs and scopes rm239Fixture created.
func tenancyFixture() []string {
	return []string{
		`DEFINE SEQUENCE IF NOT EXISTS ` + storage.ChangeFeedSequence + ` BATCH 100 START 1`,
		`DEFINE TABLE IF NOT EXISTS tn_mem SCHEMAFULL`,
		`DEFINE FIELD OVERWRITE org_id ON tn_mem TYPE record<org>`,
		`DEFINE FIELD OVERWRITE scope ON tn_mem TYPE record<mem_scope>`,
		`DEFINE FIELD OVERWRITE created_by ON tn_mem TYPE option<record<app_user>>`,
		`DEFINE FIELD OVERWRITE valid_from ON tn_mem TYPE datetime`,
		`DEFINE FIELD OVERWRITE valid_to ON tn_mem TYPE option<datetime>`,
		`DEFINE FIELD OVERWRITE updated_at ON tn_mem TYPE datetime`,
		`DEFINE FIELD OVERWRITE version ON tn_mem TYPE int`,
		`DEFINE FIELD OVERWRITE content ON tn_mem TYPE string`,
		`DEFINE INDEX IF NOT EXISTS idx_tn_valid ON tn_mem FIELDS org_id, scope, valid_to`,
		`DEFINE INDEX IF NOT EXISTS idx_tn_org_version ON tn_mem FIELDS org_id, version`,
		`UPSERT app_user:alice SET org = org:a, subject = 'alice', active = true`,
		`UPSERT app_user:amy SET org = org:a, subject = 'amy', active = true`,
		`UPSERT app_user:bob SET org = org:b, subject = 'bob', active = true`,
	}
}

// The principals the cases run as.
var (
	tnAlice = &principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1"}
	tnAmy   = &principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a2"}
	tnNosy  = &principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a2",
		Scopes: []string{"mem_scope:a1"}}
	tnBob = &principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b1"}
	// A forged grant: org a holding a scope id of org b. The org predicate
	// alone must keep org b's rows out.
	tnForged = &principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1",
		Scopes: []string{"mem_scope:b1"}}
	// Digit-only keys are legal principal ids and parse as integer record
	// keys; writes and reads must still agree.
	tnNumeric = &principal.Principal{Org: "org:42", WriteScope: "mem_scope:42"}
	// The derived legacy principal, from a user_id with a hyphen in it.
	tnLegacy = storage.PrincipalForUser("john-doe")
)

func tnWrite(name string, p *principal.Principal, content string) paramCase {
	r := storage.RenderTenancy(p, map[string]interface{}{"content": content})
	return paramCase{
		Name:     name,
		Query:    "CREATE tn_mem CONTENT {\n\t\t\t" + r.ContentFields + "content: $content\n\t\t}",
		Params:   r.Params,
		WantRows: 1,
	}
}

func tnRead(name string, p *principal.Principal, want int, conditions ...string) paramCase {
	r := storage.RenderTenancy(p, nil, conditions...)
	return paramCase{Name: name, Query: "SELECT content FROM tn_mem " + r.Where, Params: r.Params, WantRows: want}
}

func tnReadAny(name string, p *principal.Principal, want int, conditions ...string) paramCase {
	r := storage.RenderTenancy(p, nil, conditions...)
	return paramCase{Name: name, Query: "SELECT content FROM tn_mem " + r.WhereAny, Params: r.Params, WantRows: want}
}

func tnUpdate(name string, p *principal.Principal, want int, content, newContent string) paramCase {
	r := storage.RenderTenancy(p, map[string]interface{}{"content": content, "new": newContent}, "content = $content")
	return paramCase{
		Name:     name,
		Query:    "UPDATE tn_mem SET " + r.UpdateSet + "content = $new " + r.Where,
		Params:   r.Params,
		WantRows: want,
	}
}

func tnInvalidate(name string, p *principal.Principal, want int, content string) paramCase {
	r := storage.RenderTenancy(p, map[string]interface{}{"content": content}, "content = $content")
	return paramCase{
		Name:     name,
		Query:    "UPDATE tn_mem SET " + r.InvalidateSet + " " + r.Where,
		Params:   r.Params,
		WantRows: want,
	}
}

// tenancyCases runs in order: writes first, then cross-tenant writes that must
// touch nothing, then the reads that prove where each row is visible.
func tenancyCases() []paramCase {
	legacyStmt, legacyParams := storage.LegacyPrincipalStatement(tnLegacy)

	emptyScopes := storage.RenderTenancy(&principal.Principal{Org: "org:a"}, nil)
	// A filter for two scopes, run with only one bound: a caller's scopes must
	// never fall back to "any" when the text and the parameters disagree.
	short := storage.RenderTenancy(tnNosy, nil)
	short.Params["__scopes"] = []string{"mem_scope:a2"}

	return []paramCase{
		// Writes, through contentFields.
		tnWrite("contentFields: alice writes into a1", tnAlice, "a1-one"),
		tnWrite("contentFields: alice writes a second row into a1", tnAlice, "a1-two"),
		tnWrite("contentFields: amy writes into a2", tnAmy, "a2-one"),
		tnWrite("contentFields: bob writes into b1", tnBob, "b1-one"),
		tnWrite("contentFields: a digit-keyed principal writes", tnNumeric, "n-one"),

		// The legacy materialisation, then a write as that principal.
		{Name: "legacy materialisation transaction (type::record UPSERTs)", Query: legacyStmt, Params: legacyParams, AnyRows: true},
		{Name: "legacy write scope record exists after materialisation",
			Query: "SELECT id FROM type::record($s)", Params: map[string]interface{}{"s": tnLegacy.WriteScope}, WantRows: 1},
		{Name: "legacy scope links to the legacy org",
			Query:  "SELECT id FROM mem_scope WHERE id = type::record($s) AND org = type::record($o)",
			Params: map[string]interface{}{"s": tnLegacy.WriteScope, "o": tnLegacy.Org}, WantRows: 1},
		tnWrite("contentFields: the legacy principal writes", tnLegacy, "legacy-one"),

		// Cross-tenant writes must touch nothing.
		tnInvalidate("invalidateSet: bob cannot tombstone alice's row", tnBob, 0, "a1-one"),
		tnInvalidate("invalidateSet: amy cannot tombstone a sibling scope's row", tnAmy, 0, "a1-one"),
		tnUpdate("updateSet: bob cannot rewrite alice's row", tnBob, 0, "a1-one", "pwned"),
		tnUpdate("updateSet: a forged grant cannot rewrite bob's row", tnForged, 0, "b1-one", "pwned"),

		// Own writes do apply, and never move the row.
		tnInvalidate("invalidateSet: alice tombstones her own row", tnAlice, 1, "a1-two"),
		tnUpdate("updateSet: alice edits her own row", tnAlice, 1, "a1-one", "a1-one-edited"),
		{Name: "updateSet keeps org_id and scope",
			Query: "SELECT content FROM tn_mem WHERE content = 'a1-one-edited' AND org_id = org:a AND scope = mem_scope:a1", WantRows: 1},
		{Name: "no row was rewritten to pwned", Query: "SELECT content FROM tn_mem WHERE content = 'pwned'", WantRows: 0},

		// Reads through where (live only) and whereAny (tombstones included).
		tnRead("where: alice sees her live row only", tnAlice, 1),
		tnReadAny("whereAny: alice also sees her tombstone", tnAlice, 2),
		tnRead("where: amy sees only a2", tnAmy, 1),
		tnRead("where: nosy sees a2 and the granted a1", tnNosy, 2),
		tnReadAny("whereAny: nosy sees a2, a1 and the a1 tombstone", tnNosy, 3),
		tnRead("where: bob sees only org b", tnBob, 1),
		tnReadAny("whereAny: bob never sees org a, tombstones included", tnBob, 0, "content IN ['a1-one-edited', 'a1-two', 'a2-one']"),
		tnRead("where: a forged scope grant across orgs sees nothing of org b", tnForged, 0, "content = 'b1-one'"),
		tnRead("where: the digit-keyed principal reads its own row", tnNumeric, 1),
		tnRead("where: alice never sees the digit-keyed org", tnAlice, 0, "content = 'n-one'"),
		tnRead("where: the legacy principal reads its own row", tnLegacy, 1),
		tnRead("where: the legacy principal sees nothing of org a", tnLegacy, 0, "content IN ['a1-one-edited', 'a2-one']"),
		{Name: "where: an empty scope set selects nothing",
			Query: "SELECT content FROM tn_mem " + emptyScopes.Where, Params: emptyScopes.Params, WantRows: 0},
		{Name: "where: fewer bound scopes than the text has is refused",
			Query: "SELECT content FROM tn_mem " + short.Where, Params: short.Params, WantErr: true},
		{Name: "where with ORDER BY version: the feed shape stays scoped",
			Query:  "SELECT content, version FROM tn_mem " + storage.RenderTenancy(tnAlice, nil, "version > $since").WhereAny + " ORDER BY version ASC LIMIT 10",
			Params: storage.RenderTenancy(tnAlice, map[string]interface{}{"since": 0}).Params, WantRows: 2},
		{Name: "every write drew a distinct version",
			Query: "SELECT VALUE version FROM tn_mem GROUP BY version", WantRows: 6},
	}
}

// describeTenancy prints the rendered clauses once, so a report can quote the
// exact SurrealQL the cases executed.
func describeTenancy() {
	r := storage.RenderTenancy(tnAlice, nil, "content = $content")
	fmt.Printf("     where:         %s\n", r.Where)
	fmt.Printf("     whereAny:      %s\n", r.WhereAny)
	fmt.Printf("     contentFields: %s\n", truncate(r.ContentFields, 200))
	fmt.Printf("     updateSet:     %s\n", truncate(r.UpdateSet, 200))
	fmt.Printf("     invalidateSet: %s\n", r.InvalidateSet)
	fmt.Printf("     params:        %v\n", r.Params)
}
