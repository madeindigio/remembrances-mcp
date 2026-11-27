package indexer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// containmentFixture is a project root next to a directory it must never
// reach: base/root/main.go, base/outside/secret.go, and base/root/escape.go,
// a symlink to the secret.
func containmentFixture(t *testing.T) (root, secret string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret = filepath.Join(outside, "secret.go")
	if err := os.WriteFile(secret, []byte("package secret\n\nfunc Secret() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "escape.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	return root, secret
}

// TestReindexFileStaysInsideTheProjectRoot: code_reindex_file takes the path
// from the caller, so `../`, an absolute path and a symlink out of the root
// must all be refused before anything is read, with the same fixed answer a
// missing file gets.
func TestReindexFileStaysInsideTheProjectRoot(t *testing.T) {
	root, secret := containmentFixture(t)
	st := newScopedStorage()
	st.project = &storage.CodeProject{ProjectID: "p", RootPath: root}
	idx := NewIndexer(st, nil, DefaultIndexerConfig())
	withCodeToolsRoots(t, os.TempDir())
	ctx := principal.NewContext(context.Background(), testPrincipal())

	before, _ := os.ReadFile(secret)
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("not code"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An existing non-code file answers exactly like a missing one.
	for _, rel := range []string{"../outside/secret.go", secret, "escape.go", "sub/../../outside/secret.go", "missing.go", "notes.txt", "missing.txt"} {
		err := idx.ReindexFile(ctx, "p", rel)
		if !errors.Is(err, ErrFileNotFound) || err.Error() != "file not found" {
			t.Errorf("ReindexFile(%q) returned %v, want exactly \"file not found\"", rel, err)
		}
	}
	if st.principalFor("SaveCodeSymbols") != nil || st.principalFor("SaveCodeFile") != nil {
		t.Error("a refused path still reached the index")
	}
	after, _ := os.ReadFile(secret)
	if string(after) != string(before) {
		t.Fatal("the file outside the root changed")
	}
}

// TestScanSkipsSymlinksThatEscapeTheRoot: the scanner does not index, hash or
// read a symlink whose target is outside the root.
func TestScanSkipsSymlinksThatEscapeTheRoot(t *testing.T) {
	root, _ := containmentFixture(t)
	if err := os.Symlink(filepath.Join(root, "main.go"), filepath.Join(root, "alias.go")); err != nil {
		t.Fatal(err)
	}

	result, err := NewFileScanner().Scan(root)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	got := map[string]bool{}
	for _, f := range result.Files {
		got[f.RelPath] = true
	}
	if got["escape.go"] {
		t.Error("the scanner indexed a symlink pointing outside the root")
	}
	if !got["main.go"] || !got["alias.go"] {
		t.Errorf("the scanner lost files inside the root: %v", got)
	}
	if result.SkippedReason["symlink_outside_root"] != 1 {
		t.Errorf("skip reasons %v, want one symlink_outside_root", result.SkippedReason)
	}
}
