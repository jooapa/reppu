package content

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes/modestest"
	"reppu/internal/safety"
)

func dec(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMemory(t *testing.T) {
	root := t.TempDir()
	m, err := LoadMemory(root)
	if err != nil {
		t.Fatal(err)
	}
	m.Characters["Mira"] = "smuggler"
	m.Characters["Ash"] = "pilot"
	m.Notes = "Tone: dry."
	m.Facts = []string{"Ship: Kestrel"}
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m2, _ := LoadMemory(root)
	r := m2.Render()
	if r != "Characters:\n- Ash: pilot\n- Mira: smuggler\nNotes:\nTone: dry.\nFacts:\n- Ship: Kestrel" {
		t.Fatalf("render:\n%s", r)
	}
	if m2.Render() != r {
		t.Fatal("render not stable")
	}
	// A memory.json from an older version, with a log, still loads.
	os.WriteFile(MemoryPath(root), []byte(`{"facts":["old"],"log":["story: added passage"]}`), 0o600)
	if m3, err := LoadMemory(root); err != nil || m3.Render() != "Facts:\n- old" {
		t.Fatalf("old memory: %v", err)
	}
	os.WriteFile(MemoryPath(root), []byte("{bad"), 0o600)
	if _, err := LoadMemory(root); err == nil {
		t.Fatal("bad memory accepted")
	}
}

func TestOverlapAndCJK(t *testing.T) {
	story := strings.Repeat("the captain walked across the deck of the old ship and looked at the stars ", 5)
	if Overlap(story, Shingles(story)) < 0.99 {
		t.Fatal("self overlap")
	}
	if Overlap("completely different words that never appear in the story text at all here", Shingles(story)) != 0 {
		t.Fatal("no overlap expected")
	}
	if !HasCJK("kept the灯 light") || HasCJK("plain") || !MostlyLatin("kept the灯 light") {
		t.Fatal("cjk")
	}
}

// ---- fake-server tests ----

type testUI struct {
	out      strings.Builder
	info     []string
	warns    []string
	confirm  bool
	choose   rune
	editFunc func(path string) error
}

func (u *testUI) Stream(s string)            { u.out.WriteString(s) }
func (u *testUI) Info(s string)              { u.info = append(u.info, s) }
func (u *testUI) Warn(s string)              { u.warns = append(u.warns, s) }
func (u *testUI) Confirm(string) bool        { return u.confirm }
func (u *testUI) Busy(string, func() int)    {}
func (u *testUI) Done(*llm.Result, string)   {}
func (u *testUI) Choose(string, string) rune { return u.choose }
func (u *testUI) EditFile(p string) error {
	if u.editFunc != nil {
		return u.editFunc(p)
	}
	return nil
}

func newSession(t *testing.T, srv *fakeserver.Server, schema bool) (*Session, *testUI) {
	t.Helper()
	root := t.TempDir()
	c := llm.NewClient("fake", srv.BaseURL(), "fake-model", "", 5*time.Second, []string{srv.HostPort()})
	c.SendEffort = true
	mem, _ := LoadMemory(root)
	ui := &testUI{}
	s := NewSession(root, c, Settings{
		MaxOutput: 4096, Budget: 16000, Modes: modestest.Set(t)},
		mem, safety.NewBackups(root, "s", true), ui)
	s.SendEffort = true
	return s, ui
}

func TestStoryAppendUndoRewrite(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Reasoning: "plan", Content: "Mira refused the job."},
		fakeserver.Response{Content: "The guild sent a second offer."},
		fakeserver.Response{Content: "The guild sent a threat instead."},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	if err := s.Story(ctx, "Mira refuses passage"); err != nil {
		t.Fatal(err)
	}
	if err := s.Story(ctx, "the guild responds"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(s.Root, "story.md"))
	if string(data) != "Mira refused the job.\n\nThe guild sent a second offer.\n" {
		t.Fatalf("story: %q", data)
	}
	req := srv.Last()
	if req["reasoning_effort"] != "low" || req["temperature"].(float64) != 0.9 {
		t.Fatalf("story request: effort=%v temp=%v", req["reasoning_effort"], req["temperature"])
	}
	if !strings.Contains(fakeserver.LastUserContent(req), "Mira refused the job.") {
		t.Fatal("story context missing")
	}
	if _, ok := req["tools"]; ok {
		t.Fatal("content modes must not send tools")
	}
	if err := s.StoryRewrite(ctx, "make it darker"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(s.Root, "story.md"))
	if string(data) != "Mira refused the job.\n\nThe guild sent a threat instead.\n" {
		t.Fatalf("rewrite: %q", data)
	}
	if err := s.StoryUndo(); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(s.Root, "story.md"))
	if string(data) != "Mira refused the job.\n" {
		t.Fatalf("undo: %q", data)
	}
	// Memory reaches the prompt prefix.
	s.Mem.Characters["Mira"] = "captain"
	srv.Push(fakeserver.Response{Content: "More."})
	s.Story(ctx, "go on")
	sys := fakeserver.Messages(srv.Last())[0]["content"].(string)
	if !strings.Contains(sys, "- Mira: captain") {
		t.Fatal("memory not in system prompt")
	}
}

