package storage

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// Event represents a temporal event with semantic search support
type Event struct {
	ID        string                 `json:"id"`
	UserID    string                 `json:"user_id"`
	Subject   string                 `json:"subject"`
	Content   string                 `json:"content"`
	Embedding []float32              `json:"embedding,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
}

// EventSearchParams defines parameters for searching events
type EventSearchParams struct {
	UserID     string     // Required: project/user identifier
	Subject    string     // Optional: filter by subject
	Query      string     // Optional: text query for BM25 search
	Embedding  []float32  // Optional: query embedding for vector search
	FromDate   *time.Time // Optional: start date
	ToDate     *time.Time // Optional: end date
	LastHours  *int       // Optional: last N hours
	LastDays   *int       // Optional: last N days
	LastMonths *int       // Optional: last N months
	Limit      int        // Max results (default 50)
}

// EventSearchResult represents a search result with relevance score
type EventSearchResult struct {
	Event     Event   `json:"event"`
	Relevance float64 `json:"relevance"`
}

// SaveEvent stores a new event with embedding for semantic search, in the
// caller's write scope.
func (s *SurrealDBStorage) SaveEvent(ctx context.Context, userID, subject, content string, embedding []float32, metadata map[string]interface{}) (string, time.Time, error) {
	return s.SaveEventPieces(ctx, userID, subject, content, embedding, nil, metadata)
}

// SaveEventPieces is SaveEvent with the search-piece vectors of a long event,
// stored on the row in piece_embeddings (docs/adr/multi-piece-embeddings.md).
// With no pieces the row is exactly what SaveEvent writes.
func (s *SurrealDBStorage) SaveEventPieces(ctx context.Context, userID, subject, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) (string, time.Time, error) {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return "", time.Time{}, err
	}
	if metadata == nil {
		metadata = map[string]interface{}{}
	}

	pieceField := ""
	var pieceVecs [][]float64
	if len(pieces) > 0 {
		pieceField = "\n\t\t\t" + migrations.EventPieceField + ": $piece_embeddings,"
		pieceVecs = make([][]float64, len(pieces))
		for i, p := range pieces {
			pieceVecs[i] = normalizeEmbedding(p)
		}
	}

	query := fmt.Sprintf(`
		CREATE events CONTENT {
			%suser_id: $user_id,
			subject: $subject,
			content: $content,
			embedding: $embedding,%s
			metadata: $metadata,
			created_at: time::now(),
			content_hash: %s
		}`, t.contentFields(), pieceField, migrations.ContentHashSurrealExpr("$content"))

	params := t.params(map[string]interface{}{
		"subject": subject,
		"content": content,
		// Pad or truncate to the configured vector width: SurrealDB 3.x reads
		// array<float, N> as exactly N elements.
		"embedding": normalizeEmbedding(embedding),
		"metadata":  metadata,
		"user_id":   t.Principal().LegacyUserID,
	})
	if pieceVecs != nil {
		params["piece_embeddings"] = pieceVecs
	}

	var result *[]QueryResult
	if c := WriteCompanionFromContext(ctx); c != nil || len(pieces) > feedLeaseRows {
		commit := s.commitWithCompanion
		if len(pieces) > feedLeaseRows {
			commit = func(ctx context.Context, c *WriteCompanion, w companionWrite, params map[string]interface{}) ([]map[string]interface{}, error) {
				return s.writeWithLease(ctx, t, []string{t.p.WriteScope}, c, w, params)
			}
		}
		rows, err := commit(ctx, c, companionWrite{rows: query}, params)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("failed to save event: %w", err)
		}
		result = &[]QueryResult{{Status: "OK", Result: rows}}
	} else if result, err = s.query(ctx, query+" RETURN id, created_at", params); err != nil {
		return "", time.Time{}, fmt.Errorf("failed to save event: %w", err)
	}

	// Extract ID and created_at from result
	if result != nil && len(*result) > 0 {
		queryResult := (*result)[0]
		if queryResult.Status == "OK" && len(queryResult.Result) > 0 {
			rec := queryResult.Result[0]
			eventID, err := RecordIDString(rec["id"])
			if err != nil {
				return "", time.Time{}, fmt.Errorf("failed to read the saved event id: %w", err)
			}
			createdAt := getTime(rec, "created_at")
			if createdAt.IsZero() {
				createdAt = time.Now()
			}

			slog.Debug("Event saved", "id", eventID, "subject", subject, "principal", t.Principal().String())
			return eventID, createdAt, nil
		}
	}

	return "", time.Time{}, fmt.Errorf("failed to save event: no result returned")
}

// The events hybrid ranking, re-tuned for SurrealDB 4 (A3).
//
// SurrealDB 4 changed BM25 so that every matching term weighs above zero, and
// its scores are larger and unbounded (in the ranking fixtures 2 to 3 for a
// two-term match where 3.x gave 1.3 to 1.7). Added raw to a cosine in [0,1]
// they swamped it: on 4.0 a document sharing one query word with cosine 0.5
// outranked an exact semantic match, and a lexical-only match (cosine 0)
// almost tied the document that matched both ways.
//
// The score is therefore saturated to [0,1) with s/(s+1) before weighting,
// which keeps the BM25 order and makes the weights mean the same on 3.x and
// 4.x, and the semantic side carries more of the weight, because the
// embedding is what captures meaning and BM25 is a boost for exact terms.
// events_ranking_integration_test.go pins the resulting order on both
// majors. The cosine floor of the candidate filter is unchanged: the fixtures
// show it admits the partial semantic match (0.5) and excludes the noise (0).
const (
	eventsLexicalWeight  = 0.4
	eventsSemanticWeight = 0.6
	eventsCosineFloor    = 0.3
	// bm25Normalised is search::score(1) saturated to [0,1).
	bm25Normalised = "(search::score(1) / (search::score(1) + 1))"
)

// eventsCosine is an event's semantic similarity to $query_embedding: the
// best of its whole-text vector and its piece vectors (v18). An event
// without pieces scores its whole-text cosine, as before.
var eventsCosine = "math::max(array::concat([" + zeroSafeCosine("embedding", "query_embedding") + "], " +
	"array::map(piece_embeddings ?? [], |$e| " + zeroSafeCosine("$e", "query_embedding") + ")))"

// SearchEvents performs hybrid search on events with temporal filtering,
// restricted to the caller's visible scopes.
//
// params.UserID is the legacy ownership label: it selects the legacy principal
// when the context carries none, and is ignored outright when it does.
func (s *SurrealDBStorage) SearchEvents(ctx context.Context, params EventSearchParams) ([]EventSearchResult, error) {
	t, err := s.scope(ctx, params.UserID)
	if err != nil {
		return nil, err
	}

	if params.Limit <= 0 {
		params.Limit = 50
	}

	// Calculate date filters from relative time offsets
	var fromDate, toDate *time.Time
	now := time.Now()

	if params.LastHours != nil && *params.LastHours > 0 {
		t := now.Add(-time.Duration(*params.LastHours) * time.Hour)
		fromDate = &t
	} else if params.LastDays != nil && *params.LastDays > 0 {
		t := now.AddDate(0, 0, -*params.LastDays)
		fromDate = &t
	} else if params.LastMonths != nil && *params.LastMonths > 0 {
		t := now.AddDate(0, -*params.LastMonths, 0)
		fromDate = &t
	}

	if params.FromDate != nil {
		fromDate = params.FromDate
	}
	if params.ToDate != nil {
		toDate = params.ToDate
	}

	// Determine search mode
	hasQuery := params.Query != "" && params.Embedding != nil
	hasTextOnly := params.Query != "" && params.Embedding == nil
	hasVectorOnly := params.Embedding != nil && params.Query == ""

	var query string
	queryParams := map[string]interface{}{
		"limit": params.Limit,
	}

	// Conditions beyond the tenant clauses, which tenancy.where prepends.
	var conditions []string

	if params.Subject != "" {
		conditions = append(conditions, "subject = $subject")
		queryParams["subject"] = params.Subject
	}

	if fromDate != nil {
		// Use SurrealQL datetime cast for proper index usage
		conditions = append(conditions, "created_at >= <datetime>$from_date")
		queryParams["from_date"] = fromDate.UTC().Truncate(time.Second).Format(time.RFC3339)
	}

	if toDate != nil {
		// Use SurrealQL datetime cast for proper index usage
		conditions = append(conditions, "created_at <= <datetime>$to_date")
		queryParams["to_date"] = toDate.UTC().Truncate(time.Second).Format(time.RFC3339)
	}

	whereClause := t.where(conditions...)

	if hasQuery {
		// Hybrid search: combine BM25 text score and vector similarity
		queryParams["query_embedding"] = normalizeEmbedding(params.Embedding)
		queryParams["text_query"] = params.Query

		query = fmt.Sprintf(`
			SELECT 
				id, user_id, subject, content, metadata, created_at,
				(%s * %g + %s * %g) AS relevance
			FROM events
			%s
			AND (content @1@ $text_query OR %s > %g)
			ORDER BY relevance DESC, id
			LIMIT $limit
		`, bm25Normalised, eventsLexicalWeight, eventsCosine, eventsSemanticWeight, whereClause, eventsCosine, eventsCosineFloor)
	} else if hasTextOnly {
		return s.searchEventsByText(ctx, t, params, whereClause, queryParams)
	} else if hasVectorOnly {
		// Vector-only search
		queryParams["query_embedding"] = normalizeEmbedding(params.Embedding)

		query = fmt.Sprintf(`
			SELECT 
				id, user_id, subject, content, metadata, created_at,
				%s AS relevance
			FROM events
			%s
			ORDER BY relevance DESC, id
			LIMIT $limit
		`, eventsCosine, whereClause)
	} else {
		// No search query - just filter and order by recency
		query = fmt.Sprintf(`
			SELECT 
				id, user_id, subject, content, metadata, created_at,
				1.0 AS relevance
			FROM events
			%s
			ORDER BY created_at DESC
			LIMIT $limit
		`, whereClause)
	}

	result, err := s.query(ctx, query, t.params(queryParams))
	if err != nil {
		return nil, fmt.Errorf("failed to search events: %w", err)
	}

	return s.parseEventResults(result)
}

// searchEventsByText is the search without an embedding. Events that carry
// every term of the query come first, and the ones that share only some of
// them fill what is left of the limit: a question rarely repeats every word of
// the event that answers it, and without an embedding nothing else would find
// it.
//
// The two are separate queries because one BM25 order cannot keep that
// promise: it also weighs length and frequency, so a short event with one of
// the terms can outrank a long one with all of them. The hybrid search needs
// no second query, because there the embedding recovers the partial matches.
func (s *SurrealDBStorage) searchEventsByText(ctx context.Context, t *tenancy, params EventSearchParams,
	whereClause string, queryParams map[string]interface{}) ([]EventSearchResult, error) {
	queryParams["text_query"] = params.Query

	search := func(operator string) ([]EventSearchResult, error) {
		result, err := s.query(ctx, fmt.Sprintf(`
			SELECT 
				id, user_id, subject, content, metadata, created_at,
				%s AS relevance
			FROM events
			%s
			AND content %s $text_query
			ORDER BY relevance DESC, id
			LIMIT $limit
		`, bm25Normalised, whereClause, operator), t.params(queryParams))
		if err != nil {
			return nil, fmt.Errorf("failed to search events: %w", err)
		}
		return s.parseEventResults(result)
	}

	found, err := search("@1@")
	if err != nil || len(found) >= params.Limit {
		return found, err
	}
	partial, err := search("@1,OR@")
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(found))
	for _, r := range found {
		seen[r.Event.ID] = true
	}
	for _, r := range partial {
		if len(found) >= params.Limit {
			break
		}
		if !seen[r.Event.ID] {
			found = append(found, r)
		}
	}
	return found, nil
}

// parseEventResults converts query results to EventSearchResult slice
func (s *SurrealDBStorage) parseEventResults(result *[]QueryResult) ([]EventSearchResult, error) {
	if result == nil || len(*result) == 0 {
		return []EventSearchResult{}, nil
	}

	var results []EventSearchResult
	for _, qr := range *result {
		if qr.Status != "OK" {
			continue
		}
		for _, rec := range qr.Result {
			event := Event{}

			id, err := RecordIDString(rec["id"])
			if err != nil {
				return nil, fmt.Errorf("event id: %w", err)
			}
			event.ID = id
			if userID, ok := rec["user_id"].(string); ok {
				event.UserID = userID
			}
			if subject, ok := rec["subject"].(string); ok {
				event.Subject = subject
			}
			if content, ok := rec["content"].(string); ok {
				event.Content = content
			}
			if metadata, ok := rec["metadata"].(map[string]interface{}); ok {
				event.Metadata = metadata
			}
			// A string on the embedded (JSON) path, a time.Time on the remote one.
			event.CreatedAt = getTime(rec, "created_at")

			// A search without a relevance column ranks every hit equally.
			relevance := 1.0
			if raw, ok := rec["relevance"]; ok && raw != nil {
				if relevance, err = ToFloat64(raw); err != nil {
					return nil, fmt.Errorf("event %s: relevance: %w", id, err)
				}
			}

			results = append(results, EventSearchResult{
				Event:     event,
				Relevance: relevance,
			})
		}
	}

	return results, nil
}

// DeleteEvent invalidates an event the caller can see. Events are append-only
// temporal records, so the row is never removed: the tombstone is what the
// RM-9 feed shows a consumer.
func (s *SurrealDBStorage) DeleteEvent(ctx context.Context, eventID, userID string) error {
	t, err := s.scope(ctx, userID)
	if err != nil {
		return err
	}

	key, ok := keyOfTable(eventID, "events")
	if !ok {
		return fmt.Errorf("invalid event id %q: expected events:<key>", eventID)
	}
	if err := s.requireWritable(ctx, t, "events", "id = type::record('events', $id_key)", map[string]interface{}{"id_key": key}); err != nil {
		return err
	}
	own := map[string]interface{}{"id_key": key}
	lease, err := s.leaseForRows(ctx, t, 0, "events", fmt.Sprintf("id = type::record('events', $id_key) AND array::len(%s ?? []) > %d",
		migrations.EventPieceField, feedLeaseEventPieces), own)
	if err != nil {
		return err
	}
	query := fmt.Sprintf("UPDATE events SET %s %s", t.invalidateSet(),
		t.whereWritable("id = type::record('events', $id_key)"))
	if err := s.commit(ctx, t, lease, companionWrite{rows: query}, query, t.params(own)); err != nil {
		return fmt.Errorf("failed to delete event: %w", err)
	}

	return nil
}

// GetEventsBySubject retrieves all events for a subject (useful for conversation history)
func (s *SurrealDBStorage) GetEventsBySubject(ctx context.Context, userID, subject string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}

	t, err := s.scope(ctx, userID)
	if err != nil {
		return nil, err
	}

	query := fmt.Sprintf(`
		SELECT id, user_id, subject, content, metadata, created_at
		FROM events
		%s
		ORDER BY created_at ASC
		LIMIT $limit
	`, t.where("subject = $subject"))
	params := t.params(map[string]interface{}{
		"subject": subject,
		"limit":   limit,
	})

	result, err := s.query(ctx, query, params)
	if err != nil {
		return nil, fmt.Errorf("failed to get events by subject: %w", err)
	}

	searchResults, err := s.parseEventResults(result)
	if err != nil {
		return nil, err
	}

	events := make([]Event, len(searchResults))
	for i, sr := range searchResults {
		events[i] = sr.Event
	}

	return events, nil
}
