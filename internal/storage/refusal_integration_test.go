//go:build integration

package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
)

// TestA4xEngineNeverTouchesA3xStore is the startup half of "a refused source
// is byte-identical afterwards". It needs the 4.x embedded library
// (REMEMBRANCES_SURREALDB_EMBEDDED_LIB); with the 3.x one there is nothing to
// refuse and it is skipped.
//
// Real 3.x stores can be supplied with REMEMBRANCES_3X_ROCKSDB_FIXTURE and
// REMEMBRANCES_3X_SURREALKV_FIXTURE (directories written by the 3.2.4
// library; they are copied, never used in place). Without them the test
// builds the minimal on-disk markers the detector and the wrapper read.
func TestA4xEngineNeverTouchesA3xStore(t *testing.T) {
	if envOrEmpty("SURREALDB_URL") != "" {
		t.Skip("the refusal is an embedded-engine property")
	}
	version, known, err := surrealembedded.EngineVersion(context.Background())
	if err != nil || !known || engineMajor(version) < 4 {
		t.Skipf("the loaded embedded engine is not 4.x (version %q, known %v, err %v)", version, known, err)
	}

	cases := []struct {
		name    string
		fixture string
		build   func(t *testing.T, dir string)
		want    error
	}{
		{"rocksdb", os.Getenv("REMEMBRANCES_3X_ROCKSDB_FIXTURE"), fakeRocksDB, ErrRocksDBStore},
		{"surrealkv-3x", os.Getenv("REMEMBRANCES_3X_SURREALKV_FIXTURE"), fakeSurrealKV3, ErrOutdated3xStore},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "store")
			if c.fixture != "" {
				if err := copyTree(c.fixture, dir); err != nil {
					t.Fatalf("copy fixture: %v", err)
				}
			} else {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				c.build(t, dir)
			}
			before, err := storedetect.Fingerprint(dir)
			if err != nil {
				t.Fatal(err)
			}

			for _, url := range []string{dir, "surrealkv://" + dir, "rocksdb://" + dir} {
				st := NewSurrealDBStorage(&ConnectionConfig{DBPath: url, UseEmbeddedLibs: true})
				err := st.Connect(context.Background())
				if err == nil {
					_ = st.Close()
					t.Fatalf("Connect(%s) opened a store 4.x must refuse", url)
				}
				if !errors.Is(err, c.want) {
					t.Errorf("Connect(%s) = %v, want %v", url, err, c.want)
				}
			}

			// The wrapper's own check, without the Go-side guard in front of
			// it: it must refuse with its error contract and touch nothing.
			if db, err := surrealembedded.NewFromURL(context.Background(), "surrealkv://"+dir); err == nil {
				_ = db.Close()
				t.Fatal("the 4.x wrapper opened a store it must refuse")
			} else if !errors.Is(wrapOutdatedStorageError(err), c.want) {
				t.Errorf("wrapper refusal %v does not map to %v", err, c.want)
			}

			after, err := storedetect.Fingerprint(dir)
			if err != nil {
				t.Fatal(err)
			}
			if same, diff := storedetect.SameFingerprint(before, after); !same {
				t.Fatalf("the refused store changed on disk: %s", diff)
			}
		})
	}
}

func fakeRocksDB(t *testing.T, dir string) {
	t.Helper()
	for name, body := range map[string]string{
		"CURRENT":         "MANIFEST-000005\n",
		"MANIFEST-000005": "\x00\x01manifest",
		"OPTIONS-000007":  "[Version]\n",
		"000004.log":      "log",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fakeSurrealKV3(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "manifest"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 16)
	binary.BigEndian.PutUint16(b, 1)
	if err := os.WriteFile(filepath.Join(dir, "manifest", "00000000000000000000.manifest"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
}
