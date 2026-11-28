package mcp_tools

import (
	"os"
	"path/filepath"
	"testing"
)

// The kb_* tools join a caller-supplied document path to the knowledge base
// directory. Writes go through no symlink and never leave the directory;
// reads follow a symlink only to a target inside it.
func TestKnowledgeBaseFilesStayInsideTheDirectory(t *testing.T) {
	base := t.TempDir()
	kb := filepath.Join(base, "kb")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{kb, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kb, "note.md"), []byte("note"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(kb, "out.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(kb, "note.md"), filepath.Join(kb, "in.md")); err != nil {
		t.Fatal(err)
	}

	tm := &ToolManager{knowledgeBasePath: kb}

	for _, p := range []string{"../outside/secret", secret, "out", "in", "a/../../outside/secret"} {
		if err := tm.saveMarkdownFile(p, "pwned"); err == nil {
			t.Errorf("saveMarkdownFile(%q) was accepted", p)
		}
		if err := tm.removeMarkdownFile(p); err == nil {
			t.Errorf("removeMarkdownFile(%q) was accepted", p)
		}
	}
	for _, p := range []string{"../outside/secret", secret, "out"} {
		if got, err := tm.readMarkdownFile(p); err == nil || got != "" {
			t.Errorf("readMarkdownFile(%q) = %q, %v; want a refusal", p, got, err)
		}
	}

	if got, err := tm.readMarkdownFile("in"); err != nil || got != "note" {
		t.Errorf("a symlink inside the directory is not readable: %q (%v)", got, err)
	}
	if got, err := tm.readMarkdownFile("missing"); err != nil || got != "" {
		t.Errorf("a missing document returned %q, %v", got, err)
	}
	if err := tm.saveMarkdownFile("sub/new", "ok"); err != nil {
		t.Errorf("a normal write failed: %v", err)
	}

	if got, _ := os.ReadFile(secret); string(got) != "secret" {
		t.Fatalf("the file outside the directory changed: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(kb, "note.md")); string(got) != "note" {
		t.Fatalf("the file behind the inside symlink changed: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(kb, "in.md")); err != nil {
		t.Fatalf("the inside symlink was removed: %v", err)
	}
}

// kbFileExists names the file like the other file helpers: a document path
// without a markdown extension finds path + ".md" (a pre-v17 file).
func TestKBFileExistsUsesTheFileNameRule(t *testing.T) {
	kb := t.TempDir()
	if err := os.MkdirAll(filepath.Join(kb, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kb, "notes", "v1.2.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tm := &ToolManager{knowledgeBasePath: kb}
	for _, p := range []string{"notes/v1.2", "notes/v1.2.md"} {
		got, _ := tm.readMarkdownFile(p)
		if !tm.kbFileExists(p) || got != "x" {
			t.Errorf("%s: exists %v, read %q; both helpers must find notes/v1.2.md", p, tm.kbFileExists(p), got)
		}
	}
	if tm.kbFileExists("notes/v1") {
		t.Error("a missing file was reported")
	}
}
