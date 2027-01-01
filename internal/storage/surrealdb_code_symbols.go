// Package storage provides code indexing storage operations for SurrealDB.
// This file contains symbol-related operations for code indexing.
package storage

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// ===== SYMBOL OPERATIONS =====

// SaveCodeSymbol saves or updates a code symbol
func (s *SurrealDBStorage) SaveCodeSymbol(ctx context.Context, symbol *treesitter.CodeSymbol) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}
	if err := s.requireCodeProject(ctx, t, symbol.ProjectID); err != nil {
		return err
	}
	return s.saveCodeSymbolChecked(ctx, symbol)
}

// saveCodeSymbolChecked saves a symbol whose project the caller has already
// resolved, so a batch pays for the project check once per project.
func (s *SurrealDBStorage) saveCodeSymbolChecked(ctx context.Context, symbol *treesitter.CodeSymbol) error {
	return s.withTxnRetry(ctx, func(ctx context.Context) error {
		return s.saveCodeSymbolAttempt(ctx, symbol)
	})
}

func (s *SurrealDBStorage) saveCodeSymbolAttempt(ctx context.Context, symbol *treesitter.CodeSymbol) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	// Check if the symbol is already indexed in one of the caller's scopes.
	existsQuery := fmt.Sprintf("SELECT id FROM code_symbols %s",
		t.where("project_id = $project_id", "name_path = $name_path"))
	existsResult, err := s.query(ctx, existsQuery, t.params(map[string]interface{}{
		"project_id": symbol.ProjectID,
		"name_path":  symbol.NamePath,
	}))
	if err != nil {
		return fmt.Errorf("failed to check existing symbol: %w", err)
	}

	isNewSymbol := true
	if existsResult != nil && len(*existsResult) > 0 {
		queryResult := (*existsResult)[0]
		if queryResult.Status == "OK" && len(queryResult.Result) > 0 {
			isNewSymbol = false
		}
	}

	// Build params with only non-empty optional fields
	params := map[string]interface{}{
		"project_id":  symbol.ProjectID,
		"file_path":   symbol.FilePath,
		"language":    string(symbol.Language),
		"symbol_type": string(symbol.SymbolType),
		"name":        symbol.Name,
		"name_path":   symbol.NamePath,
		"start_line":  symbol.StartLine,
		"end_line":    symbol.EndLine,
		"start_byte":  symbol.StartByte,
		"end_byte":    symbol.EndByte,
	}

	// Only add optional fields if they have values
	if symbol.SourceCode != "" {
		params["source_code"] = symbol.SourceCode
	}
	if symbol.Signature != "" {
		params["signature"] = symbol.Signature
	}
	if symbol.DocString != "" {
		params["doc_string"] = symbol.DocString
	}
	if len(symbol.Embedding) > 0 {
		params["embedding"] = normalizeEmbedding(symbol.Embedding)
	}
	if symbol.ParentID != nil && *symbol.ParentID != "" {
		params["parent_id"] = *symbol.ParentID
	}
	if symbol.Metadata != nil {
		params["metadata"] = symbol.Metadata
	}

	// The field list is built from the params map, whose key set varies with
	// which optional columns the symbol carries. Sorting it keeps the emitted
	// SurrealQL deterministic, which matters for reading a query log.
	fields := make([]string, 0, len(params))
	for k := range params {
		fields = append(fields, k)
	}
	sort.Strings(fields)

	scoped := t.params(params)

	if isNewSymbol {
		assignments := make([]string, 0, len(fields))
		for _, k := range fields {
			assignments = append(assignments, fmt.Sprintf("%s: $%s", k, k))
		}
		query := fmt.Sprintf("CREATE code_symbols CONTENT {\n\t\t\t%s%s\n\t\t}",
			t.contentFields(), strings.Join(assignments, ",\n\t\t\t"))

		if _, err := s.query(ctx, query, scoped); err != nil {
			return fmt.Errorf("failed to create symbol: %w", err)
		}
	} else {
		// Exclude the identity columns: an update must not move the row.
		assignments := make([]string, 0, len(fields))
		for _, k := range fields {
			if k == "project_id" || k == "name_path" {
				continue
			}
			assignments = append(assignments, fmt.Sprintf("%s = $%s", k, k))
		}

		query := fmt.Sprintf(`
			UPDATE code_symbols SET
				%s%s
			%s
		`, t.updateSet(), strings.Join(assignments, ", "),
			t.where("project_id = $project_id", "name_path = $name_path"))

		if _, err := s.query(ctx, query, scoped); err != nil {
			return fmt.Errorf("failed to update symbol: %w", err)
		}
	}

	return nil
}

// SaveCodeSymbols saves multiple symbols in batch
func (s *SurrealDBStorage) SaveCodeSymbols(ctx context.Context, symbols []*treesitter.CodeSymbol) error {
	// Resolved up front so an empty batch with no principal still fails closed.
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}
	checked := map[string]bool{}
	for _, symbol := range symbols {
		if !checked[symbol.ProjectID] {
			if err := s.requireCodeProject(ctx, t, symbol.ProjectID); err != nil {
				return err
			}
			checked[symbol.ProjectID] = true
		}
	}
	for _, symbol := range symbols {
		if err := s.saveCodeSymbolChecked(ctx, symbol); err != nil {
			return fmt.Errorf("failed to save symbol %s: %w", symbol.NamePath, err)
		}
	}
	return nil
}

