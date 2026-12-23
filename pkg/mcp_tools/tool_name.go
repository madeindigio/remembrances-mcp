package mcp_tools

import "context"

type toolNameKey struct{}

// NewToolNameContext returns a copy of ctx that names the MCP tool being called.
// Every core tool handler runs under one, so a storage wrapper that logs or
// audits a write can say which tool made it.
func NewToolNameContext(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, toolNameKey{}, name)
}

// ToolNameFromContext returns the MCP tool a call came through, or "" when it
// did not come through one (the REST API, background work).
func ToolNameFromContext(ctx context.Context) string {
	name, _ := ctx.Value(toolNameKey{}).(string)
	return name
}
