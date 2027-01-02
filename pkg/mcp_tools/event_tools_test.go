package mcp_tools

import (
	"os"
	"strings"
	"testing"
)

// search_events reads notes, not an activity log. Its description and its help
// text send "what happened" questions to memory_timeline, and only
// conditionally, because an optional module provides that tool.
func TestSearchEventsPointsToTheTimelineWhenOffered(t *testing.T) {
	tool := (&ToolManager{}).searchEventsTool()
	if tool == nil {
		t.Fatal("search_events has no definition")
	}
	help, err := os.ReadFile("docs/tools/search_events.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"description": tool.Description, "help": string(help)} {
		if !strings.Contains(text, "memory_timeline if this server offers it") {
			t.Errorf("the %s does not point to memory_timeline conditionally", name)
		}
	}
}
