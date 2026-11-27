//go:build integration

package storage

import (
	"context"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// The scoped lookups that replaced the MCP tools' raw queries (ALCH-T-0104),
// against the real engine. The tool-level tests in pkg/mcp_tools drive the
// handlers; these pin the storage contract, including scope isolation inside
// one org, which the tool tests do not set up.

func saveSymbolFixture(t *testing.T, st *SurrealDBStorage, ctx context.Context, projectID, name string) string {
	t.Helper()
	if err := st.SaveCodeSymbol(ctx, &treesitter.CodeSymbol{
		ProjectID:  projectID,
		FilePath:   "main.go",
		Language:   treesitter.Language("go"),
		SymbolType: treesitter.SymbolType("function"),
		Name:       name,
		NamePath:   "/" + name,
		StartLine:  1,
		EndLine:    1,
		SourceCode: "func " + name + "() { shared() }",
	}); err != nil {
		t.Fatalf("SaveCodeSymbol: %v", err)
	}
	found, err := st.FindCodeSymbols(ctx, CodeSymbolQuery{ProjectID: projectID, NamePath: "/" + name})
	if err != nil || len(found) != 1 || found[0].ID == "" {
		t.Fatalf("the owner cannot find its own symbol: %+v (%v)", found, err)
	}
	return found[0].ID
}

func TestCodeSymbolLookupIsScoped(t *testing.T) {
	tn := newTenants(t)
	alice, amy, nosy, bob := as(tn.alice), as(tn.amy), as(tn.nosy), as(tn.bob)

	aliceID := saveSymbolFixture(t, tn.st, alice, "aproj", "AliceFn")
	bobID := saveSymbolFixture(t, tn.st, bob, "bproj", "BobFn")

	t.Run("by id", func(t *testing.T) {
		cases := []struct {
			name      string
			ctx       context.Context
			project   string
			id        string
			wantFound bool
		}{
			{"owner", alice, "aproj", aliceID, true},
			{"reader granted the scope", nosy, "aproj", aliceID, true},
			{"same org, scope not granted", amy, "aproj", aliceID, false},
			{"other org, right project", bob, "aproj", aliceID, false},
			{"other org, own project", bob, "bproj", aliceID, false},
			{"owner, wrong project", alice, "bproj", aliceID, false},
			{"other org's id", alice, "bproj", bobID, false},
			{"not a code symbol id", alice, "aproj", "entities:x", false},
			{"empty key", alice, "aproj", "code_symbols:", false},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				sym, err := tn.st.GetCodeSymbolByID(c.ctx, c.project, c.id)
				if err != nil {
					t.Fatalf("GetCodeSymbolByID: %v", err)
				}
				if (sym != nil) != c.wantFound {
					t.Fatalf("found=%v, want %v (%+v)", sym != nil, c.wantFound, sym)
				}
			})
		}
	})

	t.Run("find", func(t *testing.T) {
		queries := []CodeSymbolQuery{
			{ProjectID: "bproj"},
			{ProjectID: "bproj", Name: "BobFn"},
			{ProjectID: "bproj", NamePath: "/BobFn"},
			{ProjectID: "bproj", SourceContains: "shared", ExcludeName: "x"},
			{ProjectID: "bproj", RequireSource: true, Languages: []string{"go"}, IncludeKinds: []string{"function"}},
		}
		for _, q := range queries {
			got, err := tn.st.FindCodeSymbols(alice, q)
			if err != nil {
				t.Fatalf("FindCodeSymbols(%+v): %v", q, err)
			}
			if len(got) != 0 {
				t.Errorf("org a found org b's symbols with %+v: %+v", q, got)
			}
		}

		got, err := tn.st.FindCodeSymbols(amy, CodeSymbolQuery{ProjectID: "aproj"})
		if err != nil || len(got) != 0 {
			t.Errorf("a same-org caller without the scope found %+v (%v)", got, err)
		}

		got, err = tn.st.FindCodeSymbols(alice, CodeSymbolQuery{ProjectID: "aproj", SourceContains: "shared", ExcludeName: "Other"})
		if err != nil || len(got) != 1 || got[0].Name != "AliceFn" {
			t.Errorf("the owner's own search returned %+v (%v)", got, err)
		}
	})
}

func TestRecentActivityIsScoped(t *testing.T) {
	tn := newTenants(t)
	alice, bob := as(tn.alice), as(tn.bob)

	if err := tn.st.CreateEntity(bob, "person", "BobEntity", nil); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if err := tn.st.SaveDocument(bob, "bob.md", "b", vec(1), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	if err := tn.st.CreateEntity(alice, "person", "AliceEntity", nil); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if err := tn.st.SaveDocument(alice, "alice.md", "a", vec(2), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	if err := tn.st.SaveDocument(alice, "gone.md", "g", vec(3), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	if err := tn.st.DeleteDocument(alice, "gone.md"); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}

	// The legacy label never widens what a principal reads.
	for _, label := range []string{"", "bob", "local"} {
		entities, err := tn.st.ListRecentEntities(alice, label, 10)
		if err != nil {
			t.Fatalf("ListRecentEntities: %v", err)
		}
		if len(entities) != 1 || entities[0].Name != "AliceEntity" || entities[0].Type != "person" {
			t.Errorf("label %q: entities %+v, want only AliceEntity", label, entities)
		}
	}

	paths, err := tn.st.ListRecentDocumentPaths(alice, 5)
	if err != nil {
		t.Fatalf("ListRecentDocumentPaths: %v", err)
	}
	if len(paths) != 1 || paths[0] != "alice.md" {
		t.Errorf("recent documents %v, want only alice.md (no other org, no tombstone)", paths)
	}

	// Without a principal the legacy path runs in the legacy org, which
	// holds none of these rows, whatever label is passed.
	for _, label := range []string{"", "alice", "bob"} {
		entities, err := tn.st.ListRecentEntities(context.Background(), label, 10)
		if err != nil {
			t.Fatalf("ListRecentEntities (legacy): %v", err)
		}
		if len(entities) != 0 {
			t.Errorf("legacy label %q reads tenant rows: %+v", label, entities)
		}
	}
	paths, err = tn.st.ListRecentDocumentPaths(context.Background(), 5)
	if err != nil || len(paths) != 0 {
		t.Errorf("the legacy path reads tenant documents: %v (%v)", paths, err)
	}
}
