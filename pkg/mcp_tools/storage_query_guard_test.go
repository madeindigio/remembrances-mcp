package mcp_tools

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Storage.Query is the raw SurrealQL escape hatch: it carries no tenancy, so
// code that calls it reads and writes across every org. That is how the code
// tools came to read and edit other tenants' symbols and list their projects
// (ALCH-T-0104). The scoped storage methods are the way in; this test refuses
// every other.
//
// It type-checks every package of the module except the storage layer itself
// (internal/storage and below, which owns the escape hatch) and reports every
// reference to a method named Query: direct calls, spread calls and method
// values alike, on any receiver. A struct field named Query is not a method
// and is not reported, which is why this needs type information rather than a
// parse. It also refuses reflect's MethodByName("Query") outside the storage
// layer, the one way to reach the method that leaves no selector behind.
//
// The module is checked once per build tag set in rawQueryTagSets and the
// findings are united by source position, so a call behind a tag (a
// diagnostic built with `tools`, the commercial wiring) is seen too.
//
// modules/commercial is a git submodule inside this same Go module (it has
// no go.mod of its own), so when it is checked out its packages are part of
// `go list ./...` and the commercial tag set covers them. A linked worktree
// such as the fix branches' does not check the submodule out, and there the
// commercial entries of the allowlist are skipped; the main checkout has it,
// and runs them.
//
// Test files are not scanned: fixtures legitimately seed rows with raw
// statements.

// rawQueryTagSets are the build tag sets the module is checked under.
var rawQueryTagSets = []string{"", "tools", "surrealprobe", "commercial", "integration"}

// rawQueryAllowlist is every reviewed reference, keyed by
// "file|receiver type.Query", with the number of distinct references
// expected there across every tag set. A count that changes either way fails
// the test, so a new call cannot hide behind an existing entry and a removed
// one does not leave a stale grant. Entries for files that are not in the
// tree (the commercial submodule when it is not checked out) are skipped.
// Adding an entry is a security decision.
var rawQueryAllowlist = map[string]int{
	// The db-sync-server wrappers implement FullStorage by forwarding; their
	// Query is the interface method itself, passed through to the primary.
	"modules/commercial/db-sync-server/merged_storage.go|storage.FullStorage.Query": 1,
	"modules/commercial/db-sync-server/synced_storage.go|storage.FullStorage.Query": 1,

	// Developer diagnostics: separate binaries that open an engine of their
	// own and query it directly. They hold no principal, serve no request
	// and are not reachable from any tool or route.
	"cmd/test-all-tables/main.go|*surrealembedded.DB.Query":    2,
	"cmd/test-info/main.go|*surrealembedded.DB.Query":          2,
	"cmd/test-raw-db/main.go|*surrealembedded.DB.Query":        4,
	"cmd/test-simple-create/main.go|*surrealembedded.DB.Query": 5,
	// Behind tags: the SurrealQL probe (surrealprobe) checks statements
	// against an embedded engine of its own, and the v7 migration check
	// (tools) reads the schema version of a store it opens itself.
	"cmd/surrealql-probe/main.go|*surrealembedded.DB.Query":         1,
	"cmd/surrealql-probe/rm239.go|*surrealembedded.DB.Query":        1,
	"cmd/test-migration-v7/main.go|*storage.SurrealDBStorage.Query": 1,
}

type listedPackage struct {
	ImportPath      string
	Dir             string
	Export          string
	CompiledGoFiles []string
}

