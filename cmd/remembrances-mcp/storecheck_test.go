package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
)

func TestCheckStore(t *testing.T) {
	t.Setenv(dockerHintEnv, "docker run --rm -v <data>:/data IMG migrate-v4 --source {source} --target {target}")
	dir := t.TempDir()
	rocks := filepath.Join(dir, "database.db")
	_ = os.MkdirAll(rocks, 0o755)
	_ = os.WriteFile(filepath.Join(rocks, "CURRENT"), []byte("MANIFEST-000005\n"), 0o644)
	_ = os.WriteFile(filepath.Join(rocks, "MANIFEST-000005"), []byte("m"), 0o644)
	before, _ := storedetect.Fingerprint(rocks)

	var out bytes.Buffer
	if code := runCheckStore([]string{rocks}, &out); code != 3 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	want := "migrate-v4 --source " + rocks + " --target " + filepath.Join(dir, "database4.db")
	if !strings.Contains(out.String(), want) {
		t.Fatalf("the hint is not the exact command:\n%s", out.String())
	}
	after, _ := storedetect.Fingerprint(rocks)
	if same, diff := storedetect.SameFingerprint(before, after); !same {
		t.Fatalf("check-store changed the store: %s", diff)
	}

	out.Reset()
	if code := runCheckStore([]string{"surrealkv://" + filepath.Join(dir, "new.db")}, &out); code != 0 {
		t.Fatalf("a missing store must pass: %d %s", code, out.String())
	}
	stray := filepath.Join(dir, "stray")
	_ = os.MkdirAll(stray, 0o755)
	_ = os.WriteFile(filepath.Join(stray, "x"), []byte("x"), 0o644)
	if code := runCheckStore([]string{stray}, &out); code != 4 {
		t.Fatalf("an unknown directory must be refused: %d", code)
	}
}
