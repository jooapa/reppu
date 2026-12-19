package content

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
)

// The built-in mode files must make exactly the prompts the modes sent
// before they moved to YAML. The legacy builders below are copied verbatim
// from the Go code they replaced.

const (
	legacyChatRole       = "You are a helpful, concise assistant in a terminal. Answer plainly. Use short paragraphs and code blocks only when useful."
	legacyStoryRole      = "You are a fiction co-writer. Continue the story from where it ends, following the instruction. Write only the new passage as plain prose: no title, no headings, no commentary, and do not repeat earlier text. Keep characters, facts and tone consistent with the project memory."
	legacyRewriteAllRole = "You are a fiction editor. You receive a whole story that was written passage by passage and may be inconsistent. Rewrite it as one coherent story: keep its events, characters and voice unless the instruction says otherwise, fix contradictions, remove repetition and smooth the transitions. Output only the complete rewritten story as plain prose: no title unless the story has one, no headings, no commentary."
)

var legacyAutoPace = map[string]string{
	"short":  "Pace: standard. Move the scene forward through the direction's key beats in about one to three paragraphs; keep it tight.",
	"medium": "Pace: relaxed. Take about three to six paragraphs: show the beats with more sensory detail, small gestures, inner thoughts and some back-and-forth dialogue before reaching the outcome.",
	"long":   "Pace: slow and immersive. Take many paragraphs (roughly six to twelve). Linger on each moment: pauses and silences, body language, the surroundings, sounds and smells, inner thoughts of both characters, small talk and incidental filler between the important beats. Do not rush to the outcome of the direction; let it unfold gradually.",
}

func legacyStoryUser(story, instruction string) string {
	user := ""
	if strings.TrimSpace(story) == "" {
		user += "The story has not started yet.\n\n"
	} else {
		user += "Story so far (last part):\n" + legacyTailChars(strings.TrimSpace(story), 6000) + "\n\n"
	}
	return user + "Instruction for the next passage: " + instruction
}

func legacyRewriteAllUser(old, instruction string) string {
	user := "The whole story:\n<story>\n" + old + "\n</story>\n\n"
	if strings.TrimSpace(instruction) != "" {
		user += "Instruction for the rewrite: " + strings.TrimSpace(instruction)
	} else {
		user += "Instruction for the rewrite: make it one coherent, well-paced story."
	}
	return user
}

func legacyLarpRole(sc Scenario) string {
	me := sc.Me
	if me == "" {
		me = "the user's character"
	}
	var sb strings.Builder
	sb.WriteString("This is an interactive roleplay. You play " + sc.Char + ". The user plays " + me + ".\n")
	if sc.Context != "" {
		sb.WriteString("Setting and situation: " + sc.Context + "\n")
	}
	sb.WriteString("Stay in character at all times. Write only your own character's speech, actions and thoughts, and the world's reactions; never speak, act or decide for the user's character. " +
		"Keep replies vivid but reasonably short, usually one to three paragraphs, and leave room for the user to respond. " +
		"Do not summarize, do not add notes or commentary outside the story, and do not repeat earlier lines. " +
		"If the user writes something in (parentheses) or [brackets], treat it as an out-of-character direction and follow it in your next reply. " +
		"Earlier turns marked [auto:…] were written by you for both characters at the user's request; continue from them normally.")
	return sb.String()
}

func legacyAutoRole() string {
	return "You are a fiction writer continuing an interactive roleplay scene. You receive the scene so far and a note on what happens next, " +
		"and you write the next part of the scene itself: narration plus both characters' dialogue and actions, in the same style and tense as the scene. " +
		"Never answer the note, explain your plan, analyse the characters or summarize; output only story text."
}

