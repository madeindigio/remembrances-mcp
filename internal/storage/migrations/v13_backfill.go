package migrations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Executor is the minimum a caller must provide to run the data half of v13.
// Both storage paths satisfy it: the remote client and the embedded FFI wrapper
// both expose "run this SurrealQL and give me the rows back", which is why v13
// can be one dialect executed identically by both.
type Executor interface {
	Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error)
}

// LegacyOrgID, LegacyUnassignedScopeID and the legacy principal id prefixes are
// the fixed record ids the backfill derives. They are deterministic so a dry run
// and the real run produce the same mapping, and an operator can read the
// mapping before committing to it.
const (
	LegacyOrgID             = "org:legacy"
	LegacyUnassignedScopeID = "mem_scope:legacy_unassigned"
	legacyUserPrefix        = "app_user:legacy_"
	legacyScopePrefix       = "mem_scope:legacy_personal_"
)

// defaultBatchSize bounds each backfill transaction. An unbounded
// UPDATE ... WHERE org_id = NONE over a multi-million row table is a conflict
// magnet on the 3.0 executor.
const defaultBatchSize = 5000

// V13Options configures the data half of v13.
type V13Options struct {
	// DryRun reports what would happen and writes nothing.
	DryRun bool
	// BatchSize bounds each UPDATE pass. Zero means defaultBatchSize.
	BatchSize int
}

// V13Report is what a dry run prints and what a real run returns for logging.
type V13Report struct {
	// LegacyUsers maps each distinct legacy user_id to its derived slug.
	LegacyUsers map[string]string
	// RowsPerTable counts the rows each table pass would touch.
	RowsPerTable map[string]int
	// DuplicateClusters counts the (scope, content_hash) groups that would be
	// deduplicated, per table.
	DuplicateClusters map[string]int
	// Quarantined names, with the reason, the legacy user_id labels whose
	// rows are left untouched.
	Quarantined map[string]string
}

// userIDTables are the tables that carry the legacy caller-supplied user_id
// label. Rows there are treated as personal to that label, which is the
// conservative reading: the label was the only ownership signal there was.
var userIDTables = []string{"kv_memories", "vector_memories", "events"}

// contentExpr maps a table to the SurrealQL expression the backfill hashes into
// content_hash. Tables absent from the map keep content_hash at NONE.
//
// The kv_memories hash covers the value only, not the key, so two facts with
// different keys and the same value share a hash. That is why kv_memories is
// excluded from DedupTables. Making the kv hash key-aware is a schema change
// that is being revisited after v1.
var contentExpr = map[string]string{
	"kv_memories":     "<string> value",
	"vector_memories": "content",
	"knowledge_base":  "content",
	"events":          "content",
	"code_chunks":     "content",
}

// validFromExpr maps a table to the column the row's validity starts at. The
// edge tables record their creation time as `timestamp`, everything else as
// `created_at`.
func validFromExpr(table string) string {
	switch table {
	case "wrote", "mentioned_in", "related_to":
		return "timestamp ?? time::now()"
	default:
		return "created_at ?? time::now()"
	}
}

// ContentHash is the Go side of the content_hash column. It must agree exactly
// with the SurrealQL the backfill runs, `crypto::sha256(string::trim(...))`:
// a drift here means the unique dedup index silently stops deduplicating.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

// ContentHashSurrealExpr renders the SurrealQL expression that must produce the
// same value as ContentHash for the given column expression. Exported so a test
// can assert the two sides agree rather than trusting a comment.
func ContentHashSurrealExpr(columnExpr string) string {
	return fmt.Sprintf("crypto::sha256(string::trim(%s))", columnExpr)
}

// Slug derives the deterministic id fragment for a legacy user_id. Only
// lowercase ASCII letters, digits and underscore survive; every other rune
// becomes an underscore. Two distinct user_id values may therefore slug to the
// same fragment, which PreflightSlugCollisions refuses before anything is
// written.
func Slug(userID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(userID)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" {
		s = "unknown"
	}
	return s
}

