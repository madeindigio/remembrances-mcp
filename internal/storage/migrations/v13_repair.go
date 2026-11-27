package migrations

import (
	"context"
	"fmt"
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
// LIMIT 1 probe per memory table plus one INFO FOR TABLE per hash-unique table;
// it writes nothing in that case.
func RepairV13(ctx context.Context, exec Executor, opts V13Options) (*V13RepairReport, error) {
	batch := opts.BatchSize
	if batch <= 0 {
		batch = defaultBatchSize
	}
	report := &V13RepairReport{
		StrandedRows:      map[string]int{},
		DuplicateClusters: map[string]int{},
	}

	// Detection: cheap probes only.
	var strandedTables []string
	for _, table := range MemoryTables {
		has, err := hasStrandedRow(ctx, exec, table)
		if err != nil {
			return nil, fmt.Errorf("failed to probe %s for rows without org_id: %w", table, err)
		}
		if has {
			strandedTables = append(strandedTables, table)
		}
	}
	missingIndex := map[string]bool{}
	for _, table := range HashUniqueTables {
		present, err := hasIndex(ctx, exec, table, hashIndexName(table))
		if err != nil {
			return nil, fmt.Errorf("failed to read the indexes of %s: %w", table, err)
		}
		if !present {
			missingIndex[table] = true
		}
	}
	if len(strandedTables) == 0 && len(missingIndex) == 0 {
		return report, nil
	}

	if len(strandedTables) > 0 {
		for _, table := range strandedTables {
			n, err := countPending(ctx, exec, table)
			if err != nil {
				return nil, fmt.Errorf("failed to count the rows without org_id on %s: %w", table, err)
			}
			report.StrandedRows[table] = n
		}

		userIDs, err := collectStrandedUserIDs(ctx, exec)
		if err != nil {
			return nil, fmt.Errorf("failed to collect the legacy user ids of the stranded rows: %w", err)
		}
		created, err := ensureLegacyPrincipals(ctx, exec, userIDs)
		if err != nil {
			return nil, err
		}
		report.PrincipalsCreated = created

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
				return nil, fmt.Errorf("failed to drop %s before the repair: %w", hashIndexName(table), err)
			}
			missingIndex[table] = true
		}

		for _, table := range strandedTables {
			if err := backfillTable(ctx, exec, table, userIDs, batch, sequenceVersionExpr); err != nil {
				return nil, fmt.Errorf("failed to repair %s: %w", table, err)
			}
		}
		if err := verifyNoStrandedRows(ctx, exec); err != nil {
			return nil, err
		}
	}

	for _, table := range HashUniqueTables {
		if !missingIndex[table] {
			continue
		}
		if isDedupTable(table) {
			clusters, err := dedupTable(ctx, exec, table)
			if err != nil {
				return nil, fmt.Errorf("failed to deduplicate %s: %w", table, err)
			}
			report.DuplicateClusters[table] = clusters
		}
		stmt, err := hashIndexStatement(table)
		if err != nil {
			return nil, err
		}
		if _, err := exec.Query(ctx, stmt, nil); err != nil {
			return nil, fmt.Errorf("failed to rebuild %s: %w", hashIndexName(table), err)
		}
		report.IndexesRebuilt = append(report.IndexesRebuilt, hashIndexName(table))
	}
	return report, nil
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

// ensureLegacyPrincipals creates the legacy org, the unassigned scope and the
// per-user principal and personal scope for the given labels, but only the
// records that do not exist yet. Unlike the migration it never overwrites an
// existing record: by now an operator may have suspended the legacy org or
// deactivated a legacy user, and a repair must not undo that.
//
// The slug collision check compares each label with the subject of the
// principal its slug already names, as well as with the other labels, because
// the user_id values the migration saw are no longer all in one query.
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
	ensure := func(id, set string, params map[string]interface{}) error {
		rows, err := exec.Query(ctx, fmt.Sprintf("SELECT id FROM %s;", id), nil)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", id, err)
		}
		if len(rows) > 0 {
			return nil
		}
		if _, err := exec.Query(ctx, fmt.Sprintf("UPSERT %s SET %s;", id, set), params); err != nil {
			return fmt.Errorf("failed to create %s: %w", id, err)
		}
		created++
		return nil
	}

	if err := ensure(LegacyOrgID, "name = 'legacy', status = 'active'", nil); err != nil {
		return created, err
	}
	if err := ensure(LegacyUnassignedScopeID,
		fmt.Sprintf("org = %s, kind = 'org', label = 'legacy/unassigned'", LegacyOrgID), nil); err != nil {
		return created, err
	}

	for _, uid := range userIDs {
		slug := Slug(uid)
		userRec := legacyUserPrefix + slug

		rows, err := exec.Query(ctx, fmt.Sprintf("SELECT subject FROM %s;", userRec), nil)
		if err != nil {
			return created, fmt.Errorf("failed to read %s: %w", userRec, err)
		}
		if len(rows) > 0 {
			if subject, _ := rows[0]["subject"].(string); subject != uid {
				return created, fmt.Errorf(
					"v13 repair refuses to run: legacy user_id %q slugs to %q, which already belongs to %q",
					uid, slug, subject)
			}
		}

		params := map[string]interface{}{"uid": uid}
		if err := ensure(userRec, fmt.Sprintf(
			"org = %s, subject = $uid, display_name = $uid, active = true, is_org_admin = false", LegacyOrgID),
			params); err != nil {
			return created, err
		}
		if err := ensure(legacyScopePrefix+slug, fmt.Sprintf(
			"org = %s, kind = 'personal', owner_user = %s, label = 'legacy/personal/' + $uid", LegacyOrgID, userRec),
			params); err != nil {
			return created, err
		}
	}
	return created, nil
}
