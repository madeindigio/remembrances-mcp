package storage

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

// Write companions: statements a caller commits together with a typed write.
//
// The typed write methods (SaveFact, IndexVector, CreateEntity ...) take no
// transaction and most return nothing about the row they wrote. A module that
// must keep its own table in step with the memory tables (an activity log, an
// outbox, a search index) could therefore only write after the fact, in a
// second transaction, and a crash between the two left them disagreeing.
//
// A WriteCompanion closes that gap. The caller puts it in the context; the
// typed write runs its own statements and the companion's in one transaction,
// so both commit or neither does. A write whose context carries none runs
// exactly the statements it always ran.
//
// Contract:
//
//   - The companion's statements run after the write's own and read the rows it
//     wrote from $__written, an array of { id, version }. A replacing write
//     lists the new row, not the one it invalidated; a delete lists the rows it
//     invalidated, so the array is empty when there was nothing to delete; a
//     chunked document lists its chunks in order.
//   - A companion that fails (a THROW, a violated constraint) fails the write,
//     and nothing is stored.
//   - One companion serves one write. Reusing a committed one is an error, not
//     a write that silently goes without it.
//   - A parameter whose name starts with "__" or repeats one of the write's
//     own is refused, and the companion must not rebind $__written.
//   - The statements must not use RETURN, not even as a clause: it would end
//     the whole write before it is confirmed. A write whose companion has the
//     word is refused before it runs. What the statements yield is discarded.
//   - The statements must not contain BEGIN, COMMIT or CANCEL, and they may run
//     more than once: a transaction that loses a write conflict is replayed.
//   - The statements should be fast. The rows of the write already have their
//     versions, and the change feed waits only some time for them
//     (feedSettleTime).
//   - The statements are executed as given, with the authority of the storage.
//     They come from code, never from user input; values go in the parameters.
//
// Supported by SaveFact, UpdateFact, DeleteFact, IndexVector, UpdateVector,
// DeleteVector (and their Pieces variants), SaveEvent, SaveEventPieces,
// DeleteEvent, CreateEntity, DeleteEntity, CreateRelationship, SaveDocument,
// SaveDocumentChunks and DeleteDocument. Any other method (the KBDocumentStore
// ones among them) ignores the companion: check Committed after the write.

// WrittenVar is the SurrealQL variable a companion reads the written rows from.
const WrittenVar = "$__written"

// companionMarker is the column of the row that proves the transaction reached
// its end.
const companionMarker = "__companion_done"

var (
	// ErrCompanionUsed is returned by a write whose companion was already
	// committed with another write, or is in use by one.
	ErrCompanionUsed = errors.New("storage: the write companion was already used")

	// ErrCompanionReturns is returned, before anything is written, by a write
	// whose companion uses RETURN.
	ErrCompanionReturns = errors.New("storage: a write companion must not use RETURN")

	// ErrCompanionNotCommitted is returned when the engine reported no error
	// but the transaction did not reach its end, so nothing was stored.
	ErrCompanionNotCommitted = errors.New("storage: the write and its companion were not committed")
)

// returnKeyword matches RETURN as a word of its own, not $return or a.return.
var returnKeyword = regexp.MustCompile("(?i)(^|[^\\w$.`])RETURN\\b")

// WrittenRow identifies a row a typed write stored or invalidated.
type WrittenRow struct {
	// ID is the record id, "table:key".
	ID string
	// Version is the row's change feed version.
	Version int64
}

// WriteCompanion is a set of statements to commit with the next typed write.
// Build it with NewWriteCompanion.
type WriteCompanion struct {
	statements string
	params     map[string]interface{}
	state      atomic.Int32
	written    []WrittenRow
}

const (
	companionIdle int32 = iota
	companionRunning
	companionCommitted
)

// NewWriteCompanion returns a companion that runs statements with params.
func NewWriteCompanion(statements string, params map[string]interface{}) *WriteCompanion {
	own := make(map[string]interface{}, len(params))
	for k, v := range params {
		own[k] = v
	}
	return &WriteCompanion{statements: statements, params: own}
}

// Committed reports whether a write committed the companion. It is false after
// a write that failed, and after one that does not support companions.
func (c *WriteCompanion) Committed() bool {
	return c != nil && c.state.Load() == companionCommitted
}

// Written returns the rows of the write the companion was committed with, or
// nil before that.
func (c *WriteCompanion) Written() []WrittenRow {
	if !c.Committed() {
		return nil
	}
	return append([]WrittenRow(nil), c.written...)
}

type writeCompanionKey struct{}

// WithWriteCompanion returns a context whose next typed write commits c.
func WithWriteCompanion(ctx context.Context, c *WriteCompanion) context.Context {
	return context.WithValue(ctx, writeCompanionKey{}, c)
}

