package content

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"reppu/internal/llm"
	"reppu/internal/modes"
	"reppu/internal/modes/modestest"
)

// The behaviour tests were written against the Go engines. These helpers
// give them the old names, but every call now runs the steps of the
// built-in mode files.

// do runs one line in a mode: a /command, or plain input.
func (s *Session) do(ctx context.Context, mode, line string) error {
	m := s.Set.Modes.Get(mode)
	if m == nil {
		return errors.New("no mode " + mode)
	}
	if strings.HasPrefix(line, "/") {
		name, arg, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
		cmd, ok := m.Command(name)
		if !ok {
			return errors.New("no command /" + name)
		}
		return s.Run(ctx, m, &cmd, strings.TrimSpace(arg), false)
	}
	return s.Run(ctx, m, m.Input, line, true)
}

// chatModes is the conversation mode the Chat helpers use (default chat).
var chatModes = map[*Session]string{}

func (s *Session) chatMode() string {
	if m := chatModes[s]; m != "" {
		return m
	}
	return "chat"
}

func (s *Session) Chat(ctx context.Context, text string) error {
	return s.do(ctx, s.chatMode(), text)
}
func (s *Session) ChatRetry(ctx context.Context, hint string) error {
	return s.do(ctx, s.chatMode(), "/retry "+hint)
}
func (s *Session) ChatUndo() error    { return s.do(context.Background(), s.chatMode(), "/undo") }
func (s *Session) ChatContext() error { return s.do(context.Background(), s.chatMode(), "/context") }
func (s *Session) ChatHistory() []llm.Message {
	return s.History(s.Set.Modes.Get(s.chatMode()))
}

// RestoreChat replaces a mode's saved conversation.
func (s *Session) RestoreChat(r ChatRecord) {
	os.Remove(s.statePath(s.Set.Modes.Get(r.Mode)))
	s.ImportChat(r)
}

func (s *Session) Story(ctx context.Context, ins string) error { return s.do(ctx, "story", ins) }
func (s *Session) StoryRewrite(ctx context.Context, ins string) error {
	return s.do(ctx, "story", "/retry "+ins)
}
func (s *Session) StoryRewriteAll(ctx context.Context, ins string) error {
	return s.do(ctx, "story", "/rewrite "+ins)
}
func (s *Session) StoryUndo() error { return s.do(context.Background(), "story", "/undo") }
func (s *Session) StoryEdit() error { return s.do(context.Background(), "story", "/context") }

func (s *Session) Larp(ctx context.Context, text string) error {
	return s.do(ctx, "larp", text)
}
func (s *Session) LarpAuto(ctx context.Context, arg string) error {
	return s.do(ctx, "larp", "/auto "+arg)
}
func (s *Session) LarpRetry(ctx context.Context, hint string) error {
	return s.do(ctx, "larp", "/retry "+hint)
}
func (s *Session) LarpUndo() error    { return s.do(context.Background(), "larp", "/undo") }
func (s *Session) LarpRestart() error { return s.do(context.Background(), "larp", "/restart") }
func (s *Session) LarpContext() error { return s.do(context.Background(), "larp", "/context") }
func (s *Session) ScenarioCommand(arg string) error {
	return s.do(context.Background(), "larp", "/scenario "+arg)
}

// Scenario and larpState read the larp state file.
type Scenario struct{ Me, Char, Context string }

type larpState struct {
	Scenario Scenario
	History  []llm.Message
}

func (s *Session) loadLarp() larpState {
	m := s.Set.Modes.Get("larp")
	st := s.loadState(m)
	sc, _ := st["scenario"].(map[string]any)
	str := func(k string) string { v, _ := sc[k].(string); return v }
	return larpState{Scenario{str("me"), str("char"), str("context")}, toMessages(st["history"])}
}

// setLarp writes the larp state.
func (s *Session) setLarp(t *testing.T, sc Scenario, h []llm.Message) {
	t.Helper()
	m := s.Set.Modes.Get("larp")
	st := map[string]any{"scenario": map[string]any{"me": sc.Me, "char": sc.Char, "context": sc.Context}, "history": fromMessages(h)}
	if err := s.saveState(m, st); err != nil {
		t.Fatal(err)
	}
}

// newModes returns a fresh copy of the extra modes (see modestest).
func newModes(t *testing.T) *modes.Set {
	t.Helper()
	return modestest.Set(t)
}
