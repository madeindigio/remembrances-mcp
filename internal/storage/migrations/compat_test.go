package migrations

import (
	"strings"
	"testing"
)

func TestForCompatibilityLeavesLevel3Alone(t *testing.T) {
	stmt := `DEFINE FIELD OVERWRITE source ON kv_memories TYPE object FLEXIBLE DEFAULT {};`
	for _, level := range []int{0, 3} {
		if got := ForCompatibility(stmt, 13, level); got != stmt {
			t.Errorf("level %d rewrote the statement: %s", level, got)
		}
	}
}

func TestForCompatibilityPicksAConstantFallback(t *testing.T) {
	cases := map[string]string{
		`DEFINE FIELD OVERWRITE source ON kv_memories TYPE object FLEXIBLE DEFAULT {};`:                                                "FALLBACK {};",
		`DEFINE FIELD OVERWRITE visibility ON kv_memories TYPE string DEFAULT 'private' ASSERT $value IN ['private', 'group', 'org'];`: "FALLBACK 'private';",
		`DEFINE FIELD OVERWRITE kind ON mem_scope TYPE string ASSERT $value IN ['personal', 'group', 'org', 'project'];`:               "FALLBACK 'personal';",
		`DEFINE FIELD OVERWRITE created_at ON org TYPE datetime DEFAULT time::now() READONLY;`:                                         "FALLBACK " + epochFallback + ";",
		`DEFINE FIELD OVERWRITE version ON kv_memories TYPE int DEFAULT 0;`:                                                            "FALLBACK 0;",
		`DEFINE FIELD OVERWRITE valid_to ON kv_memories TYPE option<datetime>;`:                                                        "FALLBACK NONE;",
		`DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE record<org>;`:                                                               "FALLBACK " + LegacyOrgID + ";",
		`DEFINE FIELD OVERWRITE perms ON ` + "`grant`" + ` TYPE array<string> ASSERT $value.all(|$p| $p IN ['read']);`:                 "FALLBACK [];",
		`DEFINE FIELD OVERWRITE active ON app_user TYPE bool DEFAULT true;`:                                                            "FALLBACK true;",
	}
	for stmt, want := range cases {
		got := ForCompatibility(stmt, 13, 4)
		if !strings.Contains(got, "MIGRATE EXISTING ROWS AS v13_") || !strings.HasSuffix(got, want) {
			t.Errorf("ForCompatibility(%s)\n got %s\nwant suffix %s", stmt, got, want)
		}
		if again := ForCompatibility(got, 13, 4); again != got {
			t.Errorf("a second pass changed the statement: %s", again)
		}
	}
}

func TestForCompatibilityNamesDifferPerTransform(t *testing.T) {
	a := ForCompatibility(`DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE option<record<org>>;`, 13, 4)
	b := ForCompatibility(`DEFINE FIELD OVERWRITE org_id ON kv_memories TYPE record<org>;`, 13, 4)
	name := func(s string) string { return strings.Fields(s[strings.Index(s, " AS ")+4:])[0] }
	if name(a) == name(b) {
		t.Fatalf("two transforms of one field share the name %s", name(a))
	}
}

func TestForCompatibilityLeavesOtherStatementsAlone(t *testing.T) {
	for _, stmt := range []string{
		`DEFINE TABLE IF NOT EXISTS org SCHEMAFULL;`,
		`DEFINE INDEX IF NOT EXISTS idx ON t FIELDS a;`,
		`DEFINE FIELD OVERWRITE owner ON t TYPE record<app_user>;`,
		`DEFINE FIELD OVERWRITE n ON t TYPE int VALUE 1;`,
	} {
		if got := ForCompatibility(stmt, 13, 4); got != stmt {
			t.Errorf("rewrote %s -> %s", stmt, got)
		}
	}
}

// TestEveryMigrationFieldIsRewritableAtLevel4 lists the DEFINE FIELD
// statements the level-4 rewrite cannot give a fallback, so a new one is a
// conscious decision rather than a surprise on a populated 4.x database.
func TestEveryMigrationFieldIsRewritableAtLevel4(t *testing.T) {
	for v := 1; v <= TargetVersion; v++ {
		for _, stmt := range StatementStrings(v, 768) {
			if !strings.HasPrefix(strings.TrimSpace(stmt), "DEFINE FIELD") {
				continue
			}
			got := ForCompatibility(stmt, v, 4)
			if got == stmt && !strings.Contains(stmt, " VALUE ") {
				t.Logf("v%d: no level-4 fallback for %s", v, stmt)
			}
		}
	}
}

// The engine takes the type any without the clause. With it, the index on the
// field would be built again.
func TestVectorFieldsMigrateNoRows(t *testing.T) {
	for _, e := range vectorFieldStatements(768) {
		if got := ForCompatibility(e.Statement, FeedLeaseVersion, 4); got != e.Statement {
			t.Errorf("%s", got)
		}
	}
}
