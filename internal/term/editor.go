package term

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// KeyKind identifies a key.
type KeyKind int

// Keys.
const (
	KeyRune KeyKind = iota
	KeyEnter
	KeyAltEnter
	KeyBackspace
	KeyDelete
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyUp
	KeyDown
	KeyWordLeft
	KeyWordRight
	KeyCtrlA
	KeyCtrlC
	KeyCtrlD
	KeyCtrlE
	KeyCtrlK
	KeyCtrlL
	KeyCtrlU
	KeyCtrlV
	KeyCtrlW
	KeyTab
	KeyPasteStart
	KeyPasteEnd
	KeyEsc
	KeyShiftTab
	KeyCtrlB
	KeyPgUp
	KeyPgDn
	KeyWheelUp
	KeyWheelDown
	KeyMouseDown // left button pressed at X, Y (1-based cells)
	KeyMouseDrag // moved with the left button held
	KeyMouseUp   // left button released
	KeyUnknown
)

// Key is one decoded key press.
type Key struct {
	Kind KeyKind
	R    rune
	X, Y int // mouse keys: the cell, counted from 1
}

// KeyParser decodes terminal input bytes into keys. Incomplete escape
// sequences and UTF-8 runes are kept until more bytes arrive.
type KeyParser struct {
	buf []byte
}

// Feed adds bytes and returns all complete keys.
func (p *KeyParser) Feed(b []byte) []Key {
	p.buf = append(p.buf, b...)
	var keys []Key
	for len(p.buf) > 0 {
		k, n := parseKey(p.buf)
		if n == 0 {
			break // incomplete
		}
		p.buf = p.buf[n:]
		keys = append(keys, k)
	}
	return keys
}

// Flush returns the keys for bytes still buffered when no more input came:
// a lone ESC becomes KeyEsc, anything else KeyUnknown.
func (p *KeyParser) Flush() []Key {
	if len(p.buf) == 0 {
		return nil
	}
	var keys []Key
	if p.buf[0] == 0x1b && len(p.buf) == 1 {
		keys = append(keys, Key{Kind: KeyEsc})
	} else {
		keys = append(keys, Key{Kind: KeyUnknown})
	}
	p.buf = p.buf[:0]
	return keys
}

// Pending reports whether bytes are waiting for completion.
func (p *KeyParser) Pending() bool { return len(p.buf) > 0 }

// parseKey decodes one key from b. n == 0 means more bytes are needed.
func parseKey(b []byte) (Key, int) {
	c := b[0]
	switch c {
	case '\r':
		return Key{Kind: KeyEnter}, 1
	case '\n': // Ctrl+J: a new line
		return Key{Kind: KeyAltEnter}, 1
	case 127, 8:
		return Key{Kind: KeyBackspace}, 1
	case 1:
		return Key{Kind: KeyCtrlA}, 1
	case 2:
		return Key{Kind: KeyCtrlB}, 1
	case 3:
		return Key{Kind: KeyCtrlC}, 1
	case 4:
		return Key{Kind: KeyCtrlD}, 1
	case 5:
		return Key{Kind: KeyCtrlE}, 1
	case 6:
		return Key{Kind: KeyRight}, 1
	case 9:
		return Key{Kind: KeyTab}, 1
	case 11:
		return Key{Kind: KeyCtrlK}, 1
	case 12:
		return Key{Kind: KeyCtrlL}, 1
	case 14:
		return Key{Kind: KeyDown}, 1
	case 16:
		return Key{Kind: KeyUp}, 1
	case 21:
		return Key{Kind: KeyCtrlU}, 1
	case 22:
		return Key{Kind: KeyCtrlV}, 1
	case 23:
		return Key{Kind: KeyCtrlW}, 1
	case 27:
		return parseEscape(b)
	}
	if c < 32 {
		return Key{Kind: KeyUnknown}, 1
	}
	if c < utf8.RuneSelf {
		return Key{Kind: KeyRune, R: rune(c)}, 1
	}
	if !utf8.FullRune(b) {
		return Key{}, 0
	}
	r, n := utf8.DecodeRune(b)
	return Key{Kind: KeyRune, R: r}, n
}

