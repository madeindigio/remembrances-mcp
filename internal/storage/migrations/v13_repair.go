package migrations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

// V13RepairReport says what RepairV13 found and fixed. It carries counts and
// names only, never row content, so it is safe to log as is.
type V13RepairReport struct {
	// StrandedRows counts, per table, the rows found without an org_id.
	StrandedRows map[string]int
	// PrincipalsCreated counts the legacy principal records that were missing.
	PrincipalsCreated int
	// DuplicateClusters counts the (scope, content_hash) groups deduplicated.
	DuplicateClusters map[string]int
	// IndexesRebuilt names the UNIQUE content hash indexes that were built.
	IndexesRebuilt []string
	// MissingIndexes names the UNIQUE content hash indexes found missing
	// before the repair ran.
	MissingIndexes []string
	// Cutoff is the time before which a row without org_id is recovered.
	Cutoff string
	// LeftAfterCutoff counts, per table, the rows without org_id created at
	// or after Cutoff, which the repair leaves alone.
	LeftAfterCutoff map[string]int
	// SupersededFacts counts the recovered facts invalidated because the
	// same key had been saved again while they were hidden.
	SupersededFacts int
	// Quarantined counts, per legacy user_id label, the rows left untouched
	// because the label collides with another or its principal id is taken.
	Quarantined map[string]int
}

// MissingConstraints names, with their definition, the content hash indexes
// that were missing and are still missing. It is what a failed repair has to
// tell the operator.
func (r *V13RepairReport) MissingConstraints(ctx context.Context, exec Executor) []string {
	var out []string
	for _, table := range HashUniqueTables {
		present, err := hasIndex(ctx, exec, table, hashIndexName(table))
		if err == nil && present {
			continue
		}
		stmt, _ := hashIndexStatement(table)
		out = append(out, stmt)
	}
	return out
}

// NeedsRepair reports whether the report records any repair at all.
func (r *V13RepairReport) NeedsRepair() bool {
	return len(r.StrandedRows) > 0 || len(r.IndexesRebuilt) > 0
}

