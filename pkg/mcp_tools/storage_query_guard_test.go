package mcp_tools

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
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
// parse. modules/commercial is covered whenever the submodule is checked out,
// because its packages are then part of `go list ./...`.
//
// Test files are not scanned: fixtures legitimately seed rows with raw
// statements.

// rawQueryAllowlist is every reviewed reference, keyed by
// "file|receiver type.Query", with the number of references expected there.
// A count that changes either way fails the test, so a new call cannot hide
// behind an existing entry and a removed one does not leave a stale grant.
// Entries for files that are not in the tree (the commercial submodule when it
// is not checked out) are skipped. Adding an entry is a security decision.
var rawQueryAllowlist = map[string]int{
	// The db-sync-server wrappers implement FullStorage by forwarding; their
	// Query is the interface method itself, passed through to the primary.
	"modules/commercial/db-sync-server/merged_storage.go|storage.FullStorage.Query": 1,
	"modules/commercial/db-sync-server/synced_storage.go|storage.FullStorage.Query": 1,

	// Developer diagnostics: separate binaries that open an embedded engine
	// of their own and query it directly. They hold no principal, serve no
	// request and are not reachable from any tool or route.
	"cmd/test-all-tables/main.go|*surrealembedded.DB.Query":    2,
	"cmd/test-info/main.go|*surrealembedded.DB.Query":          2,
	"cmd/test-raw-db/main.go|*surrealembedded.DB.Query":        4,
	"cmd/test-simple-create/main.go|*surrealembedded.DB.Query": 5,
}

type listedPackage struct {
	ImportPath      string
	Dir             string
	Export          string
	CompiledGoFiles []string
}

func goList(t *testing.T, root string, args ...string) []listedPackage {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list", "-e", "-json"}, args...)...)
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

	// Export data for every dependency, so the checker imports compiled
	// packages instead of re-checking the world from source.
	exports := map[string]string{}
	for _, p := range goList(t, root, "-export", "-deps", "./...") {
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

	storageDir := filepath.Join(root, "internal", "storage")
	found := map[string][]string{} // key -> positions
	checked := 0

	for _, p := range goList(t, root, "-compiled", "./...") {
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
				t.Fatalf("parse %s: %v", path, err)
			}
			files = append(files, f)
		}

		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
		conf := types.Config{Importer: imp}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatalf("type-check %s: %v", p.ImportPath, err)
		}
		checked++

		for sel, selection := range info.Selections {
			if sel.Sel.Name != "Query" {
				continue
			}
			if selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr {
				continue // a field named Query
			}
			pos := fset.Position(sel.Sel.Pos())
			rel, err := filepath.Rel(root, pos.Filename)
			if err != nil {
				rel = pos.Filename
			}
			rel = filepath.ToSlash(rel)
			recv := types.TypeString(selection.Recv(), func(p *types.Package) string { return p.Name() })
			key := rel + "|" + recv + ".Query"
			found[key] = append(found[key], fmt.Sprintf("%s:%d", rel, pos.Line))
		}
	}

	if checked < 20 {
		t.Fatalf("only %d packages were type-checked; the scan is not seeing the module", checked)
	}

	keys := make([]string, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		positions := found[key]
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
