package mcp_tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

// Knowledge Base tool definitions
func (tm *ToolManager) addDocumentTool() *protocol.Tool {
	tool, err := protocol.NewTool("kb_add_document", `Add a document to the knowledge base with automatic embedding. Use how_to_use("kb_add_document") for details.`, AddDocumentInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "kb_add_document", "err", err)
		return nil
	}
	return tool
}

func (tm *ToolManager) searchDocumentsTool() *protocol.Tool {
	tool, err := protocol.NewTool("kb_search_documents", `Search knowledge-base documents by semantic similarity. Use how_to_use("kb_search_documents") for details.`, SearchDocumentsInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "kb_search_documents", "err", err)
		return nil
	}
	return tool
}

func (tm *ToolManager) getDocumentTool() *protocol.Tool {
	tool, err := protocol.NewTool("kb_get_document", `Retrieve a stored document by file path. Use how_to_use("kb_get_document") for details.`, GetDocumentInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "kb_get_document", "err", err)
		return nil
	}
	return tool
}

func (tm *ToolManager) deleteDocumentTool() *protocol.Tool {
	tool, err := protocol.NewTool("kb_delete_document", `Delete a document from the knowledge base. Use how_to_use("kb_delete_document") for details.`, DeleteDocumentInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "kb_delete_document", "err", err)
		return nil
	}
	return tool
}

// Knowledge Base tool handlers
// saveMarkdownFile saves a document as a markdown file in the knowledge base directory
func (tm *ToolManager) saveMarkdownFile(filePath, content string) error {
	if tm.knowledgeBasePath == "" {
		// Knowledge base path not configured, skip filesystem storage
		return nil
	}

	// Ensure the file has .md extension
	if !strings.HasSuffix(filePath, ".md") {
		filePath = filePath + ".md"
	}

	// Resolve inside the knowledge base, through no symlink.
	fullPath, err := pathguard.WritePath(tm.knowledgeBasePath, filePath)
	if err != nil {
		return fmt.Errorf("invalid document path: %w", err)
	}

	// Create directories if they don't exist
	dir := filepath.Dir(fullPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	// Write the content to file
	if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("failed to write file %s: %w", fullPath, err)
	}

	return nil
}

// removeMarkdownFile removes a markdown file from the knowledge base directory
func (tm *ToolManager) removeMarkdownFile(filePath string) error {
	if tm.knowledgeBasePath == "" {
		// Knowledge base path not configured, skip filesystem operation
		return nil
	}

	// Ensure the file has .md extension
	if !strings.HasSuffix(filePath, ".md") {
		filePath = filePath + ".md"
	}

	// Resolve inside the knowledge base, through no symlink.
	fullPath, err := pathguard.WritePath(tm.knowledgeBasePath, filePath)
	if err != nil {
		return fmt.Errorf("invalid document path: %w", err)
	}

	// Log the attempted removal
	slog.Info("Attempting to remove markdown file", "file_path", filePath, "full_path", fullPath)

	// Remove the file if it exists
	if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove file %s: %w", fullPath, err)
	}

	slog.Info("Successfully removed markdown file", "file_path", filePath, "full_path", fullPath)
	return nil
}

// readMarkdownFile reads a markdown file from the knowledge base directory
func (tm *ToolManager) readMarkdownFile(filePath string) (string, error) {
	if tm.knowledgeBasePath == "" {
		// Knowledge base path not configured, return empty content
		return "", nil
	}

	// Ensure the file has .md extension
	if !strings.HasSuffix(filePath, ".md") {
		filePath = filePath + ".md"
	}

	// Resolve inside the knowledge base; a symlink is followed only to a
	// target inside it.
	fullPath, err := pathguard.ReadPath(tm.knowledgeBasePath, filePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil // File doesn't exist, return empty content
		}
		return "", fmt.Errorf("invalid document path: %w", err)
	}

	// Read the file
	content, err := pathguard.ReadRegularFile(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil // File doesn't exist, return empty content
		}
		return "", fmt.Errorf("failed to read file %s: %w", fullPath, err)
	}

	return string(content), nil
}

func (tm *ToolManager) addDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input AddDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	// Chunk content and embed chunks to avoid llama/ggml batch assertions on long inputs.
	// This is consistent with the knowledge base watcher behavior.
	content := input.Content
	if len(strings.TrimSpace(content)) == 0 {
		return nil, fmt.Errorf("document content is empty")
	}

	// Guardrail: very large payloads can exhaust memory/time.
	const maxToolDocBytes = 500 * 1024 // Keep consistent with kb watcher
	if len(content) > maxToolDocBytes {
		return nil, fmt.Errorf("document too large: %d bytes (max %d)", len(content), maxToolDocBytes)
	}

	chunkSize := tm.kbChunkSize
	chunkOverlap := tm.kbChunkOverlap
	if chunkSize <= 0 {
		chunkSize = 800
	}
	if chunkOverlap < 0 {
		chunkOverlap = 200
	}

	chunks, embeddings, err := embedder.EmbedTextChunksWithOverlap(ctx, tm.embedder, content, chunkSize, chunkOverlap)
	if err != nil {
		return nil, fmt.Errorf(errGenEmbedding, err)
	}

	metadata := input.Metadata.AsMap()
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	// Add/override provenance fields.
	metadata["source"] = "tool"
	metadata["tool"] = "kb_add_document"
	metadata["total_size"] = len(content)
	metadata["chunk_size"] = chunkSize
	metadata["chunk_overlap"] = chunkOverlap

	if err := tm.storage.SaveDocumentChunks(ctx, input.FilePath, chunks, embeddings, metadata); err != nil {
		return nil, fmt.Errorf("failed to add document to database: %w", err)
	}

	// Save to filesystem as markdown file (if knowledge base path is configured)
	if err := tm.saveMarkdownFile(input.FilePath, input.Content); err != nil {
		slog.Warn("failed to save document to filesystem", "file_path", input.FilePath, "error", err)
		// Don't fail the operation if filesystem save fails, but log it
	}

	var message string
	if tm.knowledgeBasePath != "" {
		message = fmt.Sprintf("Successfully added document '%s' to knowledge base (database and filesystem)", input.FilePath)
	} else {
		message = fmt.Sprintf("Successfully added document '%s' to knowledge base (database only)", input.FilePath)
	}

	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{
			Type: "text",
			Text: message,
		},
	}, false), nil
}