// RepairV13 heals a datastore that went through the defective v13 data phase
// shipped in v2.4.0. That code applied at most one batch per pass (and none at
// all on the remote engine, where counts decode as uint64), leaving legacy rows
// with org_id, scope and version at NONE, which every tenancy filter hides. On
// the embedded engine the UNIQUE content hash indexes may also be missing.
//
// It is meant to run at every startup once the schema is at v13 or later, and
// is not a migration: it converges the data to what v13 should have produced
// and does nothing when there is nothing to fix. The healthy-store cost is one
// point read of the cutoff, one LIMIT 1 probe per memory table and one INFO
// FOR TABLE per hash-unique table, and it writes nothing except the cutoff
// record on the very first start. The probe does not scan: on the embedded engine it
// answers in 0.2 to 0.6 ms over a table of 100 000 attributed rows, against
// about 0.09 ms for a point read, so no "already repaired" marker is kept.
func RepairV13(ctx context.Context, exec Executor, opts V13Options) (report *V13RepairReport, err error) {
	batch := opts.BatchSize
	if batch <= 0 {
		batch = defaultBatchSize
	}
	report = &V13RepairReport{
		StrandedRows:      map[string]int{},
		DuplicateClusters: map[string]int{},
		Quarantined:       map[string]int{},
		LeftAfterCutoff:   map[string]int{},
	}

	// The cutoff is recorded by the first repair whether or not it finds
	// anything, so it marks the first start of a binary that carries the
	// repair, not the first time a stranded row was seen.
	cutoff, err := sweepCutoff(ctx, exec)
	if err != nil {
		return report, err
	}
	report.Cutoff = cutoff

	// Detection: cheap probes only.
	var strandedTables []string
	for _, table := range MemoryTables {
		has, err := hasStrandedRow(ctx, exec, table)
		if err != nil {
			return report, fmt.Errorf("failed to probe %s for rows without org_id: %w", table, err)
		}
		if has {
			strandedTables = append(strandedTables, table)
		}
	}
	missingIndex := map[string]bool{}
	for _, table := range HashUniqueTables {
		present, err := hasIndex(ctx, exec, table, hashIndexName(table))
		if err != nil {
			return report, fmt.Errorf("failed to read the indexes of %s: %w", table, err)
		}
		if !present {
			missingIndex[table] = true
			report.MissingIndexes = append(report.MissingIndexes, hashIndexName(table))
		}
	}
	if len(strandedTables) == 0 && len(missingIndex) == 0 {
		return report, nil
	}

	if len(strandedTables) > 0 {
		swept := sweepFilter{cutoff: cutoff}

		userIDs, err := collectStrandedUserIDs(ctx, exec, swept)
		if err != nil {
			return report, fmt.Errorf("failed to collect the legacy user ids of the stranded rows: %w", err)
		}
		attributable, quarantine, created, err := ensureLegacyPrincipals(ctx, exec, userIDs)
		report.PrincipalsCreated = created
		if err != nil {
			return report, err
		}
		filter := sweepFilter{quarantine: sortedKeys(quarantine), cutoff: cutoff}

		// A quarantined label's rows are left exactly as they are: no
		// principal, no scope, not even the org-wide fallback. Everyone else
		// is repaired.
		for _, uid := range filter.quarantine {
			n, err := countQuarantined(ctx, exec, uid, swept)
			if err != nil {
				return report, err
			}
			report.Quarantined[uid] = n
			slog.Warn("v13 repair left a legacy user's rows untouched",
				"user_id", uid, "rows", n, "reason", quarantine[uid])
		}

		for _, table := range strandedTables {
			n, err := countWhere(ctx, exec, table, "org_id = NONE"+filter.where(table), filter.params(nil))
			if err != nil {
				if !isMissingTableError(err) {
					return report, fmt.Errorf("failed to count the rows without org_id on %s: %w", table, err)
				}
			}
			if n > 0 {
				report.StrandedRows[table] = n
			}
		}

		// The hash index stays in place while the rows are recovered. On 3.2
		// a NONE field exempts a row from UNIQUE: a stranded row has org_id
		// NONE, and a recovered row is live, so valid_to NONE, so neither can
		// collide with a live row that shares its hash.
		total := 0
		for _, n := range report.StrandedRows {
			total += n
		}
		for _, table := range strandedTables {
			n, err := countWhere(ctx, exec, table, fmt.Sprintf(
				"org_id = NONE AND %s >= <datetime> $__cutoff", createdColumn(table)),
				map[string]interface{}{"__cutoff": cutoff})
			if err != nil && !isMissingTableError(err) {
				return report, fmt.Errorf("failed to count the rows without org_id after the cutoff on %s: %w", table, err)
			}
			if n > 0 {
				report.LeftAfterCutoff[table] = n
			}
		}
		slog.Warn("v13 repair is recovering rows the v2.4.0 backfill left without org_id",
			"rows", total, "rows_per_table", report.StrandedRows, "created_before", cutoff)
		if len(report.LeftAfterCutoff) > 0 {
			slog.Warn("rows without org_id created after the v13 repair cutoff were left alone; no write path should produce them",
				"rows_per_table", report.LeftAfterCutoff, "cutoff", cutoff)
		}

		// Every version the recovery allocates is above this mark, which is
		// how the rows it recovered are told apart from the rest afterwards.
		mark, err := nextVersion(ctx, exec)
		if err != nil {
			return report, err
		}
		for _, table := range strandedTables {
			if err := backfillTable(ctx, exec, table, attributable, batch, sequenceVersionExpr, filter); err != nil {
				return report, fmt.Errorf("failed to repair %s: %w", table, err)
			}
		}
		if err := verifyNoStrandedRows(ctx, exec, filter); err != nil {
			return report, err
		}
		if report.StrandedRows["kv_memories"] > 0 {
			n, err := supersedeRecoveredFacts(ctx, exec, mark)
			if err != nil {
				return report, err
			}
			report.SupersededFacts = n
		}
	}

	// Recovered rows may duplicate a live row written after the upgrade (the
	// memory looked lost, so it was stored again), and a missing index may
	// have let duplicates in, so either is a reason to run the dedup pass.
	for _, table := range HashUniqueTables {
		if !missingIndex[table] && report.StrandedRows[table] == 0 {
			continue
		}
		if isDedupTable(table) {
			clusters, err := dedupTable(ctx, exec, table, sequenceVersionExpr)
			if err != nil {
				return report, fmt.Errorf("failed to deduplicate %s: %w", table, err)
			}
			report.DuplicateClusters[table] = clusters
		}
		if !missingIndex[table] {
			continue
		}
		if err := rebuildHashIndex(ctx, exec, table); err != nil {
			return report, err
		}
		report.IndexesRebuilt = append(report.IndexesRebuilt, hashIndexName(table))
	}
	return report, nil
}

