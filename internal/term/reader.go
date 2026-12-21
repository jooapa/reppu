package term

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// ErrInterrupt is returned by ReadLine when the user presses Ctrl+C.
var ErrInterrupt = errors.New("interrupted")

// History is the input history store.
type History interface {
	All() []string
	Add(string) error
}

// restore hook: the only global mutable state (spec section 4).
var (
	restoreMu   sync.Mutex
	restoreHook func()
)

// SetRestoreHook installs the function that restores the terminal.
func SetRestoreHook(f func()) {
	restoreMu.Lock()
	restoreHook = f
	restoreMu.Unlock()
}

// RestoreTerminal runs the restore hook, if any.
func RestoreTerminal() {
	restoreMu.Lock()
	f := restoreHook
	restoreMu.Unlock()
	if f != nil {
		f()
	}
}

// Reader reads lines and keys from the user.
type Reader struct {
	In   *os.File
	Out  io.Writer
	TTY  bool
	Hist History
	// Complete, when set, provides slash-command completion in TTY mode.
	Complete Completer
	// Paste, when set, returns the clipboard's text for Ctrl+V, or a
	// message for the user.
	Paste func() (insert, msg string)
	// Screen, when set, does all reading: the main prompt ("> ") reads the
	// input box, other prompts ask a question in it.
	Screen  *Screen
	scanner *bufio.Scanner
	ed      Editor
	parser  KeyParser
	mu      sync.Mutex
}

// NewReader returns a reader for in/out. Raw-mode editing is used only when
// both are terminals.
func NewReader(in *os.File, out *os.File, hist History) *Reader {
	r := &Reader{In: in, Out: out, Hist: hist}
	r.TTY = IsTerminal(int(in.Fd())) && IsTerminal(int(out.Fd()))
	if !r.TTY {
		r.scanner = bufio.NewScanner(in)
		r.scanner.Buffer(make([]byte, 64<<10), 16<<20)
	}
	return r
}

// ReadLine reads one (possibly multi-line) input. It returns io.EOF on
// Ctrl+D at an empty line or end of input, and ErrInterrupt on Ctrl+C.
func (r *Reader) ReadLine(prompt string) (string, error) {
	return r.ReadLineInit(prompt, "")
}

