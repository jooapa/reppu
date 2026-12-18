package term

import (
	"strings"
	"testing"
)

func testCompleter(line string) []Completion {
	all := []Completion{
		{Text: "/help", Desc: "list", Final: true},
		{Text: "/mode", Desc: "MODE · switch"},
		{Text: "/new", Desc: "new session", Final: true},
	}
	if strings.HasPrefix(line, "/mode ") {
		var out []Completion
		for _, m := range []string{"code", "chat", "story"} {
			if strings.HasPrefix(m, strings.TrimPrefix(line, "/mode ")) {
				out = append(out, Completion{Text: "/mode " + m, Final: true})
			}
		}
		return out
	}
	var out []Completion
	for _, c := range all {
		if strings.HasPrefix(c.Text, line) {
			out = append(out, c)
		}
	}
	return out
}

func typeText(e *Editor, s string) {
	for _, r := range s {
		e.Handle(Key{Kind: KeyRune, R: r})
	}
}

func TestSlashShowsAllCommands(t *testing.T) {
	e := &Editor{Complete: testCompleter}
	e.Reset("")
	if m, _ := e.Menu(); m != nil {
		t.Fatalf("menu on empty line: %v", m)
	}
	typeText(e, "/")
	if m, _ := e.Menu(); len(m) != 3 {
		t.Fatalf("want 3 entries after '/', got %v", m)
	}
	typeText(e, "m")
	if m, _ := e.Menu(); len(m) != 1 || m[0].Text != "/mode" {
		t.Fatalf("want /mode only, got %v", m)
	}
}

func TestTabCompletesAndShowsArguments(t *testing.T) {
	e := &Editor{Complete: testCompleter}
	e.Reset("")
	typeText(e, "/mo")
	if a := e.Handle(Key{Kind: KeyTab}); a != ActNone {
		t.Fatalf("tab action %v", a)
	}
	if e.Text() != "/mode " {
		t.Fatalf("after tab: %q", e.Text())
	}
	if m, _ := e.Menu(); len(m) != 3 {
		t.Fatalf("want mode options, got %v", m)
	}
	typeText(e, "st")
	e.Handle(Key{Kind: KeyTab})
	if e.Text() != "/mode story" {
		t.Fatalf("after second tab: %q", e.Text())
	}
}

func TestArrowsSelectAndEnterSubmitsFinal(t *testing.T) {
	e := &Editor{Complete: testCompleter, History: []string{"older"}}
	e.Reset("")
	typeText(e, "/")
	e.Handle(Key{Kind: KeyDown}) // /mode
	e.Handle(Key{Kind: KeyDown}) // /new
	if _, sel := e.Menu(); sel != 2 {
		t.Fatalf("sel = %d", sel)
	}
	e.Handle(Key{Kind: KeyUp})
	e.Handle(Key{Kind: KeyUp})
	e.Handle(Key{Kind: KeyUp}) // wraps to /new
	if e.Text() != "/" {
		t.Fatalf("arrows must not recall history while the menu is open: %q", e.Text())
	}
	if a := e.Handle(Key{Kind: KeyEnter}); a != ActSubmit || e.Text() != "/new" {
		t.Fatalf("enter: action %v text %q", a, e.Text())
	}
}

func TestEnterOnCommandWithArgsFillsInstead(t *testing.T) {
	e := &Editor{Complete: testCompleter}
	e.Reset("")
	typeText(e, "/mo")
	if a := e.Handle(Key{Kind: KeyEnter}); a != ActNone || e.Text() != "/mode " {
		t.Fatalf("enter on /mo: action %v text %q", a, e.Text())
	}
}

func TestExactCommandSubmitsAndPlainTextUnaffected(t *testing.T) {
	e := &Editor{Complete: testCompleter}
	e.Reset("")
	typeText(e, "/new")
	if m, _ := e.Menu(); m != nil {
		t.Fatalf("exact match should hide the menu: %v", m)
	}
	if a := e.Handle(Key{Kind: KeyEnter}); a != ActSubmit {
		t.Fatalf("enter on exact command: %v", a)
	}
	e.Reset("")
	typeText(e, "hello")
	e.Handle(Key{Kind: KeyTab})
	if e.Text() != "hello    " {
		t.Fatalf("tab in normal text should still indent: %q", e.Text())
	}
	e.Reset("")
	typeText(e, "/zzz")
	e.Handle(Key{Kind: KeyTab})
	if e.Text() != "/zzz" {
		t.Fatalf("tab without matches must not insert spaces: %q", e.Text())
	}
}

func TestMenuLinesFitAndMark(t *testing.T) {
	var m []Completion
	for i := 0; i < 12; i++ {
		m = append(m, Completion{Text: "/cmd" + strings.Repeat("x", i), Desc: strings.Repeat("d", 100)})
	}
	lines := menuLines(m, 9, 40)
	if len(lines) != MaxMenuRows+1 {
		t.Fatalf("want %d lines (rows + footer), got %d", MaxMenuRows+1, len(lines))
	}
	for _, l := range lines {
		if VisibleWidth(l) > 39 {
			t.Fatalf("line too wide (%d): %q", VisibleWidth(l), l)
		}
	}
	if !strings.Contains(lines[MaxMenuRows-1], "\x1b[7m") {
		t.Fatalf("selected entry should be last visible and highlighted: %q", lines[MaxMenuRows-1])
	}
}

func TestEscClosesMenuUntilTextChanges(t *testing.T) {
	e := &Editor{Complete: testCompleter}
	e.Reset("")
	typeText(e, "/")
	e.Handle(Key{Kind: KeyEsc})
	if m, _ := e.Menu(); m != nil {
		t.Fatalf("Esc should close the menu: %v", m)
	}
	if e.Text() != "/" {
		t.Fatalf("Esc must not change the text: %q", e.Text())
	}
	typeText(e, "n")
	if m, _ := e.Menu(); len(m) != 1 {
		t.Fatalf("typing should reopen the menu: %v", m)
	}
}

func TestParserFlushLoneEsc(t *testing.T) {
	var p KeyParser
	if keys := p.Feed([]byte{0x1b}); len(keys) != 0 || !p.Pending() {
		t.Fatalf("lone ESC should wait for more bytes: %v", keys)
	}
	keys := p.Flush()
	if len(keys) != 1 || keys[0].Kind != KeyEsc || p.Pending() {
		t.Fatalf("flush: %v", keys)
	}
	// A full arrow sequence is still one key.
	if keys := p.Feed([]byte("\x1b[A")); len(keys) != 1 || keys[0].Kind != KeyUp {
		t.Fatalf("arrow: %v", keys)
	}
}