func legacyAutoPrompt(sc Scenario, history []llm.Message, direction, length string) string {
	me, char := legacyShortName(sc.Me, "You"), legacyShortName(sc.Char, "Them")
	var sb strings.Builder
	sb.WriteString("Characters:\n- " + char + ": " + sc.Char + "\n")
	if sc.Me != "" {
		sb.WriteString("- " + me + ": " + sc.Me + "\n")
	}
	if sc.Context != "" {
		sb.WriteString("Setting: " + sc.Context + "\n")
	}
	sb.WriteString("\nThe scene so far:\n\n")
	if len(history) == 0 {
		sb.WriteString("(The scene has not started yet: begin it.)\n")
	}
	for _, m := range history {
		text := strings.TrimSpace(strings.TrimSuffix(m.Content, " [cancelled]"))
		switch {
		case m.Role == "user":
			if _, ok := legacyAutoLength(text); ok {
				continue
			}
			sb.WriteString(me + ": " + text + "\n\n")
		default:
			sb.WriteString(text + "\n\n")
		}
	}
	sb.WriteString("---\nContinue the scene from exactly where it stops.\n")
	sb.WriteString("What happens next: " + direction + "\n")
	sb.WriteString(legacyAutoPace[length] + "\n")
	sb.WriteString("Write both " + me + " and " + char + ": what they say, do and feel, as the scene happens, consistent with how they have behaved so far. " +
		"End at a natural moment where " + me + " can take over again. " +
		"Start directly with the story text. No preamble, no analysis, no summary, no headings, no notes.")
	return sb.String()
}

func legacyAutoLength(userMsg string) (string, bool) {
	if i := strings.LastIndex(userMsg, "\n\n[auto:"); i >= 0 {
		userMsg = userMsg[i+2:]
	}
	if !strings.HasPrefix(userMsg, "[auto:") {
		return "", false
	}
	end := strings.IndexByte(userMsg, ']')
	if end < 0 {
		return "", false
	}
	l := userMsg[len("[auto:"):end]
	_, ok := legacyAutoPace[l]
	return l, ok
}

func legacyShortName(desc, fallback string) string {
	d := strings.TrimSpace(desc)
	if i := strings.IndexAny(d, ",(;:\n"); i > 0 {
		d = d[:i]
	}
	if i := strings.Index(d, " - "); i > 0 {
		d = d[:i]
	}
	d = strings.TrimSpace(d)
	if d == "" || len(d) > 40 {
		return fallback
	}
	return d
}

func legacyTailChars(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	if i := strings.Index(s[cut:], "\n"); i >= 0 && i < 400 {
		cut += i + 1
	}
	return "…" + s[cut:]
}

func eq(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s differs\n got: %q\nwant: %q", what, got, want)
	}
}

// sent returns the messages of the last request as role/content pairs.
func sent(srv *fakeserver.Server) []llm.Message {
	var out []llm.Message
	for _, m := range fakeserver.Messages(srv.Last()) {
		r, _ := m["role"].(string)
		c, _ := m["content"].(string)
		out = append(out, llm.Message{Role: r, Content: c})
	}
	return out
}

func eqMsgs(t *testing.T, what string, got, want []llm.Message) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d messages, want %d\n got: %q\nwant: %q", what, len(got), len(want), got, want)
		return
	}
	for i := range got {
		if got[i].Role != want[i].Role {
			t.Errorf("%s: message %d role %s, want %s", what, i, got[i].Role, want[i].Role)
		}
		eq(t, fmt.Sprintf("%s message %d", what, i), got[i].Content, want[i].Content)
	}
}

