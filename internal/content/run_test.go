package content

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes"
	"reppu/internal/modes/modestest"
)

// withMode adds a mode file to a session's modes.
func withMode(t *testing.T, s *Session, name, yaml string) *modes.Mode {
	t.Helper()
	m, err := modes.Parse(name, []byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	s.Set.Modes.Modes[name] = m
	return m
}

func TestStepsLanguage(t *testing.T) {
	s, ui := newSession(t, fakeserver.New(t), false)
	withMode(t, s, "calc", `
state:
  scope: project
  init: {items: [], n: "0"}
templates:
  shout: '{{upper .}}!'
routines:
  loop:
    - call: loop
  add:
    - append: {to: state.items, value: "{{.args}}"}
    - set: {state.n: "{{add .state.n 1}}"}
input:
  steps:
    - if: "{{eq .args \"\"}}"
      then:
        - fail: nothing given
    - call: add
    - save: true
    - info: '{{join .state.items ","}} n={{.state.n}}'
commands:
  - name: pop
    steps:
      - pop: state.items
      - save: true
      - info: '{{len .state.items}} left'
  - name: keep
    count: 1
    steps:
      - truncate: {list: state.items, keep_last: "{{.n}}"}
      - info: '{{join .state.items ","}} rest={{.rest}}'
  - name: early
    steps:
      - info: one
      - return: true
      - info: two
  - name: shout
    steps:
      - print: '{{tmpl "shout" .args}}'
  - name: forever
    steps:
      - call: loop
  - name: fields
    steps:
      - parse_fields:
          text: "{{.args}}"
          into: f
          fields: {name: [n], age: []}
          unknown: 'what is {{quote .bad}}?'
      - merge: {from: f, to: state.person}
      - info: '{{.state.person.name}}/{{.state.person.age}}'
  - name: nosave
    steps:
      - append: {to: state.items, value: lost}
      - fail: failed
`)
	ctx := context.Background()
	for _, in := range []string{"a", "b", "c"} {
		if err := s.do(ctx, "calc", in); err != nil {
			t.Fatal(err)
		}
	}
	if last := ui.info[len(ui.info)-1]; last != "a,b,c n=3" {
		t.Fatalf("input: %q", last)
	}
	if err := s.do(ctx, "calc", ""); err == nil || err.Error() != "nothing given" {
		t.Fatalf("fail: %v", err)
	}
	s.do(ctx, "calc", "/keep 2 more")
	if last := ui.info[len(ui.info)-1]; last != "b,c rest=more" {
		t.Fatalf("keep: %q", last)
	}
	s.do(ctx, "calc", "/pop")
	if last := ui.info[len(ui.info)-1]; last != "2 left" {
		t.Fatalf("pop: %q", last)
	}
	s.do(ctx, "calc", "/early")
	if last := ui.info[len(ui.info)-1]; last != "one" {
		t.Fatalf("return: %q", last)
	}
	s.do(ctx, "calc", "/shout hey")
	if ui.out.String() != "HEY!" {
		t.Fatalf("print %q", ui.out.String())
	}
	if err := s.do(ctx, "calc", "/forever"); err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Fatalf("recursion: %v", err)
	}
	if err := s.do(ctx, "calc", "/fields n: Kai | age 19"); err != nil || ui.info[len(ui.info)-1] != "Kai/19" {
		t.Fatalf("fields: %v %v", err, ui.info)
	}
	if err := s.do(ctx, "calc", "/fields height: 2"); err == nil || err.Error() != `what is "height: 2"?` {
		t.Fatalf("unknown field: %v", err)
	}
	// A failed command leaves the saved state as it was.
	path := s.statePath(s.Set.Modes.Get("calc"))
	before, _ := os.ReadFile(path)
	if err := s.do(ctx, "calc", "/nosave"); err == nil {
		t.Fatal("fail ignored")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("state changed by a failed command:\n%s\n%s", before, after)
	}
}

// A mode file can change what a built-in command does.
func TestRedefinedCommandTakesEffect(t *testing.T) {
	srv := fakeserver.New(t, fakeserver.Response{Content: "First."}, fakeserver.Response{Content: "Pirate."})
	s, ui := newSession(t, srv, false)
	chat := string(modestest.File(t, "chat.reppu.yaml"))
	i := strings.Index(chat, "  - name: retry")
	mine := chat[:i] + `  - name: retry
    help: ask again, as a pirate
    steps:
      - set:
          user: "{{(index .state.history (sub (len .state.history) 2)).content}}"
          hint: talk like a pirate
      - truncate: {list: state.history, to: "{{sub (len .state.history) 2}}"}
      - call: turn
`
	withMode(t, s, "chat", mine)
	ctx := context.Background()
	if err := s.Chat(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChatRetry(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := fakeserver.LastUserContent(srv.Last()); got != "hello\n\n(talk like a pirate)" {
		t.Fatalf("sent %q", got)
	}
	if h := s.ChatHistory(); len(h) != 2 || h[1].Content != "Pirate." {
		t.Fatalf("history %v", h)
	}
	_ = ui
}

// A mode file can only write inside the project, and never onto
// protected paths, whatever its steps say.
func TestWriteStepStaysInProject(t *testing.T) {
	s, _ := newSession(t, fakeserver.New(t), false)
	outside := filepath.Join(t.TempDir(), "x.txt")
	withMode(t, s, "w", `
input:
  steps:
    - write: {file: "{{.args}}", content: evil}
`)
	for _, f := range []string{outside, "../x.txt", ".git/config", ".env", ".reppu/memory.json"} {
		if err := s.do(context.Background(), "w", f); err == nil {
			t.Errorf("write to %s accepted", f)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("written outside the project")
	}
	if err := s.do(context.Background(), "w", "ok/fine.txt"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Root, "ok", "fine.txt")); string(b) != "evil" {
		t.Fatalf("inside: %q", b)
	}
}
