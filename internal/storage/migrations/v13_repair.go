package migrations

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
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
	// FactIndexRecut is set when the run re-cut the fact index.
	FactIndexRecut bool
	// Busy is set when another process holds the repair lock, so this one
	// skipped the work. It is not a failure.
	Busy bool
	// SupersededDocuments counts the knowledge base rows invalidated because
	// the same file_path had been saved again while they were hidden.
	SupersededDocuments int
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
	if r.Busy {
		// Another process holds the lock; this run repaired nothing.
		return false
	}
	clusters := 0
	for _, n := range r.DuplicateClusters {
		clusters += n
	}
	return len(r.StrandedRows) > 0 || len(r.IndexesRebuilt) > 0 || r.SupersededFacts > 0 ||
		r.SupersededDocuments > 0 || clusters > 0
}

// RepairV13 heals a datastore that went through the defective v13 data phase
// shipped in v2.4.0. That code applied at most one batch per pass (and none at
// all on the remote engine, where counts decode as uint64), leaving legacy rows
// with org_id, scope and version at NONE, which every tenancy filter hides. On
// the embedded engine the UNIQUE content hash indexes may also be missing.
//
// The operator runs it with `remembrances-mcp repair-v13`; startup only runs
// the read-only PlanV13Repair and reports. It is not a migration: it
// converges the data to what v13 should have produced. Its
// progress lives on schema_version:repair_v13 (the cutoff, the recovery mark
// and the pending steps), so a start that dies after recovering rows is
// finished by the next one, which resumes the stale-fact and dedup passes
// even when no stranded row is left.
//
// On a healthy store it reads the state record, probes each memory table
// with a LIMIT 1 query and reads the indexes of the two hash-unique tables,
// and writes nothing. The probe is an index scan: EXPLAIN on 3.2 shows an
// IndexScan of idx_<prefix>_valid (org_id, scope, valid_to) with access
// [NONE] and limit 1, on embedded and remote alike.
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

	// Read the state without creating it: nothing is written until there is
	// real work and the lease is held. Before the first repair has recorded
	// a cutoff, now stands in for it; the record created under the lease a
	// moment later carries the same bound to within the run.
	state, _, err := readRepairState(ctx, exec)
	if err != nil {
		return report, err
	}
	if state.cutoff == "" {
		state.cutoff = time.Now().UTC().Format(time.RFC3339Nano)
	}
	report.Cutoff = state.cutoff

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

	factNames, err := tableIndexNames(ctx, exec, "kv_memories")
	if err != nil && !isMissingTableError(err) {
		return report, fmt.Errorf("failed to read the indexes of kv_memories: %w", err)
	}
	factWork := err == nil && (!factNames[FactIndex] || factNames[LegacyFactIndex])

	// One process repairs at a time. The lease is taken only when there is
	// something to write, so a healthy store never writes it. It is
	// refreshed before every step and, through the context heartbeat, inside
	// the batch, dedup and keep-newest loops, so no write happens without
	// it. A process that cannot take it, or loses it, stops and reports
	// Busy: the owner is doing the work.
	lock := newRepairLock(exec)
	defer lock.release(ctx)
	ctx = withHeartbeat(ctx, lock.heartbeat)
	defer func() {
		if errors.Is(err, errLeaseLost) {
			report.Busy = true
			err = nil
		}
	}()

	if len(strandedTables) > 0 {
		if err := recoverStranded(ctx, exec, lock, &state, strandedTables, batch, report); err != nil || report.Busy {
			return report, err
		}
	}

	anyMissing := false
	for _, table := range HashUniqueTables {
		anyMissing = anyMissing || missingIndex[table]
	}
	if !state.markPending() && !state.dedupPending && !anyMissing && !factWork {
		return report, nil
	}
	if err := lock.step(ctx, &state, report); err != nil || report.Busy {
		return report, err
	}
	if factWork {
		fr, err := RepairFactIndex(ctx, exec)
		if err != nil {
			return report, err
		}
		report.FactIndexRecut = fr.Defined || fr.LegacyRemoved
		if err := lock.step(ctx, nil, report); err != nil || report.Busy {
			return report, err
		}
	}

	// Pending steps, from this run's recovery or from an earlier start that
	// stopped after recovering.
	if state.supersedePending {
		n, err := supersedeRecoveredFacts(ctx, exec, state.mark)
		report.SupersededFacts = n
		if err != nil {
			return report, err
		}
		state.supersedePending = false
		if err := saveRepairState(ctx, exec, state); err != nil {
			return report, err
		}
	}
	if state.kbPending {
		if err := lock.step(ctx, nil, report); err != nil || report.Busy {
			return report, err
		}
		n, err := keepNewestRecovered(ctx, exec, documentIdentity, state.mark)
		report.SupersededDocuments = n
		if err != nil {
			return report, err
		}
		state.kbPending = false
		if err := saveRepairState(ctx, exec, state); err != nil {
			return report, err
		}
	}
	for _, table := range HashUniqueTables {
		// Vectors are deduplicated after a recovery or when the index was
		// missing. Follow-up, deliberately not done: live duplicate clusters
		// that predate any recovery, on a store whose hash index is present,
		// are left alone. No recovery means no new duplicates, and the index
		// cannot refuse live duplicates anyway (see the v14 note).
		dedupDue := isDedupTable(table) && (missingIndex[table] || state.dedupPending)
		if dedupDue || missingIndex[table] {
			if err := lock.step(ctx, nil, report); err != nil || report.Busy {
				return report, err
			}
		}
		if dedupDue {
			clusters, err := dedupTable(ctx, exec, table, sequenceVersionExpr)
			if err != nil {
				return report, fmt.Errorf("failed to deduplicate %s: %w", table, err)
			}
			report.DuplicateClusters[table] = clusters
		}
		if missingIndex[table] {
			if err := rebuildHashIndex(ctx, exec, table); err != nil {
				return report, err
			}
			report.IndexesRebuilt = append(report.IndexesRebuilt, hashIndexName(table))
		}
	}
	if state.dedupPending {
		state.dedupPending = false
		if err := saveRepairState(ctx, exec, state); err != nil {
			return report, err
		}
	}
	return report, nil
}

