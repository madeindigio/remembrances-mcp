// Package mcp_tools provides the tool definitions for the MCP server.
package mcp_tools

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/madeindigio/remembrances-mcp/v2/internal/indexer"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	mcpserver "github.com/ThinkInAIXYZ/go-mcp/server"
)

// ToolManager manages all MCP tools for the remembrances server
type ToolManager struct {
	storage           storage.StorageWithStats
	embedder          embedder.Embedder
	codeEmbedder      embedder.Embedder // Embedder for code indexing (may be same as default)
	knowledgeBasePath string            // Path to knowledge base directory for markdown files
	kbChunkSize       int               // Chunk size used by kb_* tools when embedding long documents
	kbChunkOverlap    int               // Overlap used by kb_* tools when embedding long documents
	// principalResolver installs the caller identity in the context of every
	// tool call (RM-10). Nil means the context is left untouched and the
	// storage layer applies its own rule. See principal.go.
	principalResolver ToolPrincipalResolver
}

// NewToolManager creates a new tool manager
func NewToolManager(storage storage.StorageWithStats, embedder embedder.Embedder, knowledgeBasePath string) *ToolManager {
	return &ToolManager{
		storage:           storage,
		embedder:          embedder,
		codeEmbedder:      embedder, // Default to same embedder for backwards compatibility
		knowledgeBasePath: knowledgeBasePath,
		kbChunkSize:       800,
		kbChunkOverlap:    100,
	}
}

// NewToolManagerWithCodeEmbedder creates a new tool manager with a separate code embedder
func NewToolManagerWithCodeEmbedder(storage storage.StorageWithStats, embedder embedder.Embedder, codeEmbedder embedder.Embedder, knowledgeBasePath string) *ToolManager {
	return &ToolManager{
		storage:           storage,
		embedder:          embedder,
		codeEmbedder:      codeEmbedder,
		knowledgeBasePath: knowledgeBasePath,
		kbChunkSize:       800,
		kbChunkOverlap:    100,
	}
}

// SetKBChunking configures chunking behavior for kb_* tools.
// Values <= 0 fall back to safe defaults.
func (tm *ToolManager) SetKBChunking(chunkSize, chunkOverlap int) {
	if chunkSize <= 0 {
		tm.kbChunkSize = 800
	} else {
		tm.kbChunkSize = chunkSize
	}
	if chunkOverlap < 0 {
		tm.kbChunkOverlap = 200
	} else {
		tm.kbChunkOverlap = chunkOverlap
	}
}

// GetCodeEmbedder returns the embedder used for code indexing
func (tm *ToolManager) GetCodeEmbedder() embedder.Embedder {
	return tm.codeEmbedder
}

// RegisterTools registers all MCP tools with the server
func (tm *ToolManager) RegisterTools(srv *mcpserver.Server) error {
	reg := func(name string, tool *protocol.Tool, handler func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error {
		if tool == nil {
			return fmt.Errorf("tool %s creation returned nil", name)
		}
		srv.RegisterTool(tool, handler)
		return nil
	}

	if err := tm.RegisterToolsWith(reg); err != nil {
		return err
	}

	slog.Info("Successfully registered all MCP tools")
	return nil
}

// RegisterToolsWith registers all MCP tools using a provided registration callback.
// This allows callers (like module systems) to collect tools without a server.
func (tm *ToolManager) RegisterToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	if err := tm.registerRemembranceTools(reg); err != nil {
		return err
	}
	if err := tm.registerVectorTools(reg); err != nil {
		return err
	}
	if err := tm.registerGraphTools(reg); err != nil {
		return err
	}
	if err := tm.registerKBTools(reg); err != nil {
		return err
	}
	if err := tm.registerRememberTools(reg); err != nil {
		return err
	}
	if err := tm.registerMiscTools(reg); err != nil {
		return err
	}
	if err := tm.registerEventTools(reg); err != nil {
		return err
	}

	return nil
}

// RegisterFactToolsWith registers fact tools (save/get/list/delete fact).
func (tm *ToolManager) RegisterFactToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerRemembranceTools(reg)
}

// RegisterVectorToolsWith registers vector tools (add/search/update/delete vector).
func (tm *ToolManager) RegisterVectorToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerVectorTools(reg)
}

// RegisterGraphToolsWith registers knowledge graph tools (entities/relationships/traverse/get).
func (tm *ToolManager) RegisterGraphToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerGraphTools(reg)
}

// RegisterKBToolsWith registers knowledge base tools.
func (tm *ToolManager) RegisterKBToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerKBTools(reg)
}

// RegisterRememberToolsWith registers remember tools (to_remember/last_to_remember).
func (tm *ToolManager) RegisterRememberToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerRememberTools(reg)
}

// RegisterEventToolsWith registers event tools.
func (tm *ToolManager) RegisterEventToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerEventTools(reg)
}