// RepairCutoffRecord holds the v13 repair's cutoff in its applied_at, which
// the schema_version table stamps on creation.
const RepairCutoffRecord = "schema_version:repair_v13"

// sweepCutoff returns the time before which a row without org_id predates
// v13. schema_version does not record when v13 itself was applied
// (applied_at moves with every version bump), so the first repair records
// its own time and every later one reuses it. No current write path can
// store a memory row without org_id, so every row the v2.4.0 defect left
// behind was created before that first repair.
func sweepCutoff(ctx context.Context, exec Executor) (string, error) {
	read := func() (string, error) {
		rows, err := exec.Query(ctx, fmt.Sprintf("SELECT <string> applied_at AS at FROM %s;", RepairCutoffRecord), nil)
		if err != nil {
			return "", fmt.Errorf("failed to read the v13 repair cutoff: %w", err)
		}
		if len(rows) == 0 {
			return "", nil
		}
		at, _ := rows[0]["at"].(string)
		return at, nil
	}
	at, err := read()
	if err != nil || at != "" {
		return at, err
	}
	if _, err := exec.Query(ctx, fmt.Sprintf("CREATE %s SET version = 13;", RepairCutoffRecord), nil); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "already exists") {
		return "", fmt.Errorf("failed to record the v13 repair cutoff: %w", err)
	}
	at, err = read()
	if err == nil && at == "" {
		err = fmt.Errorf("the v13 repair cutoff was recorded but reads back empty")
	}
	return at, err
}

// nextVersion allocates one value from the change feed sequence.
func nextVersion(ctx context.Context, exec Executor) (int, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf("RETURN [{ v: %s }];", sequenceVersionExpr), nil)
	if err != nil {
		return 0, fmt.Errorf("failed to read the change feed sequence: %w", err)
	}
	if len(rows) == 0 {
		return 0, fmt.Errorf("the change feed sequence returned nothing")
	}
	v, err := toInt(rows[0]["v"])
	if err != nil {
		return 0, fmt.Errorf("failed to decode the change feed sequence value: %w", err)
	}
	return v, nil
}

