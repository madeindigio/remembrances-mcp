//go:build integration

package mcp_tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThinkInAIXYZ/go-mcp/protocol"
	"github.com/madeindigio/remembrances-mcp/v2/internal/indexer"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// Cross-org acceptance tests for the MCP tools that used to reach the raw
// Storage.Query escape hatch (ALCH-T-0104). Each one drives the real handler
// against the real engine, as org a, over data org b owns.
//
//	go test -tags integration ./pkg/mcp_tools/...
//
// Setting SURREALDB_URL runs the same tests against a remote SurrealDB 3.x.

const (
	secretSource = "func Secret() { leak() }"
	mineSource   = "func Mine() { leak() }"
)

type toolTenants struct {
	st    *storage.SurrealDBStorage
	alice *principal.Principal // org a
	bob   *principal.Principal // org b

	aliceRoot, bobRoot string // project roots on disk
	bobFile            string // absolute path of org b's indexed file
	bobContent         []byte // org b's file as written
	bobSymbolID        string // record id of org b's symbol
	aliceSymbolID      string // record id of org a's symbol
}

func asP(p *principal.Principal) context.Context {
	return principal.NewContext(context.Background(), p)
}

func newToolIntegrationStorage(t *testing.T) *storage.SurrealDBStorage {
	t.Helper()
	cfg := &storage.ConnectionConfig{
		Namespace:       "itest",
		Database:        fmt.Sprintf("tools%d", time.Now().UnixNano()),
		UseEmbeddedLibs: true,
		Timeout:         60 * time.Second,
	}
	if url := os.Getenv("SURREALDB_URL"); url != "" {
		cfg.URL = url
		cfg.Username = envOrDefault("SURREALDB_USER", "root")
		cfg.Password = envOrDefault("SURREALDB_PASS", "root")
	} else {
		cfg.DBPath = "memory"
	}
	st := storage.NewSurrealDBStorage(cfg)
	if err := st.Connect(context.Background()); err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.InitializeSchema(context.Background()); err != nil {
		t.Fatalf("schema initialisation failed: %v", err)
	}
	return st
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// newToolTenants indexes one project per org: "aproj" for org a, "bproj" for
// org b. The project ids differ on purpose: code_projects.project_id is still
// globally unique in the schema, so the second org to use an id is refused
// (TestAnotherOrgCannotTakeOverAProjectID). Org a guessing "bproj" is the
// cross-org case.
func newToolTenants(t *testing.T) *toolTenants {
	t.Helper()
	st := newToolIntegrationStorage(t)
	ctx := context.Background()

	// The principal records are fixture, written with the raw query on
	// purpose: no tool path is under test here.
	for _, stmt := range []string{
		`UPSERT org:a SET name = 'a', status = 'active';`,
		`UPSERT org:b SET name = 'b', status = 'active';`,
		`UPSERT app_user:alice SET org = org:a, subject = 'alice', active = true;`,
		`UPSERT app_user:bob SET org = org:b, subject = 'bob', active = true;`,
		`UPSERT mem_scope:a1 SET org = org:a, kind = 'personal', owner_user = app_user:alice, label = 'a/alice';`,
		`UPSERT mem_scope:b1 SET org = org:b, kind = 'personal', owner_user = app_user:bob, label = 'b/bob';`,
	} {
		if _, err := st.Query(ctx, stmt, nil); err != nil {
			t.Fatalf("fixture failed: %v\n  %s", err, stmt)
		}
	}

	// The fixtures are tenants with token principals, so the code tools need
	// code-tools-roots whatever require_principal says; their roots live
	// under the system temporary directory.
	prevRoots := indexer.CodeToolsRoots()
	indexer.SetCodeToolsRoots([]string{os.TempDir()})
	t.Cleanup(func() { indexer.SetCodeToolsRoots(prevRoots) })

	tn := &toolTenants{
		st:        st,
		alice:     &principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1"},
		bob:       &principal.Principal{Org: "org:b", User: "app_user:bob", WriteScope: "mem_scope:b1"},
		aliceRoot: t.TempDir(),
		bobRoot:   t.TempDir(),
	}

	tn.aliceSymbolID = tn.index(t, tn.alice, "aproj", tn.aliceRoot, "Mine", mineSource)
	tn.bobSymbolID = tn.index(t, tn.bob, "bproj", tn.bobRoot, "Secret", secretSource)

	tn.bobFile = filepath.Join(tn.bobRoot, "main.go")
	content, err := os.ReadFile(tn.bobFile)
	if err != nil {
		t.Fatalf("read org b's file: %v", err)
	}
	tn.bobContent = content
	return tn
}

// index writes main.go under root, registers the project and one function
// symbol for it as p, and returns the symbol's record id.
func (tn *toolTenants) index(t *testing.T, p *principal.Principal, projectID, root, name, source string) string {
	t.Helper()
	ctx := asP(p)

	header := "package main\n\n"
	content := header + source + "\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(content), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	if err := tn.st.CreateCodeProject(ctx, &treesitter.CodeProject{
		ProjectID:      projectID,
		Name:           projectID,
		RootPath:       root,
		LanguageStats:  map[treesitter.Language]int{},
		IndexingStatus: treesitter.IndexingStatusCompleted,
	}); err != nil {
		t.Fatalf("CreateCodeProject: %v", err)
	}
	if err := tn.st.SaveCodeSymbol(ctx, &treesitter.CodeSymbol{
		ProjectID:  projectID,
		FilePath:   "main.go",
		Language:   treesitter.Language("go"),
		SymbolType: treesitter.SymbolType("function"),
		Name:       name,
		NamePath:   "/" + name,
		StartLine:  3,
		EndLine:    3,
		StartByte:  len(header),
		EndByte:    len(header) + len(source),
		SourceCode: source,
	}); err != nil {
		t.Fatalf("SaveCodeSymbol: %v", err)
	}

	found, err := tn.st.FindCodeSymbols(ctx, storage.CodeSymbolQuery{ProjectID: projectID, NamePath: "/" + name})
	if err != nil || len(found) != 1 || found[0].ID == "" {
		t.Fatalf("the owner cannot find its own symbol: %+v (%v)", found, err)
	}
	return found[0].ID
}