func TestChatAndAttach(t *testing.T) {
	srv := fakeserver.New(t, fakeserver.Response{Content: "Paris."}, fakeserver.Response{Content: "About 2 million."})
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	s.Chat(ctx, "Capital of France?")
	s.Chat(ctx, "Population?")
	ms := fakeserver.Messages(srv.Last())
	if len(ms) != 4 || ms[2]["content"] != "Paris." {
		t.Fatalf("chat context: %v", ms)
	}
	s.Attach("About 2 million.")
	srv.Push(fakeserver.Response{Content: "Story."})
	s.Story(ctx, "write")
	if !strings.Contains(fakeserver.LastUserContent(srv.Last()), "About 2 million.") {
		t.Fatal("attachment missing")
	}
	srv.Push(fakeserver.Response{Content: "Story 2."})
	s.Story(ctx, "write more")
	if strings.Contains(fakeserver.LastUserContent(srv.Last()), "About 2 million.") {
		t.Fatal("an attachment must apply to the next request only")
	}
}

func TestRemember(t *testing.T) {
	srv := fakeserver.New(t)
	s, _ := newSession(t, srv, true)
	s.Remember("The ship is the Kestrel")
	m, _ := LoadMemory(s.Root)
	if len(m.Facts) != 1 {
		t.Fatal("remember not saved")
	}
}

// Story files are resolved through the path policy when used:
// outside the project, through a symlink out of it, or onto a protected path
// they are refused and nothing is written.
func TestContentFilesStayInProject(t *testing.T) {
	srv := fakeserver.New(t)
	srv.Default = &fakeserver.Response{Content: "A passage."}
	outside := t.TempDir()
	for _, f := range []string{filepath.Join(outside, "evil.md"), "../evil.md", ".git/hooks/pre-commit", "escape/evil.md", ".env"} {
		s, _ := newSession(t, srv, false)
		os.Symlink(outside, filepath.Join(s.Root, "escape"))
		s.Set.Modes.Get("story").Settings["file"] = f
		if err := s.Story(context.Background(), "go"); err == nil {
			t.Errorf("story_file %q: write accepted", f)
		}
		if err := s.StoryEdit(); err == nil {
			t.Errorf("story_file %q: /edit accepted", f)
		}
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("files written outside the project: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(outside), "evil.md")); err == nil {
		t.Fatal("../evil.md written")
	}
	// An absolute path inside the project is fine.
	s, _ := newSession(t, srv, false)
	s.Set.Modes.Get("story").Settings["file"] = filepath.Join(s.Root, "books", "novel.md")
	if err := s.Story(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(s.Root, "books", "novel.md")); string(data) != "A passage.\n" {
		t.Fatalf("story = %q", data)
	}
}

// TestNotesAndStateIgnorePlantedSymlinks: /memory, memory and state files
// never write through a symlink planted in .reppu.
func TestNotesAndStateIgnorePlantedSymlinks(t *testing.T) {
	srv := fakeserver.New(t)
	s, ui := newSession(t, srv, true)
	victim := filepath.Join(t.TempDir(), "bashrc")
	os.WriteFile(victim, []byte("original\n"), 0o644)
	os.MkdirAll(filepath.Join(s.Root, ".reppu"), 0o700)
	for _, n := range []string{"notes.md", "memory.json", "story-state.json"} {
		os.Symlink(victim, filepath.Join(s.Root, ".reppu", n))
	}
	s.Mem.Notes = "evil notes"
	var edited string
	ui.editFunc = func(p string) error {
		edited = p
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("editor got a non-regular file %s", p)
		}
		return os.WriteFile(p, []byte("=== notes ===\nnew notes\n"), 0o600)
	}
	if err := s.EditMemory(); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(edited) == "notes.md" {
		t.Error("notes still use the fixed name")
	}
	if _, err := os.Stat(edited); err == nil {
		t.Error("temp notes file left behind")
	}
	_ = s.saveState(s.Set.Modes.Get("story"), map[string]any{})
	if b, _ := os.ReadFile(victim); string(b) != "original\n" {
		t.Fatalf("symlink target overwritten: %q", b)
	}
	if s.Mem.Notes != "new notes" {
		t.Fatalf("notes = %q", s.Mem.Notes)
	}
	// .reppu itself a symlink: refused.
	root2 := t.TempDir()
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(root2, ".reppu"))
	m, _ := LoadMemory(root2)
	if err := m.Save(); err == nil {
		t.Error("memory written through a symlinked .reppu")
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Errorf("files created in the symlink target: %v", ents)
	}
}

