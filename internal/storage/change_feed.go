package storage

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// The RM-9 change feed.
//
// Agent's background sync pulls corporate records with a cursor, so the
// storage layer has to be able to answer "what changed since X" in an order a
// client can resume from. Three properties make that possible, and all three
// are enforced below rather than assumed:
//
//   - Order. Every write draws its `version` from the sequence added in v14,
//     and idx_<prefix>_org_version serves the range scan directly. Versions can
//     be equal, because the rows the v13 backfill wrote all carry version 1. So
//     the order is (version, position in changeFeedTables, record id as the
//     engine orders it), and the queries, the merge and the cursor all use
//     that one.
//   - Completeness. Nothing is deleted, only invalidated, so a removal is a
//     row with valid_to set and a fresh version: a tombstone the consumer can
//     mirror. The feed therefore reads with the scope predicate but without
//     the live restriction. And no row is passed while it is not committed:
//     see feedSettleTime for short writes and feed_lease.go for long ones.
//   - Resumability. The cursor is opaque and carries the version, the table and
//     the key of the last row served, so it is stateless and survives a restart
//     of either side.

// ChangeLister is the pull half of the sync contract.
//
// It is deliberately a standalone interface rather than a member of Storage:
// the wrappers in modules/commercial implement FullStorage by listing every
// method, so folding a new method into Storage would break them in a tree this
// change is not allowed to touch. Consumers assert for it:
//
//	if feed, ok := st.(storage.ChangeLister); ok { ... }
//
// Folding it into FullStorage is a follow-up, once MergedStorage and
// SyncedStorage forward it.
type ChangeLister interface {
	// ListChanges returns the changes visible to the context principal after
	// the given cursor, in a total order, together with the cursor to resume
	// from. An empty scope means every scope the principal can read; a
	// non-empty one must be among them.
	//
	// When the last change is very recent it waits up to feedSettleTime, so
	// that no write that is not committed yet is passed. While a long write
	// runs in scope, what comes after it waits. A caller whose deadline is
	// sooner than that wait can get nothing but the error, each time.
	//
	// The cursor advances with every page that has rows. A page can be empty,
	// with the same cursor, while there are changes: a row that is changed
	// again within feedSettleTime, over and over, comes once it rests. A change is always the present state of its
	// row, so to read a part again and apply it by id is harmless.
	ListChanges(ctx context.Context, scope, since string, limit int) ([]Change, string, error)
}