// TestGoldenRequests drives every model command of the built-in mode files
// against the fake server and compares each request, byte for byte, with
// what the Go engines sent.
func TestGoldenRequests(t *testing.T) {
	srv := fakeserver.New(t)
	srv.Default = &fakeserver.Response{Content: "Reply."}
	s, _ := newSession(t, srv, false)
	s.Docs = "Use British spelling."
	s.Mem.Facts = []string{"The ship is called Wren."}
	legacySystem := func(role string) string {
		return role + "\n\n## Project notes\n" + s.Docs + "\n\n## Project memory\n" + s.Mem.Render()
	}
	ctx := t.Context()
	sys := func(c string) llm.Message { return llm.Message{Role: "system", Content: c} }
	user := func(c string) llm.Message { return llm.Message{Role: "user", Content: c} }
	asst := func(c string) llm.Message { return llm.Message{Role: "assistant", Content: c} }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// chat: system with memory, the history, /retry's one-time hint.
	must(s.Chat(ctx, "hi"))
	eqMsgs(t, "chat", sent(srv), []llm.Message{sys(legacySystem(legacyChatRole)), user("hi")})
	must(s.Chat(ctx, "again"))
	eqMsgs(t, "chat 2", sent(srv), []llm.Message{sys(legacySystem(legacyChatRole)), user("hi"), asst("Reply."), user("again")})
	must(s.ChatRetry(ctx, " shorter "))
	eqMsgs(t, "chat retry", sent(srv), []llm.Message{sys(legacySystem(legacyChatRole)), user("hi"), asst("Reply."), user("again\n\n(shorter)")})
	if h := s.ChatHistory(); len(h) != 4 || h[3].Content != "Reply." || h[2].Content != "again" {
		t.Errorf("chat history after retry %q", h)
	}
	s.Attach("FILE")
	must(s.Chat(ctx, "see"))
	if m := sent(srv); m[len(m)-1].Content != "FILE\n\nsee" {
		t.Errorf("chat attachment %q", m[len(m)-1].Content)
	}
	// vanilla: no system message, no memory.
	chatModes[s] = "vanilla"
	must(s.Chat(ctx, "hi"))
	eqMsgs(t, "vanilla", sent(srv), []llm.Message{user("hi")})
	delete(chatModes, s)

	// story: the end of the story and the instruction.
	storyFile := filepath.Join(s.Root, "story.md")
	story := s.Set.Modes.Get("story")
	reset := func(text string, passages ...any) {
		t.Helper()
		must(os.WriteFile(storyFile, []byte(text), 0o644))
		must(s.saveState(story, map[string]any{"passages": passages}))
	}
	long := strings.Repeat("The sea was calm that night. ", 400)
	for _, text := range []string{"", "  ", "Once upon a time.", long, "Ünïcödé " + long} {
		for _, ins := range []string{"a storm comes", "  spaced  "} {
			reset(text)
			must(s.Story(ctx, ins))
			want := "Story so far (last part):\n" + legacyTailChars(strings.TrimSpace(text), 6000) + "\n\n"
			if strings.TrimSpace(text) == "" {
				want = "The story has not started yet.\n\n"
			}
			eqMsgs(t, "story "+strconv.Quote(text[:min(len(text), 12)]), sent(srv),
				[]llm.Message{sys(legacySystem(legacyStoryRole)), user(want + "Instruction for the next passage: " + ins)})
		}
	}
	for _, ins := range []string{"darker", ""} {
		reset("Before.\n\nP.\n", "P.")
		must(s.StoryRewrite(ctx, ins))
		eqMsgs(t, "story retry", sent(srv), []llm.Message{sys(legacySystem(legacyStoryRole)),
			user("Story so far (last part):\nBefore.\n\nInstruction for the next passage: Rewrite the following passage. " + ins + "\n\nPassage to rewrite:\nP.")})
		reset("Old.\n")
		must(s.StoryRewriteAll(ctx, " "+ins+" "))
		eqMsgs(t, "story rewrite", sent(srv), []llm.Message{sys(legacySystem(legacyRewriteAllRole)), user(legacyRewriteAllUser("Old.", ins))})
	}

	// larp: the scenario prompt, and /auto's script at every pace.
	scs := []Scenario{
		{Me: "Kai, a pilot", Char: "Mira, a smuggler", Context: "a storm at the harbour"},
		{Char: "Mira"},
		{Me: "Kai", Char: "Mira"},
		{Char: "Mira", Context: "space"},
		{Me: "Kai (a pilot) - tall", Char: strings.Repeat("Mira", 20)},
	}
	history := []llm.Message{
		user("Hello there."),
		asst("Mira nods. [cancelled]"),
		user("[auto:long] they argue"),
		asst("They argued for an hour."),
		user("ATTACHED\n\n[auto:short] rain"),
		asst("It rains."),
	}
	for _, sc := range scs {
		for _, h := range [][]llm.Message{nil, history} {
			s.setLarp(t, sc, h)
			must(s.Larp(ctx, "Hi."))
			want := append([]llm.Message{sys(legacySystem(legacyLarpRole(sc)))}, h...)
			eqMsgs(t, "larp", sent(srv), append(want, user("Hi.")))
			must(s.LarpRetry(ctx, "louder"))
			eqMsgs(t, "larp retry", sent(srv), append(want, user("Hi.\n\n(louder)")))
			for l := range legacyAutoPace {
				s.setLarp(t, sc, h)
				must(s.LarpAuto(ctx, l+" the storm hits"))
				eqMsgs(t, "auto "+l, sent(srv), []llm.Message{sys(legacySystem(legacyAutoRole())), user(legacyAutoPrompt(sc, h, "the storm hits", l))})
				must(s.LarpRetry(ctx, "slower"))
				eqMsgs(t, "auto retry "+l, sent(srv), []llm.Message{sys(legacySystem(legacyAutoRole())), user(legacyAutoPrompt(sc, h, "the storm hits\n\n(slower)", l))})
			}
			s.setLarp(t, sc, h)
			s.Attach("FILE")
			must(s.LarpAuto(ctx, "medium x"))
			eqMsgs(t, "auto attach", sent(srv), []llm.Message{sys(legacySystem(legacyAutoRole())), user(legacyAutoPrompt(sc, h, "FILE\n\nx", "medium"))})
		}
	}

	// temperatures and efforts come from the mode files
	for mode, want := range map[string]float64{"chat": 0.7, "story": 0.9, "larp": 0.9, "vanilla": 0.7} {
		if got := s.temp(s.Set.Modes.Get(mode)); got != want {
			t.Errorf("%s temperature %v, want %v", mode, got, want)
		}
	}
	for mode, want := range map[string]string{"chat": "low", "story": "low", "larp": "off"} {
		if got := s.effortFor(s.Set.Modes.Get(mode)); got != want {
			t.Errorf("%s effort %v, want %v", mode, got, want)
		}
	}
}

