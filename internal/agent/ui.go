package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"reppu/internal/llm"
	"reppu/internal/safety"
	"reppu/internal/term"
	"reppu/internal/tools"
)

// TermUI implements UI on a terminal (or plain pipes).
type TermUI struct {
	Out *term.Out // answer text
	Aux *term.Out // status lines (stderr in -p mode)
	In  *term.Reader
	// Ask is where answers to approval and confirmation prompts come from:
	// In on a terminal, /dev/tty when stdin is piped, or nil (every prompt
	// is answered "no"). Piped stdin is never read for answers, so a task
	// line like "add tests" cannot become an [a]lways answer.
	Ask            *term.Reader
	NonInteractive bool
	Think          bool
	// Editor is the editor command from the config.
	Editor string
	// Screen, when set, is the full-screen view: spinners and stats go to
	// its status bar.
	Screen  *term.Screen
	mu      sync.Mutex
	midLine bool // last Stream output did not end with a newline
	md      *term.Markdown
}

// markdown returns the renderer for answer text (colors only on a
// terminal without NO_COLOR; otherwise text passes through unchanged).
func (u *TermUI) markdown() *term.Markdown {
	if u.md == nil {
		out := u.Out
		u.md = &term.Markdown{Out: out.Print, Color: out.Color}
		if u.Screen != nil {
			u.md.Width, u.md.Logical = u.Screen.Width, true
		} else if out.Color {
			if f, ok := out.W.(interface{ Fd() uintptr }); ok {
				fd := int(f.Fd())
				u.md.Width = func() int { w, _ := term.Size(fd); return w }
			}
		}
	}
	return u.md
}

func (u *TermUI) ensureNewline() {
	u.mu.Lock()
	mid := u.midLine
	u.midLine = false
	u.mu.Unlock()
	// Flush even after a complete line: it may have been a table row.
	if !u.markdown().Flush() && mid {
		u.Out.Print("\n")
	}
}

// endTable draws a Markdown table that is still being collected.
func (u *TermUI) endTable() {
	if u.markdown().Break() {
		u.mu.Lock()
		u.midLine = false
		u.mu.Unlock()
	}
}

// Stream prints answer text.
func (u *TermUI) Stream(s string) {
	s = term.CleanText(s)
	if s == "" {
		return
	}
	u.markdown().Write(s)
	u.mu.Lock()
	u.midLine = !strings.HasSuffix(s, "\n")
	u.mu.Unlock()
}

func (u *TermUI) aux(s string) {
	u.ensureNewline()
	u.Out.StopSpinner()
	u.Aux.Println(s)
}

// Raw prints text that is not model output (tool output, tables) without
// Markdown styling.
func (u *TermUI) Raw(s string) {
	u.ensureNewline()
	s = term.CleanText(s)
	if s == "" {
		return
	}
	u.Out.Print(s)
	u.mu.Lock()
	u.midLine = !strings.HasSuffix(s, "\n")
	u.mu.Unlock()
}

// Info prints a dim status line.
func (u *TermUI) Info(s string) { u.aux("  " + u.Aux.Dim(term.Visible(s, false))) }

// Warn prints a warning line.
func (u *TermUI) Warn(s string) { u.aux("  " + u.Aux.Yellow("! "+term.Visible(s, false))) }

// Error prints an error line.
func (u *TermUI) Error(s string) { u.aux(u.Aux.Red("error: " + term.Visible(s, false))) }

// ToolLine prints one dim line for a tool action.
// Status lines (Info, Warn, Error, ToolLine, Stats) render control
// characters visibly: they show file names and commands the model chose.
func (u *TermUI) ToolLine(s string) { u.aux("  " + u.Aux.Dim("· "+term.Visible(s, false))) }

// Stats prints the per-turn stats line (on a screen: in the status bar).
func (u *TermUI) Stats(line string) {
	if u.Screen != nil {
		u.Screen.Done(line)
		return
	}
	u.aux("  " + u.Aux.Dim(term.Visible(line, false)))
}

// Thinking streams thinking text dimmed.
func (u *TermUI) Thinking(s string) {
	s = term.CleanText(s)
	u.endTable()
	u.Out.Print(u.Out.Dim(s))
	u.mu.Lock()
	u.midLine = !strings.HasSuffix(s, "\n")
	u.mu.Unlock()
}

// ShowThinking reports whether thinking text is shown.
func (u *TermUI) ShowThinking() bool { return u.Think }

// Busy shows a spinner (TTY only).
func (u *TermUI) Busy(label string, tokens func() int) {
	u.endTable()
	u.markdown().Reset() // a new reply starts outside any code block
	if u.Screen != nil {
		u.Screen.Busy(label)
		return
	}
	u.Out.StartSpinner(context.Background(), func() string {
		if tokens == nil {
			return label
		}
		if n := tokens(); n > 0 {
			return fmt.Sprintf("%s %d tokens", label, n)
		}
		return label
	})
}

// Running shows a spinner with the elapsed time and the live tail of a
// command's output (TTY only).
func (u *TermUI) Running(cmd string, tail *term.TailBuffer) {
	start := time.Now()
	label := "running " + oneLineCmd(cmd)
	u.Out.StartLive(context.Background(), func() string {
		return fmt.Sprintf("%s … %.0fs", label, time.Since(start).Seconds())
	}, tail.Lines)
}