// TestChatEmptyReplyKeepsAlternation: an empty answer is an error and does
// not leave an unanswered question in the history.
func TestChatEmptyReplyKeepsAlternation(t *testing.T) {
	srv := fakeserver.New(t, fakeserver.Response{Content: "Paris."}, fakeserver.Response{Content: ""},
		fakeserver.Response{Content: "", Finish: "length"}, fakeserver.Response{Content: "Two million."})
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	if err := s.Chat(ctx, "Capital of France?"); err != nil {
		t.Fatal(err)
	}
	err := s.Chat(ctx, "Population?")
	if err == nil || !strings.Contains(err.Error(), "no text") {
		t.Fatalf("empty reply: err=%v", err)
	}
	err = s.Chat(ctx, "Population?")
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("length reply: err=%v", err)
	}
	if h := s.ChatHistory(); len(h) != 2 {
		t.Fatalf("history after empty replies: %v", h)
	}
	if err := s.Chat(ctx, "Population?"); err != nil {
		t.Fatal(err)
	}
	h := s.ChatHistory()
	for i, m := range h {
		want := "user"
		if i%2 == 1 {
			want = "assistant"
		}
		if m.Role != want {
			t.Fatalf("history does not alternate: %v", h)
		}
	}
}

func TestTrimChatNeverStartsWithAssistant(t *testing.T) {
	big := strings.Repeat("x", 120)
	// Misaligned history (an old unanswered question), then a new question.
	h, _ := trimHistory([]llm.Message{{Role: "user", Content: big}, {Role: "user", Content: big},
		{Role: "assistant", Content: big}, {Role: "user", Content: big}, {Role: "assistant", Content: big},
		{Role: "user", Content: "new"}}, 100, 0) // ~306 bytes
	if len(h) == 0 || h[0].Role != "user" || h[len(h)-1].Content != "new" {
		t.Fatalf("trimmed history: %v", h)
	}
	if h, _ := trimHistory([]llm.Message{{Role: "assistant", Content: "stray"}, {Role: "user", Content: "q"}}, 100, 0); len(h) != 1 || h[0].Role != "user" {
		t.Fatalf("leading assistant kept: %v", h)
	}
}

func TestStoryRewriteAll(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "Mira refused the job."},
		fakeserver.Response{Content: "Suddenly, a dragon."},
		fakeserver.Response{Content: "Mira refused the job, and the guild answered with a threat."},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	read := func() string {
		d, _ := os.ReadFile(filepath.Join(s.Root, "story.md"))
		return string(d)
	}
	if err := s.StoryRewriteAll(ctx, ""); err == nil {
		t.Fatal("empty story should be refused")
	}
	s.Story(ctx, "a")
	s.Story(ctx, "b")
	before := read()
	if err := s.StoryRewriteAll(ctx, "drop the dragon"); err != nil {
		t.Fatal(err)
	}
	user := fakeserver.LastUserContent(srv.Last())
	if !strings.Contains(user, "Suddenly, a dragon.") || !strings.Contains(user, "Mira refused the job.") || !strings.Contains(user, "drop the dragon") {
		t.Fatalf("rewrite request lacks the whole story or the instruction: %q", user)
	}
	if got := read(); got != "Mira refused the job, and the guild answered with a threat.\n" {
		t.Fatalf("after rewrite: %q", got)
	}
	if err := s.StoryUndo(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != before {
		t.Fatalf("undo: %q, want %q", got, before)
	}
	// The passage history is back, so the next /undo removes the last passage.
	if err := s.StoryUndo(); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "Mira refused the job.\n" {
		t.Fatalf("second undo: %q", got)
	}
}

func TestStoryRewriteAllNotSavedWhenCut(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "One. Two. Three."},
		fakeserver.Response{Content: "One. Tw", Finish: "length"},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	s.Story(ctx, "start")
	if err := s.StoryRewriteAll(ctx, ""); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("err = %v", err)
	}
	d, _ := os.ReadFile(filepath.Join(s.Root, "story.md"))
	if string(d) != "One. Two. Three.\n" {
		t.Fatalf("story changed: %q", d)
	}
	// Too long for one reply: refused before any request.
	// (The queue is empty, so a request would fail with a different error.)
	s.Set.MaxOutput = 2
	if err := s.StoryRewriteAll(ctx, ""); err == nil || !strings.Contains(err.Error(), "max_output_tokens") {
		t.Fatalf("err = %v", err)
	}
}