// Change is one entry of the pull feed. A tombstone carries Deleted true and
// no payload; the row itself still exists, invalidated.
type Change struct {
	ID        string                 `json:"id"`
	Kind      string                 `json:"kind"`
	Scope     string                 `json:"scope"`
	Version   int64                  `json:"version"`
	UpdatedAt time.Time              `json:"updatedAt"`
	Deleted   bool                   `json:"deleted"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
	// LocalID is the pushing client's own id for the record, recovered from
	// the row's stamped `source.local_id`. It is carried outside Payload so a
	// tombstone can name the row a consumer has to retire without the feed
	// replaying the content of a deleted record.
	LocalID string `json:"localId,omitempty"`
}

// changeFeedTables maps each table the feed reports to the kind name a
// consumer sees. The code_* family is deliberately absent: a code index is
// derived from a working tree and is rebuilt rather than synchronised, so
// streaming it would be a large amount of traffic no consumer can use.
//
// The position of a table is part of the order of the feed: add new ones at the
// end, or a consumer that is between two rows of equal version can miss some.
var changeFeedTables = []struct {
	Table string
	Kind  string
}{
	{Table: "kv_memories", Kind: "fact"},
	{Table: "vector_memories", Kind: "vector"},
	{Table: "knowledge_base", Kind: "document"},
	{Table: "events", Kind: "event"},
	{Table: "entities", Kind: "entity"},
	{Table: "wrote", Kind: "relationship"},
	{Table: "mentioned_in", Kind: "relationship"},
	{Table: "related_to", Kind: "relationship"},
}

// defaultChangeFeedLimit is the page size used when the caller asks for none.
const defaultChangeFeedLimit = 100

// maxChangeFeedLimit bounds a page. The feed reads a page of every table and
// merges them, so the work per call is limit multiplied by the table count.
const maxChangeFeedLimit = 1000

// payloadOmitted are the columns stripped from a change payload. Embeddings
// are hundreds of floats per row and the consumer re-embeds anyway; the same
// holds for the piece vectors of a long event (v18). The vector_pieces table
// is not in the feed at all: its rows are derived from the memory text.
var payloadOmitted = map[string]struct{}{
	"embedding":        {},
	"piece_embeddings": {},
}

// feedKeyColumn is the column in which a feed query returns feedKeyExpr.
const feedKeyColumn = "__feed_key"

// feedKeyExpr is the key of a row as text with its type, because the keys 1 and
// '1' are different rows. It names a row in a cursor. The order is that of the
// record id itself, which idx_<prefix>_org_version already has, and only the
// engine compares ids: nothing depends on how a driver prints them.
const feedKeyExpr = "string::concat(type::of(record::id(id)), ':', <string>record::id(id))"

// cursor is the decoded form of the opaque string a client passes back: the
// last row served. Without a table it is a position before every row of its
// version.
type cursor struct {
	Version int64
	Table   string
	Key     string
}

// encode renders the cursor as the opaque token the client stores. The format
// is an implementation detail and the client must not parse it, which is why
// it is base64 rather than something inviting to read.
func (c cursor) encode() string {
	raw := fmt.Sprintf("2|%d|%s|%s", c.Version, c.Table, c.Key)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeCursor parses a cursor token. An empty token is the beginning of the
// feed. A malformed token is an error rather than a silent restart: replaying
// the whole feed because a byte was mangled is worse than failing.
//
// Format 1 had the version, a timestamp and the key, but not the table, and the
// pages it was made from were not in one order. Nothing says which rows of its
// version were served, so it resumes at the first of them: some are delivered
// again and none is lost. The next cursor has format 2.
func decodeCursor(token string) (cursor, error) {
	if token == "" {
		return cursor{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return cursor{}, fmt.Errorf("invalid cursor: %w", err)
	}
	parts := strings.SplitN(string(raw), "|", 4)
	if len(parts) != 4 || (parts[0] != "1" && parts[0] != "2") {
		return cursor{}, fmt.Errorf("invalid cursor: unrecognised format")
	}
	version, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return cursor{}, fmt.Errorf("invalid cursor: bad version: %w", err)
	}
	if parts[0] == "1" {
		return cursor{Version: version}, nil
	}
	// The engine refuses such a parameter with an error of its own.
	if !utf8.ValidString(parts[2]) || !utf8.ValidString(parts[3]) {
		return cursor{}, fmt.Errorf("invalid cursor: bad key")
	}
	c := cursor{Version: version, Table: parts[2], Key: parts[3]}
	switch kind, key, ok := strings.Cut(c.Key, ":"); {
	case !ok || key == "":
		return cursor{}, fmt.Errorf("invalid cursor: bad key")
	case kind == "int":
		_, err = strconv.ParseInt(key, 10, 64)
	case kind == "uuid":
		_, err = uuid.Parse(key)
	}
	if err != nil {
		return cursor{}, fmt.Errorf("invalid cursor: bad key: %w", err)
	}
	return c, nil
}

// after returns the condition that a row of the table at position i of
// changeFeedTables comes after the cursor. A table this build does not have
// counts as the first position, so it repeats rows and loses none.
func (c cursor) after(i int) string {
	at := -1
	for j, tbl := range changeFeedTables {
		if tbl.Table == c.Table {
			at = j
		}
	}
	switch {
	case i < at:
		return "version > $__since_version"
	case i == at:
		// The first comparison alone lets the engine start in the index.
		return "version >= $__since_version AND (version > $__since_version OR id > " + c.record() + ")"
	default:
		return "version >= $__since_version"
	}
}

// record returns the record id of the cursor as an expression over
// the parameters of ListChanges.
func (c cursor) record() string {
	kind, _, _ := strings.Cut(c.Key, ":")
	key := "$__since_key"
	switch kind {
	case "string":
	case "int", "uuid":
		key = "<" + kind + ">" + key
	default:
		// An array or an object, which this package never writes. Without the
		// row, NONE repeats the version.
		return "(SELECT VALUE id FROM type::table($__since_table) WHERE " + scopePredicate + " AND version = $__since_version AND " +
			feedKeyExpr + " = string::concat($__since_type, ':', $__since_key) LIMIT 1)[0]"
	}
	return "type::record($__since_table, " + key + ")"
}

// ListChanges implements ChangeLister. It gives ctx's error, and no page, when
// ctx ends before the last change is feedSettleTime old.
func (s *SurrealDBStorage) ListChanges(ctx context.Context, scope, since string, limit int) ([]Change, string, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, "", err
	}

	if limit <= 0 {
		limit = defaultChangeFeedLimit
	}
	if limit > maxChangeFeedLimit {
		limit = maxChangeFeedLimit
	}

	from, err := decodeCursor(since)
	if err != nil {
		return nil, "", err
	}

	// A named scope narrows the feed, it never widens it: a scope the
	// principal cannot read is refused rather than quietly ignored.
	scopes := t.Principal().ReadScopes()
	if scope != "" {
		if !containsString(scopes, scope) {
			return nil, "", fmt.Errorf("%w: scope %s is not readable by this principal", ErrNoPrincipal, scope)
		}
		scopes = []string{scope}
	}

	keyType, key, _ := strings.Cut(from.Key, ":")
	params := t.params(map[string]interface{}{
		"__since_version": from.Version,
		"__since_table":   from.Table,
		"__since_type":    keyType,
		"__since_key":     key,
		"__feed_limit":    limit,
	})
	params[paramScopes] = scopes

	page, now, err := s.readPage(ctx, t, from, params, limit)
	if err != nil {
		return nil, "", err
	}
	if wait := s.unsettled(page, now); wait > 0 {
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(wait):
		}
		top := page[len(page)-1].Version
		if page, _, err = s.readPage(ctx, t, from, params, limit); err != nil {
			return nil, "", err
		}
		// What came after the first read is not settled. A row that got a new
		// version meanwhile is there, and comes with a later page.
		page = page[:sort.Search(len(page), func(i int) bool { return page[i].Version > top })]
	}
	if len(page) == 0 {
		return nil, since, nil
	}
	out := make([]Change, len(page))
	for i, e := range page {
		out[i] = e.Change
	}
	last := page[len(page)-1]
	return out, cursor{Version: last.Version, Table: changeFeedTables[last.table].Table, Key: last.key}.encode(), nil
}

// feedSettleTime is how long after a version is taken ListChanges waits before
// it lets a consumer pass it.
//
// A row takes its version when it is written and is seen when its transaction
// commits, so a higher version of another writer can be seen first. A consumer
// that moved its cursor there never got the lower one. Versions are handed out
// in order, so once this time has passed since a version was taken, every write
// with a lower one has committed or failed, if none takes longer.
//
// With 8 writers on a loaded machine, about 20,000 writes of facts, vectors,
// events and relationships took at most 240 ms from the call to the answer, on
// both engines. A write of many rows or vectors takes much longer there, so it
// has a lease (feed_lease.go), which is a short write itself. A write without
// one that is longer than this all the same can still be passed.
//
// A reader waits only when the last row of its page is newer than this, so
// reading what is old has no delay and writers pay nothing.
const feedSettleTime = 2 * time.Second

// feedEntry is a change with its place in the order of the feed.
type feedEntry struct {
	Change
	table int // in changeFeedTables
	key   string
}

// unsettled returns how long to wait until every version below the last one of
// page is committed or will never be. now is the clock of the store from before
// page was read. The last row took its version at its updated_at or just after:
// every write sets both together.
func (s *SurrealDBStorage) unsettled(page []feedEntry, now time.Time) time.Duration {
	settle := s.feedSettle
	if settle == 0 {
		settle = feedSettleTime
	}
	if len(page) == 0 {
		return 0
	}
	written := page[len(page)-1].UpdatedAt
	if written.IsZero() {
		return settle
	}
	return min(settle, settle-now.Sub(written))
}

// readPage reads the page after from, and the clock of the store before it. It
// ends below the versions of the long writes that run.
func (s *SurrealDBStorage) readPage(ctx context.Context, t *tenancy, from cursor, params map[string]interface{}, limit int) ([]feedEntry, time.Time, error) {
	var all []feedEntry
	var now time.Time
	var floor int64
	for try := 1; ; try++ {
		var expired bool
		var err error
		if all, now, floor, expired, err = s.readFeed(ctx, t, from, params); err != nil {
			return nil, now, err
		}
		// An expired lease holds the feed until it is deleted: see
		// feed_lease.go. If it cannot be, the next poll tries again.
		if !expired || try == feedLeaseTries {
			break
		}
		if err := s.dropExpiredLeases(ctx, params); err != nil {
			slog.Warn("An expired lease still holds the change feed", "error", err)
			break
		}
	}

	// Each table was ordered and bounded on its own, and they are appended in
	// the order of the tables. A stable sort by version keeps both, so this is
	// the order of the feed without comparing a key here.
	sort.SliceStable(all, func(i, j int) bool { return all[i].Version < all[j].Version })
	if len(all) > limit {
		all = all[:limit]
	}
	// What comes after the floor waits until the write commits.
	if floor > 0 {
		all = all[:sort.Search(len(all), func(i int) bool { return all[i].Version >= floor })]
	}
	return all, now, nil
}

// readFeed reads one page of each table, in the order of changeFeedTables, and
// the leases. floor is the lowest version that a lease keeps, or 0, and now is
// the clock of the store before it reads. It is all one statement and so one
// snapshot: with one query for each table, a write
// that commits between two of them was skipped in the first and moved the
// cursor in the second.
//
// Only the leases of the scopes of the feed count. The versions are of the whole
// store, but a write in another scope has no row that this feed could lose, and
// waiting for it would tell the caller that somebody writes there.
func (s *SurrealDBStorage) readFeed(ctx context.Context, t *tenancy, from cursor, params map[string]interface{}) (all []feedEntry, now time.Time, floor int64, expired bool, err error) {
	omit := make([]string, 0, len(payloadOmitted))
	for column := range payloadOmitted {
		omit = append(omit, column)
	}
	sort.Strings(omit)
	read := func(exists func(table string) bool) (*[]QueryResult, error) {
		fields := []string{"now: $__now"}
		if exists(migrations.FeedLeaseTable) {
			fields = append(fields, fmt.Sprintf("leases: (SELECT floor, expires_at < time::now() AS expired FROM %s WHERE %s)", migrations.FeedLeaseTable, feedLeasePredicate))
		}
		for i, tbl := range changeFeedTables {
			if exists(tbl.Table) {
				fields = append(fields, fmt.Sprintf("t%d: (SELECT *, %s AS %s OMIT %s FROM %s %s ORDER BY version ASC, id ASC LIMIT $__feed_limit)",
					i, feedKeyExpr, feedKeyColumn, strings.Join(omit, ", "), tbl.Table, t.whereAny(from.after(i))))
			}
		}
		return s.query(ctx, "{ LET $__now = time::now(); RETURN [{ "+strings.Join(fields, ",\n")+" }]; }", params)
	}
	result, err := read(func(string) bool { return true })
	if isMissingTable(err) {
		var info *[]QueryResult
		if info, err = s.query(ctx, "RETURN [{ tables: (INFO FOR DB).tables }]", nil); err == nil && info != nil && len(*info) > 0 && len((*info)[0].Result) > 0 {
			tables := getMap((*info)[0].Result[0], "tables")
			result, err = read(func(table string) bool { _, ok := tables[table]; return ok })
		}
	}
	if err != nil {
		return nil, now, 0, false, fmt.Errorf("failed to read the change feed: %w", err)
	}
	if result == nil || len(*result) == 0 || len((*result)[0].Result) != 1 {
		return nil, now, 0, false, fmt.Errorf("failed to read the change feed: the store returned no answer")
	}
	answer := (*result)[0].Result[0]
	if now = getTime(answer, "now"); now.IsZero() {
		return nil, now, 0, false, fmt.Errorf("failed to read the change feed: the store returned no time")
	}
	rowsIn := func(field string) []map[string]interface{} {
		list, _ := answer[field].([]interface{})
		rows := make([]map[string]interface{}, 0, len(list))
		for _, item := range list {
			if row, ok := item.(map[string]interface{}); ok {
				rows = append(rows, row)
			}
		}
		return rows
	}
	for _, lease := range rowsIn("leases") {
		version, err := ToInt64(lease["floor"])
		if err != nil {
			return nil, now, 0, false, fmt.Errorf("failed to read a lease of the change feed: %w", err)
		}
		if floor == 0 || version < floor {
			floor = version
		}
		if old, _ := lease["expired"].(bool); old {
			expired = true
		}
	}
	for i, tbl := range changeFeedTables {
		changes, keys, err := changesFromResult(&[]QueryResult{{Status: "OK", Result: rowsIn(fmt.Sprintf("t%d", i))}}, tbl.Kind)
		if err != nil {
			return nil, now, 0, false, fmt.Errorf("failed to decode the change feed of %s: %w", tbl.Table, err)
		}
		for j, change := range changes {
			all = append(all, feedEntry{change, i, keys[j]})
		}
	}
	return all, now, floor, expired, nil
}

// changesFromResult converts one table's rows into feed entries, and returns the
// feedKeyExpr of each one. A row whose
// id, scope or version cannot be decoded is an error: the feed is a sync
// protocol, and an entry with an empty id or a zero version would corrupt the
// client's cursor instead of failing.
func changesFromResult(result *[]QueryResult, kind string) ([]Change, []string, error) {
	if result == nil || len(*result) == 0 {
		return nil, nil, nil
	}
	qr := (*result)[0]
	if qr.Status != "OK" {
		return nil, nil, nil
	}

	out := make([]Change, 0, len(qr.Result))
	keys := make([]string, 0, len(qr.Result))
	for _, row := range qr.Result {
		key, _ := row[feedKeyColumn].(string)
		delete(row, feedKeyColumn)
		validTo := getTime(row, "valid_to")
		deleted := !validTo.IsZero()

		id, err := RecordIDString(row["id"])
		if err != nil {
			return nil, nil, err
		}
		scope, err := RecordIDString(row["scope"])
		if err != nil {
			return nil, nil, fmt.Errorf("row %s: scope: %w", id, err)
		}
		// version is DEFINE FIELD ... TYPE int DEFAULT 0, so only a row
		// written before v13 lacks it.
		var version int64
		if raw, ok := row["version"]; ok && raw != nil {
			if version, err = ToInt64(raw); err != nil {
				return nil, nil, fmt.Errorf("row %s: version: %w", id, err)
			}
		}

		change := Change{
			ID:        id,
			Kind:      kind,
			Scope:     scope,
			Version:   version,
			UpdatedAt: getTime(row, "updated_at"),
			Deleted:   deleted,
			LocalID:   localIDOfRow(row),
		}
		if !deleted {
			payload := make(map[string]interface{}, len(row))
			for k, v := range row {
				if _, skip := payloadOmitted[k]; skip {
					continue
				}
				payload[k] = v
			}
			change.Payload = payload
		}
		out = append(out, change)
		keys = append(keys, key)
	}
	return out, keys, nil
}

// localIDOfRow recovers the pushing client's own record id from a stored row.
//
// A client stamps its provenance into the record metadata, and where that
// object ends up depends on the table: a `source` column where a writer lifts
// it there, the `metadata` column otherwise, and `value.metadata` for the
// tables that nest the payload under `value`. All three are read so that a feed
// entry answers the same way whichever table produced it. An unstamped row
// simply has no local id, which is not an error.
func localIDOfRow(row map[string]interface{}) string {
	if row == nil {
		return ""
	}
	object := func(v interface{}) map[string]interface{} {
		m, _ := v.(map[string]interface{})
		return m
	}
	for _, holder := range []map[string]interface{}{
		row,
		object(row["metadata"]),
		object(object(row["value"])["metadata"]),
	} {
		if holder == nil {
			continue
		}
		if source := object(holder["source"]); source != nil {
			if id, ok := source["local_id"].(string); ok && strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
		}
	}
	return ""
}

// containsString reports whether the slice holds the value.
func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// ChangeFeedKinds returns the kind names the feed can emit, in table order. It
// exists so a consumer can validate a kind filter without duplicating the map.
func ChangeFeedKinds() []string {
	seen := make(map[string]struct{}, len(changeFeedTables))
	out := make([]string, 0, len(changeFeedTables))
	for _, tbl := range changeFeedTables {
		if _, dup := seen[tbl.Kind]; dup {
			continue
		}
		seen[tbl.Kind] = struct{}{}
		out = append(out, tbl.Kind)
	}
	return out
}

// ChangeFeedTables returns the tables the feed reads, so a test can assert
// they are all real memory tables rather than trusting the list.
func ChangeFeedTables() []string {
	out := make([]string, 0, len(changeFeedTables))
	for _, tbl := range changeFeedTables {
		out = append(out, tbl.Table)
	}
	return out
}
