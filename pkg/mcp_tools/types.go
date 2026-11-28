package mcp_tools

import (
	"bytes"
	"encoding/json"
)

// FlexibleObject captures dynamic metadata/properties with JSON marshalling helpers.
type FlexibleObject map[string]interface{}

// UnmarshalJSON decodes arbitrary JSON objects while preserving number precision.
func (f *FlexibleObject) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()

	raw := make(map[string]interface{})
	if err := decoder.Decode(&raw); err != nil {
		return err
	}

	*f = FlexibleObject(raw)
	return nil
}

// MarshalJSON re-encodes the dynamic object.
func (f FlexibleObject) MarshalJSON() ([]byte, error) {
	if f == nil {
		return []byte("null"), nil
	}
	return json.Marshal(map[string]interface{}(f))
}

// AsMap returns the underlying map for storage operations.
func (f FlexibleObject) AsMap() map[string]interface{} {
	if f == nil {
		return nil
	}
	return map[string]interface{}(f)
}

// Tool input structs
type SaveFactInput struct {
	UserID string `json:"user_id"`
	Key    string `json:"key"`
	Value  string `json:"value"`
}

type GetFactInput struct {
	UserID string `json:"user_id"`
	Key    string `json:"key"`
}

type ListFactsInput struct {
	UserID string `json:"user_id"`
}

type DeleteFactInput struct {
	UserID string `json:"user_id"`
	Key    string `json:"key"`
}

type AddVectorInput struct {
	UserID   string         `json:"user_id"`
	Content  string         `json:"content"`
	Metadata FlexibleObject `json:"metadata,omitempty"`
}

type SearchVectorsInput struct {
	UserID string `json:"user_id"`
	Query  string `json:"query"`
	Limit  int    `json:"limit,omitempty"`
}

type UpdateVectorInput struct {
	ID       string         `json:"id"`
	UserID   string         `json:"user_id"`
	Content  string         `json:"content"`
	Metadata FlexibleObject `json:"metadata,omitempty"`
}

type DeleteVectorInput struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
}

type CreateEntityInput struct {
	EntityType string         `json:"entity_type"`
	Name       string         `json:"name"`
	Properties FlexibleObject `json:"properties,omitempty"`
}

type CreateRelationshipInput struct {
	FromEntity       string         `json:"from_entity"`
	ToEntity         string         `json:"to_entity"`
	RelationshipType string         `json:"relationship_type"`
	Properties       FlexibleObject `json:"properties,omitempty"`
}

type TraverseGraphInput struct {
	StartEntity      string `json:"start_entity"`
	RelationshipType string `json:"relationship_type,omitempty"`
	Depth            int    `json:"depth,omitempty"`
}

type GetEntityInput struct {
	EntityID string `json:"entity_id"`
}

type AddDocumentInput struct {
	FilePath string         `json:"file_path" description:"Document path relative to the KB root; '.md' is appended when it has no extension"`
	Content  string         `json:"content" description:"Full markdown text; a leading YAML front matter block is honoured"`
	Metadata FlexibleObject `json:"metadata,omitempty" description:"Optional caller metadata stored with the document"`
	Tags     []string       `json:"tags,omitempty" description:"Tags; when given they replace the front matter tags ('a/b' is hierarchical)"`
	Virtual  bool           `json:"virtual,omitempty" description:"Store the document without writing a file under the KB directory"`
}

type SearchDocumentsInput struct {
	Query               string   `json:"query" description:"Natural language query"`
	Limit               int      `json:"limit,omitempty" description:"Maximum results (default 10, max 100)"`
	Tags                []string `json:"tags,omitempty" description:"Only documents with these tags (a parent tag matches its children)"`
	TagsMode            string   `json:"tags_mode,omitempty" description:"any (default) or all"`
	PathPrefix          string   `json:"path_prefix,omitempty" description:"Only documents whose path starts with this prefix"`
	Since               string   `json:"since,omitempty" description:"Only documents updated at or after this date (RFC3339 or YYYY-MM-DD)"`
	Until               string   `json:"until,omitempty" description:"Only documents updated at or before this date (RFC3339, or YYYY-MM-DD for the whole day)"`
	Sort                string   `json:"sort,omitempty" description:"relevance (default), updated or created"`
	RecencyHalfLifeDays float64  `json:"recency_half_life_days,omitempty" description:"Relevance only: halve the score every N days of document age"`
	IncludeOutdated     bool     `json:"include_outdated,omitempty" description:"Also return outdated and superseded documents, flagged"`
	GroupByDocument     *bool    `json:"group_by_document,omitempty" description:"Best chunk per document (default true); false returns chunks"`
}

type GetDocumentInput struct {
	FilePath string `json:"file_path" description:"Document path"`
}

