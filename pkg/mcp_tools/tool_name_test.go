package mcp_tools

import (
	"context"
	"testing"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
)

func TestToolHandlersRunUnderTheirToolName(t *testing.T) {
	if got := ToolNameFromContext(context.Background()); got != "" {
		t.Fatalf("a bare context names the tool %q", got)
	}
	var got string
	c := newCollector()
	handler := func(ctx context.Context, _ *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		got = ToolNameFromContext(ctx)
		return &protocol.CallToolResult{}, nil
	}
	if err := withPrincipalResolver(c.reg, nil)("save_fact", nil, handler); err != nil {
		t.Fatal(err)
	}
	if _, err := c.handlers["save_fact"](context.Background(), &protocol.CallToolRequest{}); err != nil {
		t.Fatal(err)
	}
	if got != "save_fact" {
		t.Fatalf("the handler ran under tool name %q", got)
	}
}