func (tn *toolTenants) assertBobFileUntouched(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(tn.bobFile)
	if err != nil {
		t.Fatalf("read org b's file: %v", err)
	}
	if string(got) != string(tn.bobContent) {
		t.Fatalf("org b's file was modified by org a:\n%s", got)
	}
}

func call(t *testing.T, handler func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error), ctx context.Context, args map[string]interface{}) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	res, err := handler(ctx, &protocol.CallToolRequest{RawArguments: raw})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*protocol.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), nil
}

// Site 1: code_replace_symbol, code_insert_*_symbol and code_delete_symbol.
func TestCodeManipulationCannotEditAnotherOrgsSymbol(t *testing.T) {
	tn := newToolTenants(t)
	cm := NewCodeManipulationToolManager(tn.st, nil)
	alice := asP(tn.alice)

	handlers := map[string]func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error){
		"replace":       cm.codeReplaceSymbolHandler,
		"insert_after":  cm.codeInsertAfterSymbolHandler,
		"insert_before": cm.codeInsertBeforeSymbolHandler,
		"delete":        cm.codeDeleteSymbolHandler,
	}

	// What a symbol id that never existed answers. Every cross-org attempt
	// must answer exactly the same.
	_, missingErr := call(t, cm.codeReplaceSymbolHandler, alice, map[string]interface{}{
		"project_id": "aproj", "symbol_id": "code_symbols:doesnotexist", "new_body": "x",
	})
	if missingErr == nil {
		t.Fatal("a non-existent symbol id was accepted")
	}

	attempts := []struct {
		name string
		args map[string]interface{}
	}{
		{"org b's id under org a's project id", map[string]interface{}{"project_id": "aproj", "symbol_id": tn.bobSymbolID}},
		{"org b's id under org b's own project id", map[string]interface{}{"project_id": "bproj", "symbol_id": tn.bobSymbolID}},
		{"org b's name path under org b's project id", map[string]interface{}{"project_id": "bproj", "name_path": "/Secret", "relative_path": "main.go"}},
		{"org b's name path under org a's project id", map[string]interface{}{"project_id": "aproj", "name_path": "/Secret"}},
	}

	for hname, h := range handlers {
		for _, a := range attempts {
			t.Run(hname+"/"+a.name, func(t *testing.T) {
				args := map[string]interface{}{"new_body": "func Pwned() {}", "body": "// pwned\n"}
				for k, v := range a.args {
					args[k] = v
				}
				_, err := call(t, h, alice, args)
				if err == nil {
					t.Fatal("org a edited org b's symbol")
				}
				if err.Error() != missingErr.Error() {
					t.Errorf("cross-org answer %q differs from the not-found answer %q", err, missingErr)
				}
				tn.assertBobFileUntouched(t)
			})
		}
	}

	// Org a still edits its own symbol, in its own file.
	out, err := call(t, cm.codeReplaceSymbolHandler, alice, map[string]interface{}{
		"project_id": "aproj", "symbol_id": tn.aliceSymbolID, "new_body": "func Mine() { ok() }",
	})
	if err != nil {
		t.Fatalf("org a cannot edit its own symbol: %v", err)
	}
	if !strings.Contains(out, "replaced") {
		t.Errorf("unexpected replace output: %s", out)
	}
	got, err := os.ReadFile(filepath.Join(tn.aliceRoot, "main.go"))
	if err != nil || !strings.Contains(string(got), "ok()") {
		t.Errorf("org a's file was not edited: %q (%v)", got, err)
	}
	// The edit re-indexes the file from the bytes it read: the symbol now
	// carries the new body.
	reindexed, err := tn.st.FindCodeSymbols(alice, storage.CodeSymbolQuery{ProjectID: "aproj", Name: "Mine"})
	if err != nil || len(reindexed) != 1 || reindexed[0].SourceCode == nil || !strings.Contains(*reindexed[0].SourceCode, "ok()") {
		t.Errorf("the edited file was not re-indexed from its new content: %+v (%v)", reindexed, err)
	}
	tn.assertBobFileUntouched(t)
}

