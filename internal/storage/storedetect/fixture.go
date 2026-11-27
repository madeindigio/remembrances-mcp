package storedetect

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Fingerprint returns the sha256 of every regular file under dir, keyed by
// the slash-separated relative path. Two equal fingerprints mean the tree's
// bytes are unchanged; it is how "the files were not touched" is checked.
func Fingerprint(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return out, err
}

// SameFingerprint reports whether a and b list the same files with the same
// hashes, and names the first difference.
func SameFingerprint(a, b map[string]string) (bool, string) {
	for k, v := range a {
		if w, ok := b[k]; !ok {
			return false, "missing " + k
		} else if w != v {
			return false, "changed " + k
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			return false, "added " + k
		}
	}
	return true, ""
}
