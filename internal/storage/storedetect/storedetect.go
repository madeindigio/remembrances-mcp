// Package storedetect tells what kind of SurrealDB datastore a directory
// holds, by reading a few bytes and never opening it.
//
// It exists because opening is not safe. SurrealDB 4.0.1 runs SurrealKV 1.4,
// whose automatic migrations rewrite a store on open, before SurrealDB's own
// "this was written by 3.x" refusal runs:
//
//   - a RocksDB directory has its files moved into _rocksdb_backup/;
//   - a 3.x SurrealKV (v0.x format) directory is rewritten, after which 3.x
//     can no longer open it.
//
// So every path that might reach a 4.x engine is classified here first, and a
// store that must be refused is refused with the bytes on disk unchanged. The
// heuristics are the ones the 4.x embedded wrapper uses (check_store in
// surrealdb-embedded), so the Go and Rust sides agree.
package storedetect

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Kind is what a datastore directory holds.
type Kind int

const (
	// Missing: the path does not exist. A new store would be created there.
	Missing Kind = iota
	// Empty: an existing, empty directory.
	Empty
	// RocksDB: a RocksDB store (CURRENT naming an existing MANIFEST-*). Every
	// embedded 3.x install that used a plain path holds one.
	RocksDB
	// SurrealKV3: a SurrealKV store in the v0.x on-disk format (manifest
	// format version 1), which every SurrealDB 3.x release wrote.
	SurrealKV3
	// SurrealKV4: a SurrealKV store in a newer format, which 4.x opens.
	SurrealKV4
	// Unknown: a non-empty directory that is none of the above, or a file.
	Unknown
)

func (k Kind) String() string {
	switch k {
	case Missing:
		return "missing"
	case Empty:
		return "empty"
	case RocksDB:
		return "rocksdb"
	case SurrealKV3:
		return "surrealkv-3x"
	case SurrealKV4:
		return "surrealkv-4x"
	default:
		return "unknown"
	}
}

// NeedsMigrateV4 reports whether a 4.x engine must not open this kind.
func (k Kind) NeedsMigrateV4() bool { return k == RocksDB || k == SurrealKV3 }

// manifestV0 is the first SurrealKV manifest file. Its first two bytes are
// the big-endian manifest format version.
var manifestV0 = filepath.Join("manifest", fmt.Sprintf("%020d.manifest", 0))

// Detect classifies the datastore at path. It only stats files and reads the
// RocksDB CURRENT file and two bytes of the SurrealKV manifest.
func Detect(path string) (Kind, error) {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Missing, nil
	}
	if err != nil {
		return Unknown, err
	}
	if !st.IsDir() {
		return Unknown, nil
	}
	if isRocksDB(path) {
		return RocksDB, nil
	}
	if v, ok := manifestVersion(path); ok {
		if v == 1 {
			return SurrealKV3, nil
		}
		return SurrealKV4, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return Unknown, err
	}
	if len(entries) == 0 {
		return Empty, nil
	}
	return Unknown, nil
}

func isRocksDB(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "CURRENT"))
	if err != nil {
		return false
	}
	name := strings.TrimRight(string(b), "\r\n")
	if !strings.HasPrefix(name, "MANIFEST-") {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, name))
	return err == nil && st.Mode().IsRegular()
}

func manifestVersion(dir string) (uint16, bool) {
	f, err := os.Open(filepath.Join(dir, manifestV0))
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var b [2]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return 0, false
	}
	return binary.BigEndian.Uint16(b[:]), true
}

// PathOf returns the filesystem path of an embedded datastore URL, and false
// for memory and for anything that is not a local store.
func PathOf(url string) (string, bool) {
	u := strings.TrimSpace(url)
	switch {
	case u == "" || u == "memory" || strings.HasPrefix(u, "memory://") || strings.HasPrefix(u, "mem://"):
		return "", false
	case strings.HasPrefix(u, "surrealkv://"):
		return strings.TrimPrefix(u, "surrealkv://"), true
	case strings.HasPrefix(u, "rocksdb://"):
		return strings.TrimPrefix(u, "rocksdb://"), true
	case strings.HasPrefix(u, "file://"):
		return strings.TrimPrefix(u, "file://"), true
	case strings.Contains(u, "://"):
		return "", false
	default:
		return u, true
	}
}