func TestContextFormatRoundTrip(t *testing.T) {
	sys := "Be brief."
	msgs := []llm.Message{{Role: "user", Content: "hi\n\nthere"}, {Role: "assistant", Content: "hello"}}
	text := FormatContext("vanilla", &sys, msgs)
	got, err := ParseContext(text, true)
	if err != nil || got.System == nil || *got.System != sys || len(got.Messages) != 2 || got.Messages[0].Content != "hi\n\nthere" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := ParseContext(text, false); err == nil {
		t.Error("system part accepted where it is not allowed")
	}
	if _, err := ParseContext("stray\n=== user ===\nx", true); err == nil {
		t.Error("text before the first marker accepted")
	}
	if _, err := ParseContext("=== user ===\nx\n=== system ===\ny", true); err == nil {
		t.Error("late system part accepted")
	}
	got, err = ParseContext("# only comments\n", true)
	if err != nil || got.System != nil || len(got.Messages) != 0 {
		t.Fatalf("empty: %+v %v", got, err)
	}
	got, _ = ParseContext("=== user ===\n\n=== assistant ===\nok\n", true)
	if len(got.Messages) != 1 || got.Messages[0].Role != "assistant" {
		t.Fatalf("emptied message not dropped: %+v", got.Messages)
	}
}

