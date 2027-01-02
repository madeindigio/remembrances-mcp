package mcp_tools

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
// parse. It also refuses reflect's MethodByName outside the storage layer:
// with the constant "Query", and with any argument that is not a constant,
// since that could be "Query" at run time.
//
// Coverage:
//
//   - build tags: the tag sets are derived from the //go:build lines of the
//     tree (the positive tags of every constraint, together, and each tag on
//     its own), so a file behind embedded_cuda, cublas, tools or commercial
//     is checked like any other;
//   - platforms: every tag set is checked for linux/amd64, linux/arm64,
//     darwin/arm64, darwin/amd64 and windows/amd64 (a constraint naming a
//     platform only on that platform). Cross-platform checks run with cgo
//     off, as a cross build would without a C toolchain, so cgo-only files
//     are checked on the host platform only;
//   - a package that does not type-check under some configuration is still
//     scanned: every selector named Query whose meaning the checker could not
//     resolve is reported as unresolved;
//   - nested Go modules (website, local-go-llama) are not part of this
//     module's `go list ./...`; they are scanned syntactically by directory,
//     and any selector named Query or MethodByName there is reported.
//
// modules/commercial is a git submodule inside this same Go module (it has
// no go.mod of its own), so when it is checked out its packages are part of
// `go list ./...` and every configuration covers them. Where it is not
// checked out the commercial entries of the allowlist are skipped.
//
// Test files are not scanned: fixtures legitimately seed rows with raw
// statements.

// rawQueryPlatforms are the GOOS/GOARCH pairs every tag set is checked for.
var rawQueryPlatforms = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64", "windows/amd64"}

// rawQueryAllowlist is every reviewed reference, keyed by
// "file|receiver type.Query", with the number of distinct references
// expected there across every configuration. A count that changes either way
// fails the test, so a new call cannot hide behind an existing entry and a
// removed one does not leave a stale grant. Entries for files that are not in
// the tree (the commercial submodule when it is not checked out) are skipped.
// Adding an entry is a security decision.
var rawQueryAllowlist = map[string]int{
	// The db-sync-server wrappers implement FullStorage by forwarding; their
	// Query is the interface method itself, passed through to the primary.
	"modules/commercial/db-sync-server/merged_storage.go|storage.FullStorage.Query": 1,
	"modules/commercial/db-sync-server/synced_storage.go|storage.FullStorage.Query": 1,

	// The team mode service reads and writes its own core tables (team,
	// team_token, team_invite) by record id, with no tenant data in them.
	// Its one read of memory tables is --adopt-legacy, which filters on the
	// legacy org explicitly and is reachable only from the team CLI and the
	// peer-uid-checked admin socket, never from a tool or a route. It also
	// writes and deletes the lease of the change feed for the team's own scope.
	"internal/team/service.go|team.Querier.Query": 21,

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
	"cmd/surrealql-probe/backend.go|*surrealembedded.DB.Query":      1,
	"cmd/surrealql-probe/main.go|main.backend.Query":                1,
	"cmd/surrealql-probe/risky.go|main.backend.Query":               2,
	"cmd/surrealql-probe/rm239.go|main.backend.Query":               1,
	"cmd/test-migration-v7/main.go|*storage.SurrealDBStorage.Query": 1,
}

type listedPackage struct {
	ImportPath      string
	Dir             string
	Export          string
	GoFiles         []string
	CgoFiles        []string
	CompiledGoFiles []string
}

// buildConfig is one configuration the module is checked under.
type buildConfig struct {
	platform string // GOOS/GOARCH
	tags     string // comma-separated
}

func (c buildConfig) String() string { return c.platform + " tags=" + c.tags }

