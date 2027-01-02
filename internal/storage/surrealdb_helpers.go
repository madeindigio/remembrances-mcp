package storage

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// decodeResult is a generic function to decode query results into typed slices
func decodeResult[T any](result *[]QueryResult) ([]T, error) {
	if result == nil || len(*result) == 0 {
		return nil, nil
	}

	queryResult := (*result)[0]
	if queryResult.Status != "OK" {
		return nil, fmt.Errorf("query failed: %s", queryResult.Status)
	}

	if queryResult.Result == nil || len(queryResult.Result) == 0 {
		return nil, nil
	}

	// Debug: log the raw result before normalization
	if len(queryResult.Result) > 0 {
		firstItem := queryResult.Result[0]
		if idVal, hasID := firstItem["id"]; hasID {
			slog.Debug("decodeResult: raw id value", "type", fmt.Sprintf("%T", idVal))
		}
	}

	// Pre-process results to convert SurrealDB datetime objects to ISO strings
	processedResult := normalizeSurrealDBDatetimes(queryResult.Result)
	decimalsToFloats(processedResult)

	// Marshal to JSON and unmarshal to typed slice
	jsonData, err := json.Marshal(processedResult)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal result: %w", err)
	}

	// Debug logging
	slog.Debug("decodeResult: normalized JSON", "rows", len(queryResult.Result), "bytes", len(jsonData))

	var items []T
	if err := json.Unmarshal(jsonData, &items); err != nil {
		// The JSON is row content; the encoding/json error names types and
		// offsets, not values.
		slog.Error("decodeResult: unmarshal failed", "error", err, "rows", len(queryResult.Result), "bytes", len(jsonData))
		return nil, fmt.Errorf("failed to unmarshal result: %w", err)
	}

	return items, nil
}

// decimalsToFloats makes floats of the decimals in the vectors and scores of
// decoded rows, where encoding/json would meet a string. What is no number
// stays and fails there.
func decimalsToFloats(rows interface{}) {
	list, _ := rows.([]map[string]interface{})
	float := func(v interface{}) interface{} {
		switch v.(type) {
		case string, models.DecimalString:
			if f, err := ToFloat64(v); err == nil {
				return f
			}
		}
		return v
	}
	for _, row := range list {
		if v, ok := row["similarity"]; ok {
			row["similarity"] = float(v)
		}
		if vector, ok := row["embedding"].([]interface{}); ok {
			for i, v := range vector {
				vector[i] = float(v)
			}
		}
	}
}

// normalizeSurrealDBDatetimes recursively converts SurrealDB datetime objects
// from {"Datetime": "2025-..."} format to plain ISO8601 strings for proper JSON unmarshaling.
// Also normalizes SurrealDB record IDs from {"id": "xxx", "tb": "table"} to "table:xxx".
func normalizeSurrealDBDatetimes(data interface{}) interface{} {
	// Log the type we're processing for debugging
	dataType := fmt.Sprintf("%T", data)
	if strings.Contains(dataType, "RecordID") {
		slog.Debug("NORMALIZE: processing RecordID type", "type", dataType)

		// Direct check for RecordID struct (and pointers to it) - it has Table and ID fields
		val := reflect.ValueOf(data)
		for val.Kind() == reflect.Pointer {
			if val.IsNil() {
				return ""
			}
			val = val.Elem()
		}

		if val.Kind() == reflect.Struct {
			typ := val.Type()

			// Try to get Table and ID fields
			var tableField, idField reflect.Value
			for i := 0; i < val.NumField(); i++ {
				fieldName := typ.Field(i).Name
				if fieldName == "Table" {
					tableField = val.Field(i)
				}
				if fieldName == "ID" {
					idField = val.Field(i)
				}
			}

			// If we have both fields, construct the string representation
			if tableField.IsValid() && idField.IsValid() {
				tableStr := fmt.Sprintf("%v", tableField.Interface())
				idStr := fmt.Sprintf("%v", idField.Interface())
				result := tableStr + ":" + idStr
				slog.Debug("NORMALIZE: Converting RecordID")
				return result
			}
		}

		// Fallback: try to parse the string representation like "{Table:code_files ID:abc}" or "map[Table:code_files ID:abc]"
		s := fmt.Sprintf("%v", data)
		s = strings.TrimPrefix(s, "map[")
		s = strings.TrimSuffix(s, "]")
		s = strings.TrimPrefix(s, "{")
		s = strings.TrimSuffix(s, "}")
		parts := strings.Fields(s)
		if len(parts) >= 2 {
			tablePart := strings.TrimPrefix(parts[0], "Table:")
			idPart := strings.TrimPrefix(parts[1], "ID:")
			if tablePart != "" && idPart != "" {
				return tablePart + ":" + idPart
			}
		}
	}

	switch v := data.(type) {
	case []interface{}:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = normalizeSurrealDBDatetimes(item)
		}
		return result
	case []map[string]interface{}:
		// Handle slices of maps (common return type from Query)
		result := make([]map[string]interface{}, len(v))
		for i, item := range v {
			normalized := normalizeSurrealDBDatetimes(item)
			if m, ok := normalized.(map[string]interface{}); ok {
				result[i] = m
			} else {
				result[i] = item
			}
		}
		return result
	case map[string]interface{}:
		// Log what we're processing
		if _, hasTable := v["Table"]; hasTable {
			if _, hasID := v["ID"]; hasID {
				slog.Debug("NORMALIZE: Processing map with Table and ID", "len", len(v))
			}
		}

		// Check if this is a SurrealDB Datetime object
		// Format: {"Datetime": "2025-..."} or {"Time": "2025-..."}
		if datetime, ok := v["Datetime"]; ok && len(v) == 1 {
			if dtStr, ok := datetime.(string); ok {
				return dtStr
			}
		}
		if timeVal, ok := v["Time"]; ok && len(v) == 1 {
			if dtStr, ok := timeVal.(string); ok {
				return dtStr
			}
		}

		// Check if this is a SurrealDB Record ID object
		// Format 1: {"id": "xxx", "tb": "table"} (embedded SurrealDB / Go driver lowercase)
		// Format 2: {"ID": "xxx", "Table": "table"} (external SurrealDB / Go driver uppercase)
		// Handle lowercase format
		if id, hasID := v["id"]; hasID {
			if tb, hasTB := v["tb"]; hasTB && len(v) == 2 {
				if idStr, ok := id.(string); ok {
					if tbStr, ok := tb.(string); ok {
						return tbStr + ":" + idStr
					}
				}
			}
		}
		// Handle uppercase format (external SurrealDB)
		if id, hasID := v["ID"]; hasID {
			if tb, hasTB := v["Table"]; hasTB {
				slog.Debug("NORMALIZE: Found potential Record ID with uppercase", "keys", len(v))
				if idStr, ok := id.(string); ok {
					if tbStr, ok := tb.(string); ok {
						result := tbStr + ":" + idStr
						slog.Debug("NORMALIZE: Converting Record ID")
						return result
					}
				}
			}
		}

		// Recursively process all map values
		result := make(map[string]interface{}, len(v))
		for key, val := range v {
			result[key] = normalizeSurrealDBDatetimes(val)
		}
		return result
	default:
		return data
	}
}

