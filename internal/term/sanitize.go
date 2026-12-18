package term

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// isBidi reports bidirectional formatting characters, which can reorder
// how a command is displayed (U+202A–U+202E, U+2066–U+2069, U+200E/F,
// U+061C).
func isBidi(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}

// Visible renders control characters in s visibly, so text shown to the
// user (a command to approve, a file name) cannot move the cursor, clear
// the line or recolor the screen to hide what it really is. C0 controls
// become their control pictures (ESC → ␛, CR → ␍, BEL → ␇), DEL → ␡; C1
// controls, bidi overrides and invalid bytes become <U+XXXX> / <0xNN>.
// Newlines and tabs are kept when keepNL is true, otherwise shown as ␊ and ␉.
func Visible(s string, keepNL bool) string {
	clean := true
	for _, r := range s {
		if r < 0x20 && !(keepNL && (r == '\n' || r == '\t')) || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBidi(r) || r == utf8.RuneError {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, "<0x%02X>", s[i])
		case keepNL && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r < 0x20:
			b.WriteRune(0x2400 + r)
		case r == 0x7f:
			b.WriteRune('␡')
		case (r >= 0x80 && r <= 0x9f) || isBidi(r):
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// CleanText neutralises terminal control sequences in text the model (or a
// command) produced before it is printed as plain output: ESC and other C0
// controls except newline and tab are dropped, a carriage return is
// removed, DEL and C1 controls are dropped, and invalid bytes become U+FFFD.
// The text stays readable; the model cannot draw over the screen.
func CleanText(s string) string {
	clean := true
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == utf8.RuneError {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b.WriteRune(utf8.RuneError)
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// controlPicture returns a one-cell visible stand-in for a control rune.
func controlPicture(r rune) rune {
	switch {
	case r < 0x20:
		return 0x2400 + r
	case r == 0x7f:
		return '␡'
	}
	return utf8.RuneError
}