func goList(t *testing.T, root, tags string, args ...string) []listedPackage {
	t.Helper()
	base := []string{"list", "-e", "-json"}
	if tags != "" {
		base = append(base, "-tags", tags)
	}
	cmd := exec.Command("go", append(base, args...)...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v: %v\n%s", args, err, stderr.String())
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

func TestNothingOutsideStorageCallsTheRawQuery(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	found := map[string]map[string]bool{} // key -> distinct positions
	for _, tags := range rawQueryTagSets {
		scanRawQueries(t, root, tags, found)
	}

	keys := make([]string, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		positions := make([]string, 0, len(found[key]))
		for at := range found[key] {
			positions = append(positions, at)
		}
		sort.Strings(positions)
		if strings.HasPrefix(key, "reflect|") {
			for _, at := range positions {
				t.Errorf("%s looks the raw Query method up by name with reflect: the storage escape hatch is reachable only from internal/storage", at)
			}
			continue
		}
		want, allowed := rawQueryAllowlist[key]
		switch {
		case !allowed:
			for _, at := range positions {
				t.Errorf("%s references the raw Query method of %s: it carries no tenancy and reads across every org. Use a scoped storage method (storage.CodeSymbolLookup, storage.RecentActivityLister, CodeStorage) instead, or, if this is a reviewed pass-through, add %q to rawQueryAllowlist.",
					at, strings.SplitN(key, "|", 2)[1], key)
			}
		case len(positions) != want:
			t.Errorf("%s: %d references to the raw Query, allowlisted for %d: %s",
				key, len(positions), want, strings.Join(positions, ", "))
		}
	}
	for key, want := range rawQueryAllowlist {
		file := strings.SplitN(key, "|", 2)[0]
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			continue // not in this tree (submodule not checked out)
		}
		if _, ok := found[key]; !ok {
			t.Errorf("%s is allowlisted for %d references and has none: remove the entry", key, want)
		}
	}
}

// scanRawQueries type-checks the module under one tag set and adds every
// reference it finds to found, keyed by allowlist key, valued by position.
func scanRawQueries(t *testing.T, root, tags string, found map[string]map[string]bool) {
	t.Helper()

	// Export data for every dependency, so the checker imports compiled
	// packages instead of re-checking the world from source.
	exports := map[string]string{}
	for _, p := range goList(t, root, tags, "-export", "-deps", "./...") {
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{bufio.NewReader(f), f}, nil
	})

	add := func(key string, pos token.Position) {
		rel, err := filepath.Rel(root, pos.Filename)
		if err != nil {
			rel = pos.Filename
		}
		rel = filepath.ToSlash(rel)
		key = strings.Replace(key, "FILE", rel, 1)
		if found[key] == nil {
			found[key] = map[string]bool{}
		}
		found[key][fmt.Sprintf("%s:%d:%d", rel, pos.Line, pos.Column)] = true
	}

	storageDir := filepath.Join(root, "internal", "storage")
	checked := 0
	for _, p := range goList(t, root, tags, "-compiled", "./...") {
		if p.Dir == storageDir || strings.HasPrefix(p.Dir, storageDir+string(filepath.Separator)) {
			continue
		}
		if len(p.CompiledGoFiles) == 0 {
			continue
		}
		files := make([]*ast.File, 0, len(p.CompiledGoFiles))
		for _, name := range p.CompiledGoFiles {
			path := name
			if !filepath.IsAbs(path) {
				path = filepath.Join(p.Dir, name)
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				t.Fatalf("[tags %q] parse %s: %v", tags, path, err)
			}
			files = append(files, f)
		}

		info := &types.Info{
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Types:      map[ast.Expr]types.TypeAndValue{},
		}
		// A package that does not compile under this tag set (a stale
		// diagnostic) cannot be built into a binary, but it is still
		// scanned: the checker keeps going past the errors, and any Query
		// call whose receiver it could not resolve is reported as such.
		var typeErrs []error
		conf := types.Config{Importer: imp, Error: func(err error) { typeErrs = append(typeErrs, err) }}
		_, _ = conf.Check(p.ImportPath, fset, files, info)
		if len(typeErrs) > 0 {
			t.Logf("[tags %q] %s does not type-check (%v); scanning what resolves", tags, p.ImportPath, typeErrs[0])
			for _, f := range files {
				ast.Inspect(f, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Query" {
						if _, resolved := info.Selections[sel]; !resolved {
							add("FILE|unresolved.Query", fset.Position(sel.Sel.Pos()))
						}
					}
					return true
				})
			}
		}
		checked++

		for sel, selection := range info.Selections {
			if sel.Sel.Name != "Query" {
				continue
			}
			if selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr {
				continue // a field named Query
			}
			recv := types.TypeString(selection.Recv(), func(p *types.Package) string { return p.Name() })
			add("FILE|"+recv+".Query", fset.Position(sel.Sel.Pos()))
		}

		// reflect's MethodByName with a constant "Query".
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "MethodByName" {
					return true
				}
				if tv, ok := info.Types[call.Args[0]]; ok && tv.Value != nil && constant.StringVal(tv.Value) == "Query" {
					add("reflect|FILE", fset.Position(call.Pos()))
				}
				return true
			})
		}
	}

	if checked < 20 {
		t.Fatalf("[tags %q] only %d packages were type-checked; the scan is not seeing the module", tags, checked)
	}
}
