package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// QueryResult mimics the structure returned by surrealdb.Query
type QueryResult struct {
	Status string                   `json:"status"`
	Time   string                   `json:"time,omitempty"`
	Result []map[string]interface{} `json:"result"`
}

// Query is a public method to execute custom queries (used by tools that need direct database access)
func (s *SurrealDBStorage) Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error) {
	results, err := s.query(ctx, query, params)
	if err != nil {
		return nil, err
	}

	// Flatten all results into a single slice
	allResults := make([]map[string]interface{}, 0)
	if results != nil {
		for _, queryResult := range *results {
			if queryResult.Status == "OK" {
				allResults = append(allResults, queryResult.Result...)
			}
		}
	}

	// Normalize SurrealDB datetime objects to ISO strings
	normalized := normalizeSurrealDBDatetimes(allResults)
	if normalizedMaps, ok := normalized.([]map[string]interface{}); ok {
		return normalizedMaps, nil
	}

	return allResults, nil
}

// query executes a query on either embedded or remote backend.
//
// Every statement goes through RetryOnWriteConflict. SurrealDB 3.x reports the
// optimistic transaction conflicts that 2.x swallowed, and a conflicted
// transaction has committed nothing, so replaying the whole statement is safe
// for reads and writes alike. This is the single choke point, so every write
// path in the storage layer inherits the retry without carrying its own loop.
func (s *SurrealDBStorage) query(ctx context.Context, query string, params map[string]interface{}) (*[]QueryResult, error) {
	var result *[]QueryResult
	err := RetryOnWriteConflict(ctx, func() error {
		var innerErr error
		if s.useEmbedded {
			result, innerErr = s.queryEmbedded(ctx, query, params)
		} else {
			result, innerErr = s.queryRemote(ctx, query, params)
		}
		return innerErr
	})
	return result, err
}

// queryEmbedded executes a query on the embedded backend
func (s *SurrealDBStorage) queryEmbedded(ctx context.Context, query string, params map[string]interface{}) (*[]QueryResult, error) {
	if s.embeddedDB == nil {
		return nil, fmt.Errorf("embedded database not initialized")
	}

	results, err := s.embeddedDB.Query(query, params)
	if err != nil {
		return nil, err
	}

	// Convert embedded results to QueryResult format
	queryResults := make([]QueryResult, 0)

	// The embedded DB returns []interface{}, we need to convert to the expected format
	if len(results) > 0 {
		// First, check if we have multiple results that are all maps
		// This is the common case for SELECT queries returning multiple rows
		allMaps := true
		for _, r := range results {
			if _, ok := r.(map[string]interface{}); !ok {
				allMaps = false
				break
			}
		}

		if allMaps && len(results) > 0 {
			// All results are maps - collect them all into one QueryResult
			maps := make([]map[string]interface{}, 0, len(results))
			for _, r := range results {
				if m, ok := r.(map[string]interface{}); ok {
					maps = append(maps, m)
				}
			}
			queryResults = append(queryResults, QueryResult{
				Status: "OK",
				Result: maps,
			})
		} else {
			// Try to determine if this is a single result or array of results
			switch v := results[0].(type) {
			case []interface{}:
				// Array of results (e.g., from a single SELECT that returns an array)
				maps := make([]map[string]interface{}, 0, len(v))
				for _, item := range v {
					if m, ok := item.(map[string]interface{}); ok {
						maps = append(maps, m)
					}
				}
				queryResults = append(queryResults, QueryResult{
					Status: "OK",
					Result: maps,
				})
			default:
				// Try to convert all results
				maps := make([]map[string]interface{}, 0)
				for _, result := range results {
					if m, ok := result.(map[string]interface{}); ok {
						maps = append(maps, m)
					} else if arr, ok := result.([]interface{}); ok {
						for _, item := range arr {
							if m, ok := item.(map[string]interface{}); ok {
								maps = append(maps, m)
							}
						}
					}
				}
				queryResults = append(queryResults, QueryResult{
					Status: "OK",
					Result: maps,
				})
			}
		}
	} else {
		// Empty result
		queryResults = append(queryResults, QueryResult{
			Status: "OK",
			Result: []map[string]interface{}{},
		})
	}

	return &queryResults, nil
}