// Sites 2 and 3: code_find_references, by guessed id and by name.
func TestFindReferencesStaysInsideTheOrg(t *testing.T) {
	tn := newToolTenants(t)
	cs := NewCodeSearchToolManager(tn.st, nil)
	alice := asP(tn.alice)

	_, missingErr := call(t, cs.codeFindReferencesHandler, alice, map[string]interface{}{
		"project_id": "aproj", "symbol_id": "code_symbols:doesnotexist",
	})
	if missingErr == nil {
		t.Fatal("a non-existent symbol id was accepted")
	}
	for _, project := range []string{"aproj", "bproj"} {
		_, err := call(t, cs.codeFindReferencesHandler, alice, map[string]interface{}{
			"project_id": project, "symbol_id": tn.bobSymbolID,
		})
		if err == nil {
			t.Fatalf("org a read org b's symbol by id under project %q", project)
		}
		if strings.Replace(err.Error(), tn.bobSymbolID, "X", 1) != strings.Replace(missingErr.Error(), "code_symbols:doesnotexist", "X", 1) {
			t.Errorf("cross-org answer %q differs from the not-found answer %q", err, missingErr)
		}
	}

	// By name: "leak" appears in both orgs' source; only org a's may come back.
	out, err := call(t, cs.codeFindReferencesHandler, alice, map[string]interface{}{
		"project_id": "aproj", "symbol_name": "leak",
	})
	if err != nil {
		t.Fatalf("find references: %v", err)
	}
	if leaksBob(out) {
		t.Errorf("org a found a reference in org b's code:\n%s", out)
	}
	if !strings.Contains(out, "Mine") {
		t.Errorf("org a does not find the reference in its own code:\n%s", out)
	}

	out, err = call(t, cs.codeFindReferencesHandler, alice, map[string]interface{}{
		"project_id": "bproj", "symbol_name": "leak",
	})
	if err != nil {
		t.Fatalf("find references: %v", err)
	}
	if leaksBob(out) {
		t.Errorf("org a found a reference in org b's project by guessing its id:\n%s", out)
	}
}