// RegisterMiscToolsWith registers misc tools (hybrid_search/get_stats/how_to_use).
func (tm *ToolManager) RegisterMiscToolsWith(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	reg = tm.withPrincipal(reg)
	return tm.registerMiscTools(reg)
}

// registration helper groups keep RegisterTools small and readable
func (tm *ToolManager) registerRemembranceTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("save_fact", tm.saveFactTool(), tm.saveFactHandler); err != nil {
		return err
	}
	if err := reg("get_fact", tm.getFactTool(), tm.getFactHandler); err != nil {
		return err
	}
	if err := reg("list_facts", tm.listFactsTool(), tm.listFactsHandler); err != nil {
		return err
	}
	if err := reg("delete_fact", tm.deleteFactTool(), tm.deleteFactHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerVectorTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("add_vector", tm.addVectorTool(), tm.addVectorHandler); err != nil {
		return err
	}
	if err := reg("search_vectors", tm.searchVectorsTool(), tm.searchVectorsHandler); err != nil {
		return err
	}
	if err := reg("update_vector", tm.updateVectorTool(), tm.updateVectorHandler); err != nil {
		return err
	}
	if err := reg("delete_vector", tm.deleteVectorTool(), tm.deleteVectorHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerGraphTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("create_entity", tm.createEntityTool(), tm.createEntityHandler); err != nil {
		return err
	}
	if err := reg("create_relationship", tm.createRelationshipTool(), tm.createRelationshipHandler); err != nil {
		return err
	}
	if err := reg("traverse_graph", tm.traverseGraphTool(), tm.traverseGraphHandler); err != nil {
		return err
	}
	if err := reg("get_entity", tm.getEntityTool(), tm.getEntityHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerKBTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("kb_add_document", tm.addDocumentTool(), tm.addDocumentHandler); err != nil {
		return err
	}
	if err := reg("kb_search_documents", tm.searchDocumentsTool(), tm.searchDocumentsHandler); err != nil {
		return err
	}
	if err := reg("kb_get_document", tm.getDocumentTool(), tm.getDocumentHandler); err != nil {
		return err
	}
	if err := reg("kb_delete_document", tm.deleteDocumentTool(), tm.deleteDocumentHandler); err != nil {
		return err
	}
	if err := reg("kb_update_document_metadata", tm.updateDocumentMetadataTool(), tm.updateDocumentMetadataHandler); err != nil {
		return err
	}
	if err := reg("kb_mark_outdated", tm.markOutdatedTool(), tm.markOutdatedHandler); err != nil {
		return err
	}
	if err := reg("kb_related_documents", tm.relatedDocumentsTool(), tm.relatedDocumentsHandler); err != nil {
		return err
	}
	if err := reg("kb_list_documents", tm.listDocumentsTool(), tm.listDocumentsHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerRememberTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("to_remember", tm.toRememberTool(), tm.toRememberHandler); err != nil {
		return err
	}
	if err := reg("last_to_remember", tm.lastToRememberTool(), tm.lastToRememberHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerMiscTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("hybrid_search", tm.hybridSearchTool(), tm.hybridSearchHandler); err != nil {
		return err
	}
	if err := reg("get_stats", tm.getStatsTool(), tm.getStatsHandler); err != nil {
		return err
	}
	if err := reg("how_to_use", tm.howToUseTool(), tm.howToUseHandler); err != nil {
		return err
	}
	return nil
}

func (tm *ToolManager) registerEventTools(reg func(string, *protocol.Tool, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)) error) error {
	if err := reg("save_event", tm.saveEventTool(), tm.saveEventHandler); err != nil {
		return err
	}
	if err := reg("search_events", tm.searchEventsTool(), tm.searchEventsHandler); err != nil {
		return err
	}
	return nil
}

// CreateJobManager creates a JobManager for code indexing using the code embedder.
// This uses the code-specific embedder (if configured) for generating embeddings
// of code symbols, allowing specialized code embedding models to be used.
//
// The returned JobManager should be used with CodeToolManager to provide
// code indexing capabilities.
func (tm *ToolManager) CreateJobManager(fullStorage storage.FullStorage, indexerConfig indexer.IndexerConfig, jmConfig indexer.JobManagerConfig) *indexer.JobManager {
	return indexer.NewJobManager(fullStorage, tm.codeEmbedder, indexerConfig, jmConfig)
}

// CreateWatcherManager creates a WatcherManager for code project file monitoring.
// This uses the provided JobManager's indexer for reindexing changed files.
//
// The returned WatcherManager should be used with CodeToolManager to provide
// file monitoring capabilities.
func (tm *ToolManager) CreateWatcherManager(fullStorage storage.FullStorage, jm *indexer.JobManager) *indexer.WatcherManager {
	return indexer.NewWatcherManager(jm.GetIndexer(), fullStorage)
}