func goList(t *testing.T, root string, cfg buildConfig, args ...string) []listedPackage {
	t.Helper()
	base := []string{"list", "-e", "-json"}
	if cfg.tags != "" {
		base = append(base, "-tags", cfg.tags)
	}
	cmd := exec.Command("go", append(base, args...)...)
	cmd.Dir = root
	goos, goarch, _ := strings.Cut(cfg.platform, "/")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	if cfg.platform != runtime.GOOS+"/"+runtime.GOARCH {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=0")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("[%s] go list %v: %v\n%s", cfg, args, err, stderr.String())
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

// platformTag classifies a build tag: a GOOS or GOARCH (the platform matrix
// covers those), one the toolchain sets itself, or a plain build tag.
func platformTag(tag string) (goos, goarch, implicit bool) {
	switch tag {
	case "linux", "darwin", "windows", "freebsd", "openbsd", "netbsd", "android", "ios", "js", "wasip1", "plan9", "solaris", "aix", "dragonfly", "illumos":
		return true, false, false
	case "amd64", "arm64", "386", "arm", "wasm", "riscv64", "ppc64le", "s390x", "mips64", "loong64":
		return false, true, false
	case "cgo", "gc", "gccgo":
		return false, false, true
	}
	return false, false, strings.HasPrefix(tag, "go1.")
}

// positiveTags collects the tags an expression requires (those not under a
// negation), split into build tags and platform requirements.
func positiveTags(x constraint.Expr, negated bool, tags map[string]bool, goos, goarch *string) {
	switch e := x.(type) {
	case *constraint.NotExpr:
		positiveTags(e.X, !negated, tags, goos, goarch)
	case *constraint.AndExpr:
		positiveTags(e.X, negated, tags, goos, goarch)
		positiveTags(e.Y, negated, tags, goos, goarch)
	case *constraint.OrExpr:
		positiveTags(e.X, negated, tags, goos, goarch)
		positiveTags(e.Y, negated, tags, goos, goarch)
	case *constraint.TagExpr:
		if negated {
			return
		}
		isOS, isArch, implicit := platformTag(e.Tag)
		switch {
		case implicit:
		case isOS:
			*goos = e.Tag
		case isArch:
			*goarch = e.Tag
		default:
			tags[e.Tag] = true
		}
	}
}

// buildConfigs derives the configurations from the //go:build lines of the
// module's files: the default build, each tag alone, and each constraint's
// positive tags together, on every platform, or on the one a constraint
// names.
func buildConfigs(t *testing.T, root string, nested map[string]bool) []buildConfig {
	t.Helper()
	type set struct {
		tags     string
		platform string // "" = every platform
	}
	sets := map[set]bool{{}: true}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (nested[path] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.PackageClauseOnly)
		if err != nil {
			return nil
		}
		for _, group := range f.Comments {
			for _, c := range group.List {
				if !constraint.IsGoBuild(c.Text) {
					continue
				}
				x, err := constraint.Parse(c.Text)
				if err != nil {
					continue
				}
				tags := map[string]bool{}
				var goos, goarch string
				positiveTags(x, false, tags, &goos, &goarch)
				names := make([]string, 0, len(tags))
				for tag := range tags {
					names = append(names, tag)
					sets[set{tags: tag}] = true
				}
				sort.Strings(names)
				platform := ""
				if goos != "" && goarch != "" {
					platform = goos + "/" + goarch
				}
				if len(names) > 0 {
					sets[set{tags: strings.Join(names, ","), platform: platform}] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk for build constraints: %v", err)
	}

	var configs []buildConfig
	for s := range sets {
		for _, platform := range rawQueryPlatforms {
			if s.platform == "" || s.platform == platform {
				configs = append(configs, buildConfig{platform: platform, tags: s.tags})
			}
		}
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].String() < configs[j].String() })
	return configs
}

// nestedModules returns the directories under root with a go.mod of their
// own: separate Go modules that `go list ./...` does not enter.
func nestedModules(t *testing.T, root string) map[string]bool {
	t.Helper()
	nested := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				nested[path] = true
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk for nested modules: %v", err)
	}
	return nested
}

func TestNothingOutsideStorageCallsTheRawQuery(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	nested := nestedModules(t, root)
	configs := buildConfigs(t, root, nested)
	// cublas and openblas appear only in local-go-llama, a nested module,
	// which is scanned syntactically with every file, whatever its tags.
	for _, want := range []string{"embedded", "embedded_cpu", "embedded_cuda", "embedded_cuda_portable", "embedded_metal", "unix", "tools", "surrealprobe", "commercial", "integration"} {
		seen := false
		for _, c := range configs {
			if strings.Contains(","+c.tags+",", ","+want+",") {
				seen = true
			}
		}
		if !seen {
			t.Errorf("no configuration covers the %q tag: the derivation of tag sets is not seeing the tree", want)
		}
	}

	found := map[string]map[string]bool{} // key -> distinct positions
	resolved := map[string]bool{}         // positions of Query selectors some configuration resolved
	for _, cfg := range configs {
		scanRawQueries(t, root, cfg, found, resolved)
	}
	// A selector the checker could not resolve in one configuration (a
	// dependency that needs cgo in a cross build, say) is a finding only if
	// no configuration resolved it: the source position is the same in all
	// of them, and one that resolved it has said what it is.
	if unresolved := found["unresolved"]; unresolved != nil {
		for at := range unresolved {
			if resolved[at] {
				delete(unresolved, at)
			}
		}
		if len(unresolved) == 0 {
			delete(found, "unresolved")
		}
	}
	for dir := range nested {
		scanNestedModule(t, root, dir, found)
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
		switch kind, _, _ := strings.Cut(key, "|"); kind {
		case "reflect":
			for _, at := range positions {
				t.Errorf("%s looks a method up by name with reflect (MethodByName with \"Query\" or a non-constant name): the storage escape hatch is reachable only from internal/storage", at)
			}
			continue
		case "unresolved":
			for _, at := range positions {
				t.Errorf("%s has a selector named Query that no configuration could type-check: review it, it may be a raw storage Query", at)
			}
			continue
		case "nested":
			for _, at := range positions {
				t.Errorf("%s, in a nested Go module, has a selector named Query or MethodByName: review it and keep the raw storage Query out", at)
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

// relPos renders a position relative to the module root.
func relPos(root string, pos token.Position) string {
	rel, err := filepath.Rel(root, pos.Filename)
	if err != nil {
		rel = pos.Filename
	}
	return fmt.Sprintf("%s:%d:%d", filepath.ToSlash(rel), pos.Line, pos.Column)
}

// record adds one finding. FILE in the key is replaced by the file.
func record(found map[string]map[string]bool, root, key string, pos token.Position) {
	at := relPos(root, pos)
	file, _, _ := strings.Cut(at, ":")
	key = strings.Replace(key, "FILE", file, 1)
	if found[key] == nil {
		found[key] = map[string]bool{}
	}
	found[key][at] = true
}

// scanRawQueries type-checks the module under one configuration and adds
// every reference it finds to found, keyed by allowlist key, valued by
// position.
func scanRawQueries(t *testing.T, root string, cfg buildConfig, found map[string]map[string]bool, resolved map[string]bool) {
	t.Helper()

	// Export data for every dependency, so the checker imports compiled
	// packages instead of re-checking the world from source.
	exports := map[string]string{}
	for _, p := range goList(t, root, cfg, "-export", "-deps", "./...") {
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
	}
	fset := token.NewFileSet()
	_, goarch, _ := strings.Cut(cfg.platform, "/")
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
	checked := 0
	for _, p := range goList(t, root, cfg, "-compiled", "./...") {
		if p.Dir == storageDir || strings.HasPrefix(p.Dir, storageDir+string(filepath.Separator)) {
			continue
		}
		// The compiled file list is what the build sees. When it is empty (a
		// package that needs cgo in a cross configuration, or that failed to
		// load), the source files are scanned instead, so nothing is skipped.
		names := p.CompiledGoFiles
		if len(names) == 0 {
			names = append(append([]string{}, p.GoFiles...), p.CgoFiles...)
		}
		if len(names) == 0 {
			continue
		}
		files := make([]*ast.File, 0, len(names))
		for _, name := range names {
			path := name
			if !filepath.IsAbs(path) {
				path = filepath.Join(p.Dir, name)
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				t.Fatalf("[%s] parse %s: %v", cfg, path, err)
			}
			files = append(files, f)
		}

		info := &types.Info{
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Types:      map[ast.Expr]types.TypeAndValue{},
			Uses:       map[*ast.Ident]types.Object{},
		}
		// A package that does not compile under this configuration (a stale
		// diagnostic, a platform it does not support) cannot be built into
		// a binary there, but it is still scanned: the checker keeps going
		// past the errors, and every selector named Query it could not
		// resolve is reported as such.
		var typeErrs []error
		conf := types.Config{
			Importer: imp,
			Sizes:    types.SizesFor("gc", goarch),
			Error:    func(err error) { typeErrs = append(typeErrs, err) },
		}
		_, _ = conf.Check(p.ImportPath, fset, files, info)
		checked++

		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name != "Query" {
						return true
					}
					if selection, ok := info.Selections[x]; ok {
						resolved[relPos(root, fset.Position(x.Sel.Pos()))] = true
						if selection.Kind() == types.MethodVal || selection.Kind() == types.MethodExpr {
							recv := types.TypeString(selection.Recv(), func(p *types.Package) string { return p.Name() })
							record(found, root, "FILE|"+recv+".Query", fset.Position(x.Sel.Pos()))
						}
						return true // a field named Query
					}
					if id, ok := x.X.(*ast.Ident); ok {
						if _, isPkg := info.Uses[id].(*types.PkgName); isPkg {
							resolved[relPos(root, fset.Position(x.Sel.Pos()))] = true
							return true // a package-level Query function
						}
					}
					if len(typeErrs) > 0 {
						record(found, root, "unresolved", fset.Position(x.Sel.Pos()))
					}
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "MethodByName" || len(x.Args) != 1 {
						return true
					}
					tv, ok := info.Types[x.Args[0]]
					if !ok || tv.Value == nil || tv.Value.Kind() != constant.String || constant.StringVal(tv.Value) == "Query" {
						record(found, root, "reflect|FILE", fset.Position(x.Pos()))
					}
				}
				return true
			})
		}
	}

	if checked < 20 {
		t.Fatalf("[%s] only %d packages were type-checked; the scan is not seeing the module", cfg, checked)
	}
}

// scanNestedModule scans a nested Go module syntactically: any selector named
// Query or MethodByName in a non-test file is reported for review.
func scanNestedModule(t *testing.T, root, dir string, found map[string]map[string]bool) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Query" || sel.Sel.Name == "MethodByName") {
				record(found, root, "nested|FILE", fset.Position(sel.Sel.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}