// supersedeRecoveredFacts leaves one live row per fact identity (org_id,
// scope, key, user_id) wherever the recovery touched one. A fact hidden by
// v2.4.0 may have been saved again while it was hidden, and two recovered
// rows may share an identity; either way several rows are live, and GetFact,
// which orders by version, would return whichever got the highest version
// rather than the newest fact.
//
// Every live row of an identity that has a recovered row (source.origin
// 'legacy', version above mark), recovered or not, is ranked by updated_at
// DESC, then id DESC. The recovery keeps a row's own updated_at, so a re-save
// outranks the row it replaced. The first is kept; the rest are invalidated
// with superseded_by and a feed version, like any other invalidation.
//
// The join is done here rather than in a SurrealQL FOR loop: on 3.2 a FOR over
// a subquery that returns zero or one row fails, because the result is
// unwrapped to NONE or to the single object.
func supersedeRecoveredFacts(ctx context.Context, exec Executor, mark int) (int, error) {
	recovered, err := exec.Query(ctx, `
SELECT <string> (org_id ?? '') AS org, <string> (scope ?? '') AS scope, key, <string> (user_id ?? '') AS uid
FROM kv_memories WHERE valid_to = NONE AND source.origin = 'legacy' AND version > $__mark;`,
		map[string]interface{}{"__mark": mark})
	if err != nil {
		return 0, fmt.Errorf("failed to read the recovered facts: %w", err)
	}
	identity := func(r map[string]interface{}) string {
		return fmt.Sprint(r["org"], "\x00", r["scope"], "\x00", r["key"], "\x00", r["uid"])
	}

	touched := map[string]bool{}
	var keys []interface{}
	seenKey := map[string]bool{}
	for _, r := range recovered {
		touched[identity(r)] = true
		if k := fmt.Sprint(r["key"]); !seenKey[k] {
			seenKey[k] = true
			keys = append(keys, r["key"])
		}
	}

	superseded := 0
	const chunk = 1000
	for start := 0; start < len(keys); start += chunk {
		end := start + chunk
		if end > len(keys) {
			end = len(keys)
		}
		live, err := exec.Query(ctx, `
SELECT <string> id AS id, <string> (org_id ?? '') AS org, <string> (scope ?? '') AS scope, key,
	<string> (user_id ?? '') AS uid, updated_at
FROM kv_memories WHERE key IN $__keys AND valid_to = NONE
ORDER BY updated_at DESC, id DESC;`, map[string]interface{}{"__keys": keys[start:end]})
		if err != nil {
			return superseded, fmt.Errorf("failed to read the live facts that share a recovered key: %w", err)
		}
		keep := map[string]string{}
		for _, r := range live {
			id := identity(r)
			if !touched[id] {
				continue
			}
			if _, ok := keep[id]; !ok {
				keep[id] = fmt.Sprint(r["id"])
				continue
			}
			if _, err := exec.Query(ctx, fmt.Sprintf(`
UPDATE type::record($id) SET valid_to = time::now(), updated_at = time::now(),
	superseded_by = type::record($keep), version = %s;`, sequenceVersionExpr),
				map[string]interface{}{"id": fmt.Sprint(r["id"]), "keep": keep[id]}); err != nil {
				return superseded, fmt.Errorf("failed to supersede a duplicate live fact: %w", err)
			}
			superseded++
		}
	}
	return superseded, nil
}

// rebuildHashIndex builds a table's content hash index in its current shape.
func rebuildHashIndex(ctx context.Context, exec Executor, table string) error {
	stmt, err := hashIndexStatement(table)
	if err != nil {
		return err
	}
	if _, err := exec.Query(ctx, stmt, nil); err != nil {
		return fmt.Errorf("failed to rebuild %s: %w", hashIndexName(table), err)
	}
	return nil
}

func isDedupTable(table string) bool {
	for _, t := range DedupTables {
		if t == table {
			return true
		}
	}
	return false
}

// hashIndexName is the name of the UNIQUE content hash index on a table.
func hashIndexName(table string) string {
	return fmt.Sprintf("idx_%s_hash", tableIndexPrefix[table])
}

// hashIndexStatement returns the current definition of a table's content hash
// index, read from the v14 DDL so the repair can never drift from the shape
// the migration chain builds.
func hashIndexStatement(table string) (string, error) {
	prefix := fmt.Sprintf("DEFINE INDEX IF NOT EXISTS %s ON %s ", hashIndexName(table), table)
	for _, el := range v14Statements() {
		if strings.HasPrefix(el.Statement, prefix) {
			return el.Statement, nil
		}
	}
	return "", fmt.Errorf("no content hash index definition for %s in the v14 schema", table)
}

