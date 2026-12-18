package term

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func feed(e *Editor, p *KeyParser, s string) []Action {
	var acts []Action
	for _, k := range p.Feed([]byte(s)) {
		acts = append(acts, e.Handle(k))
	}
	return acts
}

func last(a []Action) Action {
	if len(a) == 0 {
		return ActNone
	}
	return a[len(a)-1]
}

func TestEditorBasics(t *testing.T) {
	var e Editor
	var p KeyParser
	e.Reset("")
	feed(&e, &p, "helo")
	feed(&e, &p, "\x1b[D") // left
	feed(&e, &p, "l")
	if e.Text() != "hello" || e.Pos() != 4 {
		t.Fatalf("%q %d", e.Text(), e.Pos())
	}
	feed(&e, &p, "\x01") // Ctrl+A
	if e.Pos() != 0 {
		t.Fatal("ctrl-a")
	}
	feed(&e, &p, "\x1b[3~") // delete
	if e.Text() != "ello" {
		t.Fatalf("delete: %q", e.Text())
	}
	feed(&e, &p, "\x05") // Ctrl+E
	feed(&e, &p, "\x7f") // backspace
	if e.Text() != "ell" || e.Pos() != 3 {
		t.Fatalf("backspace: %q", e.Text())
	}
	feed(&e, &p, "\x1b[H") // home
	feed(&e, &p, "\x0b")   // Ctrl+K
	if e.Text() != "" {
		t.Fatalf("ctrl-k: %q", e.Text())
	}
	feed(&e, &p, "go build ./...")
	feed(&e, &p, "\x17") // Ctrl+W
	if e.Text() != "go build " {
		t.Fatalf("ctrl-w: %q", e.Text())
	}
	feed(&e, &p, "\x1b[1~x\x1b[4~y") // home x end y
	if e.Text() != "xgo build y" {
		t.Fatalf("home/end: %q", e.Text())
	}
	feed(&e, &p, "\x1b[D\x1b[D\x15") // left left Ctrl+U
	if e.Text() != " y" || e.Pos() != 0 {
		t.Fatalf("ctrl-u: %q %d", e.Text(), e.Pos())
	}
	if a := feed(&e, &p, "\r"); last(a) != ActSubmit {
		t.Fatal("enter should submit")
	}
}

func TestEditorUTF8Split(t *testing.T) {
	var e Editor
	var p KeyParser
	e.Reset("")
	b := []byte("hé€")
	for i := range b {
		feed(&e, &p, string(b[i:i+1]))
	}
	if e.Text() != "hé€" || e.Pos() != 3 {
		t.Fatalf("%q %d", e.Text(), e.Pos())
	}
	// Escape sequence split across reads.
	feed(&e, &p, "\x1b")
	feed(&e, &p, "[")
	feed(&e, &p, "D")
	if e.Pos() != 2 {
		t.Fatalf("split escape pos %d", e.Pos())
	}
}

func TestEditorCtrlDAndCtrlC(t *testing.T) {
	var e Editor
	var p KeyParser
	e.Reset("")
	if a := feed(&e, &p, "\x04"); last(a) != ActEOF {
		t.Fatal("ctrl-d on empty should be EOF")
	}
	e.Reset("ab")
	feed(&e, &p, "\x1b[D")
	if a := feed(&e, &p, "\x04"); last(a) != ActNone || e.Text() != "a" {
		t.Fatalf("ctrl-d delete: %q", e.Text())
	}
	if a := feed(&e, &p, "\x03"); last(a) != ActInterrupt {
		t.Fatal("ctrl-c")
	}
	if a := feed(&e, &p, "\x0c"); last(a) != ActClear {
		t.Fatal("ctrl-l")
	}
}

func TestEditorMultiline(t *testing.T) {
	var e Editor
	var p KeyParser
	e.Reset("")
	// Bracketed paste: newlines are literal, no submit.
	acts := feed(&e, &p, "\x1b[200~line one\rline two\n\tx\x1b[201~")
	for _, a := range acts {
		if a == ActSubmit {
			t.Fatal("paste submitted")
		}
	}
	if e.Text() != "line one\nline two\n\tx" {
		t.Fatalf("paste: %q", e.Text())
	}
	// Alt+Enter inserts newline.
	feed(&e, &p, "\x1b\r")
	feed(&e, &p, "y")
	if !strings.HasSuffix(e.Text(), "x\ny") {
		t.Fatalf("alt-enter: %q", e.Text())
	}
	// Backslash at end continues.
	e.Reset("")
	acts = feed(&e, &p, "first \\\r")
	if last(acts) != ActNone || e.Text() != "first \n" {
		t.Fatalf("backslash: %q", e.Text())
	}
	feed(&e, &p, "second")
	if last(feed(&e, &p, "\r")) != ActSubmit || e.Text() != "first \nsecond" {
		t.Fatalf("submit multi: %q", e.Text())
	}
	// Home/End act on the current line.
	feed(&e, &p, "\x01")
	if e.Pos() != 7 {
		t.Fatalf("line home pos %d", e.Pos())
	}
	// CSI-u Alt+Enter.
	e.Reset("a")
	feed(&e, &p, "\x1b[13;3u")
	if e.Text() != "a\n" {
		t.Fatalf("csi-u: %q", e.Text())
	}
}

