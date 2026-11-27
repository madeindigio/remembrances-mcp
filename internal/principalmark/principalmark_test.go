package principalmark

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// allowedImporters are the only packages that may import principalmark:
// pkg/principal installs the setter, internal/storage marks the principals
// the legacy path mints, and this package's own tests.
var allowedImporters = []string{"internal/storage", "pkg/principal", "internal/principalmark"}

// TestOnlyTheLegacyPathMarksPrincipals scans every Go file of the module,
// tests and modules/commercial included (it is part of this module when
// checked out), and fails on any other importer. Being internal, the
// package is already out of reach of other modules; this keeps it out of
// reach of the rest of this one.
func TestOnlyTheLegacyPathMarksPrincipals(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const self = "github.com/madeindigio/remembrances-mcp/v2/internal/principalmark"
	scanned := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // a nested module cannot import an internal package of this one
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		scanned++
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p != self {
				continue
			}
			ok := false
			for _, allowed := range allowedImporters {
				if rel == allowed {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s imports internal/principalmark: only the legacy path (internal/storage) may mark a principal as local", filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator))))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("only %d Go files were scanned", scanned)
	}
}
