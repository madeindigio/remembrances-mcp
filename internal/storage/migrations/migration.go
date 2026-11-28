package migrations

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/surrealdb/surrealdb.go/v2"
)

// Migration represents a database migration
type Migration interface {
	Apply(ctx context.Context, db *surrealdb.DB) error
	Version() int
	Description() string
}

// SchemaElement represents a schema element for migrations
type SchemaElement struct {
	Type      string // "table", "field", "index"
	Statement string // The SurrealQL statement to execute
	OnTable   string // For fields and indexes, the table they belong to
}

// MigrationBase provides common functionality for all migrations
type MigrationBase struct {
	db *surrealdb.DB
}

// NewMigrationBase creates a new migration base with the given database connection
func NewMigrationBase(db *surrealdb.DB) *MigrationBase {
	return &MigrationBase{db: db}
}

// CheckTableExists checks if a table exists
func (m *MigrationBase) CheckTableExists(ctx context.Context, tableName string) (bool, error) {
	// INFO FOR DB returns one object, not an array of rows: decoding it into
	// a slice failed on every server, which made this report every table as
	// missing.
	result, err := surrealdb.Query[map[string]interface{}](ctx, m.db, `INFO FOR DB;`, nil)
	if err != nil {
		slog.Debug("Failed to query DB info", "error", err)
		return false, nil
	}
	if result == nil || len(*result) == 0 {
		return false, nil
	}
	qr := (*result)[0]
	if qr.Status != "OK" || qr.Result == nil {
		return false, nil
	}

	// 3.x and 4.x both carry a "tables" object keyed by table name; 4.x adds
	// keys (compatibility, extensions, types) this does not read.
	tablesRaw, ok := qr.Result["tables"]
	if !ok || tablesRaw == nil {
		return false, nil
	}

	tables, ok := tablesRaw.(map[string]interface{})
	if !ok {
		return false, nil
	}

	_, exists := tables[tableName]
	return exists, nil
}

// IsAlreadyExistsError checks if an error is due to an element already existing
func (m *MigrationBase) IsAlreadyExistsError(err error) bool {
	if err == nil {
		return false
	}

	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "already exists") ||
		strings.Contains(errStr, "already defined") ||
		strings.Contains(errStr, "duplicate")
}

// ApplyElements executes a list of schema elements in order.
//
// SurrealDB 3.x makes the old INFO FOR DB existence probe redundant: every
// statement this package emits carries IF NOT EXISTS or OVERWRITE, so applying
// it twice is a no-op rather than an error. Dropping the probe also removes the
// class of bug where a mis-classified element (the v11 analyzer registered as an
// index) made the probe look for something that could never be found.
func (m *MigrationBase) ApplyElements(ctx context.Context, elements []SchemaElement) error {
	return m.applyElements(ctx, 0, elements)
}

// ApplyVersion applies the statements of one migration version, rewritten for
// the database's compatibility level (see ForCompatibility).
func (m *MigrationBase) ApplyVersion(ctx context.Context, version int) error {
	return m.applyElements(ctx, version, Statements(version, EmbeddingDimension()))
}

func (m *MigrationBase) applyElements(ctx context.Context, version int, elements []SchemaElement) error {
	rw := NewRewriter(ctx, DBExecutor{DB: m.db})
	for i, element := range elements {
		stmt := strings.Join(rw.Rewrite(ctx, element.Statement, version), "\n")
		slog.Debug("Applying schema element", "type", element.Type, "statement", stmt)
		_, err := surrealdb.Query[[]map[string]interface{}](ctx, m.db, stmt, nil)
		if err != nil {
			if m.IsAlreadyExistsError(err) {
				slog.Debug("Schema element already exists, continuing", "type", element.Type)
				continue
			}
			return fmt.Errorf("failed to execute migration statement %d '%s': %w", i+1, element.Statement, err)
		}
	}
	return nil
}

// DBExecutor adapts a remote *surrealdb.DB to Executor: the rows of the first
// statement, an error when any statement failed.
type DBExecutor struct{ DB *surrealdb.DB }

// Query implements Executor.
func (e DBExecutor) Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error) {
	res, err := surrealdb.Query[[]map[string]interface{}](ctx, e.DB, query, params)
	if err != nil {
		return nil, err
	}
	if res == nil || len(*res) == 0 {
		return nil, nil
	}
	return (*res)[0].Result, nil
}
