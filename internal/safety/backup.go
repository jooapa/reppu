package safety

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AtomicWrite writes data to path through a temp file in the same directory
// and a rename. Parent directories are created (0755 for project dirs).
func AtomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if st, err := os.Stat(path); err == nil {
		perm = st.Mode().Perm()
	}
	f, err := os.CreateTemp(dir, ".reppu-tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(perm)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, werr)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// Change records one file modification.
type Change struct {
	Seq     int       `json:"seq"`
	Path    string    `json:"path"` // relative to root, slash-separated
	Backup  string    `json:"backup,omitempty"`
	Existed bool      `json:"existed"`
	Time    time.Time `json:"time"`
	Undone  bool      `json:"undone,omitempty"`
}

// Backups stores pre-change copies of files for /undo and /diff.
type Backups struct {
	Root    string
	Dir     string // <root>/.reppu/backups/<session>
	Changes []Change
	Enabled bool
}

// NewBackups opens (or resumes) the backup store of a session.
func NewBackups(root, session string, enabled bool) *Backups {
	b := &Backups{Root: root, Dir: filepath.Join(root, ".reppu", "backups", session), Enabled: enabled}
	if data, err := os.ReadFile(filepath.Join(b.Dir, "index.json")); err == nil {
		_ = json.Unmarshal(data, &b.Changes)
	}
	return b
}

func flatten(rel string) string {
	r := strings.NewReplacer("/", "__", "\\", "__", ":", "_")
	return r.Replace(rel)
}

// Save records the current state of rel before it is changed.
func (b *Backups) Save(rel string) error {
	if !b.Enabled {
		return nil
	}
	seq := 1
	if n := len(b.Changes); n > 0 {
		seq = b.Changes[n-1].Seq + 1
	}
	c := Change{Seq: seq, Path: filepath.ToSlash(rel), Time: time.Now()}
	abs := filepath.Join(b.Root, filepath.FromSlash(rel))
	data, err := os.ReadFile(abs)
	switch {
	case err == nil:
		c.Existed = true
		c.Backup = filepath.Join(b.Dir, fmt.Sprintf("%d-%s", seq, flatten(c.Path)))
		if err := WritePrivate(b.Root, c.Backup, data); err != nil {
			return fmt.Errorf("backup %s: %w", rel, err)
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return fmt.Errorf("backup %s: %w", rel, err)
	}
	b.Changes = append(b.Changes, c)
	return b.saveIndex()
}

func (b *Backups) saveIndex() error {
	data, _ := json.MarshalIndent(b.Changes, "", " ")
	return WritePrivate(b.Root, filepath.Join(b.Dir, "index.json"), data)
}

// ErrNothingToUndo is returned when there are no changes left.
var ErrNothingToUndo = errors.New("nothing to undo")

// Undo restores the most recent change that was not undone yet.
func (b *Backups) Undo() (Change, error) {
	for i := len(b.Changes) - 1; i >= 0; i-- {
		c := b.Changes[i]
		if c.Undone {
			continue
		}
		if err := b.restore(c); err != nil {
			return c, err
		}
		b.Changes[i].Undone = true
		return c, b.saveIndex()
	}
	return Change{}, ErrNothingToUndo
}

// LastActiveFor returns the most recent change to rel not undone yet.
func (b *Backups) LastActiveFor(rel string) (Change, bool) {
	for i := len(b.Changes) - 1; i >= 0; i-- {
		if !b.Changes[i].Undone && b.Changes[i].Path == rel {
			return b.Changes[i], true
		}
	}
	return Change{}, false
}

// UndoPath restores the most recent change to rel.
func (b *Backups) UndoPath(rel string) (Change, error) {
	for i := len(b.Changes) - 1; i >= 0; i-- {
		c := b.Changes[i]
		if c.Undone || c.Path != rel {
			continue
		}
		if err := b.restore(c); err != nil {
			return c, err
		}
		b.Changes[i].Undone = true
		return c, b.saveIndex()
	}
	return Change{}, ErrNothingToUndo
}

func (b *Backups) restore(c Change) error {
	abs := filepath.Join(b.Root, filepath.FromSlash(c.Path))
	// index.json lives in the project and could be edited: never restore
	// outside the root or from outside this session's backup directory.
	if !Within(b.Root, filepath.Clean(abs)) || abs == b.Root {
		return fmt.Errorf("undo %s: path outside project", c.Path)
	}
	if c.Existed && !Within(b.Dir, filepath.Clean(c.Backup)) {
		return fmt.Errorf("undo %s: backup outside %s", c.Path, b.Dir)
	}
	if c.Existed {
		data, err := os.ReadFile(c.Backup)
		if err != nil {
			return fmt.Errorf("undo %s: %w", c.Path, err)
		}
		return AtomicWrite(abs, data, 0o644)
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("undo %s: %w", c.Path, err)
	}
	return nil
}

// LastActive returns the most recent change not undone, if any.
func (b *Backups) LastActive() (Change, bool) {
	for i := len(b.Changes) - 1; i >= 0; i-- {
		if !b.Changes[i].Undone {
			return b.Changes[i], true
		}
	}
	return Change{}, false
}

// Diff returns the cumulative diff of every changed file against its state
// at session start.
func (b *Backups) Diff() string {
	seen := map[string]bool{}
	var sb strings.Builder
	for _, c := range b.Changes {
		if seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		var old string
		if c.Existed {
			d, err := os.ReadFile(c.Backup)
			if err != nil {
				fmt.Fprintf(&sb, "%s: backup missing\n", c.Path)
				continue
			}
			old = string(d)
		}
		cur, err := os.ReadFile(filepath.Join(b.Root, filepath.FromSlash(c.Path)))
		curExists := err == nil
		if string(cur) == old && curExists == c.Existed {
			continue
		}
		oldName, newName := "a/"+c.Path, "b/"+c.Path
		if !c.Existed {
			oldName = "/dev/null"
		}
		if !curExists {
			newName = "/dev/null"
		}
		a, bl := SplitLines(old), SplitLines(string(cur))
		if len(a) > 5000 || len(bl) > 5000 {
			fmt.Fprintf(&sb, "%s: changed (too large to diff)\n", c.Path)
			continue
		}
		sb.WriteString(Unified(oldName, newName, LineDiff(a, bl), 3, 0))
	}
	return sb.String()
}

// ExcludeFromGit adds ".reppu/" to .git/info/exclude when root is a git repo.
func ExcludeFromGit(root string) error {
	gitDir := filepath.Join(root, ".git")
	st, err := os.Stat(gitDir)
	if err != nil || !st.IsDir() {
		return nil
	}
	p := filepath.Join(gitDir, "info", "exclude")
	data, _ := os.ReadFile(p)
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == ".reppu/" || strings.TrimSpace(l) == ".reppu" {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		data = append(data, '\n')
	}
	data = append(data, ".reppu/\n"...)
	return AtomicWrite(p, data, 0o644) // replaces a symlink, never writes through it
}
