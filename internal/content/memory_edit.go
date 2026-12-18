package content

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"reppu/internal/safety"
)

// /memory: the whole project memory in one editable text file.

var memMarkerRe = regexp.MustCompile(`^=== *(characters|facts|notes) *===\s*$`)

// FormatMemory renders the memory for editing.
func FormatMemory(m *Memory) string {
	var sb strings.Builder
	sb.WriteString("# Reppu project memory. Edit anything, then save and quit (:q! leaves it as it was).\n")
	sb.WriteString("# characters: one \"Name: description\" per line.  facts: one \"- fact\" per line.\n")
	sb.WriteString("# notes: free text.\n")
	sb.WriteString("# Modes with memory: true send all of this in the system prompt (about 1,500 tokens at most).\n")
	sb.WriteString("# Lines starting with # up here are ignored.\n\n")
	sb.WriteString("=== characters ===\n")
	for _, n := range m.CharacterNames() {
		sb.WriteString(n + ": " + m.Characters[n] + "\n")
	}
	sb.WriteString("\n=== facts ===\n")
	for _, f := range m.Facts {
		sb.WriteString("- " + f + "\n")
	}
	sb.WriteString("\n=== notes ===\n")
	if n := strings.TrimSpace(m.Notes); n != "" {
		sb.WriteString(n + "\n")
	}
	return sb.String()
}

// editedMemory is a parsed memory file.
type editedMemory struct {
	Characters map[string]string
	Facts      []string
	Notes      string
}

// ParseMemory reads an edited memory file. A missing section is empty.
func ParseMemory(text string) (*editedMemory, error) {
	out := &editedMemory{Characters: map[string]string{}}
	section := ""
	var notes []string
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if m := memMarkerRe.FindStringSubmatch(line); m != nil {
			if seen[m[1]] {
				return nil, fmt.Errorf("line %d: a second %q section", i+1, m[1])
			}
			seen[m[1]] = true
			section = m[1]
			continue
		}
		t := strings.TrimSpace(line)
		switch section {
		case "":
			if t != "" && !strings.HasPrefix(t, "#") {
				return nil, fmt.Errorf("line %d: text before the first \"=== characters ===\" (or facts/notes) line", i+1)
			}
		case "characters":
			if t == "" {
				continue
			}
			name, desc, ok := strings.Cut(t, ":")
			name, desc = strings.TrimSpace(strings.TrimPrefix(name, "- ")), strings.TrimSpace(desc)
			if !ok || name == "" || desc == "" {
				return nil, fmt.Errorf("line %d: a character needs \"Name: description\"", i+1)
			}
			if strings.Contains(name, "\"") || utf8.RuneCountInString(name) > 40 {
				return nil, fmt.Errorf("line %d: character names must be short, without quotes", i+1)
			}
			if _, dup := out.Characters[name]; dup {
				return nil, fmt.Errorf("line %d: character %q appears twice", i+1, name)
			}
			out.Characters[name] = desc
		case "facts":
			if t = strings.TrimSpace(strings.TrimPrefix(t, "-")); t != "" {
				out.Facts = append(out.Facts, t)
			}
		case "notes":
			notes = append(notes, line)
		}
	}
	out.Notes = strings.TrimSpace(strings.Join(notes, "\n"))
	return out, nil
}

// EditMemory opens the whole project memory in the editor and saves what
// comes back. A file that does not read can be edited again or discarded.
func (s *Session) EditMemory() error {
	text := FormatMemory(s.Mem)
	// A new file with a random name (O_EXCL), like /notes.
	f, err := safety.CreatePrivateTemp(s.Root, filepath.Join(s.Root, ".reppu"), "memory-*.txt")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.WriteString(text)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	for {
		if err := s.UI.EditFile(tmp); err != nil {
			return err
		}
		data, err := os.ReadFile(tmp)
		if err != nil {
			return err
		}
		if string(data) == text {
			s.UI.Info("memory unchanged")
			return nil
		}
		em, perr := ParseMemory(string(data))
		if perr == nil {
			s.Mem.Characters, s.Mem.Facts, s.Mem.Notes = em.Characters, em.Facts, em.Notes
			if err := s.Mem.Save(); err != nil {
				return err
			}
			s.UI.Info(fmt.Sprintf("memory saved: %d characters, %d facts, notes %d chars",
				len(em.Characters), len(em.Facts), len(em.Notes)))
			return nil
		}
		s.UI.Warn("could not read the memory: " + perr.Error())
		if s.UI.Choose("[e]dit again or [d]iscard the changes? ", "ed") != 'e' {
			s.UI.Info("memory unchanged")
			return nil
		}
	}
}