// recoverStranded attributes the stranded rows a repair may touch. Every
// decision is taken on the counts left after the cutoff and the quarantine,
// so a store whose only rows without org_id are quarantined or newer than the
// cutoff gets no principal, no sequence value and no state write, and says so
// once per process.
func recoverStranded(ctx context.Context, exec Executor, lock *repairLock, state *repairState, strandedTables []string,
	batch int, report *V13RepairReport) error {
	swept := sweepFilter{cutoff: state.cutoff}

	for _, table := range strandedTables {
		n, err := countWhere(ctx, exec, table, fmt.Sprintf(
			"org_id = NONE AND %s >= <datetime> $__cutoff", createdColumn(table)),
			map[string]interface{}{"__cutoff": state.cutoff})
		if err != nil && !isMissingTableError(err) {
			return fmt.Errorf("failed to count the rows without org_id after the cutoff on %s: %w", table, err)
		}
		if n > 0 {
			report.LeftAfterCutoff[table] = n
		}
	}
	// LeftAfterCutoff is unreachable in practice (from v13 on the engine
	// refuses an org-less write); the count is kept for the dry run only.

	userIDs, err := collectStrandedUserIDs(ctx, exec, swept)
	if err != nil {
		return fmt.Errorf("failed to collect the legacy user ids of the stranded rows: %w", err)
	}
	// Read-only first: who would be quarantined.
	_, quarantine, _, err := ensureLegacyPrincipals(ctx, exec, userIDs, false)
	if err != nil {
		return err
	}
	filter := sweepFilter{quarantine: sortedKeys(quarantine), cutoff: state.cutoff}
	total, err := countSweepable(ctx, exec, strandedTables, filter, report)
	if err != nil {
		return err
	}
	if err := reportQuarantine(ctx, exec, quarantine, swept, report); err != nil {
		return err
	}
	if total == 0 {
		return nil
	}

	// There is work. Take the lock first, and re-read the state under it: a
	// process that held it before may have recorded a mark and pending steps
	// that this one must keep, not overwrite. Then recount, since that
	// process may have recovered some of the rows already, so the summary
	// reports what this run does.
	if err := lock.step(ctx, state, report); err != nil || report.Busy {
		return err
	}
	filter.cutoff = state.cutoff
	report.StrandedRows = map[string]int{}
	if total, err = countSweepable(ctx, exec, strandedTables, filter, report); err != nil {
		return err
	}
	if total == 0 {
		return nil
	}

	// Create the principals. A label can still be quarantined here if its id
	// appeared since the read-only pass.
	var attributable []string
	for _, uid := range userIDs {
		if _, q := quarantine[uid]; !q {
			attributable = append(attributable, uid)
		}
	}
	attributable, late, created, err := ensureLegacyPrincipals(ctx, exec, attributable, true)
	report.PrincipalsCreated = created
	if err != nil {
		return err
	}
	if len(late) > 0 {
		for uid, reason := range late {
			quarantine[uid] = reason
		}
		filter = sweepFilter{quarantine: sortedKeys(quarantine), cutoff: state.cutoff}
		if err := reportQuarantine(ctx, exec, late, swept, report); err != nil {
			return err
		}
	}

	// Record what this recovery will owe before writing any row, so a start
	// that dies halfway is finished by the next one. A mark that is still
	// pending from an earlier start is kept: it is lower, and covers both.
	if !state.markPending() {
		mark, err := nextVersion(ctx, exec)
		if err != nil {
			return err
		}
		state.mark = mark
	}
	state.supersedePending = state.supersedePending || report.StrandedRows["kv_memories"] > 0
	state.kbPending = state.kbPending || report.StrandedRows["knowledge_base"] > 0
	state.dedupPending = state.dedupPending || report.StrandedRows["vector_memories"] > 0
	if err := saveRepairState(ctx, exec, *state); err != nil {
		return err
	}

	slog.Warn("v13 repair is recovering rows the v2.4.0 backfill left without org_id",
		"rows", total, "rows_per_table", report.StrandedRows, "created_before", state.cutoff)

	// The hash index stays in place while the rows are recovered. On 3.2 a
	// NONE field exempts a row from UNIQUE: a stranded row has org_id NONE,
	// and a recovered row is live, so valid_to NONE, so neither can collide
	// with a live row that shares its hash.
	for _, table := range strandedTables {
		if err := lock.step(ctx, nil, report); err != nil || report.Busy {
			return err
		}
		if err := backfillTable(ctx, exec, table, attributable, batch, sequenceVersionExpr, filter); err != nil {
			return fmt.Errorf("failed to repair %s: %w", table, err)
		}
	}
	return verifyNoStrandedRows(ctx, exec, filter)
}

