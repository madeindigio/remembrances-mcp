package migrations

import (
	"context"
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
// LIMIT 1 probe per memory table plus one INFO FOR TABLE per hash-unique table,
// and it writes nothing. The probe does not scan: on the embedded engine it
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
	}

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

	// An index this run drops is rebuilt on every way out, so a failure in
	// the backfill or the dedup can never leave a constraint removed that
	// was in place when the repair started. With valid_to in the key the
	// build cannot be refused by live duplicates; if it fails anyway the
	// missing constraint is named at ERROR.
	dropped := map[string]bool{}
	rebuilt := map[string]bool{}
	defer func() {
		for _, table := range HashUniqueTables {
			if !dropped[table] || rebuilt[table] {
				continue
			}
			if rerr := rebuildHashIndex(ctx, exec, table); rerr != nil {
				stmt, _ := hashIndexStatement(table)
				slog.Error("v13 repair could not restore a UNIQUE constraint it removed; content duplicates are not prevented until the next start rebuilds it",
					"table", table, "index", hashIndexName(table), "definition", stmt, "error", rerr)
				continue
			}
			report.IndexesRebuilt = append(report.IndexesRebuilt, hashIndexName(table))
		}
	}()

	if len(strandedTables) > 0 {
		for _, table := range strandedTables {
			n, err := countPending(ctx, exec, table)
			if err != nil {
				return report, fmt.Errorf("failed to count the rows without org_id on %s: %w", table, err)
			}
			report.StrandedRows[table] = n
		}

		userIDs, err := collectStrandedUserIDs(ctx, exec)
		if err != nil {
			return report, fmt.Errorf("failed to collect the legacy user ids of the stranded rows: %w", err)
		}
		created, err := ensureLegacyPrincipals(ctx, exec, userIDs)
		report.PrincipalsCreated = created
		if err != nil {
			return report, err
		}

		// A stranded row may carry the same content as a live row written
		// after the upgrade (the memory looked lost, so it was stored again).
		// With the UNIQUE index in place, attributing it would collide and
		// abort the batch, so the index is dropped first and rebuilt after the
		// dedup pass, which is the order v13 itself uses.
		for _, table := range HashUniqueTables {
			if report.StrandedRows[table] == 0 || missingIndex[table] {
				continue
			}
			if _, err := exec.Query(ctx, fmt.Sprintf(
				"REMOVE INDEX IF EXISTS %s ON %s;", hashIndexName(table), table), nil); err != nil {
				return report, fmt.Errorf("failed to drop %s before the repair: %w", hashIndexName(table), err)
			}
			dropped[table] = true
			missingIndex[table] = true
		}

		for _, table := range strandedTables {
			if err := backfillTable(ctx, exec, table, userIDs, batch, sequenceVersionExpr); err != nil {
				return report, fmt.Errorf("failed to repair %s: %w", table, err)
			}
		}
		if err := verifyNoStrandedRows(ctx, exec); err != nil {
			return report, err
		}
	}

	for _, table := range HashUniqueTables {
		if !missingIndex[table] {
			continue
		}
		if isDedupTable(table) {
			clusters, err := dedupTable(ctx, exec, table, sequenceVersionExpr)
			if err != nil {
				return report, fmt.Errorf("failed to deduplicate %s: %w", table, err)
			}
			report.DuplicateClusters[table] = clusters
		}
		if err := rebuildHashIndex(ctx, exec, table); err != nil {
			return report, err
		}
		rebuilt[table] = true
		report.IndexesRebuilt = append(report.IndexesRebuilt, hashIndexName(table))
	}
	return report, nil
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
func collectStrandedUserIDs(ctx context.Context, exec Executor) ([]string, error) {
	seen := map[string]struct{}{}
	for _, table := range userIDTables {
		rows, err := exec.Query(ctx, fmt.Sprintf(
			"SELECT user_id FROM %s WHERE org_id = NONE AND user_id != NONE AND user_id != '' GROUP BY user_id;", table), nil)
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return nil, err
		}
		for _, row := range rows {
			if v, ok := row["user_id"].(string); ok && v != "" {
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
	exists              bool
	org, owner, subject string
}

func readLegacyRecord(ctx context.Context, exec Executor, id string) (legacyRecord, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT <string> (org ?? '') AS org, <string> (owner_user ?? '') AS owner, subject FROM %s;", id), nil)
	if err != nil {
		return legacyRecord{}, fmt.Errorf("failed to read %s: %w", id, err)
	}
	if len(rows) == 0 {
		return legacyRecord{}, nil
	}
	rec := legacyRecord{exists: true}
	rec.org, _ = rows[0]["org"].(string)
	rec.owner, _ = rows[0]["owner"].(string)
	rec.subject, _ = rows[0]["subject"].(string)
	return rec, nil
}

// ensureLegacyPrincipals creates the legacy org, the unassigned scope and the
// per-user principal and personal scope for the given labels, but only the
// records that do not exist yet. Unlike the migration it never overwrites an
// existing record: by now an operator may have suspended the legacy org or
// deactivated a legacy user, and a repair must not undo that.
//
// An existing record is reused only if it is what v13 would have written: in
// the legacy org, and for a user the same subject, for a personal scope the
// same owner. Anything else means the id was taken by something the repair
// does not understand, and attributing rows to it could hand them to the
// wrong principal, so the repair refuses and leaves those rows alone.
func ensureLegacyPrincipals(ctx context.Context, exec Executor, userIDs []string) (int, error) {
	if collisions := PreflightSlugCollisions(userIDs); len(collisions) > 0 {
		var msg []string
		for _, c := range collisions {
			msg = append(msg, fmt.Sprintf("%q <- %s", c.Slug, strings.Join(c.UserIDs, ", ")))
		}
		return 0, fmt.Errorf("v13 repair refuses to run: legacy user_id values collide on their derived slug: %s",
			strings.Join(msg, "; "))
	}

	created := 0
	ensure := func(id, set string, params map[string]interface{}, check func(legacyRecord) error) error {
		rec, err := readLegacyRecord(ctx, exec, id)
		if err != nil {
			return err
		}
		if rec.exists {
			if check != nil {
				if err := check(rec); err != nil {
					return fmt.Errorf("v13 repair refuses to reuse %s: %w", id, err)
				}
			}
			return nil
		}
		if _, err := exec.Query(ctx, fmt.Sprintf("UPSERT %s SET %s;", id, set), params); err != nil {
			return fmt.Errorf("failed to create %s: %w", id, err)
		}
		created++
		return nil
	}
	inLegacyOrg := func(rec legacyRecord) error {
		if rec.org != LegacyOrgID {
			return fmt.Errorf("it belongs to org %q, not %s", rec.org, LegacyOrgID)
		}
		return nil
	}

	if err := ensure(LegacyOrgID, "name = 'legacy', status = 'active'", nil, nil); err != nil {
		return created, err
	}
	if err := ensure(LegacyUnassignedScopeID,
		fmt.Sprintf("org = %s, kind = 'org', label = 'legacy/unassigned'", LegacyOrgID), nil, inLegacyOrg); err != nil {
		return created, err
	}

	for _, uid := range userIDs {
		slug := Slug(uid)
		userRec := legacyUserPrefix + slug
		params := map[string]interface{}{"uid": uid}

		if err := ensure(userRec, fmt.Sprintf(
			"org = %s, subject = $uid, display_name = $uid, active = true, is_org_admin = false", LegacyOrgID),
			params, func(rec legacyRecord) error {
				if err := inLegacyOrg(rec); err != nil {
					return err
				}
				if rec.subject != uid {
					return fmt.Errorf("legacy user_id %q slugs to %q, which already belongs to subject %q", uid, slug, rec.subject)
				}
				return nil
			}); err != nil {
			return created, err
		}
		if err := ensure(legacyScopePrefix+slug, fmt.Sprintf(
			"org = %s, kind = 'personal', owner_user = %s, label = 'legacy/personal/' + $uid", LegacyOrgID, userRec),
			params, func(rec legacyRecord) error {
				if err := inLegacyOrg(rec); err != nil {
					return err
				}
				if rec.owner != userRec {
					return fmt.Errorf("it is owned by %q, not %s", rec.owner, userRec)
				}
				return nil
			}); err != nil {
			return created, err
		}
	}
	return created, nil
}
