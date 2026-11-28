package mcp_tools

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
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

	filePath = kbMarkdownName(filePath)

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

	filePath = kbMarkdownName(filePath)

	// Resolve inside the knowledge base, through no symlink.
	fullPath, err := pathguard.WritePath(tm.knowledgeBasePath, filePath)
	if err != nil {
		return fmt.Errorf("invalid document path: %w", err)
	}

	// Remove the file if it exists
	if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove file %s: %w", fullPath, err)
	}
	return nil
}

// readMarkdownFile reads a markdown file from the knowledge base directory
func (tm *ToolManager) readMarkdownFile(filePath string) (string, error) {
	if tm.knowledgeBasePath == "" {
		// Knowledge base path not configured, return empty content
		return "", nil
	}

	filePath = kbMarkdownName(filePath)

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

func (tm *ToolManager) updateDocumentMetadataTool() *protocol.Tool {
	return kbNewTool("kb_update_document_metadata", `Change the tags, aliases, title, status or dates of a knowledge-base document without re-embedding it. Use how_to_use("kb_update_document_metadata") for details.`, UpdateDocumentMetadataInput{})
}

func (tm *ToolManager) markOutdatedTool() *protocol.Tool {
	return kbNewTool("kb_mark_outdated", `Mark a knowledge-base document as outdated, or superseded by a newer one. Use how_to_use("kb_mark_outdated") for details.`, MarkOutdatedInput{})
}

func (tm *ToolManager) relatedDocumentsTool() *protocol.Tool {
	return kbNewTool("kb_related_documents", `List the documents related to a knowledge-base document (links, backlinks, shared tags), or the wanted link targets. Use how_to_use("kb_related_documents") for details.`, RelatedDocumentsInput{})
}

func (tm *ToolManager) listDocumentsTool() *protocol.Tool {
	return kbNewTool("kb_list_documents", `List knowledge-base documents by tags, path and dates, newest first. Use how_to_use("kb_list_documents") for details.`, ListDocumentsInput{})
}

func kbNewTool(name, description string, input interface{}) *protocol.Tool {
	tool, err := protocol.NewTool(name, description, input)
	if err != nil {
		slog.Error("failed to create tool", "name", name, "err", err)
		return nil
	}
	return tool
}

// kbMarkdownName is the file name of a document path under the KB
// directory: the path itself when it ends in ".md", else the path plus ".md"
// (the name the tools have always written). With the canonical paths of
// kbmeta.CanonicalPath, which end in .md unless they end in .markdown or
// .mdx, and with the files the watcher indexes (.md only), it is the
// canonical path. Every file helper (read, write, remove, exists) names the
// file through it.
func kbMarkdownName(p string) string {
	if kbIsMarkdown(p) {
		return p
	}
	return p + ".md"
}

// kbIsMarkdown reports whether p names a file the KB watcher indexes.
func kbIsMarkdown(p string) bool {
	return strings.HasSuffix(strings.ToLower(p), ".md")
}