// SlugCollision names two legacy user_id values that map to the same slug.
type SlugCollision struct {
	Slug    string
	UserIDs []string
}

// PreflightSlugCollisions groups the given legacy user ids by slug and returns
// every group with more than one distinct id. Merging two people's memory is the
// one outcome the migration and the repair must never produce, so every label
// in a returned group is quarantined: its rows are left untouched.
func PreflightSlugCollisions(userIDs []string) []SlugCollision {
	bySlug := map[string]map[string]struct{}{}
	for _, id := range userIDs {
		s := Slug(id)
		if bySlug[s] == nil {
			bySlug[s] = map[string]struct{}{}
		}
		bySlug[s][id] = struct{}{}
	}

	var out []SlugCollision
	for s, ids := range bySlug {
		if len(ids) < 2 {
			continue
		}
		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		sort.Strings(list)
		out = append(out, SlugCollision{Slug: s, UserIDs: list})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// ApplyV13Data runs phases 3 and 4 of v13: the principal backfill, the per-table
// column backfill in bounded batches, the dedup pass and the tightening of the
// columns that become required. It is idempotent: principal records are
// created at derived ids with a CREATE that never overwrites (the same
// ensureLegacyPrincipals the startup repair uses), and every table pass is
// guarded by WHERE org_id = NONE, so re-running after a failure converges
// rather than duplicating.
func ApplyV13Data(ctx context.Context, exec Executor, opts V13Options) (*V13Report, error) {
	batch := opts.BatchSize
	if batch <= 0 {
		batch = defaultBatchSize
	}

	report := &V13Report{
		LegacyUsers:       map[string]string{},
		RowsPerTable:      map[string]int{},
		DuplicateClusters: map[string]int{},
	}

	// Phase 3a: discover the legacy principals and classify them the way the
	// startup repair does. A label whose slug collides with another, or whose
	// principal or scope id is already taken by a record v13 did not write,
	// is quarantined: its rows are left untouched (no principal, no scope, not
	// even the org-wide fallback, which would expose them), and every other
	// label is migrated. Merging two people's memory is never an outcome.
	userIDs, err := collectLegacyUserIDs(ctx, exec)
	if err != nil {
		return nil, fmt.Errorf("failed to collect legacy user ids: %w", err)
	}
	attributable, quarantine, _, err := ensureLegacyPrincipals(ctx, exec, userIDs, false)
	if err != nil {
		return nil, err
	}
	report.Quarantined = quarantine
	for _, id := range attributable {
		report.LegacyUsers[id] = Slug(id)
	}

	// Row counts, for the dry-run report and for the progress log.
	for _, table := range MemoryTables {
		n, err := countPending(ctx, exec, table)
		if err != nil {
			return nil, fmt.Errorf("failed to count pending rows on %s: %w", table, err)
		}
		report.RowsPerTable[table] = n
	}

	if opts.DryRun {
		slog.Info("Migration v13 dry run", "legacy_users", len(report.LegacyUsers),
			"quarantined", len(report.Quarantined), "tables", len(report.RowsPerTable))
		return report, nil
	}

	// Phase 3b: the principal rows, each a CREATE that never overwrites. A
	// label can still be quarantined here if its id appeared since 3a.
	attributable, late, _, err := ensureLegacyPrincipals(ctx, exec, attributable, true)
	if err != nil {
		return nil, err
	}
	for uid, reason := range late {
		quarantine[uid] = reason
		delete(report.LegacyUsers, uid)
	}
	filter := sweepFilter{quarantine: sortedKeys(quarantine)}
	if len(filter.quarantine) > 0 {
		// Counts only: a label is a person's legacy user_id.
		slog.Warn("migration v13 left the rows of some legacy labels untouched; run remembrances-mcp repair-v13 --dry-run to see them",
			"reason", "label-quarantined", "labels", len(filter.quarantine))
	}

	// Phase 3c: the per-table passes. A table whose rows are all attributed
	// already is skipped outright, so a re-run over a converged datastore issues
	// no UPDATE at all rather than a no-op pass per table.
	for _, table := range MemoryTables {
		if report.RowsPerTable[table] == 0 {
			continue
		}
		if err := backfillTable(ctx, exec, table, attributable, batch, v13VersionExpr, filter); err != nil {
			return nil, fmt.Errorf("failed to backfill %s: %w", table, err)
		}
	}

	// Post-condition: a row still lacking an org_id after the passes is
	// invisible to every tenancy filter. Refusing here, before the version
	// bumps, turns a silent loss of visibility into a failed migration that a
	// re-run finishes. Quarantined rows are the deliberate exception.
	if err := verifyNoStrandedRows(ctx, exec, filter); err != nil {
		return nil, err
	}

	// Phase 4: dedup, then tighten.
	for _, table := range DedupTables {
		clusters, err := dedupTable(ctx, exec, table, v13VersionExpr)
		if err != nil {
			return nil, fmt.Errorf("failed to deduplicate %s: %w", table, err)
		}
		report.DuplicateClusters[table] = clusters
	}
	if err := tightenColumns(ctx, exec); err != nil {
		return nil, err
	}

	return report, nil
}

// collectLegacyUserIDs returns every distinct non-empty legacy user_id across
// the tables that carry one.
func collectLegacyUserIDs(ctx context.Context, exec Executor) ([]string, error) {
	seen := map[string]struct{}{}
	for _, table := range userIDTables {
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT user_id FROM %s WHERE user_id != NONE AND user_id != '' GROUP BY user_id;", table), nil)
		if err != nil {
			// A datastore that has never held this table is not an error: 3.x
			// reports "the table does not exist" and there is nothing to map.
			if isMissingTableError(err) {
				continue
			}
			return nil, err
		}
		for _, row := range rows {
			v, ok, err := legacyLabel(row, table)
			if err != nil {
				return nil, err
			}
			if ok {
				seen[v] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// legacyLabel reads the user_id label of a grouped row. A JSON null is no
// label, the same as NONE or ”. Any other non-string value is an error: the
// row would otherwise fall through to the unassigned pass and its owner's
// memories would be made org-visible.
func legacyLabel(row map[string]interface{}, table string) (string, bool, error) {
	v, present := row["user_id"]
	if !present || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf(
			"a legacy user_id label on %s is a %T, not a string; refusing to attribute it rather than make its rows org-visible", table, v)
	}
	return s, s != "", nil
}

// isMissingTableError reports whether the error is 3.x complaining about a table
// that was never defined. In 2.x this case returned an empty result set.
//
// It matches the engine's exact message, "The table 'x' does not exist", and
// nothing looser: a missing sequence ("The sequence 'x' does not exist") or
// any other "not found" must surface, because treating it as an absent table
// skips that table's pass and lets the post-condition pass over rows that
// were never attributed.
func isMissingTableError(err error) bool {
	if err == nil {
		return false
	}
	return missingTableRe.MatchString(err.Error())
}

var missingTableRe = regexp.MustCompile(`(?i)\bthe table '[^']+' does not exist\b`)

// countPending counts the rows of a table that the backfill has yet to touch.
func countPending(ctx context.Context, exec Executor, table string) (int, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT count() AS n FROM %s WHERE org_id = NONE GROUP ALL;", table), nil)
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return toInt(rows[0]["n"])
}

// toInt decodes a count or a sequence value. The two engine paths decode
// integers differently (the remote client as uint64, the embedded wrapper as
// float64 or json.Number), and a value it cannot read is an error, never 0: a
// silent 0 is how the remote path once skipped every table.
func toInt(v interface{}) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int8:
		return int(n), nil
	case int16:
		return int(n), nil
	case int32:
		return int(n), nil
	case int64:
		return int(n), nil
	case uint:
		return int(n), nil
	case uint8:
		return int(n), nil
	case uint16:
		return int(n), nil
	case uint32:
		return int(n), nil
	case uint64:
		if n > math.MaxInt64 {
			return 0, fmt.Errorf("integer %d overflows int", n)
		}
		return int(n), nil
	case float32:
		return floatToInt(float64(n))
	case float64:
		return floatToInt(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, fmt.Errorf("cannot decode %q as an integer: %w", n.String(), err)
		}
		return int(i), nil
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("cannot decode %q as an integer: %w", n, err)
		}
		return int(i), nil
	default:
		return 0, fmt.Errorf("cannot decode %T (%v) as an integer", v, v)
	}
}

func floatToInt(f float64) (int, error) {
	if f != math.Trunc(f) || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, fmt.Errorf("%v is not an integer", f)
	}
	// float64(math.MaxInt64) rounds up to 2^63, so the bound is exclusive.
	if f >= 1<<63 || f < -(1<<63) {
		return 0, fmt.Errorf("%v overflows int", f)
	}
	return int(f), nil
}

// backfillTable runs the bounded batch passes for one table. Tables that carry a
// legacy user_id are processed per user first, then the rows with no label; the
// rest go straight to the org-wide unassigned scope.
//
// versionExpr is the SurrealQL the row's version is set to: v13VersionExpr
// during the migration, sequenceVersionExpr once the change feed sequence
// exists.
func backfillTable(ctx context.Context, exec Executor, table string, userIDs []string, batch int, versionExpr string, f sweepFilter) error {
	if isUserIDTable(table) {
		for _, uid := range userIDs {
			slug := Slug(uid)
			assignments := scopeAssignments(table, legacyScopePrefix+slug, legacyUserPrefix+slug, "private", versionExpr)
			where := "org_id = NONE AND user_id = $uid" + f.where(table)
			if err := runBatches(ctx, exec, table, where, assignments,
				f.params(map[string]interface{}{"uid": uid}), batch); err != nil {
				return err
			}
		}
	}

	// Rows with no attributable principal. Making them org-visible restores
	// exactly the access the legacy instance already gave: these tables either
	// never had a user filter, or the row never carried a label.
	assignments := scopeAssignments(table, LegacyUnassignedScopeID, "NONE", "org", versionExpr)
	if err := runBatches(ctx, exec, table, "org_id = NONE"+f.where(table), assignments, f.params(nil), batch); err != nil {
		return err
	}
	return nil
}

func isUserIDTable(table string) bool {
	for _, t := range userIDTables {
		if t == table {
			return true
		}
	}
	return false
}

// sweepFilter narrows which rows without org_id a backfill pass may touch.
// The migration uses the zero value, which touches them all; the startup
// repair uses it to leave quarantined labels alone.
type sweepFilter struct {
	// quarantine lists legacy user_id labels whose rows stay untouched.
	quarantine []string
	// cutoff, when set, limits the sweep to rows created before it (or with
	// no creation time), so a row a future defect writes without org_id is
	// reported rather than silently attributed to the legacy org.
	cutoff string
}

// where renders the filter as extra guard terms, each with a leading AND.
func (f sweepFilter) where(table string) string {
	var out string
	if len(f.quarantine) > 0 && isUserIDTable(table) {
		out += " AND !(user_id IN $__quarantine)"
	}
	if f.cutoff != "" {
		col := createdColumn(table)
		out += fmt.Sprintf(" AND (%s = NONE OR %s < <datetime> $__cutoff)", col, col)
	}
	return out
}

// params merges the filter's parameters into p.
func (f sweepFilter) params(p map[string]interface{}) map[string]interface{} {
	if len(f.quarantine) == 0 && f.cutoff == "" {
		return p
	}
	out := map[string]interface{}{}
	if len(f.quarantine) > 0 {
		out["__quarantine"] = f.quarantine
	}
	if f.cutoff != "" {
		out["__cutoff"] = f.cutoff
	}
	for k, v := range p {
		out[k] = v
	}
	return out
}

// createdColumn is the column a table records its creation time in.
func createdColumn(table string) string {
	switch table {
	case "wrote", "mentioned_in", "related_to":
		return "timestamp"
	default:
		return "created_at"
	}
}

// v13VersionExpr is the version the migration gives a backfilled row. The
// change feed sequence does not exist until v14, and the feed orders the rows
// that share it by id.
const v13VersionExpr = "1"

// sequenceVersionExpr allocates a version from the org-wide change feed
// sequence, the same expression the storage write path uses, so a row the
// startup repair recovers on a v14 store appears in the feed after every
// cursor a consumer already holds.
var sequenceVersionExpr = fmt.Sprintf("sequence::nextval('%s')", ChangeFeedSequence)

// scopeAssignments renders the SET clause of a backfill pass.
//
// updated_at keeps the row's own time (its creation time when it never had
// one) rather than the time of the backfill: the dedup pass keeps the newest
// row of a cluster, and a recovered legacy row must not win over a genuinely
// newer one.
func scopeAssignments(table, scopeID, createdBy, visibility, versionExpr string) string {
	parts := []string{
		fmt.Sprintf("org_id = %s", LegacyOrgID),
		fmt.Sprintf("scope = %s", scopeID),
		fmt.Sprintf("created_by = %s", createdBy),
		fmt.Sprintf("visibility = '%s'", visibility),
		fmt.Sprintf("valid_from = %s", validFromExpr(table)),
		fmt.Sprintf("updated_at = updated_at ?? %s", validFromExpr(table)),
		"version = " + versionExpr,
		"source = { origin: 'legacy', instance_id: 'unknown' }",
	}
	if expr, ok := contentExpr[table]; ok {
		parts = append(parts, "content_hash = "+ContentHashSurrealExpr(expr))
	}
	return strings.Join(parts, ", ")
}

// runBatches repeats a bounded UPDATE until no row matches the guard any more.
// Each batch is its own transaction, so a failure halfway leaves a partly
// converged datastore that a re-run finishes.
//
// Progress is measured by counting the guard after each batch, never by the
// rows the batch statement returns: what a multi-statement query hands back is
// not the UPDATE's result on either engine (the embedded wrapper returns the
// first statement's), and trusting it applied exactly one batch per call. A
// batch that leaves the count unchanged is an error rather than a retry, so a
// guard the SET clause cannot satisfy fails loudly instead of looping for ever.
func runBatches(ctx context.Context, exec Executor, table, where, assignments string,
	params map[string]interface{}, batch int) error {
	remaining, err := countWhere(ctx, exec, table, where, params)
	if err != nil {
		if isMissingTableError(err) {
			return nil
		}
		return fmt.Errorf("failed to count the rows matching %q: %w", where, err)
	}

	for pass := 0; remaining > 0; pass++ {
		if err := beat(ctx); err != nil {
			return err
		}
		stmt := fmt.Sprintf(`
BEGIN TRANSACTION;
LET $batch = (SELECT VALUE id FROM %s WHERE %s LIMIT %d);
UPDATE $batch SET %s;
COMMIT TRANSACTION;`, table, where, batch, assignments)

		if _, err := exec.Query(ctx, stmt, params); err != nil {
			return fmt.Errorf("batch %d failed: %w", pass, err)
		}

		after, err := countWhere(ctx, exec, table, where, params)
		if err != nil {
			return fmt.Errorf("failed to count the rows matching %q after batch %d: %w", where, pass, err)
		}
		if after >= remaining {
			return fmt.Errorf("backfill of %s made no progress on guard %q: %d rows still match after batch %d",
				table, where, after, pass)
		}
		slog.Debug("v13 backfill batch applied", "table", table, "rows", remaining-after, "remaining", after, "pass", pass)
		remaining = after
	}
	return nil
}

// countWhere counts the rows of a table matching a guard.
func countWhere(ctx context.Context, exec Executor, table, where string, params map[string]interface{}) (int, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT count() AS n FROM %s WHERE %s GROUP ALL;", table, where), params)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return toInt(rows[0]["n"])
}

// verifyNoStrandedRows fails when any memory table still holds a row without an
// org_id. It uses its own alias so a test double can tell it apart from the
// per-batch progress count.
func verifyNoStrandedRows(ctx context.Context, exec Executor, f sweepFilter) error {
	var stranded []string
	for _, table := range MemoryTables {
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT count() AS stranded FROM %s WHERE org_id = NONE%s GROUP ALL;", table, f.where(table)), f.params(nil))
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return fmt.Errorf("failed to verify the backfill of %s: %w", table, err)
		}
		if len(rows) == 0 {
			continue
		}
		n, err := toInt(rows[0]["stranded"])
		if err != nil {
			return fmt.Errorf("failed to read the post-condition count of %s: %w", table, err)
		}
		if n > 0 {
			stranded = append(stranded, fmt.Sprintf("%s=%d", table, n))
		}
	}
	if len(stranded) > 0 {
		return fmt.Errorf(
			"migration v13 backfill incomplete: rows without org_id remain and would be hidden by every tenancy filter: %s",
			strings.Join(stranded, ", "))
	}
	return nil
}

