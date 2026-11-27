package migrations

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// V13RepairPlan is what the v13 repair would do, computed without writing
// anything. Startup computes the cheap part to decide whether to tell the
// operator; `repair-v13 --dry-run` computes it all and prints it. It holds
// counts, labels and table names only, never row content.
type V13RepairPlan struct {
	// Cutoff is the recorded cutoff, or "" when no repair has run yet (the
	// run that records it will use its own start time).
	Cutoff string
	// Rows counts, per table and per target scope, the rows the repair would
	// attribute.
	Rows map[string]map[string]int
	// Quarantined counts the rows of each label the repair would leave
	// untouched; QuarantineReasons says why.
	Quarantined       map[string]int
	QuarantineReasons map[string]string
	// LeftAfterCutoff counts the rows without org_id created after the
	// cutoff, which are never touched.
	LeftAfterCutoff map[string]int
	// PendingSteps names the steps an interrupted repair still owes.
	PendingSteps []string
	// MissingIndexes names the content hash indexes the repair would build.
	MissingIndexes []string

	// Estimates, computed only for a detailed plan.
	Detailed                bool
	WouldSupersedeFacts     int
	WouldSupersedeDocuments int
	WouldDeduplicateVectors int
	// FactIndexDefine and FactIndexRemoveLegacy say what the automatic fact
	// index re-cut would still do.
	FactIndexDefine       bool
	FactIndexRemoveLegacy bool
}

// Total is the number of rows the repair would attribute.
func (p *V13RepairPlan) Total() int {
	n := 0
	for _, byScope := range p.Rows {
		for _, c := range byScope {
			n += c
		}
	}
	return n
}

// Needed reports whether the operator has something to look at: rows the
// repair would recover, rows it would leave quarantined, a pending step or a
// missing index.
func (p *V13RepairPlan) Needed() bool {
	return p.Repairable() || len(p.Quarantined) > 0
}

// Repairable reports whether running the repair would change anything.
// Quarantined rows alone are not: the repair leaves them as they are.
func (p *V13RepairPlan) Repairable() bool {
	return p.Total() > 0 || len(p.PendingSteps) > 0 || len(p.MissingIndexes) > 0 ||
		p.FactIndexDefine || p.FactIndexRemoveLegacy
}

