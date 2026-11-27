package mcp_tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Storage.Query is the raw SurrealQL escape hatch: it carries no tenancy, so a
// tool that calls it reads and writes across every org. That is how the code
// tools came to read and edit other tenants' symbols and list their projects.
// The scoped storage methods (CodeSymbolLookup, RecentActivityLister and the
// rest of the storage surface) are the way in; this test refuses the spelling
// that bypasses them.
//
// It is parse-based, like TestNoBackgroundContextIsBuiltByHand in
// internal/indexer, so it needs no type information and also covers
// modules/commercial when that submodule is checked out. A call is flagged
// when its selector is named Query and it takes the three arguments of
// Storage.Query (ctx, query, params); url.Values-style Query() calls take none
// and are not storage access.

// rawQueryAllowlist names the only functions that may call a storage Query,
// as "path relative to the repository root:enclosing function". Adding an
// entry is a security decision.
var rawQueryAllowlist = map[string]string{
	// The db-sync-server wrappers implement FullStorage by forwarding; their
	// Query is the interface method itself, passed through to the primary.
	"modules/commercial/db-sync-server/merged_storage.go:Query": "FullStorage pass-through",
	"modules/commercial/db-sync-server/synced_storage.go:Query": "FullStorage pass-through",
}

func TestToolsNeverCallTheRawStorageQuery(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}

	dirs := []string{"pkg/mcp_tools", "modules"}
	scanned := 0
	for _, dir := range dirs {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			scanned++
			checkRawQueryCalls(t, path, rel)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	if scanned < 10 {
		t.Fatalf("only %d files were scanned; the walk is not seeing pkg/mcp_tools and modules", scanned)
	}
}

func checkRawQueryCalls(t *testing.T, path, rel string) {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			// Package-level var initialisers could call Query too.
			ast.Inspect(decl, func(n ast.Node) bool {
				reportRawQuery(t, fset, n, rel, "")
				return true
			})
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			reportRawQuery(t, fset, n, rel, fn.Name.Name)
			return true
		})
	}
}

func reportRawQuery(t *testing.T, fset *token.FileSet, n ast.Node, rel, funcName string) {
	t.Helper()

	call, ok := n.(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Query" || len(call.Args) != 3 {
		return
	}
	if _, allowed := rawQueryAllowlist[rel+":"+funcName]; allowed {
		return
	}
	pos := fset.Position(call.Pos())
	t.Errorf("%s:%d calls the raw storage Query in %s(): it carries no tenancy and reads across every org. Use a scoped storage method (storage.CodeSymbolLookup, storage.RecentActivityLister, CodeStorage) instead, or, if this is a reviewed pass-through, add it to rawQueryAllowlist.",
		rel, pos.Line, funcName)
}
