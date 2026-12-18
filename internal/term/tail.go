package term

import (
	"strings"
	"sync"
	"unicode"
)

// TailBuffer keeps the last few lines of streaming command output for live
// display. Carriage returns (progress bars) replace the current line, and
// control characters and ANSI escapes are removed. Safe for concurrent use.
type TailBuffer struct {
	mu    sync.Mutex
	max   int
	lines []string
	cur   []rune
	esc   int // 0 none, 1 after ESC, 2 inside CSI, 3 inside OSC
}

// NewTailBuffer keeps up to max complete lines plus the current partial line.
func NewTailBuffer(max int) *TailBuffer { return &TailBuffer{max: max} }

// Write adds output bytes.
func (t *TailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range string(p) {
		switch {
		case t.esc == 1: // first char after ESC
			switch r {
			case '[':
				t.esc = 2
			case ']':
				t.esc = 3
			default:
				t.esc = 0
			}
		case t.esc == 2: // CSI ends with a letter or ~
			if unicode.IsLetter(r) || r == '~' {
				t.esc = 0
			}
		case t.esc == 3: // OSC ends with BEL (or ESC \, handled by the ESC case)
			if r == 0x07 {
				t.esc = 0
			} else if r == 0x1b {
				t.esc = 1
			}
		case r == 0x1b:
			t.esc = 1
		case r == '\n':
			t.lines = append(t.lines, string(t.cur))
			if len(t.lines) > t.max {
				t.lines = t.lines[len(t.lines)-t.max:]
			}
			t.cur = t.cur[:0]
		case r == '\r':
			t.cur = t.cur[:0]
		case r == '\t':
			t.cur = append(t.cur, ' ', ' ', ' ', ' ')
		case unicode.IsControl(r):
		default:
			t.cur = append(t.cur, r)
		}
	}
	return len(p), nil
}

// Lines returns up to max most recent lines, including a non-empty partial line.
func (t *TailBuffer) Lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]string(nil), t.lines...)
	if strings.TrimSpace(string(t.cur)) != "" {
		out = append(out, string(t.cur))
	}
	if len(out) > t.max {
		out = out[len(out)-t.max:]
	}
	return out
}