// hasStrandedRow reports whether a table holds at least one row without an
// org_id. LIMIT 1 keeps it to a single row read on a healthy table.
func hasStrandedRow(ctx context.Context, exec Executor, table string) (bool, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT id FROM %s WHERE org_id = NONE LIMIT 1;", table), nil)
	if err != nil {
		if isMissingTableError(err) {
			return false, nil
		}
		return false, err
	}
	return len(rows) > 0, nil
}

// hasIndex reports whether a table defines the named index. A table that
// does not exist has nothing to index and so counts as having it.
func hasIndex(ctx context.Context, exec Executor, table, index string) (bool, error) {
	names, err := tableIndexNames(ctx, exec, table)
	if err != nil {
		if isMissingTableError(err) {
			return true, nil
		}
		return false, err
	}
	return names[index], nil
}

// tableIndexNames returns the names of the indexes a table defines. INFO FOR
// TABLE returns an object, which neither engine path decodes as a row set, so
// the names are wrapped into a one-row array.
func tableIndexNames(ctx context.Context, exec Executor, table string) (map[string]bool, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"RETURN [{ names: object::keys((INFO FOR TABLE %s).indexes) }];", table), nil)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, row := range rows {
		names, _ := row["names"].([]interface{})
		for _, n := range names {
			out[fmt.Sprint(n)] = true
		}
	}
	return out, nil
}

