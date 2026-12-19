package content

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"reppu/internal/llm"
	"reppu/internal/safety"
)

// Editable context: /context writes a mode's context to a text file, opens
// it in the editor and reads it back. Parts start with a marker line:
//
//	=== system ===
//	=== user ===
//	=== assistant ===

// EditedContext is a parsed context file.
type EditedContext struct {
	System   *string // nil when the file has no system part
	Messages []llm.Message
}

var markerRe = regexp.MustCompile(`^=== *(system|user|assistant) *===\s*$`)

// FormatContext renders a context for editing. system may be nil (no
// system part is offered, e.g. larp, where /scenario sets it).
func FormatContext(mode string, system *string, msgs []llm.Message) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Reppu context of mode %q. Change anything, then save and quit.\n", mode)
	if system != nil {
		sb.WriteString("# Parts start with a line \"=== system ===\", \"=== user ===\" or \"=== assistant ===\".\n")
		sb.WriteString("# The system part is sent first; leave it empty to send none.\n")
	} else {
		sb.WriteString("# Parts start with a line \"=== user ===\" or \"=== assistant ===\".\n")
	}
	sb.WriteString("# Delete every part to clear the context. Lines starting with # up here are ignored.\n\n")
	if system != nil {
		sb.WriteString("=== system ===\n" + *system + "\n\n")
	}
	for _, m := range msgs {
		sb.WriteString("=== " + m.Role + " ===\n" + m.Content + "\n\n")
	}
	return sb.String()
}

// ParseContext reads an edited context. allowSystem says whether a system
// part may appear (first, at most once).
func ParseContext(text string, allowSystem bool) (*EditedContext, error) {
	out := &EditedContext{}
	type part struct {
		role  string
		lines []string
	}
	var parts []*part
	var cur *part
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if m := markerRe.FindStringSubmatch(line); m != nil {
			cur = &part{role: m[1]}
			parts = append(parts, cur)
			continue
		}
		if cur == nil {
			t := strings.TrimSpace(line)
			if t != "" && !strings.HasPrefix(t, "#") {
				return nil, fmt.Errorf("line %d: text before the first \"=== user ===\" (or system/assistant) line", i+1)
			}
			continue
		}
		cur.lines = append(cur.lines, line)
	}
	for i, p := range parts {
		body := strings.Trim(strings.Join(p.lines, "\n"), "\n")
		if p.role == "system" {
			if !allowSystem {
				return nil, errors.New("this context has no system part (a mode command sets it, like /system in vanilla)")
			}
			if i != 0 {
				return nil, errors.New("the system part must come first")
			}
			b := body
			out.System = &b
			continue
		}
		if strings.TrimSpace(body) == "" {
			continue // an emptied message is dropped
		}
		out.Messages = append(out.Messages, llm.Message{Role: p.role, Content: body})
	}
	return out, nil
}

// systemNote is the read-only line about the system prompt at the top of
// a context that does not edit it.
func systemNote(sys string) string {
	sys = strings.TrimSpace(sys)
	if sys == "" {
		return "# No system prompt. /system TEXT sets one.\n"
	}
	preview := strings.Join(strings.Fields(sys), " ")
	if r := []rune(preview); len(r) > 80 {
		preview = string(r[:79]) + "…"
	}
	return fmt.Sprintf("# System prompt (%d characters; /system shows and changes it): %s\n", len([]rune(sys)), preview)
}

// valueMarker separates the explanation from the value in editValue.
const valueMarker = "# ---- everything below this line is the text ----"

// editValue opens one text in the editor. It reports whether it changed.
func (s *Session) editValue(title, cur string) (string, bool, error) {
	f, err := safety.CreatePrivateTemp(s.Root, filepath.Join(s.Root, ".reppu"), "text-*.txt")
	if err != nil {
		return "", false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	head := "# " + title + ". Change it, then save and quit; leave it empty for none.\n" + valueMarker + "\n"
	_, werr := f.WriteString(head + cur + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", false, werr
	}
	if err := s.UI.EditFile(tmp); err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return "", false, err
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if _, after, ok := strings.Cut(text, valueMarker+"\n"); ok {
		text = after
	}
	v := strings.Trim(text, "\n")
	if v == strings.Trim(cur, "\n") {
		s.UI.Info("unchanged")
		return cur, false, nil
	}
	return v, true, nil
}

// editContext opens text in the editor until it parses or the user gives
// up. It returns nil (and no error) when the edit is discarded.
func (s *Session) editContext(text string, allowSystem bool) (*EditedContext, error) {
	// A new file with a random name (O_EXCL), like /notes.
	f, err := safety.CreatePrivateTemp(s.Root, filepath.Join(s.Root, ".reppu"), "context-*.txt")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.WriteString(text)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, werr
	}
	for {
		if err := s.UI.EditFile(tmp); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(tmp)
		if err != nil {
			return nil, err
		}
		if string(data) == text {
			s.UI.Info("context unchanged")
			return nil, nil
		}
		parsed, perr := ParseContext(string(data), allowSystem)
		if perr == nil {
			return parsed, nil
		}
		s.UI.Warn("could not read the context: " + perr.Error())
		if s.UI.Choose("[e]dit again or [d]iscard the changes? ", "ed") != 'e' {
			s.UI.Info("context unchanged")
			return nil, nil
		}
	}
}
