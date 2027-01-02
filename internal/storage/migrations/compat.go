package migrations

import (
	"context"
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
)

// SurrealDB 4 compatibility levels.
//
// Every database on a 4.x engine has a compatibility level. Databases in a
// datastore created by 3.x stay at level 3 and behave as they did; a new 4.x
// datastore starts its databases at level 4. At level 4 a SCHEMAFULL table
// with rows refuses a DEFINE FIELD its rows might not satisfy unless the
// statement says what they become:
//
//	DEFINE FIELD ... MIGRATE EXISTING ROWS AS <name> USING <expr> [FALLBACK <value>]
//
// 3.x cannot parse that clause, so the migrations keep one dialect and the
// runner adds the clause only where the level asks for it. The fallback has to
// be a constant: the engine refuses a transform that reads the clock, the data
// or the session, and refuses to leave FALLBACK out unless the transform
// cannot fail.

// CompatibilityLevelQuery reads the level. INFO FOR DB returns one object, so
// it is wrapped in an array to come back as a row on every client path.
const CompatibilityLevelQuery = "SELECT compatibility FROM [(INFO FOR DB)];"

// CompatibilityLevel returns the database's compatibility level: 0 on 3.x,
// which has none, and 3 or 4 on 4.x. Errors read as 0, the 3.x behaviour, so
// a failed probe never adds a clause 3.x would refuse to parse.
func CompatibilityLevel(ctx context.Context, exec Executor) int {
	rows, err := exec.Query(ctx, CompatibilityLevelQuery, nil)
	if err != nil || len(rows) == 0 {
		return 0
	}
	level, err := toInt(rows[0]["compatibility"])
	if err != nil {
		return 0
	}
	return level
}

// MigrateRowsLevel is the first level that needs MIGRATE EXISTING ROWS.
const MigrateRowsLevel = 4

// epochFallback stands for "this row predates the field". A datetime default
// such as time::now() cannot be the fallback (the transform may not read the
// clock), and a constant keeps the transform identical when a failed
// migration is retried, which the engine requires for a reused name.
const epochFallback = "d'1970-01-01T00:00:00Z'"

var defineFieldRe = regexp.MustCompile(
	`(?is)^\s*DEFINE\s+FIELD\s+(?:OVERWRITE\s+|IF\s+NOT\s+EXISTS\s+)?(\S+)\s+ON\s+(?:TABLE\s+)?(\S+)\s+TYPE\s+(.+?)\s*;?\s*$`)

var assertInRe = regexp.MustCompile(`(?i)ASSERT\s+\$value\s+IN\s+\[\s*('[^']*')`)

// clauseRe finds where the TYPE ends and the next clause starts.
var clauseRe = regexp.MustCompile(`(?i)\s(FLEXIBLE|DEFAULT|READONLY|ASSERT|VALUE|PERMISSIONS|COMMENT|REFERENCE)\b`)

// ForCompatibility returns stmt as a database at the given level needs it.
// Below level 4, and for anything that is not a single DEFINE FIELD, it
// returns stmt unchanged. At level 4 it appends
//
//	MIGRATE EXISTING ROWS AS v<version>_<table>_<field>_<hash> USING $value FALLBACK <constant>
//
// where the constant is the field's literal DEFAULT when it has one, the first
// value of an `ASSERT $value IN [...]` list, NONE for an optional type, or the
// zero value of the type. A field whose type has no constant this can name
// (a record link other than org and mem_scope, a geometry) is returned
// unchanged: it still works on an empty table, and on a populated one the
// engine's refusal names the field, which is better than inventing a value.
func ForCompatibility(stmt string, version, level int) string {
	if level < MigrateRowsLevel {
		return stmt
	}
	if strings.Contains(strings.ToUpper(stmt), "MIGRATE EXISTING ROWS") {
		return stmt
	}
	m := defineFieldRe.FindStringSubmatch(stmt)
	if m == nil {
		return stmt
	}
	field, table, rest := m[1], m[2], m[3]

	typ, clauses := rest, ""
	if loc := clauseRe.FindStringIndex(rest); loc != nil {
		typ, clauses = strings.TrimSpace(rest[:loc[0]]), rest[loc[0]:]
	}
	// Every row satisfies it, and the engine changes it without the clause.
	if strings.EqualFold(typ, "any") {
		return stmt
	}
	// A computed field holds no stored value to migrate.
	if regexp.MustCompile(`(?i)\sVALUE\s`).MatchString(" " + clauses + " ") {
		return stmt
	}

	fallback, ok := fallbackFor(typ, clauses)
	if !ok {
		return stmt
	}
	// The engine records each migration name per table and refuses a reused
	// name with a different transform, so the fallback is part of the name:
	// a later redefinition of the same field (v13 tightening option<T> to T)
	// gets its own name, and a retried migration reuses its own.
	h := fnv.New32a()
	_, _ = h.Write([]byte(fallback))
	name := fmt.Sprintf("v%d_%s_%s_%06x", version, migrationIdent(table), migrationIdent(field), h.Sum32()&0xffffff)
	body := strings.TrimRight(strings.TrimSpace(stmt), ";")
	return fmt.Sprintf("%s MIGRATE EXISTING ROWS AS %s USING $value FALLBACK %s;", body, name, fallback)
}

