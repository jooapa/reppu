package term

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// Mouse reporting (for the wheel) keeps the terminal from selecting text,
// so the screen selects conversation text itself: drag with the left
// button, and the text is copied when the button is released.

// selPos is a cell of the conversation: a row of all its wrapped rows and
// a column.
type selPos struct{ row, col int }

type selection struct {
	a, b     selPos // where the drag started and where it is now
	dragging bool
	on       bool // something is selected (and highlighted)
}

// span returns the selection's first and last cell in reading order.
func (sl *selection) span() (selPos, selPos) {
	a, b := sl.a, sl.b
	if b.row < a.row || b.row == a.row && b.col < a.col {
		a, b = b, a
	}
	return a, b
}

// cols returns the columns [from, to) selected in a row, ok false when the
// row is not selected.
func (sl *selection) cols(row int) (from, to int, ok bool) {
	if !sl.on {
		return 0, 0, false
	}
	a, b := sl.span()
	if row < a.row || row > b.row {
		return 0, 0, false
	}
	from, to = 0, 1<<30
	if row == a.row {
		from = a.col
	}
	if row == b.row {
		to = b.col + 1
	}
	return from, to, true
}

const selFar = 1 << 30 // a column past the end of any row

// mouse handles a mouse key; it is called with the lock held and returns
// something to run after it is released.
func (s *Screen) mouse(k Key) func() {
	inside := k.Y-2 >= 0 && k.Y-2 < s.viewH
	switch k.Kind {
	case KeyMouseDown:
		s.sel = selection{}
		if inside && s.allRows > 0 {
			p := s.mousePos(k.X, k.Y)
			s.sel = selection{a: p, b: p, dragging: true}
		}
	case KeyMouseDrag:
		if s.sel.dragging {
			s.sel.b = s.mousePos(k.X, k.Y)
			s.sel.on = s.sel.a != s.sel.b
		}
	case KeyMouseUp:
		if !s.sel.dragging {
			return nil
		}
		s.sel.dragging = false
		if !s.sel.on {
			return nil
		}
		text := s.selText()
		if text == "" {
			return nil
		}
		// OSC 52 asks the terminal to set the clipboard; terminals
		// without it are covered by the desktop's clipboard tool.
		io.WriteString(s.out, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(text))+"\a")
		return func() {
			msg := fmt.Sprintf("✓ copied %d characters", utf8.RuneCountInString(text))
			if err := copyClipboard(text); err != nil && !osc52Likely() {
				msg = "✗ could not copy: " + err.Error()
			}
			s.mu.Lock()
			s.flash, s.flashUntil = msg, time.Now().Add(3*time.Second)
			s.mu.Unlock()
			s.dirty()
		}
	}
	return nil
}

// mousePos turns a terminal cell into a conversation cell. Dragging past
// the top or bottom of the conversation scrolls it.
func (s *Screen) mousePos(x, y int) selPos {
	vr, col := y-2, x-1
	switch {
	case vr < 0:
		s.scrollBy(-1)
		vr, col = 0, 0
	case vr >= s.viewH:
		s.scrollBy(1)
		vr, col = s.viewH-1, selFar
	}
	row := s.top + vr
	if row >= s.allRows {
		row, col = s.allRows-1, selFar
	}
	return selPos{max(row, 0), max(col, 0)}
}

// selText returns the selected text. Rows wrapped from one line are joined
// with the spaces the wrapping took out; lines end with a newline.
func (s *Screen) selText() string {
	a, b := s.sel.span()
	var sb strings.Builder
	g := 0
	for _, l := range s.lines {
		rows := s.rowsOf(l, s.convW)
		if g > b.row {
			break
		}
		if g+len(rows) <= a.row {
			g += len(rows)
			continue
		}
		plain := plainLine(l.text)
		pos := 0
		for k, r := range rows {
			rp := stripANSI(r)
			gap := ""
			if i := strings.Index(plain[pos:], rp); i >= 0 {
				gap = plain[pos : pos+i]
				pos += i + len(rp)
			}
			if from, to, ok := s.sel.cols(g); ok {
				if k > 0 && g > a.row {
					sb.WriteString(gap)
				}
				sb.WriteString(sliceCols(rp, from, to))
			}
			g++
		}
		if g-1 >= a.row && g-1 < b.row {
			sb.WriteString("\n")
		}
	}
	lines := strings.Split(sb.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// plainLine is a conversation line as WrapStyled lays it out, without
// colors: tabs expanded, control characters dropped.
func plainLine(line string) string {
	var sb strings.Builder
	col := 0
	for _, r := range stripANSI(line) {
		switch {
		case r == '\t':
			k := 4 - col%4
			sb.WriteString(strings.Repeat(" ", k))
			col += k
		case r < 0x20 || r == 0x7f:
		default:
			sb.WriteRune(r)
			col += runeWidth(r)
		}
	}
	return sb.String()
}

// sliceCols returns the characters of a plain row that touch columns
// [from, to).
func sliceCols(s string, from, to int) string {
	var sb strings.Builder
	col := 0
	for _, r := range s {
		w := runeWidth(r)
		if col < to && col+max(w, 1) > from {
			sb.WriteRune(r)
		}
		col += w
	}
	return sb.String()
}

// highlightCols shows columns [from, to) of a styled row in reverse video.
func highlightCols(s string, from, to int) string {
	var sb strings.Builder
	col, in := 0, false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
				if j < len(s) {
					j++
				}
			}
			sb.WriteString(s[i:j])
			if in {
				sb.WriteString("\x1b[7m") // a reset in between turned it off
			}
			i = j
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		w := runeWidth(r)
		hit := col < to && col+max(w, 1) > from
		if hit != in {
			in = hit
			if in {
				sb.WriteString("\x1b[7m")
			} else {
				sb.WriteString("\x1b[27m")
			}
		}
		sb.WriteRune(r)
		col += w
		i += n
	}
	if in {
		sb.WriteString("\x1b[27m")
	}
	return sb.String()
}

// copyClipboard gives text to the desktop's clipboard tool (tests replace
// it).
var copyClipboard = func(text string) error {
	var cands [][]string
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		cands = append(cands, []string{"wl-copy"})
	}
	if os.Getenv("DISPLAY") != "" {
		cands = append(cands, []string{"xclip", "-selection", "clipboard", "-in"},
			[]string{"xsel", "--clipboard", "--input"})
	}
	if len(cands) == 0 {
		return fmt.Errorf("no desktop clipboard here")
	}
	for _, c := range cands {
		if _, err := exec.LookPath(c[0]); err != nil {
			continue
		}
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Stdin = strings.NewReader(text)
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			continue
		}
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err == nil {
				return nil
			}
		case <-time.After(3 * time.Second):
			return nil // still serving the selection: it has the text
		}
	}
	return fmt.Errorf("copying needs wl-copy or xclip (package wl-clipboard or xclip)")
}

// osc52Likely reports whether the terminal probably understands OSC 52,
// so a missing clipboard tool is not an error.
func osc52Likely() bool {
	if os.Getenv("TMUX") != "" || os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("WEZTERM_PANE") != "" ||
		os.Getenv("ALACRITTY_WINDOW_ID") != "" || os.Getenv("WT_SESSION") != "" {
		return true
	}
	switch os.Getenv("TERM_PROGRAM") {
	case "iTerm.app", "WezTerm", "ghostty", "tmux", "vscode":
		return true
	}
	t := os.Getenv("TERM")
	return strings.Contains(t, "foot") || strings.Contains(t, "kitty") || strings.Contains(t, "ghostty") || strings.Contains(t, "alacritty")
}
