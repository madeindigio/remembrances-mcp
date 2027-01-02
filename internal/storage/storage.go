// Package storage handles the interaction with the underlying database.
package storage

import (
	"context"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// Storage provides a unified interface for all database operations
// supporting the three-level memory architecture: key-value, vector, and graph
type Storage interface {
	// Connection management
	Connect(ctx context.Context) error
	Close() error
	Ping(ctx context.Context) error
	InitializeSchema(ctx context.Context) error

	// Raw query support
	Query(ctx context.Context, query string, params map[string]interface{}) ([]map[string]interface{}, error)

	// Key-Value operations for discrete facts and preferences
	SaveFact(ctx context.Context, userID, key string, value interface{}) error
	GetFact(ctx context.Context, userID, key string) (interface{}, error)
	UpdateFact(ctx context.Context, userID, key string, value interface{}) error
	DeleteFact(ctx context.Context, userID, key string) error
	ListFacts(ctx context.Context, userID string) (map[string]interface{}, error)
	ListFactKeys(ctx context.Context, userID string) ([]string, error)
	ListUserIDs(ctx context.Context, table string) ([]string, error)

	// Vector operations for semantic/RAG storage
	IndexVector(ctx context.Context, userID, content string, embedding []float32, metadata map[string]interface{}) error
	SearchSimilar(ctx context.Context, userID string, queryEmbedding []float32, limit int) ([]VectorResult, error)
	UpdateVector(ctx context.Context, id, userID, content string, embedding []float32, metadata map[string]interface{}) error
	DeleteVector(ctx context.Context, id, userID string) error

	// Graph operations for entities and relationships
	CreateEntity(ctx context.Context, entityType, name string, properties map[string]interface{}) error
	CreateRelationship(ctx context.Context, fromEntity, toEntity, relationshipType string, properties map[string]interface{}) error
	TraverseGraph(ctx context.Context, startEntity, relationshipType string, depth int) ([]GraphResult, error)
	GetEntity(ctx context.Context, entityID string) (*Entity, error)
	DeleteEntity(ctx context.Context, entityID string) error
	ListEntityIDs(ctx context.Context) ([]string, error)

	// Knowledge base operations for markdown documents
	SaveDocument(ctx context.Context, filePath, content string, embedding []float32, metadata map[string]interface{}) error
	SaveDocumentChunks(ctx context.Context, filePath string, chunks []string, embeddings [][]float32, metadata map[string]interface{}) error
	SearchDocuments(ctx context.Context, queryEmbedding []float32, limit int) ([]DocumentResult, error)
	DeleteDocument(ctx context.Context, filePath string) error
	GetDocument(ctx context.Context, filePath string) (*Document, error)
	ListDocumentPaths(ctx context.Context) ([]string, error)

	// Hybrid search combining vector, key-value, and graph queries
	HybridSearch(ctx context.Context, userID string, queryEmbedding []float32, entities []string, limit int) (*HybridSearchResult, error)

	// Event operations for temporal event storage
	SaveEvent(ctx context.Context, userID, subject, content string, embedding []float32, metadata map[string]interface{}) (string, time.Time, error)
	SearchEvents(ctx context.Context, params EventSearchParams) ([]EventSearchResult, error)
	DeleteEvent(ctx context.Context, eventID, userID string) error
	GetEventsBySubject(ctx context.Context, userID, subject string, limit int) ([]Event, error)
}

// VectorResult represents a result from vector similarity search
type VectorResult struct {
	ID         string                 `json:"id"`
	UserID     *string                `json:"user_id,omitempty"`
	Content    string                 `json:"content"`
	Similarity float64                `json:"similarity"`
	Metadata   map[string]interface{} `json:"metadata"`
	CreatedAt  time.Time              `json:"created_at"`
	UpdatedAt  time.Time              `json:"updated_at"`
	// PieceIndex is the search piece that gave Similarity, when it came from
	// a piece of a long memory rather than from its whole-text vector.
	PieceIndex *int `json:"piece_index,omitempty"`
}

// Entity represents a graph node
type Entity struct {
	ID         string                 `json:"id"`
	UserID     *string                `json:"user_id,omitempty"`
	Type       string                 `json:"type"`
	Name       string                 `json:"name"`
	Properties map[string]interface{} `json:"properties"`
	CreatedAt  time.Time              `json:"created_at"`
	UpdatedAt  time.Time              `json:"updated_at"`
}

// Relationship represents a graph edge
type Relationship struct {
	ID         string                 `json:"id"`
	UserID     *string                `json:"user_id,omitempty"`
	From       string                 `json:"from"`
	To         string                 `json:"to"`
	Type       string                 `json:"type"`
	Properties map[string]interface{} `json:"properties"`
	Timestamp  time.Time              `json:"timestamp"`
}

// GraphResult represents a result from graph traversal
type GraphResult struct {
	Entity       *Entity       `json:"entity"`
	Relationship *Relationship `json:"relationship,omitempty"`
	Path         []string      `json:"path"`
	Depth        int           `json:"depth"`
}

// Document represents a knowledge base document
type Document struct {
	ID        string                 `json:"id,omitempty"`
	UserID    *string                `json:"user_id,omitempty"`
	FilePath  string                 `json:"file_path"`
	Content   string                 `json:"content"`
	Embedding []float32              `json:"embedding"`
	Metadata  map[string]interface{} `json:"metadata"`
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
}

// DocumentResult represents a result from document search
type DocumentResult struct {
	Document   *Document `json:"document"`
	Similarity float64   `json:"similarity"`
	Score      float64   `json:"score"`
}

// HybridSearchResult combines results from multiple search types
type HybridSearchResult struct {
	VectorResults []VectorResult         `json:"vector_results"`
	GraphResults  []GraphResult          `json:"graph_results"`
	Facts         map[string]interface{} `json:"facts"`
	TotalResults  int                    `json:"total_results"`
	QueryTime     time.Duration          `json:"query_time"`
}

// ConnectionConfig holds database connection configuration
type ConnectionConfig struct {
	// Remote connection settings
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`

	// Embedded database settings
	DBPath          string `json:"db_path"`
	UseEmbeddedLibs bool   `json:"use_embedded_libs"`
	EmbeddedLibsDir string `json:"embedded_libs_dir"`

	// General settings
	Namespace string        `json:"namespace"`
	Database  string        `json:"database"`
	Timeout   time.Duration `json:"timeout"`
}

// MemoryStats provides statistics about stored memories
type MemoryStats struct {
	KeyValueCount     int   `json:"key_value_count"`
	VectorCount       int   `json:"vector_count"`
	EntityCount       int   `json:"entity_count"`
	RelationshipCount int   `json:"relationship_count"`
	DocumentCount     int   `json:"document_count"`
	EventCount        int   `json:"event_count"`
	TotalSize         int64 `json:"total_size_bytes"`
}

// GetStats returns statistics about stored memories
type StatsProvider interface {
	GetStats(ctx context.Context, userID string) (*MemoryStats, error)
	CountByUserID(ctx context.Context, tableName string) (map[string]int, error)
}

// CodeStorage provides code indexing storage operations
type CodeStorage interface {
	// Project operations
	CreateCodeProject(ctx context.Context, project *treesitter.CodeProject) error
	GetCodeProject(ctx context.Context, projectID string) (*CodeProject, error)
	ListCodeProjects(ctx context.Context) ([]CodeProject, error)
	UpdateProjectStatus(ctx context.Context, projectID string, status treesitter.IndexingStatus) error
	UpdateProjectWatcher(ctx context.Context, projectID string, enabled bool) error
	DeleteCodeProject(ctx context.Context, projectID string) error

	// File operations
	SaveCodeFile(ctx context.Context, file *treesitter.CodeFile) error
	GetCodeFile(ctx context.Context, projectID, filePath string) (*CodeFile, error)
	ListCodeFiles(ctx context.Context, projectID string) ([]CodeFile, error)
	DeleteCodeFile(ctx context.Context, projectID, filePath string) error

	// Symbol operations
	SaveCodeSymbol(ctx context.Context, symbol *treesitter.CodeSymbol) error
	SaveCodeSymbols(ctx context.Context, symbols []*treesitter.CodeSymbol) error
	GetCodeSymbol(ctx context.Context, projectID, namePath string) (*CodeSymbol, error)
	FindSymbolsByName(ctx context.Context, projectID, name string, symbolTypes []treesitter.SymbolType, limit int) ([]CodeSymbol, error)
	FindSymbolsByFile(ctx context.Context, projectID, filePath string) ([]CodeSymbol, error)
	FindChildSymbols(ctx context.Context, projectID, parentID string) ([]CodeSymbol, error)
	SearchSymbolsBySimilarity(ctx context.Context, projectID string, queryEmbedding []float32, symbolTypes []treesitter.SymbolType, limit int) ([]CodeSymbolSearchResult, error)
	DeleteSymbolsByFile(ctx context.Context, projectID, filePath string) error

	// Indexing job operations
	CreateIndexingJob(ctx context.Context, job *treesitter.IndexingJob) (string, error)
	UpdateIndexingJob(ctx context.Context, jobID string, status treesitter.IndexingStatus, progress float64, filesIndexed int, err *string) error
	GetIndexingJob(ctx context.Context, jobID string) (*CodeIndexingJob, error)
	ListActiveIndexingJobs(ctx context.Context) ([]CodeIndexingJob, error)
	GetCodeProjectStats(ctx context.Context, projectID string) (map[string]interface{}, error)

	// Chunk operations (for large symbol semantic search)
	SaveCodeChunk(ctx context.Context, chunk *CodeChunk) error
	SaveCodeChunks(ctx context.Context, chunks []*CodeChunk) error
	DeleteChunksBySymbol(ctx context.Context, symbolID string) error
	DeleteChunksByFile(ctx context.Context, projectID, filePath string) error
	GetChunksBySymbol(ctx context.Context, symbolID string) ([]CodeChunk, error)
	SearchChunksBySimilarity(ctx context.Context, projectID string, queryEmbedding []float32, limit int) ([]CodeChunkSearchResult, error)
}

// CodeSymbolLookup is the scoped symbol lookup the MCP code tools use instead
// of raw SurrealQL through Query.
//
// Like ChangeLister it is a standalone interface rather than a member of
// CodeStorage: the wrappers in modules/commercial implement FullStorage by
// listing every method, so folding new methods into CodeStorage would break
// them in a tree this change cannot touch. Consumers assert for it and fail
// closed when it is missing. Folding it into CodeStorage is a follow-up, once
// MergedStorage and SyncedStorage forward it.
type CodeSymbolLookup interface {
	// GetCodeSymbolByID returns the symbol with this record id when it
	// belongs to projectID and is visible to the caller, and nil otherwise.
	GetCodeSymbolByID(ctx context.Context, projectID, symbolID string) (*CodeSymbol, error)

	// FindCodeSymbols returns the visible symbols of a project matching q.
	FindCodeSymbols(ctx context.Context, q CodeSymbolQuery) ([]CodeSymbol, error)
}

// FactSharing tells which of the caller's own facts hide another one: a fact
// with the same key in a scope the caller also reads. GetFact and ListFacts
// answer with the caller's own. Standalone for the same reason as
// CodeSymbolLookup.
type FactSharing interface {
	// SharedFactKeys returns the sorted keys that are both in the caller's
	// write scope and in another readable one. key limits it to one key, ""
	// looks at all. userID is a legacy label, consulted only when the context
	// carries no principal.
	SharedFactKeys(ctx context.Context, userID, key string) ([]string, error)
}

// RecentActivityLister lists what a caller touched most recently, for
// last_to_remember. Standalone for the same reason as CodeSymbolLookup.
type RecentActivityLister interface {
	// ListRecentEntities returns the most recently updated visible entities.
	// userID is a legacy label, consulted only when the context carries no
	// principal.
	ListRecentEntities(ctx context.Context, userID string, limit int) ([]Entity, error)

	// ListRecentDocumentPaths returns the file paths of the most recently
	// updated visible knowledge base rows.
	ListRecentDocumentPaths(ctx context.Context, limit int) ([]string, error)
}

// Combined interface that includes stats
type StorageWithStats interface {
	Storage
	StatsProvider
}

// Combined interface that includes stats and code storage
type FullStorage interface {
	Storage
	StatsProvider
	CodeStorage
}

// PieceStorage is implemented by storages that keep the search-piece vectors
// of long memories and events (docs/adr/multi-piece-embeddings.md). pieces
// holds one vector per piece in text order; nil or empty means the text fits
// one piece and the call is the plain IndexVector, UpdateVector or SaveEvent.
type PieceStorage interface {
	IndexVectorPieces(ctx context.Context, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error
	UpdateVectorPieces(ctx context.Context, id, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error
	SaveEventPieces(ctx context.Context, userID, subject, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) (string, time.Time, error)
}

// IndexVectorWithPieces stores a memory with its piece vectors when st keeps
// pieces, and as a plain IndexVector otherwise (the memory is then found by
// its whole-text vector only).
func IndexVectorWithPieces(ctx context.Context, st Storage, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error {
	if ps, ok := st.(PieceStorage); ok && len(pieces) > 0 {
		return ps.IndexVectorPieces(ctx, userID, content, embedding, pieces, metadata)
	}
	return st.IndexVector(ctx, userID, content, embedding, metadata)
}

// UpdateVectorWithPieces is UpdateVector with piece vectors. It always goes
// through UpdateVectorPieces when st keeps pieces, even with none, so the
// pieces of the previous text are invalidated.
func UpdateVectorWithPieces(ctx context.Context, st Storage, id, userID, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) error {
	if ps, ok := st.(PieceStorage); ok {
		return ps.UpdateVectorPieces(ctx, id, userID, content, embedding, pieces, metadata)
	}
	return st.UpdateVector(ctx, id, userID, content, embedding, metadata)
}

// SaveEventWithPieces is SaveEvent with piece vectors.
func SaveEventWithPieces(ctx context.Context, st Storage, userID, subject, content string, embedding []float32, pieces [][]float32, metadata map[string]interface{}) (string, time.Time, error) {
	if ps, ok := st.(PieceStorage); ok && len(pieces) > 0 {
		return ps.SaveEventPieces(ctx, userID, subject, content, embedding, pieces, metadata)
	}
	return st.SaveEvent(ctx, userID, subject, content, embedding, metadata)
}
