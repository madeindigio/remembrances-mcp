package storage

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// Leases of the change feed.
//
// A row gets its version when it is written, and others see it when its
// transaction commits. While a long transaction runs, another writer commits a
// higher version, a consumer moves its cursor there, and the rows of the long
// one come out below the cursor: nobody delivers them.
//
// So a long write commits a lease first, with a version (the floor) that is
// lower than all the ones it will take, and ListChanges stops below the lowest
// floor. The write deletes its lease in its own transaction: whoever sees its
// rows does not see the lease, and the other way round.
//
// A lease expires, or a crash would stop the feed for ever. A reader does not
// ignore an expired one, it deletes it. The write deletes the same row, so the
// engine lets only one of the two commit, and a write without its lease throws.
// So one that lasts longer than its lease fails, and never commits below a
// cursor. The same happens when the client stops waiting and the server goes on:
// the client deletes the lease, and the write cannot commit any more.

// feedLeaseTime is how long a crash can stop the feed of a scope. It is far
// more than the largest write takes, because a write that passes it may fail.
const feedLeaseTime = 10 * time.Minute

// newFeedLeaseTime is how long a lease lasts until the writer knows that it
// exists. If the answer never comes, nobody knows whether there is a lease or
// will be one, and this is how long it can stop the feed.
const newFeedLeaseTime = 30 * time.Second

// feedLeaseTimeout bounds each request about a lease. They do not end with the
// context of the caller.
const feedLeaseTimeout = 10 * time.Second

// feedLeaseLost cancels a write whose lease is not there.
const feedLeaseLost = "change feed: the lease of this write is gone"

// isFeedLease leaves out what CreateRelationship wrote in a table of this name
// before v20. The migration gives those rows the floor 0.
const isFeedLease = "floor > 0"

// feedLeaseTries bounds the attempts of a write that lost its lease.
const feedLeaseTries = 3

// feedLeaseRows is from how many rows, or vectors of one row, a write of a size
// that only the data tells takes a lease. 50 pieces of a vector are deleted in
// 0.2 s, and a write without a lease has feedSettleTime.
const feedLeaseRows = 50

// feedLeaseEventPieces is the same for deleting an event, whose vectors are in one
// row. The engine indexes them all again then: 5 take 0.1 s, 25 take 1.5 s and
// 50 take 10 s.
const feedLeaseEventPieces = 5

// FeedLease is what a long write adds to its transaction.
type FeedLease struct {
	// Guard goes first in the transaction. It is one statement.
	Guard string
	// Params are its parameters. Their names start with "__lease".
	Params map[string]interface{}
}

// WithFeedLease runs write, which must run one transaction that starts with the
// guard, so that the change feed of scopes loses none of its rows. They must be
// all the scopes that write changes. query runs a statement in the same store.
// write runs again if it loses its lease.
func WithFeedLease(ctx context.Context, query func(ctx context.Context, stmt string, params map[string]interface{}) error, org string, scopes []string, write func(FeedLease) error) error {
	var err error
	for range feedLeaseTries {
		err = tryFeedLease(ctx, query, org, scopes, write)
		if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), feedLeaseLost) {
			break
		}
	}
	return err
}

func tryFeedLease(ctx context.Context, query func(ctx context.Context, stmt string, params map[string]interface{}) error, org string, scopes []string, write func(FeedLease) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const record = "type::record('" + migrations.FeedLeaseTable + "', $__lease)"
	key := uuid.NewString()
	// A request that was cancelled can still reach the store, after the one
	// that deletes its lease. So these wait for their answer.
	run := func(stmt string, params map[string]interface{}) error {
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), feedLeaseTimeout)
		defer cancel()
		params["__lease"] = key
		return query(own, stmt, params)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// Also when nobody knows whether the write committed: then this does
		// nothing or stops it.
		if err := run("DELETE "+record+" RETURN NONE", map[string]interface{}{}); err != nil {
			slog.Warn("The change feed waits until a lease expires", "error", err)
		}
	}()
	err := run(fmt.Sprintf("CREATE %s CONTENT { org_id: type::record($__lease_org), scopes: $__lease_scopes.map(|$s| type::record($s)), floor: %s, expires_at: time::now() + %ds } RETURN NONE",
		record, versionExpr, int(newFeedLeaseTime.Seconds())), map[string]interface{}{"__lease_org": org, "__lease_scopes": scopes})
	if err == nil {
		// An UPDATE that comes late finds no row, and makes none.
		err = run(fmt.Sprintf("UPDATE %s SET expires_at = time::now() + %ds RETURN NONE", record, int(feedLeaseTime.Seconds())), map[string]interface{}{})
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = write(FeedLease{
			Guard:  "IF record::exists(" + record + ") { DELETE " + record + " RETURN NONE } ELSE { THROW $__lease_lost }",
			Params: map[string]interface{}{"__lease": key, "__lease_lost": feedLeaseLost},
		})
	}
	committed = err == nil
	return err
}

