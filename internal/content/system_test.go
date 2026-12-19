package content

import (
	"os"
	"strings"
	"testing"
	"time"

	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes"
	"reppu/internal/safety"
)

// vanillaSession uses only the built-in modes (no extra mode files).
func vanillaSession(t *testing.T, srv *fakeserver.Server) (*Session, *testUI) {
	t.Helper()
	root := t.TempDir()
	c := llm.NewClient("fake", srv.BaseURL(), "fake-model", "", 5*time.Second, []string{srv.HostPort()})
	mem, _ := LoadMemory(root)
	ui := &testUI{}
	s := NewSession(root, c, Settings{MaxOutput: 4096, Budget: 16000, Modes: modes.Defaults()},
		mem, safety.NewBackups(root, "s", true), ui)
	return s, ui
}

func TestSystemCommand(t *testing.T) {
	srv := fakeserver.New(t)
	srv.Default = &fakeserver.Response{Content: "ok"}
	s, ui := vanillaSession(t, srv)
	ctx := t.Context()
	sys := func() string {
		m := fakeserver.Messages(srv.Last())
		if m[0]["role"] == "system" {
			return m[0]["content"].(string)
		}
		return ""
	}
	if err := s.do(ctx, "vanilla", "hi"); err != nil || sys() != "" {
		t.Fatalf("no system prompt expected: %v %q", err, sys())
	}
	if err := s.do(ctx, "vanilla", "/system Talk like a pirate."); err != nil {
		t.Fatal(err)
	}
	if err := s.do(ctx, "vanilla", "hello"); err != nil || sys() != "Talk like a pirate." {
		t.Fatalf("system %q %v", sys(), err)
	}
	// /system show prints it.
	ui.out.Reset()
	if err := s.do(ctx, "vanilla", "/system show"); err != nil || !strings.Contains(ui.out.String(), "Talk like a pirate.") {
		t.Fatalf("show: %v %q", err, ui.out.String())
	}
	// /system alone edits only the system prompt.
	var shown string
	ui.editFunc = func(p string) error {
		b, _ := os.ReadFile(p)
		shown = string(b)
		return os.WriteFile(p, []byte(strings.Replace(shown, "Talk like a pirate.", "# Rules\nBe brief.", 1)), 0o600)
	}
	if err := s.do(ctx, "vanilla", "/system"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown, "Talk like a pirate.") || strings.Contains(shown, "=== user ===") {
		t.Fatalf("editor showed:\n%s", shown)
	}
	if err := s.do(ctx, "vanilla", "again"); err != nil || sys() != "# Rules\nBe brief." {
		t.Fatalf("system %q %v", sys(), err)
	}
	if n := len(s.History(s.Set.Modes.Get("vanilla"))); n != 6 {
		t.Fatalf("history changed: %d messages", n)
	}
	// /system clear removes it.
	if err := s.do(ctx, "vanilla", "/system clear"); err != nil {
		t.Fatal(err)
	}
	if err := s.do(ctx, "vanilla", "last"); err != nil || sys() != "" {
		t.Fatalf("system after clear %q %v", sys(), err)
	}
}
