package pathguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// fixture builds:
//
//	outside/secret.txt
//	root/inside.txt
//	root/dir/nested.txt
//	root/link-out      -> outside/secret.txt
//	root/link-in       -> root/inside.txt
//	root/dirlink-in    -> root/dir
//	root/dirlink-out   -> outside
func fixture(t *testing.T) (root, outside string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "root")
	outside = filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(root, "dir"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(outside, "secret.txt"):  "secret",
		filepath.Join(root, "inside.txt"):     "inside",
		filepath.Join(root, "dir/nested.txt"): "nested",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{
		"link-out":    filepath.Join(outside, "secret.txt"),
		"link-in":     filepath.Join(root, "inside.txt"),
		"dirlink-in":  filepath.Join(root, "dir"),
		"dirlink-out": outside,
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	return root, outside
}

func TestReadPath(t *testing.T) {
	root, _ := fixture(t)

	refused := []string{
		"", ".", "..", "../outside/secret.txt", "dir/../inside.txt", "dir/../../outside/secret.txt",
		"/etc/passwd", filepath.Join(root, "inside.txt"), `..\outside`,
		"link-out", "dirlink-out/secret.txt",
	}
	for _, rel := range refused {
		if got, err := ReadPath(root, rel); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("ReadPath(%q) = %q, %v; want ErrOutsideRoot", rel, got, err)
		}
	}

	allowed := map[string]string{
		"inside.txt":            "inside",
		"./dir/nested.txt":      "nested",
		"link-in":               "inside",
		"dirlink-in/nested.txt": "nested",
	}
	for rel, want := range allowed {
		got, err := ReadPath(root, rel)
		if err != nil {
			t.Errorf("ReadPath(%q): %v", rel, err)
			continue
		}
		content, err := os.ReadFile(got)
		if err != nil || string(content) != want {
			t.Errorf("ReadPath(%q) = %q reads %q (%v), want %q", rel, got, content, err, want)
		}
	}

	if _, err := ReadPath(root, "missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file returned %v, want fs.ErrNotExist", err)
	}
}

func TestWritePath(t *testing.T) {
	root, outside := fixture(t)

	refused := []string{
		"", "..", "../outside/secret.txt", "dir/../inside.txt", "/tmp/x", filepath.Join(root, "inside.txt"),
		// Every symlink is refused for writing, wherever it points.
		"link-out", "link-in", "dirlink-in/nested.txt", "dirlink-in/new.txt", "dirlink-out/secret.txt",
	}
	for _, rel := range refused {
		if got, err := WritePath(root, rel); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("WritePath(%q) = %q, %v; want ErrOutsideRoot", rel, got, err)
		}
	}

	for _, rel := range []string{"inside.txt", "dir/nested.txt", "new.txt", "newdir/deeper/new.txt"} {
		got, err := WritePath(root, rel)
		if err != nil {
			t.Errorf("WritePath(%q): %v", rel, err)
			continue
		}
		if filepath.Dir(got) == outside {
			t.Errorf("WritePath(%q) = %q escapes", rel, got)
		}
	}

	// A root that does not exist yet (a knowledge base before its first
	// write) is allowed.
	if _, err := WritePath(filepath.Join(root, "not-yet"), "a.md"); err != nil {
		t.Errorf("WritePath under a missing root: %v", err)
	}

	if content, _ := os.ReadFile(filepath.Join(outside, "secret.txt")); string(content) != "secret" {
		t.Fatalf("the file outside the root changed: %q", content)
	}
}

func TestContainedTarget(t *testing.T) {
	root, _ := fixture(t)
	if !ContainedTarget(root, filepath.Join(root, "link-in")) {
		t.Error("a link inside the root was reported as escaping")
	}
	if ContainedTarget(root, filepath.Join(root, "link-out")) {
		t.Error("a link outside the root was reported as contained")
	}
}
