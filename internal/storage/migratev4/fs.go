package migratev4

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
)

// backupAndVerify copies src to backup (which must not exist) and checks that
// every file's sha256 matches. A mismatch removes nothing: the operator gets
// the error and both trees to compare.
func backupAndVerify(src, backup string) (int, error) {
	if _, err := os.Stat(backup); err == nil {
		return 0, fmt.Errorf("the backup path %s already exists", backup)
	}
	before, err := storedetect.Fingerprint(src)
	if err != nil {
		return 0, fmt.Errorf("cannot hash the source: %w", err)
	}
	if err := copyTree(src, backup); err != nil {
		return 0, fmt.Errorf("backup failed: %w", err)
	}
	return verifyBackup(src, backup, before)
}

// verifyBackup is a variable so a test can simulate a corrupted copy.
var verifyBackup = func(src, backup string, before map[string]string) (int, error) {
	after, err := storedetect.Fingerprint(backup)
	if err != nil {
		return 0, fmt.Errorf("cannot hash the backup: %w", err)
	}
	if same, diff := storedetect.SameFingerprint(before, after); !same {
		return 0, fmt.Errorf("%w (%s): %s vs %s", ErrBackupMismatch, diff, src, backup)
	}
	// The source must also still be what it was while it was copied.
	now, err := storedetect.Fingerprint(src)
	if err != nil {
		return 0, fmt.Errorf("cannot re-hash the source: %w", err)
	}
	if same, diff := storedetect.SameFingerprint(before, now); !same {
		return 0, fmt.Errorf("%w: the source changed during the backup (%s); is a server still running on it?", ErrBackupMismatch, diff)
	}
	return len(before), nil
}

// copyTree copies a directory tree, keeping file modes; it refuses symlinks,
// which a datastore does not contain.
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("refusing to copy the symlink %s", path)
		case !info.Mode().IsRegular():
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Sync(); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func treeSize(dir string) (int64, error) {
	var n int64
	err := filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			n += info.Size()
		}
		return nil
	})
	return n, err
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
