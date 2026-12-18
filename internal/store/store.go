// Package store persists sessions (JSON Lines), input history and the
// per-project allowlist.
package store

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"reppu/internal/safety"
)

// Record is one line of a session transcript.
type Record struct {
	Time time.Time       `json:"t"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Session appends records to <root>/.reppu/sessions/<id>.jsonl.
type Session struct {
	ID   string
	Path string
	mu   sync.Mutex
	f    *os.File
}

// NewSessionID returns an id in the YYYYMMDD-HHMMSS format.
func NewSessionID(t time.Time) string { return t.Format("20060102-150405") }

// SessionsDir is where a project's transcripts live.
func SessionsDir(root string) string { return filepath.Join(root, ".reppu", "sessions") }

// OpenSession opens (creating or appending) the transcript for id.
func OpenSession(root, id string) (*Session, error) {
	dir := SessionsDir(root)
	p := filepath.Join(dir, id+".jsonl")
	f, err := safety.OpenAppendPrivate(root, p)
	if err != nil {
		return nil, fmt.Errorf("open session: %w", err)
	}
	return &Session{ID: id, Path: p, f: f}, nil
}

// UniqueSessionID returns a new id that does not collide with an existing file.
func UniqueSessionID(root string, t time.Time) string {
	id := NewSessionID(t)
	base := id
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(SessionsDir(root), id+".jsonl")); errors.Is(err, fs.ErrNotExist) {
			return id
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
}

// Log appends a record. Errors are returned but callers may ignore them;
// the transcript is best-effort.
func (s *Session) Log(typ string, v any) error {
	if s == nil || s.f == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(Record{Time: time.Now(), Type: typ, Data: data})
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.f.Write(append(line, '\n'))
	return err
}

// Close closes the transcript file.
func (s *Session) Close() error {
	if s == nil || s.f == nil {
		return nil
	}
	return s.f.Close()
}

// SessionInfo is one transcript on disk.
type SessionInfo struct {
	ID  string
	Mod time.Time // last write
}

// ListSessions returns the project's transcripts, most recently used first.
func ListSessions(root string) []SessionInfo {
	ents, err := os.ReadDir(SessionsDir(root))
	if err != nil {
		return nil
	}
	var es []SessionInfo
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		es = append(es, SessionInfo{strings.TrimSuffix(e.Name(), ".jsonl"), info.ModTime()})
	}
	sort.Slice(es, func(i, j int) bool {
		if es[i].Mod.Equal(es[j].Mod) {
			return es[i].ID > es[j].ID
		}
		return es[i].Mod.After(es[j].Mod)
	})
	return es
}

// ReadSession reads all records of a transcript.
func ReadSession(root, id string) ([]Record, error) {
	f, err := os.Open(filepath.Join(SessionsDir(root), id+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}

// History is the persisted input history.
type History struct {
	Path  string
	Lines []string
	Max   int
}

// LoadHistory reads the history file (one entry per line; embedded newlines
// are stored as \n escapes).
func LoadHistory(path string, max int) *History {
	h := &History{Path: path, Max: max}
	data, err := os.ReadFile(path)
	if err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if l != "" {
				h.Lines = append(h.Lines, unescapeHist(l))
			}
		}
	}
	if len(h.Lines) > max {
		h.Lines = h.Lines[len(h.Lines)-max:]
	}
	return h
}

func escapeHist(s string) string {
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n").Replace(s)
}

func unescapeHist(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				sb.WriteByte('\n')
				i++
				continue
			case '\\':
				sb.WriteByte('\\')
				i++
				continue
			}
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

// Add appends an entry (skipping blanks and immediate duplicates) and saves.
func (h *History) Add(line string) error {
	if strings.TrimSpace(line) == "" {
		return nil
	}
	if n := len(h.Lines); n > 0 && h.Lines[n-1] == line {
		return nil
	}
	h.Lines = append(h.Lines, line)
	if len(h.Lines) > h.Max {
		h.Lines = h.Lines[len(h.Lines)-h.Max:]
	}
	if h.Path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(h.Path), 0o700); err != nil {
		return err
	}
	var sb strings.Builder
	for _, l := range h.Lines {
		sb.WriteString(escapeHist(l))
		sb.WriteByte('\n')
	}
	return safety.AtomicWrite(h.Path, []byte(sb.String()), 0o600)
}

// ProjectRules are the per-project command rules from [a]lways, /allow and /deny.
type ProjectRules struct {
	Root  string   `json:"root"`
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
	path  string
}

// ProjectRulesPath returns ~/.config/reppu/projects/<sha256(root)>.json.
func ProjectRulesPath(configDir, root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(configDir, "projects", hex.EncodeToString(sum[:])+".json")
}

// LoadProjectRules reads the rules file (missing is fine).
func LoadProjectRules(configDir, root string) *ProjectRules {
	p := ProjectRulesPath(configDir, root)
	r := &ProjectRules{Root: root, path: p}
	if data, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(data, r)
		r.Root, r.path = root, p
	}
	return r
}

// Save writes the rules (0600, dirs 0700).
func (r *ProjectRules) Save() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(r, "", "  ")
	return safety.AtomicWrite(r.path, data, 0o600)
}

// AddAllow adds a pattern to the allowlist and removes it from the denylist.
func (r *ProjectRules) AddAllow(p string) {
	r.Deny = remove(r.Deny, p)
	if !contains(r.Allow, p) {
		r.Allow = append(r.Allow, p)
	}
}

// AddDeny adds a pattern to the denylist and removes it from the allowlist.
func (r *ProjectRules) AddDeny(p string) {
	r.Allow = remove(r.Allow, p)
	if !contains(r.Deny, p) {
		r.Deny = append(r.Deny, p)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func remove(xs []string, s string) []string {
	var out []string
	for _, x := range xs {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}