// GetCodeSymbol retrieves a symbol by project and name path
func (s *SurrealDBStorage) GetCodeSymbol(ctx context.Context, projectID, namePath string) (*CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s ORDER BY updated_at DESC LIMIT 1;",
		t.where("project_id = $project_id", "name_path = $name_path"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"name_path":  namePath,
	})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to get symbol: %w", err)
	}

	symbols, err := decodeResult[CodeSymbol](result)
	if err != nil {
		return nil, fmt.Errorf("failed to decode symbol: %w", err)
	}

	if len(symbols) == 0 {
		return nil, nil
	}

	return &symbols[0], nil
}

// FindSymbolsByName finds symbols by name (partial or exact match)
func (s *SurrealDBStorage) FindSymbolsByName(ctx context.Context, projectID, name string, symbolTypes []treesitter.SymbolType, limit int) ([]CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s",
		t.where("project_id = $project_id", "name CONTAINS $name"))

	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"name":       name,
	})

	if len(symbolTypes) > 0 {
		types := make([]string, len(symbolTypes))
		for i, t := range symbolTypes {
			types[i] = string(t)
		}
		query += ` AND symbol_type IN $types`
		params["types"] = types
	}

	// 4.x returns rows in no particular order without ORDER BY.
	query += fmt.Sprintf(` ORDER BY file_path ASC, start_line ASC LIMIT %d;`, limit)

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to find symbols: %w", err)
	}

	return decodeResult[CodeSymbol](result)
}

// FindSymbolsByFile retrieves all symbols in a file
func (s *SurrealDBStorage) FindSymbolsByFile(ctx context.Context, projectID, filePath string) ([]CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s ORDER BY start_line ASC;",
		t.where("project_id = $project_id", "file_path = $file_path"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"file_path":  filePath,
	})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to find symbols: %w", err)
	}

	return decodeResult[CodeSymbol](result)
}

// FindChildSymbols retrieves child symbols of a parent
func (s *SurrealDBStorage) FindChildSymbols(ctx context.Context, projectID, parentID string) ([]CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s ORDER BY start_line ASC;",
		t.where("project_id = $project_id", "parent_id = $parent_id"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"parent_id":  parentID,
	})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to find child symbols: %w", err)
	}

	return decodeResult[CodeSymbol](result)
}

// SearchSymbolsBySimilarity performs semantic search on code symbols
func (s *SurrealDBStorage) SearchSymbolsBySimilarity(ctx context.Context, projectID string, queryEmbedding []float32, symbolTypes []treesitter.SymbolType, limit int) ([]CodeSymbolSearchResult, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`
		SELECT *, vector::similarity::cosine(embedding, $embedding) AS similarity
		FROM code_symbols
		%s
	`, t.where("project_id = $project_id", "embedding != NONE"))

	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"embedding":  normalizeEmbedding(queryEmbedding),
	})

	if len(symbolTypes) > 0 {
		types := make([]string, len(symbolTypes))
		for i, t := range symbolTypes {
			types[i] = string(t)
		}
		query += ` AND symbol_type IN $types`
		params["types"] = types
	}

	query += fmt.Sprintf(` ORDER BY similarity DESC LIMIT %d;`, limit)

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to search symbols: %w", err)
	}

	// Decode results with similarity
	type symbolWithSimilarity struct {
		CodeSymbol
		Similarity float64 `json:"similarity"`
	}

	symbols, err := decodeResult[symbolWithSimilarity](result)
	if err != nil {
		return nil, fmt.Errorf("failed to decode search results: %w", err)
	}

	results := make([]CodeSymbolSearchResult, len(symbols))
	for i, s := range symbols {
		sym := s.CodeSymbol
		results[i] = CodeSymbolSearchResult{
			Symbol:     &sym,
			Similarity: s.Similarity,
		}
	}

	return results, nil
}

// DeleteSymbolsByFile deletes all symbols in a file
func (s *SurrealDBStorage) DeleteSymbolsByFile(ctx context.Context, projectID, filePath string) error {
	t, err := s.scope(ctx, "")
	if err != nil {
		return err
	}

	where, err := s.codeIndexRows(ctx, t, projectID)
	if err != nil {
		return err
	}

	query := fmt.Sprintf("DELETE FROM code_symbols %s;",
		where("project_id = $project_id", "file_path = $file_path"))
	params := t.params(map[string]interface{}{
		"project_id": projectID,
		"file_path":  filePath,
	})

	_, err = s.query(ctx, query, params)
	return err
}

// codeSymbolIDPrefix is the table part every code symbol record id carries.
// A caller-supplied id naming any other table cannot be a code symbol, and is
// answered as not found before it reaches type::record().
const codeSymbolIDPrefix = "code_symbols:"

