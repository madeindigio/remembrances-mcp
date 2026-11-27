package mcp_tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// Remember tool definitions
func (tm *ToolManager) toRememberTool() *protocol.Tool {
	tool, err := protocol.NewTool("to_remember", `Store important information for future sessions. Use how_to_use("to_remember") for details.`, ToRememberInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "to_remember", "err", err)
		return nil
	}
	return tool
}

func (tm *ToolManager) lastToRememberTool() *protocol.Tool {
	tool, err := protocol.NewTool("last_to_remember", `Retrieve stored context and recent work for a user. Use how_to_use("last_to_remember") for details.`, LastToRememberInput{})
	if err != nil {
		slog.Error("failed to create tool", "name", "last_to_remember", "err", err)
		return nil
	}
	return tool
}

// Remember tool handlers
func (tm *ToolManager) toRememberHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input ToRememberInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	// Store the content as a special fact
	err := tm.storage.SaveFact(ctx, input.UserID, "__to_remember__", input.Content)
	if err != nil {
		return nil, fmt.Errorf("failed to save to_remember fact: %w", err)
	}

	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{
			Type: "text",
			Text: fmt.Sprintf("Successfully stored important information for user '%s'. This will be retrievable via 'last_to_remember'.", input.UserID),
		},
	}, false), nil
}

func (tm *ToolManager) lastToRememberHandler(ctx context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
	var input LastToRememberInput
	if err := json.Unmarshal(request.RawArguments, &input); err != nil {
		return nil, fmt.Errorf(errParseArgs, err)
	}

	// Collect all the information
	result := make(map[string]interface{})

	// 1. Get the "to_remember" fact
	toRemember, err := tm.storage.GetFact(ctx, input.UserID, "__to_remember__")
	if err == nil && toRemember != nil {
		result["to_remember"] = toRemember
	}

	// 2. Get all facts
	facts, err := tm.storage.ListFacts(ctx, input.UserID)
	if err == nil && len(facts) > 0 {
		// Filter out the __to_remember__ key since we already included it
		filteredFacts := make(map[string]interface{})
		for k, v := range facts {
			if k != "__to_remember__" {
				filteredFacts[k] = v
			}
		}
		if len(filteredFacts) > 0 {
			result["facts"] = filteredFacts
		}
	}

	// 3. Get recent vectors (limit to 10 most recent by using a broad search)
	// Note: We don't have a direct "list all vectors" method, so we use stats to check if any exist
	stats, err := tm.storage.GetStats(ctx, input.UserID)
	if err == nil && stats.VectorCount > 0 {
		result["vectors_count"] = stats.VectorCount
		result["vectors_note"] = "Use search_vectors to query specific semantic memories"
	}

	// 4. Get graph entities - query the database directly for recent entities
	graphInfo, err := tm.getRecentGraphEntities(ctx, input.UserID)
	if err == nil && len(graphInfo) > 0 {
		result["graph_entities"] = graphInfo
	}

	// 5. Get the 5 most recent documents from knowledge base
	recentDocs, err := tm.getRecentDocuments(ctx, recentDocumentLimit)
	if err == nil && len(recentDocs) > 0 {
		result["recent_documents"] = recentDocs
	}

	// Add metadata
	result["retrieved_at"] = time.Now().Format(time.RFC3339)
	result["user_id"] = input.UserID
	result["note"] = "This information may be of interest to remember what you have been working on most recently or what is important to remember"

	return protocol.NewCallToolResult([]protocol.Content{
		&protocol.TextContent{
			Type: "text",
			Text: MarshalTOON(result),
		},
	}, false), nil
}

// recentEntityLimit and recentDocumentLimit are the sizes of the two recent
// lists last_to_remember returns.
const (
	recentEntityLimit   = 10
	recentDocumentLimit = 5
)

// getRecentGraphEntities returns the most recently updated entities the caller
// can see. userID is the legacy label the tool still accepts: the storage
// consults it only when the call carries no principal, so it can narrow the
// legacy path to that label's scopes but never widen what a principal reads.
func (tm *ToolManager) getRecentGraphEntities(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	lister, ok := tm.storage.(storage.RecentActivityLister)
	if !ok {
		return nil, fmt.Errorf("storage does not support listing recent activity")
	}
	entities, err := lister.ListRecentEntities(ctx, userID, recentEntityLimit)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]interface{}, 0, len(entities))
	for _, e := range entities {
		out = append(out, map[string]interface{}{
			"id":         e.ID,
			"type":       e.Type,
			"name":       e.Name,
			"properties": e.Properties,
			"created_at": e.CreatedAt.Format(time.RFC3339),
			"updated_at": e.UpdatedAt.Format(time.RFC3339),
		})
	}
	return out, nil
}

// getRecentDocuments returns the file paths of the most recently updated live
// knowledge base rows the caller can see.
func (tm *ToolManager) getRecentDocuments(ctx context.Context, limit int) ([]string, error) {
	lister, ok := tm.storage.(storage.RecentActivityLister)
	if !ok {
		return nil, fmt.Errorf("storage does not support listing recent activity")
	}
	return lister.ListRecentDocumentPaths(ctx, limit)
}