func (tm *ToolManager) searchDocumentsHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input SearchDocumentsInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	if input.Limit == 0 {
		input.Limit = 10
	}

	// Generate embedding for the query
	queryEmbedding, err := tm.embedder.EmbedQuery(ctx, input.Query)
	if err != nil {
		return nil, fmt.Errorf(errGenQueryEmbedding, err)
	}

	results, err := tm.storage.SearchDocuments(ctx, queryEmbedding, input.Limit)
	if err != nil {
		return nil, fmt.Errorf("failed to search documents: %w", err)
	}

	sanitizeDocumentSearchResults(results)

	if len(results) == 0 {
		suggestions := tm.FindDocumentAlternatives(ctx, input.Query)
		payload := CreateEmptyResultTOON(fmt.Sprintf("No documents found for query '%s'", input.Query), suggestions)
		return protocol.NewCallToolResult([]protocol.Content{
			&protocol.TextContent{Type: "text", Text: payload},
		}, false), nil
	}

	response := map[string]interface{}{
		"query":   input.Query,
		"limit":   input.Limit,
		"count":   len(results),
		"results": results,
	}

	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{Type: "text", Text: MarshalTOON(response)},
	}, false), nil
}

func (tm *ToolManager) getDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input GetDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	// First try to get from database
	document, err := tm.storage.GetDocument(ctx, input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to get document: %w", err)
	}

	if document != nil {
		// Found in database, return it
		// Don't include embedding in response (too large)
		doc := *document
		doc.Embedding = nil

		response := map[string]interface{}{
			"source":   "database",
			"path":     input.FilePath,
			"document": doc,
		}

		return protocol.NewCallToolResult([]protocol.Content{
			&protocol.TextContent{Type: "text", Text: MarshalTOON(response)},
		}, false), nil
	}

	// Not found in database, try to read from filesystem
	if tm.knowledgeBasePath != "" {
		content, err := tm.readMarkdownFile(input.FilePath)
		if err != nil {
			slog.Warn("failed to read document from filesystem", "file_path", input.FilePath, "error", err)
		} else if content != "" {
			// Found in filesystem, return it as a simple content response
			response := map[string]interface{}{
				"source":  "filesystem",
				"path":    input.FilePath,
				"content": content,
			}
			return protocol.NewCallToolResult([]protocol.Content{
				&protocol.TextContent{Type: "text", Text: MarshalTOON(response)},
			}, false), nil
		}
	}

	// Not found in either location
	suggestions := tm.FindDocumentAlternatives(ctx, input.FilePath)
	payload := CreateEmptyResultTOON(fmt.Sprintf("No document found at path '%s' in database or filesystem", input.FilePath), suggestions)
	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{Type: "text", Text: payload},
	}, false), nil
}

func (tm *ToolManager) deleteDocumentHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input DeleteDocumentInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	// Check existence before attempting deletion to provide helpful suggestions
	dbDocument, err := tm.storage.GetDocument(ctx, input.FilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to check document before delete: %w", err)
	}

	fsExists := false
	if tm.knowledgeBasePath != "" {
		path := input.FilePath
		if !strings.HasSuffix(path, ".md") {
			path = path + ".md"
		}
		if _, statErr := pathguard.ReadPath(tm.knowledgeBasePath, path); statErr == nil {
			fsExists = true
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			slog.Warn("failed to stat document before delete", "file_path", input.FilePath, "error", statErr)
		}
	}

	if dbDocument == nil && !fsExists {
		suggestions := tm.FindDocumentAlternatives(ctx, input.FilePath)
		payload := CreateEmptyResultTOON(
			fmt.Sprintf("No document found at path '%s' in database or filesystem", input.FilePath),
			suggestions,
		)
		return protocol.NewCallToolResult([]protocol.Content{
			&protocol.TextContent{Type: "text", Text: payload},
		}, false), nil
	}
	slog.Info("Processing delete document request", "file_path", input.FilePath)

	// Delete from database
	err = tm.storage.DeleteDocument(ctx, input.FilePath)
	if err != nil {
		slog.Error("Failed to delete document from database", "file_path", input.FilePath, "error", err)
		return nil, fmt.Errorf("failed to delete document from database: %w", err)
	}

	slog.Info("Successfully deleted document from database", "file_path", input.FilePath)

	// Remove from filesystem (if knowledge base path is configured)
	if err := tm.removeMarkdownFile(input.FilePath); err != nil {
		slog.Warn("failed to remove document from filesystem", "file_path", input.FilePath, "error", err)
		// Don't fail the operation if filesystem removal fails, but log it
	}

	var message string
	if tm.knowledgeBasePath != "" {
		message = fmt.Sprintf("Successfully deleted document '%s' from knowledge base (database and filesystem)", input.FilePath)
	} else {
		message = fmt.Sprintf("Successfully deleted document '%s' from knowledge base (database only)", input.FilePath)
	}

	slog.Info("Completed delete document request", "file_path", input.FilePath, "message", message)

	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{
			Type: "text",
			Text: message,
		},
	}, false), nil
}