// collectStrandedUserIDs returns the distinct legacy user_id labels carried by
// rows that still lack an org_id.
func collectStrandedUserIDs(ctx context.Context, exec Executor, f sweepFilter) ([]string, error) {
	seen := map[string]struct{}{}
	for _, table := range userIDTables {
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT user_id FROM %s WHERE org_id = NONE AND user_id != NONE AND user_id != ''%s GROUP BY user_id;",
			table, f.where(table)), f.params(nil))
		if err != nil {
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

// legacyRecord is what ensureLegacyPrincipals reads of an existing principal
// or scope record.
type legacyRecord struct {
	org, owner, subject, name, status string
}

func readLegacyRecord(ctx context.Context, exec Executor, id string) (legacyRecord, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT <string> (org ?? '') AS org, <string> (owner_user ?? '') AS owner, subject, name, status FROM %s;", id), nil)
	if err != nil {
		return legacyRecord{}, fmt.Errorf("failed to read %s: %w", id, err)
	}
	var rec legacyRecord
	if len(rows) > 0 {
		rec.org, _ = rows[0]["org"].(string)
		rec.owner, _ = rows[0]["owner"].(string)
		rec.subject, _ = rows[0]["subject"].(string)
		rec.name, _ = rows[0]["name"].(string)
		rec.status, _ = rows[0]["status"].(string)
	}
	return rec, nil
}

// errForeignRecord marks a principal or scope id that exists but is not what
// v13 would have written.
type errForeignRecord struct{ msg string }

func (e errForeignRecord) Error() string { return e.msg }

// ensureLegacyPrincipals makes sure the legacy org, the unassigned scope and,
// per label, the legacy user and personal scope exist, and reports which
// labels can be repaired.
//
// Each record is created with a single CREATE, which the engine refuses when
// the id exists, so an existing record is never overwritten: an operator may
// have suspended the legacy org or deactivated a legacy user, and a repair
// must not undo that. An existing record is reused only if it is what v13
// would have written: in the legacy org, and for a user the same subject, for
// a personal scope the owner app_user:legacy_<slug>. org:legacy is reused
// whatever its name and status, with a warning when they are not v13's.
//
// A label whose slug collides with another label, or whose user or scope id
// is taken by something else, is quarantined: it is returned with the reason
// and its rows are left alone, while every other label is repaired. Only a
// foreign unassigned scope, which every unlabelled row would land in, or a
// database error, aborts the repair.
func ensureLegacyPrincipals(ctx context.Context, exec Executor, userIDs []string) (
	attributable []string, quarantine map[string]string, created int, err error) {
	quarantine = map[string]string{}
	for _, c := range PreflightSlugCollisions(userIDs) {
		for _, uid := range c.UserIDs {
			quarantine[uid] = fmt.Sprintf("its slug %q collides with %s", c.Slug, strings.Join(c.UserIDs, ", "))
		}
	}

	ensure := func(id, set string, params map[string]interface{}, check func(legacyRecord) error) error {
		_, err := exec.Query(ctx, fmt.Sprintf("CREATE %s SET %s;", id, set), params)
		if err == nil {
			created++
			return nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return fmt.Errorf("failed to create %s: %w", id, err)
		}
		rec, err := readLegacyRecord(ctx, exec, id)
		if err != nil {
			return err
		}
		if check != nil {
			if cerr := check(rec); cerr != nil {
				return errForeignRecord{fmt.Sprintf("%s exists and is not the legacy record: %v", id, cerr)}
			}
		}
		return nil
	}
	inLegacyOrg := func(rec legacyRecord) error {
		if rec.org != LegacyOrgID {
			return fmt.Errorf("it belongs to org %q, not %s", rec.org, LegacyOrgID)
		}
		return nil
	}

	if err := ensure(LegacyOrgID, "name = 'legacy', status = 'active'", nil, func(rec legacyRecord) error {
		if rec.name != "legacy" || rec.status != "active" {
			slog.Warn("v13 repair reuses org:legacy, which no longer has the name and status v13 gave it",
				"name", rec.name, "status", rec.status)
		}
		return nil
	}); err != nil {
		return nil, quarantine, created, err
	}
	if err := ensure(LegacyUnassignedScopeID,
		fmt.Sprintf("org = %s, kind = 'org', label = 'legacy/unassigned'", LegacyOrgID), nil, inLegacyOrg); err != nil {
		return nil, quarantine, created, fmt.Errorf("v13 repair refuses to run: %w", err)
	}

	for _, uid := range userIDs {
		if _, q := quarantine[uid]; q {
			continue
		}
		slug := Slug(uid)
		userRec := legacyUserPrefix + slug
		params := map[string]interface{}{"uid": uid}

		err := ensure(userRec, fmt.Sprintf(
			"org = %s, subject = $uid, display_name = $uid, active = true, is_org_admin = false", LegacyOrgID),
			params, func(rec legacyRecord) error {
				if err := inLegacyOrg(rec); err != nil {
					return err
				}
				if rec.subject != uid {
					return fmt.Errorf("its subject is %q, not %q", rec.subject, uid)
				}
				return nil
			})
		if err == nil {
			err = ensure(legacyScopePrefix+slug, fmt.Sprintf(
				"org = %s, kind = 'personal', owner_user = %s, label = 'legacy/personal/' + $uid", LegacyOrgID, userRec),
				params, func(rec legacyRecord) error {
					if err := inLegacyOrg(rec); err != nil {
						return err
					}
					if rec.owner != userRec {
						return fmt.Errorf("it is owned by %q, not %s", rec.owner, userRec)
					}
					return nil
				})
		}
		var foreign errForeignRecord
		switch {
		case err == nil:
			attributable = append(attributable, uid)
		case errors.As(err, &foreign):
			quarantine[uid] = foreign.Error()
		default:
			return nil, quarantine, created, err
		}
	}
	return attributable, quarantine, created, nil
}

// countQuarantined counts the rows without org_id a quarantined label holds.
func countQuarantined(ctx context.Context, exec Executor, uid string, f sweepFilter) (int, error) {
	total := 0
	for _, table := range userIDTables {
		n, err := countWhere(ctx, exec, table, "org_id = NONE AND user_id = $uid"+f.where(table),
			f.params(map[string]interface{}{"uid": uid}))
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return 0, fmt.Errorf("failed to count the quarantined rows of %q on %s: %w", uid, table, err)
		}
		total += n
	}
	return total, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