type DeleteDocumentInput struct {
	FilePath string `json:"file_path" description:"Document path"`
}

type UpdateDocumentMetadataInput struct {
	FilePath     string    `json:"file_path" description:"Document path"`
	Tags         *[]string `json:"tags,omitempty" description:"Replace the tags (empty list clears them)"`
	Aliases      *[]string `json:"aliases,omitempty" description:"Replace the aliases (names wiki links can use)"`
	Title        *string   `json:"title,omitempty" description:"Replace the title (empty string clears it)"`
	Status       *string   `json:"status,omitempty" description:"active, draft, outdated or superseded"`
	SupersededBy *string   `json:"superseded_by,omitempty" description:"Path or slug of the newer document (empty string clears it)"`
	ValidUntil   *string   `json:"valid_until,omitempty" description:"Date after which the document counts as outdated (RFC3339 or YYYY-MM-DD; empty string clears it)"`
	ReviewBy     *string   `json:"review_by,omitempty" description:"Date after which results are flagged stale (RFC3339 or YYYY-MM-DD; empty string clears it)"`
	Reason       *string   `json:"reason,omitempty" description:"Why the status changed (recorded with the status change)"`
}

type MarkOutdatedInput struct {
	FilePath     string `json:"file_path" description:"Document path"`
	SupersededBy string `json:"superseded_by,omitempty" description:"Path or slug of the newer document; sets status superseded instead of outdated"`
	Reason       string `json:"reason,omitempty" description:"Why the document is outdated"`
}

type RelatedDocumentsInput struct {
	FilePath string `json:"file_path,omitempty" description:"Document path; omit it to list wanted (unresolved) link targets"`
	Limit    int    `json:"limit,omitempty" description:"Maximum results (default 10)"`
}

type ListDocumentsInput struct {
	Tags            []string `json:"tags,omitempty" description:"Only documents with these tags (a parent tag matches its children)"`
	TagsMode        string   `json:"tags_mode,omitempty" description:"any (default) or all"`
	PathPrefix      string   `json:"path_prefix,omitempty" description:"Only documents whose path starts with this prefix"`
	Since           string   `json:"since,omitempty" description:"Only documents updated at or after this date (RFC3339 or YYYY-MM-DD)"`
	Until           string   `json:"until,omitempty" description:"Only documents updated at or before this date (RFC3339, or YYYY-MM-DD for the whole day)"`
	Sort            string   `json:"sort,omitempty" description:"updated (default), created or path"`
	IncludeOutdated bool     `json:"include_outdated,omitempty" description:"Also list outdated and superseded documents, flagged"`
	Limit           int      `json:"limit,omitempty" description:"Maximum results (default 50, max 500)"`
}

type HybridSearchInput struct {
	UserID   string   `json:"user_id"`
	Query    string   `json:"query"`
	Entities []string `json:"entities,omitempty"`
	Limit    int      `json:"limit,omitempty"`
}

type GetStatsInput struct {
	UserID string `json:"user_id"`
}

type ToRememberInput struct {
	UserID  string `json:"user_id"`
	Content string `json:"content"`
}

type LastToRememberInput struct {
	UserID string `json:"user_id"`
}

// Event tool input structs
type SaveEventInput struct {
	UserID   string         `json:"user_id" jsonschema:"required,description=Project or user identifier"`
	Subject  string         `json:"subject" jsonschema:"required,description=Semantic subject/category for the event (e.g. 'conversation:session_1' or 'log:build')"`
	Content  string         `json:"content" jsonschema:"required,description=Event content or message"`
	Metadata FlexibleObject `json:"metadata,omitempty" jsonschema:"description=Optional additional metadata"`
}

type SearchEventsInput struct {
	UserID     string `json:"user_id" jsonschema:"required,description=Project or user identifier"`
	Subject    string `json:"subject,omitempty" jsonschema:"description=Filter by subject"`
	Query      string `json:"query,omitempty" jsonschema:"description=Text or semantic query"`
	FromDate   string `json:"from_date,omitempty" jsonschema:"description=Start date (RFC3339 format)"`
	ToDate     string `json:"to_date,omitempty" jsonschema:"description=End date (RFC3339 format)"`
	LastHours  int    `json:"last_hours,omitempty" jsonschema:"description=Get events from last N hours"`
	LastDays   int    `json:"last_days,omitempty" jsonschema:"description=Get events from last N days"`
	LastMonths int    `json:"last_months,omitempty" jsonschema:"description=Get events from last N months"`
	Limit      int    `json:"limit,omitempty" jsonschema:"description=Maximum results (default 50)"`
}

const (
	errParseArgs         = "failed to parse arguments: %w"
	errGenEmbedding      = "failed to generate embedding: %w"
	errGenQueryEmbedding = "failed to generate query embedding: %w"
)