// withFeedLease is WithFeedLease in the org of t.
func (s *SurrealDBStorage) withFeedLease(ctx context.Context, t *tenancy, scopes []string, write func(FeedLease) error) error {
	return WithFeedLease(ctx, func(ctx context.Context, stmt string, params map[string]interface{}) error {
		_, err := s.query(ctx, stmt, params)
		return err
	}, t.p.Org, scopes, write)
}

// addTo returns w with the guard, and params with those of the guard.
func (l FeedLease) addTo(w companionWrite, params map[string]interface{}) (companionWrite, map[string]interface{}) {
	w.before = append([]string{l.Guard}, w.before...)
	merged := make(map[string]interface{}, len(params)+len(l.Params))
	for _, from := range []map[string]interface{}{params, l.Params} {
		for name, value := range from {
			merged[name] = value
		}
	}
	return w, merged
}

// writeWithLease runs w in one transaction with c, which can be nil, under a
// lease in scopes. It returns what commitWithCompanion does.
func (s *SurrealDBStorage) writeWithLease(ctx context.Context, t *tenancy, scopes []string, c *WriteCompanion, w companionWrite, params map[string]interface{}) (rows []map[string]interface{}, err error) {
	if c == nil {
		c = NewWriteCompanion("", nil)
	}
	err = s.withFeedLease(ctx, t, scopes, func(lease FeedLease) error {
		leased, merged := lease.addTo(w, params)
		rows, err = s.commitWithCompanion(ctx, c, leased, merged)
		return err
	})
	return rows, err
}

// commit runs a typed write with the companion of ctx, if there is one, and
// under a lease in scopes, if there are any. plain is the same write without
// both.
func (s *SurrealDBStorage) commit(ctx context.Context, t *tenancy, scopes []string, w companionWrite, plain string, params map[string]interface{}) error {
	c := WriteCompanionFromContext(ctx)
	var err error
	switch {
	case len(scopes) > 0:
		_, err = s.writeWithLease(ctx, t, scopes, c, w, params)
	case c != nil:
		_, err = s.commitWithCompanion(ctx, c, w, params)
	default:
		_, err = s.query(ctx, plain, params)
	}
	return err
}

// leaseForRows returns the scopes of the lease for a write that changes the
// live rows of table with condition, or none when they are not more than few.
func (s *SurrealDBStorage) leaseForRows(ctx context.Context, t *tenancy, few int, table, condition string, own map[string]interface{}) ([]string, error) {
	result, err := s.query(ctx, fmt.Sprintf("SELECT count() AS n FROM %s %s GROUP ALL", table, t.whereWritable(condition)), t.params(own))
	if err != nil {
		return nil, fmt.Errorf("failed to count the rows to change: %w", err)
	}
	if result == nil || len(*result) == 0 || len((*result)[0].Result) == 0 {
		return nil, nil
	}
	n, err := ToInt((*result)[0].Result[0]["n"])
	if err != nil || n <= few {
		return nil, err
	}
	return t.writableScopes(), nil
}

// dropExpiredLeases deletes the expired leases of the scopes of params.
func (s *SurrealDBStorage) dropExpiredLeases(ctx context.Context, params map[string]interface{}) error {
	_, err := s.query(ctx, "DELETE "+migrations.FeedLeaseTable+" WHERE "+feedLeasePredicate+" AND expires_at < time::now() RETURN NONE", params)
	return err
}

// feedLeasePredicate filters the leases to those of the scopes of a feed.
const feedLeasePredicate = "org_id = type::record($" + paramOrg + ") AND " + isFeedLease + " AND scopes ANYINSIDE $" + paramScopes + ".map(|$s| type::record($s))"