func fallbackFor(typ, clauses string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(typ))
	if strings.HasPrefix(lower, "option<") || strings.Contains(lower, "| none") || strings.Contains(lower, "|none") {
		return "NONE", true
	}
	if d := literalDefault(clauses); d != "" {
		return d, true
	}
	if a := assertInRe.FindStringSubmatch(clauses); a != nil {
		return a[1], true
	}
	switch {
	case lower == "string":
		return "''", true
	case lower == "int" || lower == "number":
		return "0", true
	case lower == "float":
		return "0.0", true
	case lower == "decimal":
		return "0dec", true
	case lower == "bool":
		return "false", true
	case lower == "object":
		return "{}", true
	case lower == "datetime":
		return epochFallback, true
	case lower == "duration":
		return "0s", true
	case (strings.HasPrefix(lower, "array") || strings.HasPrefix(lower, "set")) && !regexp.MustCompile(`,\s*\d+\s*>$`).MatchString(lower):
		// A sized array (array<float, 768>) has no constant fallback the
		// engine's static check accepts short of N literals.
		return "[]", true
	case lower == "record<org>":
		return LegacyOrgID, true
	case lower == "record<mem_scope>":
		return LegacyUnassignedScopeID, true
	case strings.Contains(lower, "| null") || strings.Contains(lower, "|null"):
		return "NULL", true
	}
	return "", false
}

// literalDefault returns the DEFAULT expression when it is a constant: a
// quoted string, a number, a boolean, NONE or NULL, or an empty object or
// array. Anything that calls a function or reads a parameter is not one.
func literalDefault(clauses string) string {
	re := regexp.MustCompile(`(?i)\bDEFAULT\s+(?:ALWAYS\s+)?('[^']*'|-?\d+(?:\.\d+)?(?:f|dec)?|true|false|NONE|NULL|\{\s*\}|\[\s*\])`)
	m := re.FindStringSubmatch(clauses)
	if m == nil {
		return ""
	}
	return m[1]
}

func migrationIdent(s string) string {
	s = strings.Trim(s, "`⟨⟩")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// SplitStatements splits a DDL batch the migrations build as one string into
// its statements, one per non-empty line ending in a semicolon. It exists for
// ForCompatibility, which works on single statements; it is not a SurrealQL
// parser and is only used on the package's own line-per-statement batches.
func SplitStatements(batch string) []string {
	var out []string
	for _, line := range strings.Split(batch, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// Rewriter applies ForCompatibility for one database, adding the clause only
// on tables that hold rows: an empty table needs none, and the engine checks
// every FALLBACK against the field statically, so leaving the clause out where
// it is not needed keeps a fresh 4.x datastore on exactly the 3.x statements.
type Rewriter struct {
	exec    Executor
	level   int
	hasRows map[string]bool
}

// NewRewriter reads the compatibility level once.
func NewRewriter(ctx context.Context, exec Executor) *Rewriter {
	return &Rewriter{exec: exec, level: CompatibilityLevel(ctx, exec), hasRows: map[string]bool{}}
}

// Level is the compatibility level the rewriter read.
func (r *Rewriter) Level() int { return r.level }

// Rewrite returns the statements this database needs in place of stmt: stmt
// itself, or at level 4 on a populated table the DEFINE FIELD with its
// MIGRATE EXISTING ROWS clause. The engine also refuses to migrate a field an
// index reads ("remove the index, migrate, then define it again"), so those
// indexes are removed first and redefined afterwards from the definitions
// INFO FOR TABLE reports.
func (r *Rewriter) Rewrite(ctx context.Context, stmt string, version int) []string {
	if r == nil || r.level < MigrateRowsLevel {
		return []string{stmt}
	}
	m := defineFieldRe.FindStringSubmatch(stmt)
	if m == nil {
		return []string{stmt}
	}
	field, table := strings.Trim(m[1], "`"), m[2]
	rows, seen := r.hasRows[table]
	if !seen {
		got, err := r.exec.Query(ctx, fmt.Sprintf("SELECT id FROM %s LIMIT 1;", table), nil)
		rows = err == nil && len(got) > 0
		r.hasRows[table] = rows
	}
	if !rows {
		return []string{stmt}
	}
	rewritten := ForCompatibility(stmt, version, r.level)
	if rewritten == stmt {
		return []string{stmt}
	}

	var before, after []string
	for name, def := range r.indexesReading(ctx, table, field) {
		before = append(before, fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON %s;", name, table))
		after = append(after, strings.TrimRight(def, ";")+";")
	}
	// Not wrapped in a transaction: 4.0.1 refuses the index removal and the
	// field migration inside one. If the DEFINE FIELD fails the indexes are
	// gone until the migration is retried, which redefines them: every index
	// the migrations build is DEFINE INDEX IF NOT EXISTS in its own version.
	return append(append(before, rewritten), after...)
}

var indexFieldsRe = regexp.MustCompile(`(?i)\bFIELDS\s+(.+?)(?:\s+(?:UNIQUE|HNSW|FULLTEXT|COUNT|CONCURRENTLY|COMMENT)\b|$)`)

// indexesReading returns name -> definition for the indexes on table whose
// FIELDS list names field.
func (r *Rewriter) indexesReading(ctx context.Context, table, field string) map[string]string {
	out := map[string]string{}
	rows, err := r.exec.Query(ctx, fmt.Sprintf("SELECT indexes FROM [(INFO FOR TABLE %s)];", table), nil)
	if err != nil || len(rows) == 0 {
		return out
	}
	idx, ok := rows[0]["indexes"].(map[string]interface{})
	if !ok {
		return out
	}
	for name, raw := range idx {
		def, ok := raw.(string)
		if !ok {
			continue
		}
		fm := indexFieldsRe.FindStringSubmatch(def)
		if fm == nil {
			continue
		}
		for _, f := range strings.Split(fm[1], ",") {
			if strings.Trim(strings.TrimSpace(f), "`") == field {
				out[name] = def
				break
			}
		}
	}
	return out
}
