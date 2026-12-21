package term

import (
	"strings"
	"testing"
)

func TestWrapStyledWords(t *testing.T) {
	rows := WrapStyled("the quick \x1b[1mbrown fox\x1b[0m jumps", 12)
	var plain []string
	for _, r := range rows {
		if w := DisplayWidth(stripANSI(r)); w > 12 {
			t.Fatalf("row %q is %d wide", r, w)
		}
		plain = append(plain, stripANSI(r))
	}
	if strings.Join(plain, "|") != "the quick |brown fox |jumps" {
		t.Fatalf("rows: %q", plain)
	}
	// The bold carries over to the next row.
	if !strings.HasPrefix(rows[1], "\x1b[1m") {
		t.Fatalf("color lost: %q", rows[1])
	}
	// A word longer than the row is cut.
	if rows := WrapStyled(strings.Repeat("x", 25), 10); len(rows) != 3 {
		t.Fatalf("long word: %q", rows)
	}
}

func TestInputRowsWrapAndCursor(t *testing.T) {
	buf := []rune("hello world foo\nbar")
	rows, r, c := InputRows(buf, len(buf), 12)
	if strings.Join(rows, "|") != "hello world |foo|bar" || r != 2 || c != 3 {
		t.Fatalf("rows %q cursor %d,%d", rows, r, c)
	}
	_, r, c = InputRows(buf, 13, 12) // the second o of "foo"
	if r != 1 || c != 1 {
		t.Fatalf("cursor %d,%d", r, c)
	}
	// A full row puts the cursor on a new one.
	rows, r, c = InputRows([]rune("abcd"), 4, 4)
	if len(rows) != 2 || r != 1 || c != 0 {
		t.Fatalf("rows %q cursor %d,%d", rows, r, c)
	}
}

func TestScreenWriteErase(t *testing.T) {
	s := NewScreen(nil, nil)
	s.write("one\ntwo raw")
	s.write("\r\x1b[J\x1b[1mtwo\x1b[0m\n") // the Markdown redraw of a line
	s.write("hdr\n\r\x1b[1A\x1b[Jtable\n")
	var got []string
	for _, l := range s.lines {
		got = append(got, stripANSI(l.text))
	}
	if strings.Join(got, "|") != "one|two|table|" {
		t.Fatalf("lines %q", got)
	}
}

func TestNewKeys(t *testing.T) {
	cases := map[string]KeyKind{
		"\x1b[Z": KeyShiftTab, "\x1b[5~": KeyPgUp, "\x1b[6~": KeyPgDn, "\x1b[<64;3;4M": KeyWheelUp,
		"\x1b[<65;3;4M": KeyWheelDown, "\x1b[<0;3;4M": KeyMouseDown, "\x1b[<32;3;4M": KeyMouseDrag, "\x1b[<0;3;4m": KeyMouseUp, "\x1b[<2;3;4M": KeyUnknown, "\x1b[13;2u": KeyAltEnter, "\n": KeyAltEnter,
		"\x1b[99;5u": KeyCtrlC, "\x1b[27u": KeyEsc, "\x1b[9;2u": KeyShiftTab, "\x02": KeyCtrlB, "\r": KeyEnter,
	}
	for in, want := range cases {
		var p KeyParser
		if ks := p.Feed([]byte(in)); len(ks) != 1 || ks[0].Kind != want {
			t.Errorf("%q: %+v, want %d", in, ks, want)
		}
	}
}

func TestParseColor(t *testing.T) {
	for _, ok := range []string{"cyan", "Orange", "#ff8800", "208"} {
		if _, _, err := ParseColor(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ultraviolet", "#12", "300"} {
		if _, _, err := ParseColor(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
