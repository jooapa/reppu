package content

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"reppu/internal/safety"
)

// Memory is the shared project memory in .reppu/memory.json.
type Memory struct {
	Characters map[string]string `json:"characters"`
	Notes      string            `json:"notes"`
	Facts      []string          `json:"facts"`
	path       string
	root       string
}

// MemoryPath returns <root>/.reppu/memory.json.
func MemoryPath(root string) string { return filepath.Join(root, ".reppu", "memory.json") }

// LoadMemory reads memory.json (missing is fine).
func LoadMemory(root string) (*Memory, error) {
	m := &Memory{Characters: map[string]string{}, path: MemoryPath(root), root: root}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("read memory: %w", err)
	}
	if err := json.Unmarshal(data, m); err != nil {
		return m, fmt.Errorf("memory.json is invalid: %w", err)
	}
	if m.Characters == nil {
		m.Characters = map[string]string{}
	}
	return m, nil
}

// Save writes memory.json atomically.
func (m *Memory) Save() error {
	data, _ := json.MarshalIndent(m, "", "  ")
	if m.root != "" {
		return safety.WritePrivate(m.root, m.path, append(data, '\n'))
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	return safety.AtomicWrite(m.path, append(data, '\n'), 0o600)
}

// CharacterNames returns sorted character names.
func (m *Memory) CharacterNames() []string {
	ns := make([]string, 0, len(m.Characters))
	for n := range m.Characters {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	return ns
}

const memoryTokenCap = 1500

// Render formats characters, notes and facts with stable ordering, capped
// at about 1,500 tokens.
func (m *Memory) Render() string {
	var sb strings.Builder
	if len(m.Characters) > 0 {
		sb.WriteString("Characters:\n")
		for _, n := range m.CharacterNames() {
			fmt.Fprintf(&sb, "- %s: %s\n", n, m.Characters[n])
		}
	}
	if strings.TrimSpace(m.Notes) != "" {
		sb.WriteString("Notes:\n" + strings.TrimSpace(m.Notes) + "\n")
	}
	if len(m.Facts) > 0 {
		sb.WriteString("Facts:\n")
		for _, f := range m.Facts {
			fmt.Fprintf(&sb, "- %s\n", f)
		}
	}
	s := strings.TrimRight(sb.String(), "\n")
	maxBytes := int(memoryTokenCap * 3.6)
	if len(s) > maxBytes {
		s = strings.ToValidUTF8(s[:maxBytes], "") + "\n[… memory truncated]"
	}
	return s
}