func TestEditContext(t *testing.T) {
	srv := fakeserver.New(t)
	srv.Default = &fakeserver.Response{Content: "ok"}
	s, ui := newSession(t, srv, false)
	chatModes[s] = "vanilla"
	ctx := t.Context()
	if err := s.Chat(ctx, "hi"); err != nil {
		t.Fatal(err)
	}
	// The user sets a system prompt and changes the reply; /context shows
	// the system prompt only as a note.
	if err := s.do(ctx, "vanilla", "/system You are a cat."); err != nil {
		t.Fatal(err)
	}
	var shown string
	ui.editFunc = func(p string) error {
		b, _ := os.ReadFile(p)
		shown = string(b)
		return os.WriteFile(p, []byte("=== user ===\nhi\n\n=== assistant ===\nmeow\n"), 0o600)
	}
	if err := s.ChatContext(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown, "# System prompt (14 characters; /system shows and changes it): You are a cat.") || strings.Contains(shown, "=== system ===") {
		t.Fatalf("context file:\n%s", shown)
	}
	if err := s.Chat(ctx, "again"); err != nil {
		t.Fatal(err)
	}
	m := fakeserver.Messages(srv.Last())
	if len(m) != 4 || m[0]["content"] != "You are a cat." || m[2]["content"] != "meow" {
		t.Fatalf("sent %v", m)
	}
	// A system part in /context is refused.
	ui.editFunc = func(p string) error { return os.WriteFile(p, []byte("=== system ===\nx\n=== user ===\nhi\n"), 0o600) }
	ui.choose = 'd'
	if err := s.ChatContext(); err != nil {
		t.Fatal(err)
	}
	if len(ui.warns) == 0 || !strings.Contains(ui.warns[len(ui.warns)-1], "/system") {
		t.Fatalf("warns %v", ui.warns)
	}
	// Chat mode keeps its own context.
	chatModes[s] = "chat"
	if len(s.ChatHistory()) != 0 {
		t.Fatal("chat shares vanilla's history")
	}
	// A broken edit can be discarded.
	chatModes[s] = "vanilla"
	ui.editFunc = func(p string) error { return os.WriteFile(p, []byte("junk\n=== user ===\nx\n"), 0o600) }
	ui.choose = 'd'
	if err := s.ChatContext(); err != nil {
		t.Fatal(err)
	}
	if len(s.ChatHistory()) != 4 {
		t.Fatalf("discarded edit changed the context: %v", s.ChatHistory())
	}
	// Larp: the conversation is editable, the system part is not.
	if err := s.ScenarioCommand("char: Mira"); err != nil {
		t.Fatal(err)
	}
	if err := s.Larp(ctx, "Hello."); err != nil {
		t.Fatal(err)
	}
	ui.editFunc = func(p string) error {
		return os.WriteFile(p, []byte("=== user ===\nHello, captain.\n\n=== assistant ===\nMira smiles.\n"), 0o600)
	}
	if err := s.LarpContext(); err != nil {
		t.Fatal(err)
	}
	if h := s.loadLarp().History; len(h) != 2 || h[0].Content != "Hello, captain." || h[1].Content != "Mira smiles." {
		t.Fatalf("history %v", h)
	}
}

func TestEditMemory(t *testing.T) {
	srv := fakeserver.New(t)
	s, ui := newSession(t, srv, false)
	s.Mem.Characters["Mira"] = "smuggler captain"
	s.Mem.Facts = []string{"The ship is Wren", "Kai is 19"}
	s.Mem.Notes = "Tone: dry humour."
	text := FormatMemory(s.Mem)
	em, err := ParseMemory(text)
	if err != nil || em.Characters["Mira"] != "smuggler captain" || len(em.Facts) != 2 || em.Notes != "Tone: dry humour." {
		t.Fatalf("round trip %+v %v", em, err)
	}
	// Edit: a new character, one fact gone, notes changed.
	ui.editFunc = func(p string) error {
		return os.WriteFile(p, []byte("=== characters ===\nMira: smuggler captain\nKai: rookie pilot\n\n=== facts ===\n- The ship is Wren\n\n=== notes ===\nTone: grim.\n\n# kept as text\n"), 0o600)
	}
	if err := s.EditMemory(); err != nil {
		t.Fatal(err)
	}
	m, _ := LoadMemory(s.Root)
	if len(m.Characters) != 2 || len(m.Facts) != 1 || m.Notes != "Tone: grim.\n\n# kept as text" {
		t.Fatalf("saved %+v", m)
	}
	// A broken file can be discarded.
	ui.editFunc = func(p string) error { return os.WriteFile(p, []byte("=== characters ===\nno colon here\n"), 0o600) }
	ui.choose = 'd'
	if err := s.EditMemory(); err != nil {
		t.Fatal(err)
	}
	if m, _ := LoadMemory(s.Root); len(m.Characters) != 2 {
		t.Fatal("discarded edit was saved")
	}
	for _, bad := range []string{"stray\n=== facts ===\n", "=== facts ===\n=== facts ===\n", "=== characters ===\nA: x\nA: y\n"} {
		if _, err := ParseMemory(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
