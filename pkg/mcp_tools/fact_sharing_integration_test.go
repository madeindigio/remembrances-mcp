//go:build integration

package mcp_tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// The fact tools answer with the caller's own fact and say when it hides a
// shared one.
func TestFactToolsSayWhenAFactIsAlsoShared(t *testing.T) {
	tn := newToolTenants(t)
	ctx := context.Background()
	if _, err := tn.st.Query(ctx, `UPSERT mem_scope:b2 SET org = org:b, kind = 'personal', owner_user = app_user:bob, label = 'b/second'`, nil); err != nil {
		t.Fatal(err)
	}
	team := asP(&principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b1"})
	me := asP(&principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b2", Scopes: []string{"mem_scope:b1"}})
	tm := &ToolManager{storage: tn.st}
	for _, f := range []struct {
		ctx        context.Context
		key, value string
	}{{me, "editor", "mine"}, {team, "editor", "theirs"}, {team, "deploy", "theirs"}} {
		if err := tn.st.SaveFact(f.ctx, "", f.key, f.value); err != nil {
			t.Fatal(err)
		}
	}
	call := func(h func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error), args map[string]interface{}) string {
		raw, _ := json.Marshal(args)
		res, err := h(me, &protocol.CallToolRequest{RawArguments: raw})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*protocol.TextContent).Text
	}
	get := call(tm.getFactHandler, map[string]interface{}{"user_id": "u", "key": "editor"})
	if !strings.Contains(get, "mine") || strings.Contains(get, "theirs") || !strings.Contains(get, "also_shared") {
		t.Errorf("own and shared:\n%s", get)
	}
	if get := call(tm.getFactHandler, map[string]interface{}{"user_id": "u", "key": "deploy"}); !strings.Contains(get, "theirs") || strings.Contains(get, "also_shared") {
		t.Errorf("shared only:\n%s", get)
	}
	list := call(tm.listFactsHandler, map[string]interface{}{"user_id": "u"})
	if i := strings.Index(list, "also_shared"); i < 0 || !strings.Contains(list[i:], "editor") || strings.Count(list, "deploy") != 1 {
		t.Errorf("list:\n%s", list)
	}
}