// countSweepable counts, per table, the rows the repair may attribute.
func countSweepable(ctx context.Context, exec Executor, tables []string, f sweepFilter, report *V13RepairReport) (int, error) {
	total := 0
	for _, table := range tables {
		n, err := countWhere(ctx, exec, table, "org_id = NONE"+f.where(table), f.params(nil))
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return 0, fmt.Errorf("failed to count the rows without org_id on %s: %w", table, err)
		}
		if n > 0 {
			report.StrandedRows[table] = n
			total += n
		}
	}
	return total, nil
}

// reportQuarantine counts the quarantined labels' rows and warns once per
// process. The log carries counts only: a label is a person's legacy
// user_id, and only the operator's repair-v13 plan on stdout may name it.
func reportQuarantine(ctx context.Context, exec Executor, quarantine map[string]string, f sweepFilter, report *V13RepairReport) error {
	rows := 0
	for _, uid := range sortedKeys(quarantine) {
		n, err := countQuarantined(ctx, exec, uid, f)
		if err != nil {
			return err
		}
		report.Quarantined[uid] = n
		rows += n
	}
	if len(quarantine) > 0 {
		warnOnce("quarantine", "v13 repair left the rows of some legacy labels untouched; run remembrances-mcp repair-v13 --dry-run to see them",
			"reason", "label-quarantined", "labels", len(quarantine), "rows", rows)
	}
	return nil
}

var warned sync.Map

// warnOnce logs a warning the first time its key is seen in this process, so
// a condition every start finds again is not repeated on every start.
func warnOnce(key, msg string, args ...any) {
	if _, seen := warned.LoadOrStore(key, true); seen {
		return
	}
	slog.Warn(msg, args...)
}

// repairLockTTL bounds how long a repair that died keeps the others out. A
// live owner checks it on every batch pass, cluster and chunk, and refreshes
// it before every step and at least every repairHeartbeatEvery, well inside
// the TTL.
const repairLockTTL = "10m"

