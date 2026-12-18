package safety

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// reppu keeps its state below <root>/.reppu, a directory the model's
// commands can write to. A planted symlink (.reppu/notes.md → ~/.bashrc,
// .reppu/backups → ~) must not redirect reppu's own writes, so state
// files are written through these helpers: every directory between the
// root and the file must be a real directory (not a symlink), and files
// are replaced by temp file + rename (which replaces a symlink rather than
// writing through it) or opened with a check that the final component is
// not a symlink.
//
// Limitation: a symlink swapped in between the check and the write (a
// race with a concurrently running command) is not prevented.

// PrivateDir creates dir (which must be below root) with mode 0700 where it
// is missing, and fails when dir or any directory between root and dir is
// a symlink or not a directory.
func PrivateDir(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s is outside %s", dir, root)
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			if err := os.Mkdir(cur, 0o700); err != nil && !os.IsExist(err) {
				return err
			}
			st, err = os.Lstat(cur)
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to write through it", cur)
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", cur)
		}
	}
	return nil
}

// WritePrivate writes a state file below root (mode 0600) by temp file and
// rename, after PrivateDir checks its directory.
func WritePrivate(root, path string, data []byte) error {
	if err := PrivateDir(root, filepath.Dir(path)); err != nil {
		return err
	}
	return AtomicWrite(path, data, 0o600)
}

// OpenAppendPrivate opens (creating, mode 0600) a state file below root for
// appending. A symlink in its place, or in a directory above it, is refused.
func OpenAppendPrivate(root, path string) (*os.File, error) {
	if err := PrivateDir(root, filepath.Dir(path)); err != nil {
		return nil, err
	}
	before, lerr := os.Lstat(path)
	if lerr == nil && !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (symlink?); refusing to write", path)
	}
	flags := os.O_WRONLY | os.O_APPEND
	if lerr != nil {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || (lerr == nil && !os.SameFile(before, after)) {
		f.Close()
		return nil, fmt.Errorf("%s changed while opening; refusing to write", path)
	}
	return f, nil
}

// CreatePrivateTemp creates a new file with a random name (O_EXCL, 0600) in
// dir below root.
func CreatePrivateTemp(root, dir, pattern string) (*os.File, error) {
	if err := PrivateDir(root, dir); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, pattern)
}