// maxCodeSymbolQueryLimit bounds FindCodeSymbols. The MCP tools ask for at
// most a few hundred rows; the bound keeps a caller-supplied limit from
// turning one tool call into a dump of the table.
const maxCodeSymbolQueryLimit = 1000

// GetCodeSymbolByID returns the symbol with the given record id, provided it
// belongs to projectID and lives in a scope of the caller's org that the
// caller may read. A symbol of another org, of another scope, of another
// project or one that does not exist are all the same answer: nil, nil. The
// caller cannot tell them apart, which is the point.
func (s *SurrealDBStorage) GetCodeSymbolByID(ctx context.Context, projectID, symbolID string) (*CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(symbolID, codeSymbolIDPrefix) || len(symbolID) == len(codeSymbolIDPrefix) {
		return nil, nil
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s LIMIT 1;",
		t.where("id = type::record($symbol_id)", "project_id = $project_id"))
	params := t.params(map[string]interface{}{
		"symbol_id":  symbolID,
		"project_id": projectID,
	})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to get symbol: %w", err)
	}

	symbols, err := decodeResult[CodeSymbol](result)
	if err != nil {
		return nil, fmt.Errorf("failed to decode symbol: %w", err)
	}
	if len(symbols) == 0 {
		return nil, nil
	}
	return &symbols[0], nil
}

// CodeSymbolQuery selects symbols of one project. Every non-zero field adds a
// condition; they are ANDed after the tenant predicate. ProjectID is required.
type CodeSymbolQuery struct {
	ProjectID string

	// Name matches the symbol name exactly; NameContains as a substring.
	// ExcludeName drops symbols with exactly this name.
	Name         string
	NameContains string
	ExcludeName  string

	// NamePath matches the name path exactly; NamePathContains as a
	// substring.
	NamePath         string
	NamePathContains string

	// FilePath matches the file path exactly; FilePathContains as a
	// substring.
	FilePath         string
	FilePathContains string

	// SourceContains requires the source code to contain this text.
	// RequireSource requires the symbol to carry source code at all.
	SourceContains string
	RequireSource  bool

	// Languages and IncludeKinds restrict to these values; ExcludeKinds
	// drops these symbol types.
	Languages    []string
	IncludeKinds []string
	ExcludeKinds []string

	// Limit bounds the result. Zero or less means the maximum.
	Limit int
}

// FindCodeSymbols returns the symbols matching q in the caller's visible
// scopes, ordered by file path and start line. It is the scoped replacement
// for the raw code_symbols queries the MCP tools used to build by hand.
func (s *SurrealDBStorage) FindCodeSymbols(ctx context.Context, q CodeSymbolQuery) ([]CodeSymbol, error) {
	t, err := s.scope(ctx, "")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(q.ProjectID) == "" {
		return nil, fmt.Errorf("project_id is required")
	}

	conditions := []string{"project_id = $project_id"}
	own := map[string]interface{}{"project_id": q.ProjectID}
	add := func(cond, name string, value interface{}) {
		conditions = append(conditions, cond)
		own[name] = value
	}
	if q.Name != "" {
		add("name = $name", "name", q.Name)
	}
	if q.NameContains != "" {
		add("name CONTAINS $name_contains", "name_contains", q.NameContains)
	}
	if q.ExcludeName != "" {
		add("name != $exclude_name", "exclude_name", q.ExcludeName)
	}
	if q.NamePath != "" {
		add("name_path = $name_path", "name_path", q.NamePath)
	}
	if q.NamePathContains != "" {
		add("name_path CONTAINS $name_path_contains", "name_path_contains", q.NamePathContains)
	}
	if q.FilePath != "" {
		add("file_path = $file_path", "file_path", q.FilePath)
	}
	if q.FilePathContains != "" {
		add("file_path CONTAINS $file_path_contains", "file_path_contains", q.FilePathContains)
	}
	if q.RequireSource || q.SourceContains != "" {
		conditions = append(conditions, "source_code != NONE")
	}
	if q.SourceContains != "" {
		add("source_code CONTAINS $source_contains", "source_contains", q.SourceContains)
	}
	if len(q.Languages) > 0 {
		add("language IN $languages", "languages", q.Languages)
	}
	if len(q.IncludeKinds) > 0 {
		add("symbol_type IN $include_kinds", "include_kinds", q.IncludeKinds)
	}
	if len(q.ExcludeKinds) > 0 {
		add("symbol_type NOT IN $exclude_kinds", "exclude_kinds", q.ExcludeKinds)
	}

	limit := q.Limit
	if limit <= 0 || limit > maxCodeSymbolQueryLimit {
		limit = maxCodeSymbolQueryLimit
	}

	query := fmt.Sprintf("SELECT * FROM code_symbols %s ORDER BY file_path ASC, start_line ASC LIMIT %d;",
		t.where(conditions...), limit)

	result, err := s.query(ctx, query, t.params(own))
	if err != nil {
		return nil, fmt.Errorf("failed to find symbols: %w", err)
	}
	return decodeResult[CodeSymbol](result)
}