// repairHeartbeatEvery is how often the loops refresh the lease. A variable
// so a test can make every batch refresh.
var repairHeartbeatEvery = time.Minute

// errLeaseLost reports that another process took the lease mid-run.
var errLeaseLost = errors.New("the v13 repair lease was taken by another process")

type heartbeatKey struct{}

// withHeartbeat attaches the lease refresh to ctx, for the loops that do the
// writes. Outside a repair (the migration) there is none and beat is a no-op.
func withHeartbeat(ctx context.Context, fn func(context.Context) error) context.Context {
	return context.WithValue(ctx, heartbeatKey{}, fn)
}

// beat refreshes the lease if one is attached and due.
func beat(ctx context.Context) error {
	if fn, ok := ctx.Value(heartbeatKey{}).(func(context.Context) error); ok {
		return fn(ctx)
	}
	return nil
}

// repairLock is a lease on RepairStateRecord taken by compare-and-set: the
// UPDATE only matches when the lock is free, expired or already ours, and the
// read after it decides who won. A write conflict between two takers is
// retried by the storage layer, and the retry then finds the lock taken.
type repairLock struct {
	exec      Executor
	owner     string
	held      bool
	refreshed time.Time
}

// heartbeat refreshes a held lease when it is due. Losing it is errLeaseLost,
// which RepairV13 reports as Busy.
func (l *repairLock) heartbeat(ctx context.Context) error {
	if !l.held {
		return nil
	}
	// Every call checks the lease (one SELECT); a refresh is due once a
	// minute, well inside the TTL.
	owner, _, _, err := l.read(ctx)
	if err != nil {
		return err
	}
	if owner == l.owner && time.Since(l.refreshed) < repairHeartbeatEvery {
		return nil
	}
	won := false
	if owner == l.owner {
		if won, err = l.take(ctx); err != nil {
			return err
		}
	}
	if !won {
		l.held = false
		slog.Info("another process took the v13 repair lock mid-run; this one stops")
		return errLeaseLost
	}
	return nil
}

func newRepairLock(exec Executor) *repairLock {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return &repairLock{exec: exec, owner: "repair-" + hex.EncodeToString(b)}
}

// step takes or refreshes the lock before a step. When it cannot, it sets
// report.Busy and logs at Info. When state is given and the lock was just
// taken, the state is re-read under the lock.
func (l *repairLock) step(ctx context.Context, state *repairState, report *V13RepairReport) error {
	wasHeld := l.held
	won, err := l.take(ctx)
	if err != nil {
		return err
	}
	if !won {
		l.held = false
		report.Busy = true
		slog.Info("another process holds the v13 repair lock; this one skips the repair", "lost_mid_run", wasHeld)
		return nil
	}
	l.held = true
	if state != nil && !wasHeld {
		fresh, _, err := readRepairState(ctx, l.exec)
		if err != nil {
			return err
		}
		*state = fresh
	}
	return nil
}

func (l *repairLock) take(ctx context.Context) (bool, error) {
	// Read first: a lease another live owner holds means Busy, and a Busy
	// process writes nothing at all, not even the state fields.
	owner, live, exists, err := l.read(ctx)
	if err != nil {
		return false, err
	}
	if owner != "" && owner != l.owner && live {
		return false, nil
	}
	if err := ensureRepairStateFields(ctx, l.exec); err != nil {
		return false, err
	}
	params := map[string]interface{}{"owner": l.owner}
	if !exists {
		// No repair has run: creating the record is taking the lease. A
		// concurrent creator makes this CREATE fail, and the CAS below then
		// finds the lease taken.
		_, err := l.exec.Query(ctx, fmt.Sprintf(
			"CREATE %s SET version = 13, cutoff = time::now(), lock_owner = $owner, lock_until = time::now() + %s;",
			RepairStateRecord, repairLockTTL), params)
		if err == nil {
			l.refreshed = time.Now()
			return true, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return false, fmt.Errorf("failed to record the v13 repair state: %w", err)
		}
	}
	if _, err := l.exec.Query(ctx, fmt.Sprintf(`
UPDATE %s SET lock_owner = $owner, lock_until = time::now() + %s
WHERE lock_owner = NONE OR lock_owner = $owner OR lock_until = NONE OR lock_until < time::now();`,
		RepairStateRecord, repairLockTTL), params); err != nil {
		return false, fmt.Errorf("failed to take the v13 repair lock: %w", err)
	}
	owner, _, _, err = l.read(ctx)
	if err != nil {
		// The UPDATE may have given us the lock; do not leave it to the TTL.
		l.releaseOwned(ctx)
		return false, err
	}
	if owner != l.owner {
		return false, nil
	}
	l.refreshed = time.Now()
	// A record from a build that kept the cutoff in applied_at.
	if _, err := l.exec.Query(ctx, fmt.Sprintf(
		"UPDATE %s SET cutoff = applied_at ?? time::now() WHERE cutoff = NONE;", RepairStateRecord), nil); err != nil {
		return true, fmt.Errorf("failed to record the v13 repair cutoff: %w", err)
	}
	return true, nil
}