// extractRecordID returns the "table:key" form of an optional record id
// through RecordIDString. A kind RecordIDString does not know is logged and
// read as absent; callers that need the id use RecordIDString and handle the
// error.
func extractRecordID(id interface{}) string {
	str, err := RecordIDString(id)
	if err != nil {
		slog.Warn("unreadable record id", "error", err)
		return ""
	}
	return str
}

func getMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func getString(m map[string]interface{}, key string) string {
	if val, ok := m[key].(string); ok {
		return val
	}
	return ""
}

// getFloat64 reads an optional number: an absent or NONE field is 0, any
// numeric kind is converted through ToFloat64, anything else is an error.
func getFloat64(m map[string]interface{}, key string) (float64, error) {
	val, ok := m[key]
	if !ok || val == nil {
		return 0, nil
	}
	f, err := ToFloat64(val)
	if err != nil {
		return 0, fmt.Errorf("field %q: %w", key, err)
	}
	return f, nil
}

func getMap(m map[string]interface{}, key string) map[string]interface{} {
	if val, ok := m[key].(map[string]interface{}); ok {
		return val
	}
	return make(map[string]interface{})
}

func getTime(m map[string]interface{}, key string) time.Time {
	val, ok := m[key]
	if !ok {
		return time.Time{}
	}

	slog.Debug("getTime", "key", key, "type", reflect.TypeOf(val))
	switch v := val.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	case time.Time:
		return v
	case float64:
		return time.Unix(int64(v), 0)
	case int64:
		return time.Unix(v, 0)
	case map[string]interface{}:
		// Handle SurrealDB Datetime object format: {"Datetime": "2025-..."}
		if datetime, ok := v["Datetime"]; ok {
			if dtStr, ok := datetime.(string); ok {
				if t, err := time.Parse(time.RFC3339, dtStr); err == nil {
					return t
				}
				if t, err := time.Parse(time.RFC3339Nano, dtStr); err == nil {
					return t
				}
			}
		}
	default:
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Struct {
			f := rv.FieldByName("Time")
			if f.IsValid() && f.Type() == reflect.TypeOf(time.Time{}) {
				return f.Interface().(time.Time)
			}
		}
	}
	return time.Time{}
}

// convertEmbeddingToFloat64 normalises an embedding to the configured vector
// width and converts it for SurrealDB. It delegates to normalizeEmbedding so
// there is one dimension authority rather than a copy of the rule per file.
func convertEmbeddingToFloat64(embedding []float32) []float64 {
	return normalizeEmbedding(embedding)
}

// keyOfTable returns the key part of id when id names a record of table, in
// the "table:key" form the storage layer hands out (the key optionally
// wrapped in ⟨⟩ or backticks, as escaped record ids print). The second result
// is false for anything else: a name, an id of another table, an empty key.
//
// Queries match the key with type::record('<table>', $key) rather than
// casting the whole string with type::record($id). SurrealDB 4 refuses the
// one-argument cast on any string that is not a well-formed record id (a
// name, a key with a hyphen), and 3.x silently truncated such keys
// ("x:john-doe" became x:john); the two-argument form takes the key verbatim
// on both majors. Deciding "is this an id of that table" in Go keeps a name
// from ever reaching type::record.
func keyOfTable(id, table string) (string, bool) {
	prefix := table + ":"
	if !strings.HasPrefix(id, prefix) {
		return "", false
	}
	key := strings.TrimPrefix(id, prefix)
	switch {
	case strings.HasPrefix(key, "⟨") && strings.HasSuffix(key, "⟩"):
		key = strings.TrimSuffix(strings.TrimPrefix(key, "⟨"), "⟩")
		key = strings.ReplaceAll(key, `\⟩`, "⟩")
	case len(key) >= 2 && strings.HasPrefix(key, "`") && strings.HasSuffix(key, "`"):
		key = key[1 : len(key)-1]
	}
	if key == "" {
		return "", false
	}
	return key, true
}
