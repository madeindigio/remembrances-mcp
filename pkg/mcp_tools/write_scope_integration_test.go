//go:build integration

package mcp_tools

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"

	"github.com/madeindigio/remembrances-mcp/v2/internal/indexer"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// A caller that can read the project of a colleague may look at it, and that
// is all: the tools that edit code write to the source files on disk, so they
// must be refused before they touch one.
func TestCodeToolsDoNotChangeAReadableProject(t *testing.T) {
	tn := newToolTenants(t)
	reader := asP(&principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b2", Scopes: []string{"mem_scope:b1"}})
	if _, err := tn.st.Query(context.Background(),
		`UPSERT mem_scope:b2 SET org = org:b, kind = 'personal', owner_user = app_user:bob, label = 'b/second'`, nil); err != nil {
		t.Fatal(err)
	}
	if p, err := tn.st.GetCodeProject(reader, "bproj"); err != nil || p == nil {
		t.Fatalf("fixture: the reader must see the project: %+v, %v", p, err)
	}

	index := func() string {
		rows, err := tn.st.Query(context.Background(), "SELECT * FROM code_symbols WHERE project_id = 'bproj' ORDER BY id", nil)
		if err != nil || len(rows) == 0 {
			t.Fatalf("reading the index: %d rows, %v", len(rows), err)
		}
		return MarshalTOON(rows)
	}
	before := index()

	cm := NewCodeManipulationToolManager(tn.st, nil)
	for name, h := range map[string]func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error){
		"replace":       cm.codeReplaceSymbolHandler,
		"insert_after":  cm.codeInsertAfterSymbolHandler,
		"insert_before": cm.codeInsertBeforeSymbolHandler,
		"delete":        cm.codeDeleteSymbolHandler,
	} {
		for by, args := range map[string]map[string]interface{}{
			"id":   {"project_id": "bproj", "symbol_id": tn.bobSymbolID},
			"name": {"project_id": "bproj", "name_path": "/Secret"},
		} {
			args["new_body"], args["body"] = "func Changed() {}", "// changed\n"
			_, err := call(t, h, reader, args)
			if err == nil || !strings.Contains(err.Error(), "can read but not write") {
				t.Errorf("%s by %s: err = %v, want a refusal", name, by, err)
			}
			if got, _ := os.ReadFile(tn.bobFile); string(got) != string(tn.bobContent) {
				t.Errorf("%s by %s changed the file on disk", name, by)
				if err := os.WriteFile(tn.bobFile, tn.bobContent, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	idx := indexer.NewIndexer(tn.st, bagEmbedder{}, indexer.DefaultIndexerConfig())
	if err := idx.ReindexFile(reader, "bproj", "main.go"); err == nil {
		t.Error("the reader indexed a file of the project again")
	}
	watch := indexer.NewWatcherManager(idx, tn.st)
	if _, _, err := watch.ActivateProject(reader, "bproj"); !errors.Is(err, storage.ErrReadOnlyScope) {
		t.Errorf("watching: err = %v, want ErrReadOnlyScope", err)
	}
	if _, _, err := watch.ActivateProject(asP(tn.bob), "bproj"); err != nil {
		t.Errorf("the owner could not watch its project after that: %v", err)
	}
	if err := watch.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := idx.DeleteProject(reader, "bproj"); err == nil {
		t.Error("the reader deleted the project")
	}
	if after := index(); after != before {
		t.Error("the code index of the other scope changed")
	}

	// The owner still edits it.
	if _, err := call(t, cm.codeReplaceSymbolHandler, asP(tn.bob), map[string]interface{}{
		"project_id": "bproj", "symbol_id": tn.bobSymbolID, "new_body": "func Secret() { ok() }",
	}); err != nil {
		t.Errorf("the owner cannot edit its own symbol: %v", err)
	}
}

// The same for the knowledge base tools: each is refused on a document of a
// scope the caller can only read, and works for the document's owner.
func TestKBToolsDoNotChangeAReadableDocument(t *testing.T) {
	e := newKBToolEnv(t, false)
	reader := e.amy.Clone()
	reader.Scopes = []string{"mem_scope:a1"}
	e.do(t, e.alice, "add", map[string]interface{}{"file_path": "x.md", "content": "# Theirs\n\nbody\n"})
	state := func() string {
		rows, err := e.st.Query(context.Background(), "SELECT * FROM kb_doc WHERE valid_to = NONE ORDER BY id", nil)
		if err != nil {
			t.Fatal(err)
		}
		return MarshalTOON(rows)
	}

	calls := []struct {
		tool string
		args map[string]interface{}
	}{
		{"update", map[string]interface{}{"file_path": "x.md", "title": "Changed"}},
		{"outdate", map[string]interface{}{"file_path": "x.md", "reason": "old"}},
		{"delete", map[string]interface{}{"file_path": "x.md"}},
	}
	for _, c := range calls {
		before := state()
		if _, err := call(t, e.handlers()[c.tool], asP(reader), c.args); err == nil || !strings.Contains(err.Error(), "can read but not write") {
			t.Errorf("%s as a reader: err = %v, want a refusal", c.tool, err)
		}
		if state() != before {
			t.Errorf("%s as a reader changed the document", c.tool)
		}
		if _, err := call(t, e.handlers()[c.tool], asP(e.alice), c.args); err != nil {
			t.Errorf("%s as the owner: %v", c.tool, err)
		}
		if state() == before {
			t.Errorf("%s as the owner changed nothing", c.tool)
		}
	}
}