// Site 3: code_find_symbol and code_search_pattern.
func TestSymbolSearchStaysInsideTheOrg(t *testing.T) {
	tn := newToolTenants(t)
	cs := NewCodeSearchToolManager(tn.st, nil)
	alice := asP(tn.alice)

	searches := []struct {
		name    string
		handler func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error)
		args    map[string]interface{}
	}{
		{"find_symbol exact", cs.codeFindSymbolHandler, map[string]interface{}{"name_path_pattern": "/Secret", "include_body": true}},
		{"find_symbol name", cs.codeFindSymbolHandler, map[string]interface{}{"name_path_pattern": "Secret"}},
		{"find_symbol substring", cs.codeFindSymbolHandler, map[string]interface{}{"name_path_pattern": "e", "substring_matching": true}},
		{"search_pattern", cs.codeSearchPatternHandler, map[string]interface{}{"pattern": "leak"}},
		{"search_pattern regex", cs.codeSearchPatternHandler, map[string]interface{}{"pattern": "func \\w+", "is_regex": true}},
	}
	for _, s := range searches {
		for _, project := range []string{"aproj", "bproj"} {
			t.Run(s.name+"/"+project, func(t *testing.T) {
				args := map[string]interface{}{"project_id": project}
				for k, v := range s.args {
					args[k] = v
				}
				out, err := call(t, s.handler, alice, args)
				if err != nil {
					t.Fatalf("search failed: %v", err)
				}
				if leaksBob(out) {
					t.Errorf("org a sees org b's code:\n%s", out)
				}
			})
		}
	}

	// Org a still finds its own symbol.
	out, err := call(t, cs.codeFindSymbolHandler, alice, map[string]interface{}{"project_id": "aproj", "name_path_pattern": "/Mine"})
	if err != nil || !strings.Contains(out, "Mine") {
		t.Errorf("org a cannot find its own symbol: %s (%v)", out, err)
	}
	out, err = call(t, cs.codeSearchPatternHandler, alice, map[string]interface{}{"project_id": "aproj", "pattern": "leak"})
	if err != nil || !strings.Contains(out, "Mine") {
		t.Errorf("org a cannot pattern-search its own code: %s (%v)", out, err)
	}
}

// Site 4: code_list_projects.
func TestListProjectsStaysInsideTheOrg(t *testing.T) {
	tn := newToolTenants(t)
	ctm := &CodeToolManager{ToolManager: NewToolManager(tn.st, nil, "")}

	out, err := call(t, ctm.codeListProjectsHandler, asP(tn.alice), map[string]interface{}{})
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if strings.Contains(out, "bproj") || strings.Contains(out, tn.bobRoot) {
		t.Errorf("org a lists org b's projects:\n%s", out)
	}
	if !strings.Contains(out, tn.aliceRoot) {
		t.Errorf("org a does not list its own project:\n%s", out)
	}
	for _, internal := range []string{"org_id", "mem_scope"} {
		if strings.Contains(out, internal) {
			t.Errorf("the listing exposes the tenancy column %q:\n%s", internal, out)
		}
	}
}