func parseEscape(b []byte) (Key, int) {
	if len(b) < 2 {
		return Key{}, 0
	}
	switch b[1] {
	case '\r', '\n':
		return Key{Kind: KeyAltEnter}, 2
	case 'b':
		return Key{Kind: KeyWordLeft}, 2
	case 'f':
		return Key{Kind: KeyWordRight}, 2
	case 127:
		return Key{Kind: KeyCtrlW}, 2
	case 'O':
		if len(b) < 3 {
			return Key{}, 0
		}
		switch b[2] {
		case 'H':
			return Key{Kind: KeyHome}, 3
		case 'F':
			return Key{Kind: KeyEnd}, 3
		case 'A':
			return Key{Kind: KeyUp}, 3
		case 'B':
			return Key{Kind: KeyDown}, 3
		case 'C':
			return Key{Kind: KeyRight}, 3
		case 'D':
			return Key{Kind: KeyLeft}, 3
		}
		return Key{Kind: KeyUnknown}, 3
	case '[':
		// CSI: parameters then a final byte in 0x40..0x7e.
		i := 2
		for i < len(b) && (b[i] < 0x40 || b[i] > 0x7e) {
			i++
			if i > 16 {
				return Key{Kind: KeyUnknown}, i
			}
		}
		if i >= len(b) {
			return Key{}, 0
		}
		params, final := string(b[2:i]), b[i]
		n := i + 1
		if strings.HasPrefix(params, "<") && (final == 'M' || final == 'm') {
			return mouseKey(params[1:], final), n
		}
		switch final {
		case 'Z':
			return Key{Kind: KeyShiftTab}, n
		case 'A':
			return Key{Kind: KeyUp}, n
		case 'B':
			return Key{Kind: KeyDown}, n
		case 'C':
			if strings.HasSuffix(params, ";5") || strings.HasSuffix(params, ";3") {
				return Key{Kind: KeyWordRight}, n
			}
			return Key{Kind: KeyRight}, n
		case 'D':
			if strings.HasSuffix(params, ";5") || strings.HasSuffix(params, ";3") {
				return Key{Kind: KeyWordLeft}, n
			}
			return Key{Kind: KeyLeft}, n
		case 'H':
			return Key{Kind: KeyHome}, n
		case 'F':
			return Key{Kind: KeyEnd}, n
		case '~':
			switch params {
			case "1", "7":
				return Key{Kind: KeyHome}, n
			case "4", "8":
				return Key{Kind: KeyEnd}, n
			case "3":
				return Key{Kind: KeyDelete}, n
			case "5":
				return Key{Kind: KeyPgUp}, n
			case "6":
				return Key{Kind: KeyPgDn}, n
			case "200":
				return Key{Kind: KeyPasteStart}, n
			case "201":
				return Key{Kind: KeyPasteEnd}, n
			}
		case 'u':
			return csiU(params), n
		}
		return Key{Kind: KeyUnknown}, n
	}
	// Alt+<key>: ignore the Alt and drop the key.
	_, n := parseKey(b[1:])
	if n == 0 {
		return Key{}, 0
	}
	return Key{Kind: KeyUnknown}, 1 + n
}

