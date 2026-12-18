package safety

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The Landlock sandbox gives commands read-write access to the whole
// project, .git included: Landlock cannot make a subdirectory read-only
// under a writable parent. Code a command runs (go test of model-written
// tests) could plant a hook or a config entry (core.fsmonitor,
// core.hooksPath, diff.external, a filter driver) that git later runs
// outside the sandbox. GitGuard detects such changes and restores the
// previous state.

const (
	gitGuardWalkLimit = 20000   // entries walked looking for nested .git
	gitGuardFileLimit = 1 << 20 // larger files are compared but not restored
	gitGuardMaxGitDir = 64      // nested repositories checked
)

type gitEntry struct {
	mode fs.FileMode
	link string // symlink target
	data []byte // regular file content (nil if too large)
	size int64
	big  bool
}

func (a gitEntry) equal(b gitEntry) bool {
	if a.mode != b.mode || a.link != b.link || a.size != b.size || a.big != b.big {
		return false
	}
	return a.big || bytes.Equal(a.data, b.data)
}

// GitSnapshot records the git files that can make git run code: config,
// config.worktree, info/attributes and hooks of the project's repository,
// nested repositories (bounded walk) and their modules and worktrees, and
// .git files (gitdir pointers).
type GitSnapshot struct {
	root    string
	entries map[string]gitEntry // relative path → state
}

// SnapshotGit records the guarded git files below root.
func SnapshotGit(root string) *GitSnapshot {
	s := &GitSnapshot{root: root, entries: map[string]gitEntry{}}
	for _, p := range guardedPaths(root) {
		if e, ok := readGitEntry(p); ok {
			rel, _ := filepath.Rel(root, p)
			s.entries[rel] = e
		}
	}
	return s
}

func readGitEntry(p string) (gitEntry, bool) {
	st, err := os.Lstat(p)
	if err != nil {
		return gitEntry{}, false
	}
	e := gitEntry{mode: st.Mode()}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		e.link, _ = os.Readlink(p)
	case st.Mode().IsRegular():
		e.size = st.Size()
		if st.Size() > gitGuardFileLimit {
			e.big = true
		} else if b, err := os.ReadFile(p); err == nil {
			e.data = b
		}
	}
	return e, true
}

// guardedPaths lists the files and directories to watch.
func guardedPaths(root string) []string {
	var out []string
	for _, g := range gitDirs(root) {
		st, err := os.Lstat(g)
		if err != nil {
			continue
		}
		out = append(out, g)
		if !st.IsDir() {
			continue // a gitdir pointer file or a symlink: watched itself
		}
		n := 0
		_ = filepath.WalkDir(g, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			n++
			if n > gitGuardWalkLimit {
				return filepath.SkipAll
			}
			rel, _ := filepath.Rel(g, p)
			rel = filepath.ToSlash(rel)
			name := d.Name()
			if d.IsDir() && p != g {
				switch name {
				case "objects", "refs", "logs", "lfs", "rr-cache", "fsmonitor--daemon":
					return filepath.SkipDir
				}
			}
			inHooks := strings.Contains("/"+rel+"/", "/hooks/") && name != "hooks"
			switch {
			case p == g:
			case inHooks:
				out = append(out, p)
				if d.IsDir() {
					return filepath.SkipDir // the directory itself is watched
				}
			case d.IsDir() && name == "hooks":
				out = append(out, p)
			case !d.IsDir() && (name == "config" || name == "config.worktree" || name == "commondir" ||
				strings.HasSuffix("/"+rel, "/info/attributes")):
				out = append(out, p)
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// gitDirs returns root/.git and the .git entries of nested repositories,
// found by a bounded walk that skips .reppu.
func gitDirs(root string) []string {
	var out []string
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		n++
		if n > gitGuardWalkLimit || len(out) >= gitGuardMaxGitDir {
			return filepath.SkipAll
		}
		name := d.Name()
		if name == ".git" {
			out = append(out, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && p != root && (name == ".reppu" || name == "node_modules") {
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

// GitChange describes one restored (or unrestorable) change.
type GitChange struct {
	Path     string // relative to the root
	What     string // "added", "changed", "removed"
	Restored bool
	Err      string
}

func (c GitChange) String() string {
	s := c.What + " " + c.Path
	switch {
	case c.What == "added repository":
		s += " (" + c.Err + ")"
	case c.Restored && c.What == "added":
		s += " (removed)"
	case c.Restored:
		s += " (restored)"
	case c.Err != "":
		s += " (NOT restored: " + c.Err + ")"
	}
	return s
}

// Diff returns the guarded paths that differ from the snapshot.
func (s *GitSnapshot) Diff() []GitChange {
	now := SnapshotGit(s.root)
	var out []GitChange
	for rel, e := range now.entries {
		old, ok := s.entries[rel]
		switch {
		case !ok:
			out = append(out, GitChange{Path: rel, What: "added"})
		case !old.equal(e):
			out = append(out, GitChange{Path: rel, What: "changed"})
		}
	}
	for rel := range s.entries {
		if _, ok := now.entries[rel]; !ok {
			out = append(out, GitChange{Path: rel, What: "removed"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Restore puts the guarded files back the way the snapshot found them and
// returns what it changed. Added files are deleted, changed and removed
// ones rewritten with their old content and mode.
func (s *GitSnapshot) Restore() []GitChange {
	changes := s.Diff()
	// Deletions first, deepest paths first; then restorations, shallowest
	// first so directories exist before their files.
	sort.SliceStable(changes, func(i, j int) bool {
		ai, aj := changes[i].What == "added", changes[j].What == "added"
		if ai != aj {
			return ai
		}
		if ai {
			return len(changes[i].Path) > len(changes[j].Path)
		}
		return len(changes[i].Path) < len(changes[j].Path)
	})
	for i := range changes {
		c := &changes[i]
		abs := filepath.Join(s.root, c.Path)
		if c.What == "added" {
			if st, err := os.Lstat(abs); err == nil && st.IsDir() && filepath.Base(abs) == ".git" {
				// A new nested repository: its config and hooks are
				// removed (listed separately), its objects are kept.
				c.What = "added repository"
				c.Err = "kept; its config and hooks were removed"
				continue
			}
			if err := os.RemoveAll(abs); err != nil {
				c.Err = err.Error()
			} else {
				c.Restored = true
			}
			continue
		}
		old := s.entries[c.Path]
		if err := restoreEntry(abs, old); err != nil {
			c.Err = err.Error()
		} else {
			c.Restored = true
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes
}

func restoreEntry(abs string, e gitEntry) error {
	if e.big {
		return errString("file too large to keep a copy")
	}
	// Whatever is there now (a symlink, a directory, a changed file) goes;
	// a directory is only replaced when the old entry was not one.
	if st, err := os.Lstat(abs); err == nil {
		if !(st.IsDir() && e.mode.IsDir()) {
			if err := os.RemoveAll(abs); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	switch {
	case e.mode.IsDir():
		if err := os.MkdirAll(abs, e.mode.Perm()); err != nil {
			return err
		}
		return os.Chmod(abs, e.mode.Perm())
	case e.mode&fs.ModeSymlink != 0:
		return os.Symlink(e.link, abs)
	case e.mode.IsRegular():
		f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, e.mode.Perm())
		if err != nil {
			return err
		}
		if _, err := f.Write(e.data); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Chmod(abs, e.mode.Perm())
	}
	return errString("unsupported file type")
}

type errString string

func (e errString) Error() string { return string(e) }
