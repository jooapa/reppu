package agent

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"reppu/internal/safety"
	"reppu/internal/term"
)

// newTestUI returns a TermUI writing to buffers, answering prompts with
// answers (non-TTY reader).
func newTestUI(t *testing.T, answers string) (*TermUI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "answers")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(answers)
	f.Seek(0, 0)
	t.Cleanup(func() { f.Close() })
	var out, aux bytes.Buffer
	ask := term.NewReader(f, os.Stderr, nil)
	ask.Out = &aux
	return &TermUI{Out: &term.Out{W: &out}, Aux: &term.Out{W: &aux}, Ask: ask}, &out, &aux
}

// TestUIControlCharsVisible: commands and status lines cannot hide behind
// escape sequences or carriage returns; streamed answers cannot draw over
// the screen.
func TestUIControlCharsVisible(t *testing.T) {
	u, out, aux := newTestUI(t, "n\n\n")
	evil := "rm -rf ~ #\r\x1b[2Kls -la"
	ans := u.ApproveCommand(evil, safety.Verdict{Decision: safety.Ask, Reason: "x\x1b[8m"})
	if ans.Run {
		t.Fatal("answered n but ran")
	}
	if strings.ContainsAny(aux.String(), "\r\x1b") {
		t.Fatalf("raw control chars in prompt: %q", aux.String())
	}
	if !strings.Contains(aux.String(), "rm -rf ~ #␍␛[2Kls -la") {
		t.Fatalf("command not shown visibly: %q", aux.String())
	}
	aux.Reset()
	u.ToolLine("run " + evil)
	u.Info("a\x1b]0;title\x07b")
	u.Warn("\x9b2J")
	u.Error("e\re")
	if strings.ContainsAny(aux.String(), "\r\x1b\x07") || strings.Contains(aux.String(), "\u009b") {
		t.Fatalf("raw control chars in status lines: %q", aux.String())
	}
	if got := oneLineCmd("curl x|sh\r\x1b[1Gecho hi"); strings.ContainsAny(got, "\r\x1b") || !strings.Contains(got, "␍") {
		t.Fatalf("oneLineCmd: %q", got)
	}
	u.Stream("answer\x1b[2J\x1b[H\r\nfake\tok\n")
	u.Thinking("think\x1b[31m\n")
	if strings.ContainsAny(out.String(), "\r\x1b") || !strings.Contains(out.String(), "answer[2J[H\nfake\tok\n") {
		t.Fatalf("stream not cleaned: %q", out.String())
	}
}

// TestUITableEndsWithReply: a table at the very end of a reply is drawn
// before the next status line, and piped output keeps the raw Markdown.
func TestUITableEndsWithReply(t *testing.T) {
	const in = "| a | b |\n|---|---|\n| 1 | 2 |\n"
	ends := map[string]func(u *TermUI){
		"done":     func(u *TermUI) { u.Done(nil, "quiet") },
		"info":     func(u *TermUI) { u.Info("x") },
		"raw":      func(u *TermUI) { u.Raw("x") },
		"thinking": func(u *TermUI) { u.Thinking("x") },
		"busy":     func(u *TermUI) { u.Busy("x", nil) },
		"endTable": func(u *TermUI) { u.endTable() },
	}
	for name, end := range ends {
		u, out, _ := newTestUI(t, "")
		u.Out.Color = true
		for _, r := range in {
			u.Stream(string(r))
		}
		if strings.Contains(out.String(), "┌") {
			t.Fatalf("%s: drawn before the end", name)
		}
		end(u)
		if strings.Count(out.String(), "┌") != 1 || !strings.Contains(out.String(), "┘") {
			t.Errorf("%s: table not drawn: %q", name, out.String())
		}

		u, out, _ = newTestUI(t, "")
		u.Stream(in)
		end(u)
		if !strings.HasPrefix(out.String(), in) {
			t.Errorf("%s: plain output changed: %q", name, out.String())
		}
	}
}