// mouseKey decodes an SGR mouse report ("64;10;5" + M): the wheel, and
// the left button for selecting text.
func mouseKey(params string, final byte) Key {
	f := strings.Split(params, ";")
	if len(f) != 3 {
		return Key{Kind: KeyUnknown}
	}
	b, err1 := strconv.Atoi(f[0])
	x, err2 := strconv.Atoi(f[1])
	y, err3 := strconv.Atoi(f[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return Key{Kind: KeyUnknown}
	}
	b &^= 4 | 8 | 16 // Shift, Alt, Ctrl
	switch {
	case b == 64:
		return Key{Kind: KeyWheelUp}
	case b == 65:
		return Key{Kind: KeyWheelDown}
	case b == 0 && final == 'M':
		return Key{Kind: KeyMouseDown, X: x, Y: y}
	case b == 32 && final == 'M':
		return Key{Kind: KeyMouseDrag, X: x, Y: y}
	case b == 0 && final == 'm':
		return Key{Kind: KeyMouseUp, X: x, Y: y}
	}
	return Key{Kind: KeyUnknown}
}

// csiU decodes a key in the kitty keyboard protocol ("99;5" + u is
// Ctrl+C): Shift or Alt with Enter is a new line, Ctrl with a letter is
// its control key.
func csiU(params string) Key {
	cps, mods, _ := strings.Cut(params, ";")
	cps, _, _ = strings.Cut(cps, ":")
	mods, _, _ = strings.Cut(mods, ":")
	cp, m := 0, 1
	fmt.Sscanf(cps, "%d", &cp)
	if mods != "" {
		fmt.Sscanf(mods, "%d", &m)
	}
	m--
	shift, alt, ctrl := m&1 != 0, m&2 != 0, m&4 != 0
	switch {
	case cp == 13 && (shift || alt || ctrl):
		return Key{Kind: KeyAltEnter}
	case cp == 13:
		return Key{Kind: KeyEnter}
	case cp == 9 && shift:
		return Key{Kind: KeyShiftTab}
	case cp == 9:
		return Key{Kind: KeyTab}
	case cp == 27:
		return Key{Kind: KeyEsc}
	case cp == 127 && (alt || ctrl):
		return Key{Kind: KeyCtrlW}
	case cp == 127:
		return Key{Kind: KeyBackspace}
	case ctrl && cp >= 'a' && cp <= 'z':
		k, _ := parseKey([]byte{byte(cp - 'a' + 1)})
		return k
	case !ctrl && !alt && cp >= 32:
		return Key{Kind: KeyRune, R: rune(cp)}
	}
	return Key{Kind: KeyUnknown}
}

// Action is the editor's response to a key.
type Action int

// Editor actions.
const (
	ActNone Action = iota
	ActSubmit
	ActEOF
	ActInterrupt
	ActClear
	ActPaste // insert the clipboard (Ctrl+V)
)

// Editor is the line-editing state machine (no I/O).
type Editor struct {
	buf     []rune
	pos     int
	History []string
	histIdx int
	draft   []rune
	pasting bool
	pasted  bool // the running paste contained something

	// Complete, when set, supplies completions for slash commands.
	Complete Completer
	menu     []Completion
	sel      int
	menuFor  string
}

// Reset starts a new line with optional initial text.
func (e *Editor) Reset(initial string) {
	e.buf = []rune(initial)
	e.pos = len(e.buf)
	e.histIdx = len(e.History)
	e.draft = nil
	e.pasting = false
	e.menu, e.sel, e.menuFor = nil, 0, ""
	e.refreshMenu()
}

// imageEnd matches an attached image's marker before the cursor.
var imageEnd = regexp.MustCompile(`\[image: [^\]\n]* #[0-9a-f]{16}\.[a-z]{3,4}\]$`)

// Insert adds pasted text at the cursor.
func (e *Editor) Insert(text string) {
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") {
		if unicode.IsPrint(r) || r == '\n' || r == '\t' {
			e.insert(r)
		}
	}
	e.refreshMenu()
}

// Text returns the current buffer.
func (e *Editor) Text() string { return string(e.buf) }

// Pos returns the cursor position in runes.
func (e *Editor) Pos() int { return e.pos }

func (e *Editor) insert(rs ...rune) {
	nb := make([]rune, 0, len(e.buf)+len(rs))
	nb = append(nb, e.buf[:e.pos]...)
	nb = append(nb, rs...)
	nb = append(nb, e.buf[e.pos:]...)
	e.buf = nb
	e.pos += len(rs)
}

func (e *Editor) lineStart() int {
	i := e.pos
	for i > 0 && e.buf[i-1] != '\n' {
		i--
	}
	return i
}

func (e *Editor) lineEnd() int {
	i := e.pos
	for i < len(e.buf) && e.buf[i] != '\n' {
		i++
	}
	return i
}