// oneLineCmd shortens a command for the status line. Control characters
// are rendered visibly first, so "\r" or an escape sequence cannot hide
// part of the command.
func oneLineCmd(cmd string) string {
	cmd = strings.Join(strings.Fields(term.Visible(cmd, true)), " ")
	if r := []rune(cmd); len(r) > 60 {
		cmd = string(r[:59]) + "…"
	}
	return cmd
}

// Done ends a reply: it stops the spinner, draws what is still pending and,
// unless label is "quiet", prints stats.
func (u *TermUI) Done(res *llm.Result, label string) {
	u.Out.StopSpinner()
	u.ensureNewline()
	if u.Screen != nil {
		sum := ""
		if label != "quiet" && res != nil && res.Usage != nil {
			sum = fmt.Sprintf("%.1fs · %d tokens · %.1f tok/s", res.End.Sub(res.Start).Seconds(), res.Usage.CompletionTokens, res.TokPerSec())
		}
		u.Screen.Done(sum)
		return
	}
	if label == "quiet" || res == nil || res.Usage == nil {
		return
	}
	us := res.Usage
	u.Stats(fmt.Sprintf("%.1f tok/s · %d tokens · %.1fs · prompt %s (%s cached)", res.TokPerSec(), us.CompletionTokens,
		res.End.Sub(res.Start).Seconds(), fmtK(us.PromptTokens), fmtK(us.PromptTokensDetails.CachedTokens)))
}

// noAnswer reports that a prompt cannot be asked, and says so once per
// prompt on the status output.
func (u *TermUI) noAnswer(q string) bool {
	if u.NonInteractive {
		return true
	}
	if u.Ask == nil {
		u.Warn(q + " — no terminal to ask; answered no")
		return true
	}
	return false
}

// Confirm asks a yes/no question (no in non-interactive mode or without a
// terminal).
func (u *TermUI) Confirm(q string) bool {
	if u.noAnswer(q) {
		return false
	}
	u.ensureNewline()
	u.Out.StopSpinner()
	return u.Ask.ReadKey("  "+u.Aux.Yellow("? ")+term.Visible(q, false)+" [y/n] ") == 'y'
}

// Choose asks for one of keys; the first key is the default.
func (u *TermUI) Choose(q, keys string) rune {
	if u.noAnswer(strings.TrimSpace(q)) {
		return []rune(keys)[len([]rune(keys))-1]
	}
	u.ensureNewline()
	u.Out.StopSpinner()
	for i := 0; i < 5; i++ {
		k := u.Ask.ReadKey("  " + u.Aux.Yellow("? ") + term.Visible(q, false))
		if k == 0 {
			break
		}
		if strings.ContainsRune(keys, k) {
			return k
		}
	}
	return []rune(keys)[len([]rune(keys))-1]
}

// EditFile opens the configured editor (config "editor", default vim;
// empty means $VISUAL, $EDITOR, then vi).
func (u *TermUI) EditFile(path string) error {
	u.Out.StopSpinner()
	if u.NonInteractive || u.In == nil || !u.In.TTY {
		return fmt.Errorf("an editor needs an interactive terminal")
	}
	return term.RunEditor(u.Editor, path)
}

// ApproveCommand asks whether to run a command.
func (u *TermUI) ApproveCommand(cmd string, v safety.Verdict) tools.Answer {
	if u.NonInteractive {
		return tools.Answer{Run: false, Reason: "non-interactive"}
	}
	if u.noAnswer("run: " + oneLineCmd(cmd)) {
		return tools.Answer{Run: false, Reason: "no terminal to ask for approval (stdin is not a terminal)"}
	}
	u.ensureNewline()
	u.Out.StopSpinner()
	always := "[a]lways"
	if v.Suggest != "" {
		always = fmt.Sprintf("[a]lways for %q", v.Suggest)
	}
	// The command is shown with its control characters made visible: a
	// "\r" or escape sequence must not hide what really runs.
	shown := term.Visible(cmd, true)
	if strings.Contains(shown, "\n") {
		shown = "\n      " + strings.ReplaceAll(shown, "\n", "\n      ") + "\n   "
	}
	if v.Reason != "" {
		u.Aux.Println("  " + u.Aux.Dim("("+term.Visible(v.Reason, false)+")"))
	}
	prompt := fmt.Sprintf("  %s run: %s   [y]es  [n]o  %s  [e]dit ", u.Aux.Yellow("?"), shown, always)
	for {
		switch u.Ask.ReadKey(prompt) {
		case 'y':
			return tools.Answer{Run: true}
		case 'a':
			if v.Suggest == "" {
				return tools.Answer{Run: true}
			}
			return tools.Answer{Run: true, Always: true}
		case 'e':
			edited, err := u.Ask.ReadLineInit("  edit: ", cmd)
			if err != nil || strings.TrimSpace(edited) == "" {
				return tools.Answer{Run: false, Reason: "cancelled"}
			}
			return tools.Answer{Run: true, Command: edited}
		case 'n':
			reason, _ := u.Ask.ReadLine("  reason (optional): ")
			return tools.Answer{Run: false, Reason: strings.TrimSpace(reason)}
		case 0:
			return tools.Answer{Run: false, Reason: "cancelled"}
		}
	}
}