// DedupTables are the tables whose live rows are deduplicated by content hash.
// kv_memories is deliberately absent although it carries a UNIQUE hash index:
// a fact's identity is its key, and its hash covers the value only, so
// deduplicating it by hash would tombstone one of two distinct facts that
// happen to share a value and GetFact would then report the key as missing.
var DedupTables = []string{"vector_memories"}

// dedupTable invalidates duplicate rows inside one scope rather than deleting
// them, which is the same rule the refinement worker follows: the newest row
// stays live, the older ones get a valid_to and a superseded_by. It returns the
// number of duplicate clusters it resolved.
//
// A tombstone is an invalidation like any other, so it gets updated_at and a
// version from versionExpr the way the storage write path's invalidateSet
// does: during the migration that is v13VersionExpr, on the startup repair the
// change feed sequence, so a feed consumer sees the row go.
func dedupTable(ctx context.Context, exec Executor, table, versionExpr string) (int, error) {
	// A cluster is the same content written by the same principal with the
	// same visibility into one scope of one org. Every cast reads NONE as
	// '': on 3.2 <string> NONE is NONE, not a string, and would be dropped. visibility and created_by
	// are part of the key so a private row can never replace a shared one,
	// nor one creator's row another's.
	rows, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> (org_id ?? '') AS org_id, <string> (scope ?? '') AS scope, content_hash,
	<string> (visibility ?? '') AS visibility, <string> (created_by ?? '') AS created_by, count() AS n FROM %s
WHERE org_id != NONE AND valid_to = NONE AND content_hash != NONE
GROUP BY org_id, scope, content_hash, visibility, created_by;`, table), nil)
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, err
	}

	clusters := 0
	for _, row := range rows {
		n, err := toInt(row["n"])
		if err != nil {
			return clusters, fmt.Errorf("failed to read a duplicate cluster size on %s: %w", table, err)
		}
		if n < 2 {
			continue
		}
		hash, _ := row["content_hash"].(string)
		org, _ := row["org_id"].(string)
		scope, _ := row["scope"].(string)
		visibility, _ := row["visibility"].(string)
		createdBy, _ := row["created_by"].(string)
		if hash == "" || org == "" || scope == "" {
			continue
		}
		clusters++

		// Keep the newest and invalidate the rest. The order is updated_at
		// descending, then the record id descending, so two rows with the same
		// timestamp still resolve the same way on every run. The ids and the
		// scope are cast to strings in SurrealQL: SELECT VALUE comes back
		// empty through the embedded wrapper and the remote client decodes
		// record ids into structs type::record cannot parse back.
		ids, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> id AS id, updated_at FROM %s
WHERE org_id = type::record($org) AND scope = type::record($scope) AND valid_to = NONE
	AND content_hash = $hash AND <string> (visibility ?? '') = $visibility AND <string> (created_by ?? '') = $created_by
ORDER BY updated_at DESC, id DESC;`, table), map[string]interface{}{
			"hash": hash, "org": org, "scope": scope, "visibility": visibility, "created_by": createdBy,
		})
		if err != nil {
			return clusters, err
		}
		if len(ids) < 2 {
			continue
		}
		if err := beat(ctx); err != nil {
			return clusters, err
		}
		keep := fmt.Sprint(idOf(ids[0]))
		for _, r := range ids[1:] {
			victim := fmt.Sprint(idOf(r))
			if _, err := exec.Query(ctx, fmt.Sprintf(`
UPDATE type::record($id) SET valid_to = time::now(), updated_at = time::now(),
	superseded_by = type::record($keep), version = %s;`, versionExpr),
				map[string]interface{}{"id": victim, "keep": keep}); err != nil {
				return clusters, err
			}
		}
	}
	return clusters, nil
}