// handleKey applies one key without completion-menu handling.
func (e *Editor) handleKey(k Key) Action {
	if e.pasting {
		if k.Kind == KeyPasteEnd {
			e.pasting = false
			if !e.pasted {
				return ActPaste // nothing as text: perhaps an image
			}
			return ActNone
		}
		e.pasted = true
		switch k.Kind {
		case KeyEnter, KeyAltEnter:
			e.insert('\n')
		case KeyTab:
			e.insert('\t')
		case KeyRune:
			e.insert(k.R)
		}
		return ActNone
	}
	switch k.Kind {
	case KeyRune:
		if unicode.IsPrint(k.R) || k.R == ' ' {
			e.insert(k.R)
		}
	case KeyTab:
		e.insert(' ', ' ', ' ', ' ')
	case KeyPasteStart:
		e.pasting, e.pasted = true, false
	case KeyCtrlV:
		return ActPaste
	case KeyEnter:
		if e.pos == len(e.buf) && e.pos > 0 && e.buf[e.pos-1] == '\\' {
			e.buf[e.pos-1] = '\n'
			return ActNone
		}
		return ActSubmit
	case KeyAltEnter:
		e.insert('\n')
	case KeyBackspace:
		if m := imageEnd.FindString(string(e.buf[:e.pos])); m != "" { // as one character
			n := utf8.RuneCountInString(m)
			e.buf = append(e.buf[:e.pos-n], e.buf[e.pos:]...)
			e.pos -= n
		} else if e.pos > 0 {
			e.buf = append(e.buf[:e.pos-1], e.buf[e.pos:]...)
			e.pos--
		}
	case KeyDelete:
		if e.pos < len(e.buf) {
			e.buf = append(e.buf[:e.pos], e.buf[e.pos+1:]...)
		}
	case KeyCtrlD:
		if len(e.buf) == 0 {
			return ActEOF
		}
		if e.pos < len(e.buf) {
			e.buf = append(e.buf[:e.pos], e.buf[e.pos+1:]...)
		}
	case KeyLeft:
		if e.pos > 0 {
			e.pos--
		}
	case KeyRight:
		if e.pos < len(e.buf) {
			e.pos++
		}
	case KeyHome, KeyCtrlA:
		e.pos = e.lineStart()
	case KeyEnd, KeyCtrlE:
		e.pos = e.lineEnd()
	case KeyWordLeft:
		for e.pos > 0 && unicode.IsSpace(e.buf[e.pos-1]) {
			e.pos--
		}
		for e.pos > 0 && !unicode.IsSpace(e.buf[e.pos-1]) {
			e.pos--
		}
	case KeyWordRight:
		for e.pos < len(e.buf) && unicode.IsSpace(e.buf[e.pos]) {
			e.pos++
		}
		for e.pos < len(e.buf) && !unicode.IsSpace(e.buf[e.pos]) {
			e.pos++
		}
	case KeyCtrlU:
		s := e.lineStart()
		e.buf = append(e.buf[:s], e.buf[e.pos:]...)
		e.pos = s
	case KeyCtrlK:
		end := e.lineEnd()
		e.buf = append(e.buf[:e.pos], e.buf[end:]...)
	case KeyCtrlW:
		i := e.pos
		for i > 0 && unicode.IsSpace(e.buf[i-1]) {
			i--
		}
		for i > 0 && !unicode.IsSpace(e.buf[i-1]) {
			i--
		}
		e.buf = append(e.buf[:i], e.buf[e.pos:]...)
		e.pos = i
	case KeyCtrlL:
		return ActClear
	case KeyCtrlC:
		return ActInterrupt
	case KeyUp:
		if e.histIdx > 0 {
			if e.histIdx == len(e.History) {
				e.draft = append([]rune(nil), e.buf...)
			}
			e.histIdx--
			e.buf = []rune(e.History[e.histIdx])
			e.pos = len(e.buf)
		}
	case KeyDown:
		if e.histIdx < len(e.History) {
			e.histIdx++
			if e.histIdx == len(e.History) {
				e.buf = append([]rune(nil), e.draft...)
			} else {
				e.buf = []rune(e.History[e.histIdx])
			}
			e.pos = len(e.buf)
		}
	}
	return ActNone
}