func TestEditorHistory(t *testing.T) {
	var e Editor
	var p KeyParser
	e.History = []string{"one", "two"}
	e.Reset("")
	feed(&e, &p, "dra")
	feed(&e, &p, "\x1b[A")
	if e.Text() != "two" {
		t.Fatalf("up: %q", e.Text())
	}
	feed(&e, &p, "\x1b[A\x1b[A")
	if e.Text() != "one" {
		t.Fatalf("up up: %q", e.Text())
	}
	feed(&e, &p, "\x1bOB\x1b[B")
	if e.Text() != "dra" {
		t.Fatalf("back to draft: %q", e.Text())
	}
}

func TestWordMotion(t *testing.T) {
	var e Editor
	var p KeyParser
	e.Reset("alpha beta gamma")
	feed(&e, &p, "\x1b[1;5D")
	if e.Pos() != 11 {
		t.Fatalf("word left %d", e.Pos())
	}
	feed(&e, &p, "\x1bb")
	if e.Pos() != 6 {
		t.Fatalf("alt-b %d", e.Pos())
	}
	feed(&e, &p, "\x1bf")
	if e.Pos() != 10 {
		t.Fatalf("alt-f %d", e.Pos())
	}
}

func TestLayout(t *testing.T) {
	rows, cols := layout(2, 10, []rune("abcdefgh\nxy"))
	// "> abcdefgh" fills 10 columns: wraps to row 1 col 0 after 'h'.
	if rows[8] != 1 || cols[8] != 0 {
		t.Fatalf("wrap: %d %d", rows[8], cols[8])
	}
	if rows[11] != 2 || cols[11] != 4 {
		t.Fatalf("newline: %d %d", rows[11], cols[11])
	}
	if VisibleWidth("\x1b[2m> \x1b[0m") != 2 {
		t.Fatal("visible width")
	}
}

func TestNonTTYReader(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "in")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("hello\nmulti \\\nline\ny\n")
	f.Seek(0, 0)
	var out bytes.Buffer
	r := &Reader{In: f, Out: &out}
	r.TTY = false
	r2 := NewReader(f, f, nil)
	r.scanner = r2.scanner
	if l, err := r.ReadLine("> "); err != nil || l != "hello" {
		t.Fatalf("%q %v", l, err)
	}
	if l, _ := r.ReadLine("> "); l != "multi \nline" {
		t.Fatalf("continuation: %q", l)
	}
	if k := r.ReadKey("? "); k != 'y' {
		t.Fatalf("key %q", k)
	}
	if _, err := r.ReadLine("> "); err != io.EOF {
		t.Fatalf("eof: %v", err)
	}
}

func TestOutColorsAndSpinner(t *testing.T) {
	var b bytes.Buffer
	o := &Out{W: &b}
	if o.Dim("x") != "x" {
		t.Fatal("no color expected")
	}
	o.Color = true
	if o.Dim("x") != "\x1b[2mx\x1b[0m" {
		t.Fatal("dim")
	}
	o.TTY = true
	o.StartSpinner(context.Background(), func() string { return "thinking… 3 tokens" })
	time.Sleep(150 * time.Millisecond)
	o.Print("done\n")
	if o.SpinnerActive() || !strings.Contains(b.String(), "thinking… 3 tokens") || !strings.HasSuffix(b.String(), "done\n") {
		t.Fatalf("spinner output: %q", b.String())
	}
	if FmtTokens(6234) != "6.2K" || FmtTokens(12) != "12" {
		t.Fatal("fmt tokens")
	}
}

func TestRestoreHook(t *testing.T) {
	called := false
	SetRestoreHook(func() { called = true })
	RestoreTerminal()
	SetRestoreHook(nil)
	RestoreTerminal()
	if !called {
		t.Fatal("hook not called")
	}
}

func TestPasteKeysAndImageBackspace(t *testing.T) {
	var p KeyParser
	var e Editor
	e.Reset("")
	last := func(in string) (a Action) {
		for _, k := range p.Feed([]byte(in)) {
			a = e.Handle(k)
		}
		return a
	}
	if last("\x16") != ActPaste || last("\x1b[200~\x1b[201~") != ActPaste {
		t.Fatal("Ctrl+V and an empty paste ask for the clipboard")
	}
	if last("\x1b[200~ab\x1b[201~") != ActNone || e.Text() != "ab" {
		t.Fatalf("a text paste: %q", e.Text())
	}
	e.Insert(" [image: pasted #0123456789abcdef.png]\x1b")
	last("\x7f")
	if e.Text() != "ab " {
		t.Fatalf("backspace must remove the image: %q", e.Text())
	}
	if last("\x7f"); e.Text() != "ab" {
		t.Fatalf("%q", e.Text())
	}
}
