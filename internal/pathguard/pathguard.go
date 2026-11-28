// Package pathguard keeps file access inside a root directory.
//
// Every place that turns a relative path into a file on disk (a project root
// plus a caller-supplied or stored file_path, the knowledge base directory
// plus a document path) goes through it. A path is refused when it is
// absolute, when it has a `..` component, or when it resolves outside the
// root; the two entry points differ only in how they treat symlinks:
//
//   - ReadPath follows a symlink only when its resolved target stays inside
//     the resolved root.
//   - WritePath follows none: the final path and every existing component
//     under the root are checked with Lstat, and any symlink among them is
//     refused, even one whose target is inside the root, because a write is
//     where a swapped link does damage.
//
// The checks run at resolution time. A component replaced between the check
// and the open is not caught; the code index and the knowledge base are not
// written by untrusted local users, and the threat here is a path string
// supplied over the wire or stored in the database.
package pathguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrOutsideRoot is returned for every refused path. It carries no detail
// about where the path pointed.
var ErrOutsideRoot = errors.New("path is outside the root")

// ErrSymlink is returned by WritePath when the path goes through a symlink.
var ErrSymlink = fmt.Errorf("%w: refusing to write through a symlink", ErrOutsideRoot)

// cleanRel validates a relative path and returns it cleaned. It refuses an
// empty path, an absolute one, a NUL byte, any `..` component (anywhere, even
// one that would cancel out), and a path that names the root itself.
func cleanRel(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", ErrOutsideRoot
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || filepath.VolumeName(rel) != "" {
		return "", ErrOutsideRoot
	}
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return "", ErrOutsideRoot
		}
	}
	clean := filepath.Clean(rel)
	if clean == "." {
		return "", ErrOutsideRoot
	}
	return clean, nil
}

// within reports whether target is root or below it. Both must be absolute
// and clean.
func within(root, target string) bool {
	r, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if r == "." {
		return false
	}
	return r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

// realRoot resolves the root to an absolute path with its own symlinks
// evaluated. The root is operator configuration and may itself sit under a
// symlink; only what is below it is policed.
func realRoot(root string) (string, error) {
	if root == "" {
		return "", ErrOutsideRoot
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// ReadPath returns the file rel names under root, for reading. The returned
// path has every symlink resolved, and it is inside the resolved root. A
// missing file is reported as an error wrapping fs.ErrNotExist, so callers
// keep telling "absent" from "refused".
func ReadPath(root, rel string) (string, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return "", err
	}
	base, err := realRoot(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(base, clean)
	if !within(base, joined) {
		return "", ErrOutsideRoot
	}
	target, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w", fs.ErrNotExist)
		}
		return "", err
	}
	if !within(base, target) {
		return "", ErrOutsideRoot
	}
	return target, nil
}

// WritePath returns the file rel names under root, for writing or removing.
// No existing component below the root, the final one included, may be a
// symlink. Components that do not exist yet are allowed (the caller may be
// about to create them). A root that does not exist yet is allowed too, as
// the knowledge base directory is created on first write.
func WritePath(root, rel string) (string, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return "", err
	}
	base, err := realRoot(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if base, err = filepath.Abs(root); err != nil {
			return "", err
		}
	}
	joined := filepath.Join(base, clean)
	if !within(base, joined) {
		return "", ErrOutsideRoot
	}

	current := base
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			break // nothing below a missing component exists either
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", ErrSymlink
		}
	}
	return joined, nil
}

// WatchableDir reports whether a watcher may add path: it must be a real
// directory, not a symlink to one, and resolve inside root. fsnotify follows
// a symlinked directory it is asked to watch, so a link planted in a watched
// tree would otherwise extend the watch, and everything the watcher then
// reads, to wherever it points.
func WatchableDir(root, path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	return ContainedTarget(root, path)
}

// IsSymlinkedDir reports whether path is a symlink whose target is a
// directory. A watcher skips such an entry entirely.
func IsSymlinkedDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return false
	}
	target, err := os.Stat(path)
	return err == nil && target.IsDir()
}

// ErrNotRegular is returned for a path that is not a regular file: a FIFO,
// a device, a socket or a directory. Opening a FIFO for reading blocks until
// a writer appears, and opening a device can have side effects, so none of
// them is ever opened.
var ErrNotRegular = errors.New("not a regular file")

// OpenRegular opens path for reading only if it is a regular file (following
// symlinks; containment is the caller's job). The type is checked before
// opening, so a FIFO or a device is never opened, and again on the open
// descriptor, which is opened non-blocking so that a FIFO swapped in between
// cannot hang the caller.
func OpenRegular(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err = f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, ErrNotRegular
	}
	return f, nil
}

// ReadRegularFile is os.ReadFile through OpenRegular.
func ReadRegularFile(path string) ([]byte, error) {
	f, err := OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// IsRegularEntry reports whether a walked entry may be opened: a regular file,
// or a symlink whose target is one. Every other type is skipped unopened.
func IsRegularEntry(d fs.DirEntry, path string) bool {
	if d.Type().IsRegular() {
		return true
	}
	if d.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// ContainedTarget reports whether path, an entry found while walking root,
// resolves inside root. It is for walkers, which see real directory entries
// and only need to know whether a symlink among them escapes.
func ContainedTarget(root, path string) bool {
	base, err := realRoot(root)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return within(base, target)
}