// WriteCompanionFromContext returns the companion ctx carries, or nil.
func WriteCompanionFromContext(ctx context.Context) *WriteCompanion {
	c, _ := ctx.Value(writeCompanionKey{}).(*WriteCompanion)
	return c
}

// companionWrite is a typed write split around the statement whose rows the
// companion is told about.
type companionWrite struct {
	// before runs first: the invalidation of a previous version, usually.
	before []string
	// rows is the statement or subquery that yields the written rows.
	rows string
	// after runs between the write and the companion, and may read $__written.
	after []string
}

// commitWithCompanion runs w and c in one transaction and returns the written
// rows as the engine reported them (id, version and created_at).
func (s *SurrealDBStorage) commitWithCompanion(ctx context.Context, c *WriteCompanion, w companionWrite, params map[string]interface{}) ([]map[string]interface{}, error) {
	if returnKeyword.MatchString(c.statements) {
		return nil, ErrCompanionReturns
	}
	if !c.state.CompareAndSwap(companionIdle, companionRunning) {
		return nil, ErrCompanionUsed
	}
	committed := false
	defer func() {
		if !committed {
			c.state.Store(companionIdle)
		}
	}()

	merged := make(map[string]interface{}, len(params)+len(c.params))
	for k, v := range params {
		merged[k] = v
	}
	for k, v := range c.params {
		if _, taken := params[k]; taken || strings.HasPrefix(k, "__") {
			return nil, fmt.Errorf("storage: write companion parameter %q is reserved or already used by the write", k)
		}
		merged[k] = v
	}

	// Everything runs in one block, which is one statement and so one
	// transaction. BEGIN ... COMMIT would be as atomic, but the embedded engine
	// answers only the first statement of a request, and the evidence that the
	// write was committed would be lost with the others.
	stmts := append([]string(nil), w.before...)
	stmts = append(stmts, fmt.Sprintf("LET %s = (SELECT id, version, created_at FROM (%s))", WrittenVar, trimStatement(w.rows)))
	stmts = append(stmts, w.after...)
	// The companion runs in a block bound to a variable. Its own variables stay
	// inside, and what its statements yield is never decoded: a CREATE ONLY yields an object where the driver expects rows.
	if own := trimStatement(c.statements); own != "" {
		stmts = append(stmts, "LET $__companion = {\n"+own+";\nNONE\n}")
	}
	stmts = append(stmts, fmt.Sprintf("RETURN [{ %s: true, rows: %s }]", companionMarker, WrittenVar))
	var b strings.Builder
	b.WriteString("{\n")
	for _, stmt := range stmts {
		if stmt = trimStatement(stmt); stmt != "" {
			b.WriteString(stmt)
			b.WriteString(";\n")
		}
	}
	b.WriteString("};")

	result, err := s.query(ctx, b.String(), merged)
	if err != nil {
		return nil, err
	}
	// Older embedded engines can report a failed statement as a success, so the
	// row the block returns is the evidence, not a nil error.
	rows, ok := companionRows(result)
	if !ok {
		return nil, ErrCompanionNotCommitted
	}
	c.written = make([]WrittenRow, 0, len(rows))
	for _, row := range rows {
		id, err := RecordIDString(row["id"])
		if err != nil {
			id = ""
		}
		version, _ := ToInt64(row["version"])
		c.written = append(c.written, WrittenRow{ID: id, Version: version})
	}
	committed = true
	c.state.Store(companionCommitted)
	return rows, nil
}

// runWrite runs a typed write that is a single statement, together with the
// companion of ctx when there is one.
func (s *SurrealDBStorage) runWrite(ctx context.Context, stmt string, params map[string]interface{}) error {
	var err error
	if c := WriteCompanionFromContext(ctx); c != nil {
		_, err = s.commitWithCompanion(ctx, c, companionWrite{rows: stmt}, params)
	} else {
		_, err = s.query(ctx, stmt, params)
	}
	return err
}

// companionRows finds the marker row and returns the written rows it carries.
func companionRows(result *[]QueryResult) ([]map[string]interface{}, bool) {
	if result == nil {
		return nil, false
	}
	for _, qr := range *result {
		for _, row := range qr.Result {
			if done, _ := row[companionMarker].(bool); !done {
				continue
			}
			list, _ := row["rows"].([]interface{})
			rows := make([]map[string]interface{}, 0, len(list))
			for _, item := range list {
				if m, ok := item.(map[string]interface{}); ok {
					rows = append(rows, m)
				}
			}
			return rows, true
		}
	}
	return nil, false
}

// trimStatement drops the surrounding space and the final semicolon.
func trimStatement(stmt string) string {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
}