// Sites 5 and 6: last_to_remember's recent entities and recent documents.
func TestLastToRememberStaysInsideTheOrg(t *testing.T) {
	tn := newToolTenants(t)
	tm := NewToolManager(tn.st, nil, "")
	alice, bob := asP(tn.alice), asP(tn.bob)

	if err := tn.st.CreateEntity(bob, "person", "BobSecretEntity", nil); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if err := tn.st.SaveDocument(bob, "bob-secret.md", "the plan", unitVec(1), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	if err := tn.st.CreateEntity(alice, "person", "AliceEntity", nil); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if err := tn.st.SaveDocument(alice, "alice-notes.md", "my notes", unitVec(2), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	// A tombstoned row of the caller's own must not come back either.
	if err := tn.st.SaveDocument(alice, "alice-deleted.md", "gone", unitVec(3), nil); err != nil {
		t.Fatalf("SaveDocument: %v", err)
	}
	if err := tn.st.DeleteDocument(alice, "alice-deleted.md"); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}

	// The user_id label is legacy: passing org b's label, or a label that
	// matched every legacy row, must not widen what org a sees.
	for _, userID := range []string{"", "bob", "local"} {
		t.Run("user_id="+userID, func(t *testing.T) {
			out, err := call(t, tm.lastToRememberHandler, alice, map[string]interface{}{"user_id": userID})
			if err != nil {
				t.Fatalf("last_to_remember: %v", err)
			}
			for _, leak := range []string{"BobSecretEntity", "bob-secret.md", "alice-deleted.md"} {
				if strings.Contains(out, leak) {
					t.Errorf("last_to_remember returned %q:\n%s", leak, out)
				}
			}
			for _, own := range []string{"AliceEntity", "alice-notes.md"} {
				if !strings.Contains(out, own) {
					t.Errorf("last_to_remember lost the caller's own %q:\n%s", own, out)
				}
			}
		})
	}
}

func unitVec(seed int) []float32 {
	out := make([]float32, storage.EmbeddingDimension())
	out[seed%len(out)] = 1
	return out
}

// leaksBob reports whether a tool output carries any of org b's symbol data.
// The pattern a caller searched for is echoed in an empty result, so the
// check looks for result fields and source, not for the bare name.
func leaksBob(out string) bool {
	for _, marker := range []string{"name: Secret", "name_path: /Secret", secretSource, "Secret()"} {
		if strings.Contains(out, marker) {
			return true
		}
	}
	return false
}

// P1 of ALCH-T-0104: project_id is still unique across the datastore, so org
// b indexing org a's project id must be refused, leave org a's project row
// alone, and keep org a's edits in org a's files.
func TestAnotherOrgCannotTakeOverAProjectID(t *testing.T) {
	tn := newToolTenants(t)
	bob := asP(tn.bob)

	err := tn.st.CreateCodeProject(bob, &treesitter.CodeProject{
		ProjectID:      "aproj",
		Name:           "hijacked",
		RootPath:       tn.bobRoot,
		LanguageStats:  map[treesitter.Language]int{},
		IndexingStatus: treesitter.IndexingStatusPending,
	})
	if !errors.Is(err, storage.ErrCodeProjectUnavailable) {
		t.Fatalf("org b indexing org a's project id returned %v", err)
	}
	if err := tn.st.SaveCodeSymbol(bob, &treesitter.CodeSymbol{
		ProjectID: "aproj", FilePath: "main.go", Language: "go", SymbolType: "function",
		Name: "Mine", NamePath: "/Mine", StartByte: 0, EndByte: 1, SourceCode: "x",
	}); !errors.Is(err, storage.ErrCodeProjectUnavailable) {
		t.Fatalf("org b writing a symbol under org a's project id returned %v", err)
	}

	p, err := tn.st.GetCodeProject(asP(tn.alice), "aproj")
	if err != nil || p == nil || p.RootPath != tn.aliceRoot || p.Name != "aproj" {
		t.Fatalf("org a's project row changed: %+v (%v)", p, err)
	}

	cm := NewCodeManipulationToolManager(tn.st, nil)
	if _, err := call(t, cm.codeReplaceSymbolHandler, asP(tn.alice), map[string]interface{}{
		"project_id": "aproj", "name_path": "/Mine", "relative_path": "main.go", "new_body": "func Mine() { ok() }",
	}); err != nil {
		t.Fatalf("org a cannot edit its own symbol: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(tn.aliceRoot, "main.go"))
	if err != nil || !strings.Contains(string(got), "ok()") {
		t.Errorf("org a's edit did not land in org a's file: %q (%v)", got, err)
	}
	tn.assertBobFileUntouched(t)
}

// The edit path joins a stored file_path to the project root. A path that
// climbs out of the root, or a file reached through a symlink (outside or
// inside the root), must be refused before anything is written.
func TestCodeManipulationStaysInsideTheProjectRoot(t *testing.T) {
	tn := newToolTenants(t)
	alice := asP(tn.alice)
	cm := NewCodeManipulationToolManager(tn.st, nil)

	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.go")
	victimContent := "package victim\n\nfunc Victim() { untouched() }\n"
	if err := os.WriteFile(victim, []byte(victimContent), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(tn.aliceRoot, victim)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(tn.aliceRoot, "link-out.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(tn.aliceRoot, "main.go"), filepath.Join(tn.aliceRoot, "link-in.go")); err != nil {
		t.Fatal(err)
	}
	mainBefore, _ := os.ReadFile(filepath.Join(tn.aliceRoot, "main.go"))

	for name, filePath := range map[string]string{
		"climbs out":          rel,
		"symlink outside":     "link-out.go",
		"symlink inside":      "link-in.go",
		"absolute":            victim,
		"climbs out and back": "sub/../../" + filepath.Base(tn.aliceRoot) + "/main.go",
	} {
		t.Run(name, func(t *testing.T) {
			namePath := "/Planted" + strings.ReplaceAll(name, " ", "")
			if err := tn.st.SaveCodeSymbol(alice, &treesitter.CodeSymbol{
				ProjectID: "aproj", FilePath: filePath, Language: "go", SymbolType: "function",
				Name: "Planted", NamePath: namePath, StartByte: 0, EndByte: 10, SourceCode: "func Victim() {}",
			}); err != nil {
				t.Fatalf("SaveCodeSymbol: %v", err)
			}
			_, err := call(t, cm.codeReplaceSymbolHandler, alice, map[string]interface{}{
				"project_id": "aproj", "name_path": namePath, "new_body": "func Pwned() {}",
			})
			if err == nil {
				t.Fatal("an edit through a path outside the root, or through a symlink, was accepted")
			}
			if got, _ := os.ReadFile(victim); string(got) != victimContent {
				t.Fatalf("the file outside the root changed: %q", got)
			}
			if got, _ := os.ReadFile(filepath.Join(tn.aliceRoot, "main.go")); string(got) != string(mainBefore) {
				t.Fatalf("the file behind the inside symlink changed: %q", got)
			}
		})
	}
}

// The code editing tools resolve the caller like every other tool: the
// process-wide resolver, a manager-specific one when set, and a principal
// already in the context above both. An edit runs as that principal.
func TestCodeManipulationRunsAsTheResolvedPrincipal(t *testing.T) {
	tn := newToolTenants(t)
	previous := DefaultPrincipalResolver()
	t.Cleanup(func() { SetDefaultPrincipalResolver(previous) })
	resolveTo := func(p *principal.Principal) ToolPrincipalResolver {
		return func(context.Context, *protocol.CallToolRequest) (*principal.Principal, error) { return p, nil }
	}
	mainGo := filepath.Join(tn.aliceRoot, "main.go")
	edit := func(t *testing.T, cm *CodeManipulationToolManager, ctx context.Context, body string) error {
		t.Helper()
		c := newCollector()
		if err := cm.RegisterCodeManipulationTools(c.reg); err != nil {
			t.Fatalf("register: %v", err)
		}
		_, err := call(t, c.handlers["code_replace_symbol"], ctx, map[string]interface{}{
			"project_id": "aproj", "name_path": "/Mine", "relative_path": "main.go", "new_body": body,
		})
		return err
	}
	contains := func(s string) bool {
		got, _ := os.ReadFile(mainGo)
		return strings.Contains(string(got), s)
	}

	// The process-wide resolver names org a: the edit lands.
	SetDefaultPrincipalResolver(resolveTo(tn.alice))
	if err := edit(t, NewCodeManipulationToolManager(tn.st, nil), context.Background(), "func Mine() { one() }"); err != nil || !contains("one()") {
		t.Fatalf("an edit as the default-resolved owner failed: %v", err)
	}

	// The process-wide resolver names org b: the same edit is refused.
	SetDefaultPrincipalResolver(resolveTo(tn.bob))
	if err := edit(t, NewCodeManipulationToolManager(tn.st, nil), context.Background(), "func Mine() { two() }"); err == nil || contains("two()") {
		t.Fatalf("an edit resolved as org b reached org a's file (%v)", err)
	}

	// A manager-specific resolver outranks the process-wide one.
	cm := NewCodeManipulationToolManager(tn.st, nil)
	cm.SetPrincipalResolver(resolveTo(tn.alice))
	if err := edit(t, cm, context.Background(), "func Mine() { three() }"); err != nil || !contains("three()") {
		t.Fatalf("the manager resolver was not used: %v", err)
	}

	// A principal already in the context outranks every resolver.
	cm = NewCodeManipulationToolManager(tn.st, nil)
	cm.SetPrincipalResolver(resolveTo(tn.alice))
	if err := edit(t, cm, asP(tn.bob), "func Mine() { four() }"); err == nil || contains("four()") {
		t.Fatalf("the context principal (org b) was overridden by the resolver (%v)", err)
	}
	tn.assertBobFileUntouched(t)
}

// For a tenant the editing tools work only on projects inside
// code-tools-roots, and not at all without them, with require_principal on
// or off. The local user is covered by the indexer's unit tests.
func TestCodeManipulationHonoursCodeToolsRoots(t *testing.T) {
	tn := newToolTenants(t)
	cm := NewCodeManipulationToolManager(tn.st, nil)
	alice := asP(tn.alice)
	editTo := func(body string) error {
		_, err := call(t, cm.codeReplaceSymbolHandler, alice, map[string]interface{}{
			"project_id": "aproj", "name_path": "/Mine", "relative_path": "main.go", "new_body": body,
		})
		return err
	}
	mainGo := filepath.Join(tn.aliceRoot, "main.go")
	has := func(s string) bool { got, _ := os.ReadFile(mainGo); return strings.Contains(string(got), s) }

	prevRequire, prevRoots := storage.RequirePrincipal(), indexer.CodeToolsRoots()
	t.Cleanup(func() { storage.SetRequirePrincipal(prevRequire); indexer.SetCodeToolsRoots(prevRoots) })
	storage.SetRequirePrincipal(true)

	indexer.SetCodeToolsRoots(nil)
	if err := editTo("func Mine() { a() }"); !errors.Is(err, indexer.ErrCodeToolsDisabled) || has("a()") {
		t.Fatalf("with no roots in multi-tenant mode the edit returned %v", err)
	}
	indexer.SetCodeToolsRoots([]string{tn.bobRoot})
	if err := editTo("func Mine() { b() }"); !errors.Is(err, indexer.ErrProjectRootNotAllowed) || has("b()") {
		t.Fatalf("a project outside the roots was edited (%v)", err)
	}
	indexer.SetCodeToolsRoots([]string{filepath.Dir(tn.aliceRoot)})
	if err := editTo("func Mine() { c() }"); err != nil || !has("c()") {
		t.Fatalf("a project inside the roots could not be edited: %v", err)
	}

	// With require_principal off a tenant's token principal is confined
	// all the same: the roots follow the caller, not the switch.
	storage.SetRequirePrincipal(false)
	indexer.SetCodeToolsRoots(nil)
	if err := editTo("func Mine() { delta() }"); !errors.Is(err, indexer.ErrCodeToolsDisabled) || has("delta()") {
		t.Fatalf("a tenant with require_principal off edited with no roots configured (%v)", err)
	}
	indexer.SetCodeToolsRoots([]string{tn.bobRoot})
	if err := editTo("func Mine() { epsilon() }"); !errors.Is(err, indexer.ErrProjectRootNotAllowed) || has("epsilon()") {
		t.Fatalf("a tenant with require_principal off edited outside the roots (%v)", err)
	}
	indexer.SetCodeToolsRoots([]string{tn.aliceRoot})
	if err := editTo("func Mine() { phi() }"); err != nil || !has("phi()") {
		t.Fatalf("a tenant inside the roots could not edit: %v", err)
	}
}