// idOf pulls a record id out of a row that may be either the bare value or a
// map carrying an "id" key, depending on the execution path.
func idOf(row map[string]interface{}) interface{} {
	if v, ok := row["id"]; ok {
		return v
	}
	if v, ok := row["VALUE"]; ok {
		return v
	}
	for _, v := range row {
		return v
	}
	return ""
}

// tightenColumns makes org_id and scope required now that every row has them,
// and builds the UNIQUE dedup index. A collision surviving the dedup pass aborts
// here, before the version bumps, which is the correct outcome: a silently
// skipped uniqueness constraint would let the same fact be stored twice for ever.
func tightenColumns(ctx context.Context, exec Executor) error {
	// One statement per call: the embedded wrapper reports only the first
	// statement's error, so a failing second statement in a pair would pass
	// unseen there. Each statement goes through the rewriter, which at
	// compatibility level 4 expands a DEFINE FIELD on a populated table into
	// its MIGRATE EXISTING ROWS form, also one statement per call. Every row
	// already holds a value after the backfill, so the fallback that clause
	// carries is never used and only satisfies the engine's static check.
	rw := NewRewriter(ctx, exec)
	run := func(stmt string) error {
		for _, s := range rw.Rewrite(ctx, stmt, 13) {
			if _, err := exec.Query(ctx, s, nil); err != nil {
				return err
			}
		}
		return nil
	}
	for _, table := range MemoryTables {
		// At level 4 the rewriter's MIGRATE EXISTING ROWS fallback for a
		// record<org> column is the legacy org and the unassigned scope, so
		// tightening a table that still holds rows without an org (a
		// quarantined label's, left out on purpose) would silently hand them
		// to every legacy principal. Such a table keeps its optional columns;
		// 3.x never rewrites existing rows and is tightened as before.
		if rw.Level() >= MigrateRowsLevel {
			stranded, err := hasStrandedRow(ctx, exec, table)
			if err != nil && !isMissingTableError(err) {
				return fmt.Errorf("failed to check %s for rows without an org: %w", table, err)
			}
			if stranded {
				slog.Warn("Scope columns left optional: the table holds rows without an org", "table", table)
				continue
			}
		}
		for _, stmt := range []string{
			fmt.Sprintf(`DEFINE FIELD OVERWRITE org_id ON %s TYPE record<org>;`, table),
			fmt.Sprintf(`DEFINE FIELD OVERWRITE scope ON %s TYPE record<mem_scope>;`, table),
		} {
			if err := run(stmt); err != nil {
				if isMissingTableError(err) {
					break
				}
				return fmt.Errorf("failed to tighten the scope columns on %s: %w", table, err)
			}
		}
	}

	// The index is built in its v14 shape, with valid_to in the key. The v13
	// shape (org_id, scope, content_hash) cannot be built over a store that
	// has two rows with the same hash in a scope, and every store the dedup
	// pass touched has them: the invalidated row keeps its hash. On 3.2 a
	// NONE field exempts a row from UNIQUE, so valid_to in the key means one
	// live row per hash and any number of tombstones, which is what v14 then
	// defines anyway.
	for _, table := range HashUniqueTables {
		index, err := hashIndexStatement(table)
		if err != nil {
			return err
		}
		for _, stmt := range []string{
			fmt.Sprintf(`DEFINE FIELD OVERWRITE content_hash ON %s TYPE string;`, table),
			index,
		} {
			if err := run(stmt); err != nil {
				if isMissingTableError(err) {
					break
				}
				return fmt.Errorf("failed to build the content hash index on %s: %w", table, err)
			}
		}
	}
	return nil
}