// read returns the lease holder, whether its lease is still live, and
// whether the state record exists.
func (l *repairLock) read(ctx context.Context) (owner string, live, exists bool, err error) {
	rows, err := l.exec.Query(ctx, fmt.Sprintf(
		"SELECT <string> (lock_owner ?? '') AS owner, (lock_until ?? d'1970-01-01T00:00:00Z') > time::now() AS live FROM %s;",
		RepairStateRecord), nil)
	if err != nil {
		return "", false, false, fmt.Errorf("failed to read the v13 repair lock: %w", err)
	}
	if len(rows) == 0 {
		return "", false, false, nil
	}
	owner, _ = rows[0]["owner"].(string)
	live, _ = rows[0]["live"].(bool)
	return owner, live, true, nil
}

// ensureRepairStateFields defines the state fields schema_version lacks, and
// only those, so a store that has them gets no DDL.
func ensureRepairStateFields(ctx context.Context, exec Executor) error {
	rows, err := exec.Query(ctx,
		"RETURN [{ names: object::keys((INFO FOR TABLE schema_version).fields) }];", nil)
	if err != nil {
		return fmt.Errorf("failed to read the schema_version fields: %w", err)
	}
	have := map[string]bool{}
	for _, row := range rows {
		names, _ := row["names"].([]interface{})
		for _, n := range names {
			have[fmt.Sprint(n)] = true
		}
	}
	for _, stmt := range repairStateFields {
		name := strings.Fields(stmt)[5] // DEFINE FIELD IF NOT EXISTS <name> ON ...
		if have[name] {
			continue
		}
		if _, err := exec.Query(ctx, stmt, nil); err != nil {
			return fmt.Errorf("failed to define the v13 repair state: %w", err)
		}
	}
	return nil
}

// release frees the lock if this process holds it. It runs on every exit
// path, with a context that outlives a cancelled caller and a short bound.
func (l *repairLock) release(ctx context.Context) {
	if !l.held {
		return
	}
	l.releaseOwned(ctx)
	l.held = false
}

// releaseOwned clears the lock if this owner holds it, whatever l.held says.
func (l *repairLock) releaseOwned(ctx context.Context) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := l.exec.Query(rctx, fmt.Sprintf(
		"UPDATE %s SET lock_owner = NONE, lock_until = NONE WHERE lock_owner = $owner;", RepairStateRecord),
		map[string]interface{}{"owner": l.owner}); err != nil {
		slog.Warn("could not release the v13 repair lock; it expires on its own", "ttl", repairLockTTL)
	}
}

// RepairStateRecord holds the v13 repair's progress.
const RepairStateRecord = "schema_version:repair_v13"

// RepairCutoffRecord is the old name of RepairStateRecord.
const RepairCutoffRecord = RepairStateRecord

// repairState is the v13 repair's progress, kept on RepairStateRecord.
//
//   - cutoff: the time before which a row without org_id predates the repair.
//     schema_version does not record when v13 itself ran (applied_at moves on
//     every write to the record), so the first repair records its own time.
//     No current write path can store a memory row without org_id, so every
//     row the v2.4.0 defect left was created before that.
//   - mark: every version a recovery allocates is above it, which is how the
//     recovered rows are told apart from the rest afterwards.
//   - supersedePending, dedupPending: the steps a recovery still owes.
type repairState struct {
	cutoff           string
	mark             int
	supersedePending bool
	kbPending        bool
	dedupPending     bool
}

