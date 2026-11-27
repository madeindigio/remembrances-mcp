package storedetect

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// RocksDBFixture writes the two files Detect looks at for a RocksDB store.
func rocksFixture(t *testing.T, dir string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, "CURRENT"), []byte("MANIFEST-000005\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "MANIFEST-000005"), []byte{1, 2, 3}, 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "OPTIONS-000007"), []byte("[Version]"), 0o644))
}

func kvFixture(t *testing.T, dir string, version uint16) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(dir, "manifest"), 0o755))
	var b [8]byte
	binary.BigEndian.PutUint16(b[:], version)
	must(t, os.WriteFile(filepath.Join(dir, manifestV0), b[:], 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	root := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(root, name)
		must(t, os.MkdirAll(p, 0o755))
		return p
	}

	rocks := mk("rocks")
	rocksFixture(t, rocks)
	kv3 := mk("kv3")
	kvFixture(t, kv3, 1)
	kv4 := mk("kv4")
	kvFixture(t, kv4, 2)
	stray := mk("stray")
	must(t, os.WriteFile(filepath.Join(stray, "notes.txt"), []byte("x"), 0o644))
	dangling := mk("dangling")
	must(t, os.WriteFile(filepath.Join(dangling, "CURRENT"), []byte("MANIFEST-000009\n"), 0o644))

	cases := map[string]Kind{
		filepath.Join(root, "nope"): Missing,
		mk("empty"):                 Empty,
		rocks:                       RocksDB,
		kv3:                         SurrealKV3,
		kv4:                         SurrealKV4,
		stray:                       Unknown,
		dangling:                    Unknown,
	}
	for path, want := range cases {
		got, err := Detect(path)
		if err != nil || got != want {
			t.Errorf("Detect(%s) = %v, %v; want %v", filepath.Base(path), got, err, want)
		}
	}
	if !RocksDB.NeedsMigrateV4() || !SurrealKV3.NeedsMigrateV4() || SurrealKV4.NeedsMigrateV4() || Empty.NeedsMigrateV4() {
		t.Error("NeedsMigrateV4 is wrong")
	}
}

func TestPathOf(t *testing.T) {
	cases := map[string]string{
		"/data/db":             "/data/db",
		"surrealkv:///data/db": "/data/db",
		"rocksdb:///data/db":   "/data/db",
		"file:///data/db":      "/data/db",
		"memory":               "",
		"ws://localhost:8000":  "",
	}
	for in, want := range cases {
		got, ok := PathOf(in)
		if got != want || ok != (want != "") {
			t.Errorf("PathOf(%q) = %q, %v", in, got, ok)
		}
	}
}