// queryRemote executes a query on the remote backend
func (s *SurrealDBStorage) queryRemote(ctx context.Context, query string, params map[string]interface{}) (*[]QueryResult, error) {
	if s.db == nil {
		return nil, fmt.Errorf("remote database not initialized")
	}

	result, err := surrealdb.Query[[]map[string]interface{}](ctx, s.db, query, params)
	if err != nil {
		return nil, err
	}

	// Convert surrealdb.QueryResult to our QueryResult format
	queryResults := make([]QueryResult, 0)
	if result != nil {
		for _, qr := range *result {
			rows := make([]map[string]interface{}, len(qr.Result))
			for i, row := range qr.Result {
				rows[i] = normalizeRemoteRow(row)
			}
			queryResults = append(queryResults, QueryResult{
				Status: qr.Status,
				Time:   qr.Time,
				Result: rows,
			})
		}
	}

	return &queryResults, nil
}

// create creates a record on either embedded or remote backend
func (s *SurrealDBStorage) create(ctx context.Context, resource string, data interface{}) (interface{}, error) {
	if s.useEmbedded {
		if s.embeddedDB == nil {
			return nil, fmt.Errorf("embedded database not initialized")
		}
		return s.embeddedDB.Create(resource, data)
	}

	if s.db == nil {
		return nil, fmt.Errorf("remote database not initialized")
	}
	return surrealdb.Create[map[string]interface{}](ctx, s.db, resource, data)
}

// update updates a record on either embedded or remote backend
func (s *SurrealDBStorage) update(ctx context.Context, resource string, data interface{}) (interface{}, error) {
	if s.useEmbedded {
		if s.embeddedDB == nil {
			return nil, fmt.Errorf("embedded database not initialized")
		}
		return s.embeddedDB.Update(resource, data)
	}

	if s.db == nil {
		return nil, fmt.Errorf("remote database not initialized")
	}
	return surrealdb.Update[map[string]interface{}](ctx, s.db, resource, data)
}

// delete deletes a record on either embedded or remote backend
func (s *SurrealDBStorage) delete(ctx context.Context, resource string) (interface{}, error) {
	if s.useEmbedded {
		if s.embeddedDB == nil {
			return nil, fmt.Errorf("embedded database not initialized")
		}
		return s.embeddedDB.Delete(resource)
	}

	if s.db == nil {
		return nil, fmt.Errorf("remote database not initialized")
	}
	return surrealdb.Delete[map[string]interface{}](ctx, s.db, resource)
}

// unmarshalResult helps unmarshal results consistently
func unmarshalResult(result interface{}, target interface{}) error {
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("failed to marshal result: %w", err)
	}

	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("failed to unmarshal result: %w", err)
	}

	return nil
}

// normalizeRemoteRow and normalizeRemoteValue bring what surrealdb.go/v2
// decodes into an interface back to the small set of kinds the storage layer
// switches on, so the remote path and the embedded (JSON) path agree:
//
//   - a record id becomes its "table:key" string, as the embedded path returns
//     it and as type::record() accepts it back;
//   - a datetime becomes a time.Time;
//   - every sized integer (cbor.2 decodes int8..uint32 and uint64 into their
//     own kinds) becomes an int64, and every float (float32, and Float16 over
//     cbor.2) a float64.
//
// Doing it once at the query boundary keeps the type switches across the
// package from each having to learn the cbor.2 kinds.
func normalizeRemoteRow(row map[string]interface{}) map[string]interface{} {
	if row == nil {
		return nil
	}
	out := make(map[string]interface{}, len(row))
	for k, v := range row {
		out[k] = normalizeRemoteValue(v)
	}
	return out
}

func normalizeRemoteValue(v interface{}) interface{} {
	switch x := v.(type) {
	case nil:
		return nil
	case map[string]interface{}:
		return normalizeRemoteRow(x)
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, e := range x {
			out[i] = normalizeRemoteValue(e)
		}
		return out
	case models.RecordID:
		return x.String()
	case *models.RecordID:
		if x == nil {
			return nil
		}
		return x.String()
	case models.CustomDateTime:
		return x.Time
	case *models.CustomDateTime:
		if x == nil {
			return nil
		}
		return x.Time
	case models.CustomDuration:
		return x.Duration
	case int8:
		return int64(x)
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case uint8:
		return int64(x)
	case uint16:
		return int64(x)
	case uint32:
		return int64(x)
	case uint:
		if uint64(x) <= math.MaxInt64 {
			return int64(x)
		}
		return uint64(x)
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x)
		}
		return x
	case float32:
		return float64(x)
	case models.Float16:
		return x.Float64()
	case time.Time:
		return x
	default:
		return v
	}
}