// markPending reports whether a pass that needs the mark is still owed.
func (st repairState) markPending() bool { return st.supersedePending || st.kbPending }

var repairStateFields = []string{
	"DEFINE FIELD IF NOT EXISTS cutoff ON schema_version TYPE option<datetime>;",
	"DEFINE FIELD IF NOT EXISTS recovery_mark ON schema_version TYPE option<int>;",
	"DEFINE FIELD IF NOT EXISTS supersede_pending ON schema_version TYPE option<bool>;",
	"DEFINE FIELD IF NOT EXISTS dedup_pending ON schema_version TYPE option<bool>;",
	"DEFINE FIELD IF NOT EXISTS kb_pending ON schema_version TYPE option<bool>;",
	"DEFINE FIELD IF NOT EXISTS lock_owner ON schema_version TYPE option<string>;",
	"DEFINE FIELD IF NOT EXISTS lock_until ON schema_version TYPE option<datetime>;",
}

// readRepairState reads the repair state without creating it. exists is
// false when no repair has run yet.
func readRepairState(ctx context.Context, exec Executor) (st repairState, exists bool, err error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> (cutoff ?? '') AS cutoff, <string> applied_at AS at, recovery_mark ?? 0 AS mark,
	supersede_pending ?? false AS supersede, kb_pending ?? false AS kb, dedup_pending ?? false AS dedup
FROM %s;`, RepairStateRecord), nil)
	if err != nil {
		return repairState{}, false, fmt.Errorf("failed to read the v13 repair state: %w", err)
	}
	if len(rows) == 0 {
		return repairState{}, false, nil
	}
	st.cutoff, _ = rows[0]["cutoff"].(string)
	if st.mark, err = toInt(rows[0]["mark"]); err != nil {
		return repairState{}, true, fmt.Errorf("failed to decode the v13 repair mark: %w", err)
	}
	st.supersedePending, _ = rows[0]["supersede"].(bool)
	st.kbPending, _ = rows[0]["kb"].(bool)
	st.dedupPending, _ = rows[0]["dedup"].(bool)
	return st, true, nil
}

// saveRepairState records the mark and the pending steps.
func saveRepairState(ctx context.Context, exec Executor, st repairState) error {
	if _, err := exec.Query(ctx, fmt.Sprintf(
		"UPDATE %s SET recovery_mark = $mark, supersede_pending = $supersede, kb_pending = $kb, dedup_pending = $dedup;", RepairStateRecord),
		map[string]interface{}{"mark": st.mark, "supersede": st.supersedePending, "kb": st.kbPending, "dedup": st.dedupPending}); err != nil {
		return fmt.Errorf("failed to record the v13 repair progress: %w", err)
	}
	return nil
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

// identitySpec names what makes two live rows of a table the same memory.
type identitySpec struct {
	table    string
	keyField string
	withUser bool
}

// factIdentity is (org_id, scope, key, user_id): a fact re-saved in another
// scope, or by another label, is another fact by design.
var factIdentity = identitySpec{table: "kv_memories", keyField: "key", withUser: true}

// documentIdentity is (org_id, scope, file_path). Chunks carry their own
// file_path (<path>#chunk<n>), so each chunk is its own identity.
var documentIdentity = identitySpec{table: "knowledge_base", keyField: "file_path"}

// supersedeRecoveredFacts is keepNewestRecovered for facts.
func supersedeRecoveredFacts(ctx context.Context, exec Executor, mark int) (int, error) {
	return keepNewestRecovered(ctx, exec, factIdentity, mark)
}

// keepNewestRecovered leaves one live row per identity wherever the recovery
// touched one. A memory hidden by v2.4.0 may have been saved again while it
// was hidden, and two recovered rows may share an identity; either way
// several rows are live, and a read that orders by version would return
// whichever got the highest version rather than the newest memory.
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
func keepNewestRecovered(ctx context.Context, exec Executor, spec identitySpec, mark int) (int, error) {
	uidExpr := "''"
	if spec.withUser {
		uidExpr = "<string> (user_id ?? '')"
	}
	recovered, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> (org_id ?? '') AS org, <string> (scope ?? '') AS scope, %s AS raw, <string> (%s ?? '') AS key, %s AS uid
FROM %s WHERE valid_to = NONE AND source.origin = 'legacy' AND version > $__mark;`,
		spec.keyField, spec.keyField, uidExpr, spec.table), map[string]interface{}{"__mark": mark})
	if err != nil {
		if isMissingTableError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to read the recovered rows of %s: %w", spec.table, err)
	}
	identity := func(r map[string]interface{}) string {
		return fmt.Sprint(r["org"], "\x00", r["scope"], "\x00", r["key"], "\x00", r["uid"])
	}

	// A row without a key (or path) has no identity: it is never grouped
	// with another, so two such rows are never treated as one memory. The
	// raw value goes into the IN list, so the lookup stays an index scan;
	// the cast one, with NONE read as '', builds the identity.
	touched := map[string]bool{}
	var keys []interface{}
	seenKey := map[string]bool{}
	for _, r := range recovered {
		k, _ := r["key"].(string)
		if k == "" {
			continue
		}
		touched[identity(r)] = true
		if !seenKey[k] {
			seenKey[k] = true
			keys = append(keys, r["raw"])
		}
	}

	superseded := 0
	const chunk = 1000
	for start := 0; start < len(keys); start += chunk {
		end := start + chunk
		if end > len(keys) {
			end = len(keys)
		}
		live, err := exec.Query(ctx, fmt.Sprintf(`
SELECT <string> id AS id, <string> (org_id ?? '') AS org, <string> (scope ?? '') AS scope, <string> (%s ?? '') AS key,
	%s AS uid, updated_at
FROM %s WHERE %s IN $__keys AND valid_to = NONE
ORDER BY updated_at DESC, id DESC;`, spec.keyField, uidExpr, spec.table, spec.keyField),
			map[string]interface{}{"__keys": keys[start:end]})
		if err != nil {
			return superseded, fmt.Errorf("failed to read the live rows of %s that share a recovered key: %w", spec.table, err)
		}
		if err := beat(ctx); err != nil {
			return superseded, err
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
				return superseded, fmt.Errorf("failed to supersede a duplicate live row of %s: %w", spec.table, err)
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
	exists                            bool
	org, owner, subject, name, status string
}

func readLegacyRecord(ctx context.Context, exec Executor, id string) (legacyRecord, error) {
	rows, err := exec.Query(ctx, fmt.Sprintf(
		"SELECT <string> (org ?? '') AS org, <string> (owner_user ?? '') AS owner, subject, name, status FROM %s;", id), nil)
	if err != nil {
		if isMissingTableError(err) {
			// A dry run before the v13 DDL: no principal table, no record.
			return legacyRecord{}, nil
		}
		return legacyRecord{}, fmt.Errorf("failed to read %s: %w", id, err)
	}
	var rec legacyRecord
	if len(rows) > 0 {
		rec.exists = true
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
//
// With create false it only reads: it classifies the labels the same way and
// writes nothing, which is how the repair decides whether there is any work
// before it creates a principal.
func ensureLegacyPrincipals(ctx context.Context, exec Executor, userIDs []string, create bool) (
	attributable []string, quarantine map[string]string, created int, err error) {
	quarantine = map[string]string{}
	for _, c := range PreflightSlugCollisions(userIDs) {
		for _, uid := range c.UserIDs {
			quarantine[uid] = fmt.Sprintf("its slug %q collides with %s", c.Slug, strings.Join(c.UserIDs, ", "))
		}
	}

	ensure := func(id, set string, params map[string]interface{}, check func(legacyRecord) error) error {
		if create {
			_, err := exec.Query(ctx, fmt.Sprintf("CREATE %s SET %s;", id, set), params)
			if err == nil {
				created++
				return nil
			}
			if !strings.Contains(strings.ToLower(err.Error()), "already exists") {
				return fmt.Errorf("failed to create %s: %w", id, err)
			}
		}
		rec, err := readLegacyRecord(ctx, exec, id)
		if err != nil {
			return err
		}
		if !rec.exists {
			return nil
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
			// The core does not gate reads on org status, so this changes
			// nothing about who can see the recovered rows; it is reported
			// so an operator who suspended the org knows rows were added.
			slog.Warn("v13 repair reuses the legacy org although its name or status differs from v13's; the core does not gate reads on org status, so recovered rows are visible as they were before v2.4.0 hid them",
				"reason", "legacy-org-changed")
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