// ReadLineInit is ReadLine with initial buffer text.
func (r *Reader) ReadLineInit(prompt, initial string) (string, error) {
	if r.Screen != nil {
		if prompt == "> " && initial == "" {
			return r.Screen.ReadInput()
		}
		return r.Screen.ReadLine(prompt, initial)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.TTY {
		fmt.Fprint(r.Out, prompt)
		if !r.scanner.Scan() {
			if err := r.scanner.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		line := r.scanner.Text()
		// Trailing backslash continues the line, as in the TTY editor.
		for strings.HasSuffix(line, "\\") && r.scanner.Scan() {
			line = strings.TrimSuffix(line, "\\") + "\n" + r.scanner.Text()
		}
		return line, nil
	}
	fd := int(r.In.Fd())
	st, err := MakeRaw(fd)
	if err != nil {
		return "", err
	}
	SetRestoreHook(func() {
		Restore(fd, st)
		fmt.Fprint(r.Out, "\x1b[?2004l")
	})
	defer func() {
		Restore(fd, st)
		fmt.Fprint(r.Out, "\x1b[?2004l")
		SetRestoreHook(nil)
	}()
	fmt.Fprint(r.Out, "\x1b[?2004h")
	if r.Hist != nil {
		r.ed.History = r.Hist.All()
	}
	r.ed.Complete = r.Complete
	r.ed.Reset(initial)
	rd := &renderer{out: r.Out, prompt: prompt, fd: int(r.In.Fd())}
	m0, s0 := r.ed.Menu()
	rd.draw(r.ed.buf, r.ed.pos, m0, s0)
	buf := make([]byte, 4096)
	for {
		n, err := r.In.Read(buf)
		if err != nil {
			return "", err
		}
		keys := r.parser.Feed(buf[:n])
		if r.parser.Pending() && !Readable(fd, 40) {
			keys = append(keys, r.parser.Flush()...) // lone Esc
		}
		for _, k := range keys {
			switch r.ed.Handle(k) {
			case ActSubmit:
				rd.draw(r.ed.buf, len(r.ed.buf), nil, 0)
				rd.finish(r.ed.buf)
				line := r.ed.Text()
				if r.Hist != nil && strings.TrimSpace(line) != "" {
					_ = r.Hist.Add(line)
				}
				return line, nil
			case ActEOF:
				rd.draw(r.ed.buf, len(r.ed.buf), nil, 0)
				rd.finish(r.ed.buf)
				return "", io.EOF
			case ActInterrupt:
				rd.draw(r.ed.buf, len(r.ed.buf), nil, 0)
				rd.finish(r.ed.buf)
				return "", ErrInterrupt
			case ActClear:
				fmt.Fprint(r.Out, "\x1b[H\x1b[2J")
				rd.cursorRow = 0
			case ActPaste:
				if r.Paste == nil {
					break
				}
				text, msg := r.Paste()
				if msg != "" {
					rd.draw(r.ed.buf, len(r.ed.buf), nil, 0)
					rd.finish(r.ed.buf)
					fmt.Fprint(r.Out, "  "+msg+"\r\n")
					rd.cursorRow = 0
				}
				r.ed.Insert(text)
			}
		}
		if !r.ed.pasting {
			m, sel := r.ed.Menu()
			rd.draw(r.ed.buf, r.ed.pos, m, sel)
		}
	}
}

// ReadKey asks a single-key question and returns the lower-cased key.
// In non-TTY mode it reads a line and returns its first character.
// Ctrl+C or EOF returns 0.
func (r *Reader) ReadKey(prompt string) rune {
	if r.Screen != nil {
		return r.Screen.ReadKey(prompt)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprint(r.Out, prompt)
	if !r.TTY {
		if !r.scanner.Scan() {
			fmt.Fprintln(r.Out)
			return 0
		}
		t := strings.TrimSpace(r.scanner.Text())
		if t == "" {
			return '\n'
		}
		c, _ := utf8.DecodeRuneInString(strings.ToLower(t))
		return c
	}
	fd := int(r.In.Fd())
	st, err := MakeRaw(fd)
	if err != nil {
		return 0
	}
	SetRestoreHook(func() { Restore(fd, st) })
	defer func() {
		Restore(fd, st)
		SetRestoreHook(nil)
	}()
	// Keys typed before the question appeared (type-ahead meant for the
	// next prompt, a held key) must not answer it: an approval needs a
	// key pressed after the command was shown. ReadLine keeps type-ahead.
	_ = FlushInput(fd)
	buf := make([]byte, 64)
	for {
		n, err := r.In.Read(buf)
		if err != nil || n == 0 {
			fmt.Fprint(r.Out, "\r\n")
			return 0
		}
		c := buf[0]
		if c == 3 || c == 4 {
			fmt.Fprint(r.Out, "^C\r\n")
			return 0
		}
		if c == '\r' || c == '\n' {
			fmt.Fprint(r.Out, "\r\n")
			return '\n'
		}
		if c == 27 {
			if n == 1 && !Readable(fd, 40) { // lone Esc: cancel, like Ctrl+C
				fmt.Fprint(r.Out, "esc\r\n")
				return 0
			}
			continue // an arrow or other escape sequence: ignore
		}
		ch, _ := utf8.DecodeRune(buf[:n])
		ch = []rune(strings.ToLower(string(ch)))[0]
		fmt.Fprintf(r.Out, "%c\r\n", ch)
		return ch
	}
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// VisibleWidth returns the display width of s without ANSI escapes.
func VisibleWidth(s string) int {
	return utf8.RuneCountInString(ansiRE.ReplaceAllString(s, ""))
}

const contPrompt = "… "

// renderer redraws the edit buffer across terminal rows.
type renderer struct {
	out       io.Writer
	prompt    string
	fd        int
	cursorRow int // cursor row relative to the first row of the input
	width     int
}

// layout computes (row, col) after each rune position, with wrapping.
func layout(promptW, width int, buf []rune) (rows, cols []int) {
	row, col := 0, promptW
	rows = make([]int, len(buf)+1)
	cols = make([]int, len(buf)+1)
	if col >= width {
		row, col = row+col/width, col%width
	}
	rows[0], cols[0] = row, col
	for i, c := range buf {
		if c == '\n' {
			row++
			col = utf8.RuneCountInString(contPrompt)
		} else {
			col++
			if col >= width {
				row++
				col = 0
			}
		}
		rows[i+1], cols[i+1] = row, col
	}
	return rows, cols
}

func (rd *renderer) draw(buf []rune, pos int, menu []Completion, sel int) {
	w, _ := Size(rd.fd)
	rd.width = w
	var sb strings.Builder
	if rd.cursorRow > 0 {
		fmt.Fprintf(&sb, "\x1b[%dA", rd.cursorRow)
	}
	sb.WriteString("\r\x1b[J")
	sb.WriteString(rd.prompt)
	for _, c := range buf {
		switch {
		case c == '\n':
			sb.WriteString("\r\n" + contPrompt)
		case c < 0x20 || c == 0x7f || (c >= 0x80 && c <= 0x9f):
			// Control characters in the buffer (a command offered for
			// editing) are drawn as one visible cell, never sent raw.
			sb.WriteRune(controlPicture(c))
		default:
			sb.WriteRune(c)
		}
	}
	rows, cols := layout(VisibleWidth(rd.prompt), w, buf)
	endRow, endCol := rows[len(buf)], cols[len(buf)]
	if endCol == 0 && len(buf) > 0 && buf[len(buf)-1] != '\n' {
		sb.WriteString("\r\n") // leave the pending-wrap state
	}
	curRow, curCol := rows[pos], cols[pos]
	lines := menuLines(menu, sel, w)
	for _, l := range lines {
		sb.WriteString("\r\n" + l)
	}
	if up := endRow + len(lines) - curRow; up > 0 {
		fmt.Fprintf(&sb, "\x1b[%dA", up)
	}
	sb.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(&sb, "\x1b[%dC", curCol)
	}
	rd.cursorRow = curRow
	io.WriteString(rd.out, sb.String())
}

// menuLines formats the visible part of the completion menu, one line per
// entry, each fitting within width-1 columns (no wrapping).
func menuLines(menu []Completion, sel, width int) []string {
	if len(menu) == 0 {
		return nil
	}
	start := 0
	if sel >= MaxMenuRows {
		start = sel - MaxMenuRows + 1
	}
	end := min(start+MaxMenuRows, len(menu))
	nameW := 0
	for _, c := range menu[start:end] {
		nameW = max(nameW, len([]rune(c.Text)))
	}
	var out []string
	for i := start; i < end; i++ {
		c := menu[i]
		line := "  " + c.Text + strings.Repeat(" ", nameW-len([]rune(c.Text))) + "  " + c.Desc
		if r := []rune(line); width > 1 && len(r) > width-1 {
			line = string(r[:width-1])
		}
		switch {
		case i == sel && c.Accent != "":
			line = "\x1b[7;" + c.Accent + "m" + line + "\x1b[0m"
		case i == sel:
			line = "\x1b[7m" + line + "\x1b[0m" // reverse video for the selection
		case c.Accent != "":
			// The name in the mode's color, the description dim as usual.
			r := []rune(line)
			k := min(len(r), 2+len([]rune(c.Text)))
			line = "\x1b[" + c.Accent + "m" + string(r[:k]) + "\x1b[0;2m" + string(r[k:]) + "\x1b[0m"
		default:
			line = "\x1b[2m" + line + "\x1b[0m"
		}
		out = append(out, line)
	}
	if len(menu) > end || start > 0 {
		more := fmt.Sprintf("  (%d/%d · Tab completes, ↑↓ select)", sel+1, len(menu))
		out = append(out, "\x1b[2m"+more+"\x1b[0m")
	}
	return out
}

// finish moves the cursor below the input.
func (rd *renderer) finish(buf []rune) {
	w := rd.width
	if w == 0 {
		w, _ = Size(rd.fd)
	}
	rows, _ := layout(VisibleWidth(rd.prompt), w, buf)
	if down := rows[len(buf)] - rd.cursorRow; down > 0 {
		fmt.Fprintf(rd.out, "\x1b[%dB", down)
	}
	fmt.Fprint(rd.out, "\r\n")
	rd.cursorRow = 0
}

// RunEditor opens editor (or $VISUAL, $EDITOR, vi when it is empty) on path
// with the terminal attached. editor may carry flags: "code --wait".
func RunEditor(editor, path string) error {
	ed := strings.TrimSpace(editor)
	if ed == "" {
		ed = os.Getenv("VISUAL")
	}
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		ed = "vi"
	}
	parts := strings.Fields(ed)
	if s := active(); s != nil {
		s.Suspend()
		defer s.Resume()
	}
	cmd := exec.Command(parts[0], append(parts[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor %s: %w", ed, err)
	}
	return nil
}