// PlanV13Repair reports what RepairV13 would do and writes nothing. The cheap
// part, which startup runs, is the state read, one LIMIT 1 index probe per
// memory table and the hash index check; only when a probe finds a row does
// it classify labels and count. detailed adds the supersede and dedup
// estimates and the fact index check, which `repair-v13 --dry-run` prints.
func PlanV13Repair(ctx context.Context, exec Executor, detailed bool) (*V13RepairPlan, error) {
	plan := &V13RepairPlan{
		Rows:              map[string]map[string]int{},
		Quarantined:       map[string]int{},
		QuarantineReasons: map[string]string{},
		LeftAfterCutoff:   map[string]int{},
		Detailed:          detailed,
	}
	state, _, err := readRepairState(ctx, exec)
	if err != nil {
		return nil, err
	}
	plan.Cutoff = state.cutoff
	cutoff := state.cutoff
	if cutoff == "" {
		cutoff = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if state.supersedePending {
		plan.PendingSteps = append(plan.PendingSteps, "supersede recovered facts")
	}
	if state.kbPending {
		plan.PendingSteps = append(plan.PendingSteps, "supersede recovered documents")
	}
	if state.dedupPending {
		plan.PendingSteps = append(plan.PendingSteps, "deduplicate vectors")
	}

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
			plan.MissingIndexes = append(plan.MissingIndexes, hashIndexName(table))
		}
	}
	if detailed {
		names, err := tableIndexNames(ctx, exec, "kv_memories")
		if err != nil && !isMissingTableError(err) {
			return nil, fmt.Errorf("failed to read the indexes of kv_memories: %w", err)
		}
		plan.FactIndexDefine = !names[FactIndex]
		plan.FactIndexRemoveLegacy = names[LegacyFactIndex]
	}
	if len(strandedTables) == 0 {
		return plan, nil
	}

	for _, table := range strandedTables {
		n, err := countWhere(ctx, exec, table, fmt.Sprintf(
			"org_id = NONE AND %s >= <datetime> $__cutoff", createdColumn(table)),
			map[string]interface{}{"__cutoff": cutoff})
		if err != nil && !isMissingTableError(err) {
			return nil, fmt.Errorf("failed to count the rows without org_id after the cutoff on %s: %w", table, err)
		}
		if n > 0 {
			plan.LeftAfterCutoff[table] = n
		}
	}

	swept := sweepFilter{cutoff: cutoff}
	userIDs, err := collectStrandedUserIDs(ctx, exec, swept)
	if err != nil {
		return nil, fmt.Errorf("failed to collect the legacy user ids of the stranded rows: %w", err)
	}
	attributable, quarantine, _, err := ensureLegacyPrincipals(ctx, exec, userIDs, false)
	if err != nil {
		return nil, err
	}
	for uid, reason := range quarantine {
		n, err := countQuarantined(ctx, exec, uid, swept)
		if err != nil {
			return nil, err
		}
		plan.Quarantined[uid] = n
		plan.QuarantineReasons[uid] = reason
	}
	filter := sweepFilter{quarantine: sortedKeys(quarantine), cutoff: cutoff}

	for _, table := range strandedTables {
		total, err := countWhere(ctx, exec, table, "org_id = NONE"+filter.where(table), filter.params(nil))
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return nil, fmt.Errorf("failed to count the rows without org_id on %s: %w", table, err)
		}
		if total == 0 {
			continue
		}
		byScope := map[string]int{}
		personal := 0
		if isUserIDTable(table) {
			for _, uid := range attributable {
				n, err := countWhere(ctx, exec, table, "org_id = NONE AND user_id = $uid"+filter.where(table),
					filter.params(map[string]interface{}{"uid": uid}))
				if err != nil {
					return nil, fmt.Errorf("failed to count the rows of %q on %s: %w", uid, table, err)
				}
				if n > 0 {
					byScope[legacyScopePrefix+Slug(uid)] = n
					personal += n
				}
			}
		}
		if rest := total - personal; rest > 0 {
			byScope[LegacyUnassignedScopeID] = rest
		}
		plan.Rows[table] = byScope
	}

	if !detailed {
		return plan, nil
	}
	attributableSet := map[string]bool{}
	for _, uid := range attributable {
		attributableSet[uid] = true
	}
	if plan.WouldSupersedeFacts, err = estimateKeepNewest(ctx, exec, factIdentity, filter, attributableSet); err != nil {
		return nil, err
	}
	if plan.WouldSupersedeDocuments, err = estimateKeepNewest(ctx, exec, documentIdentity, filter, attributableSet); err != nil {
		return nil, err
	}
	if len(plan.Rows["vector_memories"]) > 0 || missingIndex["vector_memories"] || state.dedupPending {
		if plan.WouldDeduplicateVectors, err = estimateVectorDedup(ctx, exec, filter, attributableSet); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// targetScope is the scope the backfill gives a row with this label.
func targetScope(table, uid string, attributable map[string]bool) string {
	if isUserIDTable(table) && attributable[uid] {
		return legacyScopePrefix + Slug(uid)
	}
	return LegacyUnassignedScopeID
}

// estimateKeepNewest counts the rows keepNewestRecovered would invalidate:
// for every identity a stranded row would land in, the stranded and live rows
// of that identity, minus the one kept.
func estimateKeepNewest(ctx context.Context, exec Executor, spec identitySpec, f sweepFilter, attributable map[string]bool) (int, error) {
	uidExpr := "''"
	if spec.withUser {
		uidExpr = "<string> (user_id ?? '')"
	}
	stranded, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT %s AS raw, <string> (%s ?? '') AS key, %s AS uid FROM %s WHERE org_id = NONE%s;",
		spec.keyField, spec.keyField, uidExpr, spec.table, f.where(spec.table)), f.params(nil))
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to read the stranded rows of %s: %w", spec.table, err)
	}
	groups := map[string]int{}
	touched := map[string]bool{}
	var keys []interface{}
	seenKey := map[string]bool{}
	for _, r := range stranded {
		k, _ := r["key"].(string)
		if k == "" {
			continue // no key, no identity: never grouped (as in the repair)
		}
		uid := fmt.Sprint(r["uid"])
		id := fmt.Sprint(LegacyOrgID, "\x00", targetScope(spec.table, uid, attributable), "\x00", k, "\x00", uid)
		groups[id]++
		touched[id] = true
		if !seenKey[k] {
			seenKey[k] = true
			keys = append(keys, r["raw"])
		}
	}
	const chunk = 1000
	for start := 0; start < len(keys); start += chunk {
		end := start + chunk
		if end > len(keys) {
			end = len(keys)
		}
		live, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> (scope ?? '') AS scope, <string> (%s ?? '') AS key, %s AS uid FROM %s
WHERE org_id = %s AND valid_to = NONE AND %s IN $__keys;`,
			spec.keyField, uidExpr, spec.table, LegacyOrgID, spec.keyField),
			map[string]interface{}{"__keys": keys[start:end]})
		if err != nil {
			return 0, fmt.Errorf("failed to read the live rows of %s: %w", spec.table, err)
		}
		for _, r := range live {
			id := fmt.Sprint(LegacyOrgID, "\x00", r["scope"], "\x00", r["key"], "\x00", r["uid"])
			if touched[id] {
				groups[id]++
			}
		}
	}
	n := 0
	for _, c := range groups {
		n += c - 1
	}
	return n, nil
}

// estimateVectorDedup counts the vectors the dedup pass would invalidate
// after the recovery: every live cluster, with the stranded rows added to the
// cluster they would land in.
func estimateVectorDedup(ctx context.Context, exec Executor, f sweepFilter, attributable map[string]bool) (int, error) {
	groups := map[string]int{}
	live, err := exec.Query(ctx, `
SELECT <string> (org_id ?? '') AS org_id, <string> (scope ?? '') AS scope, content_hash,
	<string> (visibility ?? '') AS visibility, <string> (created_by ?? '') AS created_by, count() AS n FROM vector_memories
WHERE org_id != NONE AND valid_to = NONE AND content_hash != NONE
GROUP BY org_id, scope, content_hash, visibility, created_by;`, nil)
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to read the vector clusters: %w", err)
	}
	for _, r := range live {
		n, err := toInt(r["n"])
		if err != nil {
			return 0, err
		}
		groups[fmt.Sprint(r["org_id"], "\x00", r["scope"], "\x00", r["content_hash"], "\x00", r["visibility"], "\x00", r["created_by"])] += n
	}
	stranded, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT %s AS h, <string> (user_id ?? '') AS uid FROM vector_memories WHERE org_id = NONE%s;",
		ContentHashSurrealExpr("content"), f.where("vector_memories")), f.params(nil))
	if err != nil && !isMissingTableError(err) {
		return 0, fmt.Errorf("failed to read the stranded vectors: %w", err)
	}
	for _, r := range stranded {
		uid := fmt.Sprint(r["uid"])
		scope, visibility, createdBy := LegacyUnassignedScopeID, "org", ""
		if attributable[uid] {
			scope, visibility, createdBy = legacyScopePrefix+Slug(uid), "private", legacyUserPrefix+Slug(uid)
		}
		groups[fmt.Sprint(LegacyOrgID, "\x00", scope, "\x00", r["h"], "\x00", visibility, "\x00", createdBy)]++
	}
	n := 0
	for _, c := range groups {
		if c > 1 {
			n += c - 1
		}
	}
	return n, nil
}

// SortedTables returns the plan's tables in a stable order, for printing.
func (p *V13RepairPlan) SortedTables() []string {
	out := make([]string, 0, len(p.Rows))
	for t := range p.Rows {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
