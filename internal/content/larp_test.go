package content

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reppu/internal/llm/fakeserver"
)

func TestParseScenario(t *testing.T) {
	parse := func(arg string) (Scenario, error) {
		s, _ := newSession(t, fakeserver.New(t), false)
		err := s.ScenarioCommand(arg)
		return s.loadLarp().Scenario, err
	}
	f, err := parse("me: Kai, a rookie pilot | char: Mira, smuggler captain | context: a storm at the harbour")
	if err != nil || f.Me != "Kai, a rookie pilot" || f.Char != "Mira, smuggler captain" || f.Context != "a storm at the harbour" {
		t.Fatalf("%v %v", f, err)
	}
	f, err = parse("- scene = the ship is sinking")
	if err != nil || f != (Scenario{Context: "the ship is sinking"}) {
		t.Fatalf("%v %v", f, err)
	}
	f, err = parse("char Mira, older now")
	if err != nil || f.Char != "Mira, older now" {
		t.Fatalf("%v %v", f, err)
	}
	if _, err := parse("a dark night"); err == nil || err.Error() != "cannot tell which field \"a dark night\" is for\n"+legacyLarpUsage {
		t.Fatalf("text without a field name: %v", err)
	}
	if _, err := parse("|"); err == nil || err.Error() != legacyLarpUsage {
		t.Fatalf("nothing given: %v", err)
	}
}

const legacyLarpUsage = "usage: /scenario me: WHO YOU PLAY | char: WHO THE AI PLAYS | context: THE SETTING\n" +
	"  each field can also be set alone, e.g. /scenario context: a storm hits the harbour\n" +
	"  /scenario shows the scenario; /scenario clear removes it and the conversation"

func TestLarpFlow(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "\"You're late,\" Mira says."},
		fakeserver.Response{Content: "\"Late again.\" Mira crosses her arms."},
		fakeserver.Response{Content: "Mira laughs."},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	if err := s.Larp(ctx, "hello"); err == nil {
		t.Fatal("larp without a character should ask for a scenario")
	}
	if err := s.ScenarioCommand("me: Kai, a rookie pilot | char: Mira, smuggler captain | context: the docks at night"); err != nil {
		t.Fatal(err)
	}
	if err := s.Larp(ctx, "Sorry, the tram broke down."); err != nil {
		t.Fatal(err)
	}
	req := srv.Last()
	sys := fakeserver.Messages(req)[0]["content"].(string)
	for _, want := range []string{"You play Mira, smuggler captain", "The user plays Kai, a rookie pilot", "the docks at night", "never speak, act or decide for the user's character"} {
		if !strings.Contains(sys, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, sys)
		}
	}
	if req["reasoning_effort"] != "off" || req["temperature"].(float64) != 0.9 { // from larp.reppu.yaml
		t.Fatalf("effort=%v temp=%v", req["reasoning_effort"], req["temperature"])
	}
	// The scene survives a new session object (a restart of reppu).
	s2, _ := newSession(t, srv, true)
	s2.Root = s.Root
	if st := s2.loadLarp(); len(st.History) != 2 || st.Scenario.Char != "Mira, smuggler captain" {
		t.Fatalf("not saved: %+v", st)
	}
	// /retry replaces the reply and sends the same user line.
	if err := s2.LarpRetry(ctx, "make her angrier"); err != nil {
		t.Fatal(err)
	}
	msgs := fakeserver.Messages(srv.Last())
	if len(msgs) != 2 || !strings.Contains(msgs[1]["content"].(string), "tram broke down") || !strings.Contains(msgs[1]["content"].(string), "(make her angrier)") {
		t.Fatalf("retry request: %v", msgs)
	}
	st := s2.loadLarp()
	if len(st.History) != 2 || st.History[1].Content != "\"Late again.\" Mira crosses her arms." || strings.Contains(st.History[0].Content, "angrier") {
		t.Fatalf("after retry: %+v", st.History)
	}
	// A second line sends the whole conversation.
	if err := s2.Larp(ctx, "Kai grins."); err != nil {
		t.Fatal(err)
	}
	if n := len(fakeserver.Messages(srv.Last())); n != 4 {
		t.Fatalf("second line sent %d messages, want 4", n)
	}
	if err := s2.LarpUndo(); err != nil {
		t.Fatal(err)
	}
	if h := s2.loadLarp().History; len(h) != 2 {
		t.Fatalf("undo left %d messages", len(h))
	}
	if err := s2.LarpRestart(); err != nil {
		t.Fatal(err)
	}
	if st := s2.loadLarp(); len(st.History) != 0 || st.Scenario.Me == "" {
		t.Fatalf("restart: %+v", st)
	}
	// Changing one field keeps the others.
	if err := s2.ScenarioCommand("context: a storm hits"); err != nil {
		t.Fatal(err)
	}
	if sc := s2.loadLarp().Scenario; sc.Context != "a storm hits" || sc.Char != "Mira, smuggler captain" {
		t.Fatalf("partial update: %+v", sc)
	}
}

func TestLarpFailedReplyKeepsHistory(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "Hi."},
		fakeserver.Response{Content: "", Finish: "length"},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	s.ScenarioCommand("char: Mira")
	if err := s.Larp(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Larp(ctx, "two"); err == nil {
		t.Fatal("empty reply should be an error")
	}
	if h := s.loadLarp().History; len(h) != 2 || h[1].Content != "Hi." {
		t.Fatalf("history after failed reply: %+v", h)
	}
}

func TestParseAuto(t *testing.T) {
	srv := fakeserver.New(t)
	srv.Default = &fakeserver.Response{Content: "Scene."}
	s, _ := newSession(t, srv, false)
	s.ScenarioCommand("char: Mira")
	for in, want := range map[string]string{
		"long Kai admits it":   "[auto:long] Kai admits it",
		"Kai admits it":        "[auto:short] Kai admits it",
		"MED they argue":       "[auto:medium] they argue",
		"shortly after, rain.": "[auto:short] shortly after, rain.",
	} {
		if err := s.LarpAuto(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		h := s.loadLarp().History
		if got := h[len(h)-2].Content; got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	err := s.LarpAuto(context.Background(), "long")
	if err == nil || err.Error() != "usage: /auto [short|medium|long] WHAT HAPPENS NEXT\n  e.g. /auto long Kai finally admits he stole the map, and Mira takes it badly" {
		t.Errorf("a pace without a direction: %v", err)
	}
}

func TestLarpAuto(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "\"Sorry I'm late.\""},
		fakeserver.Response{Content: "The user wants Kai to confess. Let me write a slow scene.\n\nKai hesitates. \"I took it,\" he says. Mira goes still."},
		fakeserver.Response{Content: "\"Why?\" Mira asks."},
		fakeserver.Response{Content: "A longer take."},
	)
	s, ui := newSession(t, srv, true)
	ctx := context.Background()
	s.ScenarioCommand("me: Kai, a rookie pilot | char: Mira, smuggler captain | context: the docks")
	if err := s.Larp(ctx, "Kai runs up, out of breath."); err != nil {
		t.Fatal(err)
	}
	if err := s.LarpAuto(ctx, "long Kai admits he stole the map"); err != nil {
		t.Fatal(err)
	}
	msgs := fakeserver.Messages(srv.Last())
	if len(msgs) != 2 {
		t.Fatalf("auto turn should send one script message, sent %d messages", len(msgs))
	}
	if sys := msgs[0]["content"].(string); !strings.Contains(sys, "fiction writer continuing") || !strings.Contains(sys, "Never answer the note") {
		t.Fatalf("auto system prompt:\n%s", sys)
	}
	u := msgs[1]["content"].(string)
	for _, want := range []string{"Kai: Kai runs up, out of breath.", "\"Sorry I'm late.\"", "What happens next: Kai admits he stole the map", "slow and immersive", "Write both Kai and Mira", "Start directly with the story text"} {
		if !strings.Contains(u, want) {
			t.Fatalf("script lacks %q:\n%s", want, u)
		}
	}
	// The preamble paragraph was neither shown nor saved.
	h := s.loadLarp().History
	if got := h[len(h)-1].Content; got != "Kai hesitates. \"I took it,\" he says. Mira goes still." {
		t.Fatalf("saved reply %q", got)
	}
	if strings.Contains(ui.out.String(), "The user wants") {
		t.Fatalf("preamble was shown: %q", ui.out.String())
	}
	if h[len(h)-2].Content != "[auto:long] Kai admits he stole the map" {
		t.Fatalf("saved note %q", h[len(h)-2].Content)
	}
	// A normal line afterwards is a normal chat turn (never speak for Kai);
	// the auto turn's note is not sent as a chat message.
	if err := s.Larp(ctx, "\"Because I needed it.\""); err != nil {
		t.Fatal(err)
	}
	msgs = fakeserver.Messages(srv.Last())
	if sys := msgs[0]["content"].(string); !strings.Contains(sys, "never speak, act or decide for the user's character") {
		t.Fatal("normal turn after auto should use the normal prompt")
	}
	// /retry of an auto turn keeps the auto prompt and pace.
	s.LarpUndo()
	if err := s.LarpRetry(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if u := fakeserver.Messages(srv.Last())[1]["content"].(string); !strings.Contains(u, "slow and immersive") || strings.Contains(u, "What happens next: [auto") {
		t.Fatalf("retry of an auto turn: %s", u)
	}
	if h := s.loadLarp().History; len(h) != 4 || h[3].Content != "A longer take." {
		t.Fatalf("history: %+v", h)
	}
}

// preambleFilter is the larp mode's /auto filter: the generic
// paragraph filter with the mode's is_preamble template.
func preambleFilter(t *testing.T) *paragraphFilter {
	m := newModes(t).Get("larp")
	return &paragraphFilter{hold: 700, max: 3, drop: func(p string) bool {
		return truthy(m.Render("is_preamble", map[string]any{"p": p, "settings": m.Settings}))
	}}
}

func TestPreambleFilter(t *testing.T) {
	run := func(chunks ...string) (shown, kept string, dropped int) {
		f := preambleFilter(t)
		var b strings.Builder
		for _, c := range chunks {
			b.WriteString(f.Write(c))
		}
		b.WriteString(f.Flush())
		return b.String(), f.kept.String(), f.dropped
	}
	shown, kept, d := run("The user is asking about the char", "acter dynamic.\n\nLet me provide a thoughtful response.\n\n", "Rain drums on the roof. ", "\"Stay,\" she says.")
	if d != 2 || shown != "Rain drums on the roof. \"Stay,\" she says." || kept != shown {
		t.Fatalf("shown %q kept %q dropped %d", shown, kept, d)
	}
	// Story text is passed through untouched, including quotes first.
	for _, story := range []string{"\"The user manual is wet,\" Kai says.\n\nShe laughs.", "Kai waits.\n\nNothing happens.", "*She sighs.* Fine."} {
		if shown, _, d := run(story[:5], story[5:]); shown != story || d != 0 {
			t.Fatalf("%q -> %q (dropped %d)", story, shown, d)
		}
	}
	// A short reply that never ends its first paragraph is decided at Flush.
	if shown, _, _ := run("Short."); shown != "Short." {
		t.Fatalf("flush: %q", shown)
	}
	// At most three paragraphs are dropped.
	if shown, _, d := run("Okay.\n\nSure.\n\nAlright.\n\nNote: x\n\nRain."); d != 3 || shown != "Note: x\n\nRain." {
		t.Fatalf("max: %q %d", shown, d)
	}
}

// The mode file's is_preamble decides exactly like the Go code it replaced.
func TestIsPreambleGolden(t *testing.T) {
	m := newModes(t).Get("larp")
	cases := []string{"", "  ", "The user wants a scene.", "the user's character", "User wants more", "Let me think.", "let's write it",
		"I'll do it", "I will write", "I need to", "I should", "I'm going to", "Okay, so", "ok, fine", "OK.", "Alright then", "Sure!",
		"Here's the scene", "here is it", "We need to", "Now I write", "Now, I", "Thinking...", "<think>", "</think>",
		"This is a roleplay", "This scene is", "The scene should", "The direction says", "I have to", "My task", "To continue",
		"Continuing the scene", "Plan: x", "Note: y", "(note z)", "[Note] w", "---", "Scene: dock", "Continuation:",
		"\"The user,\" she says.", "“The user” he said", "She looks at the user.", "He said \"the user\"", "**The user wants**",
		"# Plan: x", "> okay", "Rain falls.", "Mira laughs.", "Ok", "Kai: hello", "Sure enough, it rained.", "Now it rains.", "I'llx"}
	for _, c := range cases {
		got := truthy(m.Render("is_preamble", map[string]any{"p": c, "settings": m.Settings}))
		if got != legacyIsPreamble(c) {
			t.Errorf("%q: %v, want %v", c, got, !got)
		}
	}
}

var legacyPreambleStarts = []string{
	"the user", "user wants", "user is", "user's", "let me", "let's write", "i'll ", "i will ", "i need to", "i should", "i'm going to",
	"okay", "ok,", "ok.", "alright", "sure", "here's", "here is", "we need", "now i", "now, i", "thinking", "<think", "</think",
	"this is a roleplay", "this scene", "the scene should", "the direction", "i have to", "my task", "to continue", "continuing the scene",
	"plan:", "note:", "(note", "[note",
}

func legacyIsPreamble(p string) bool {
	l := strings.ToLower(strings.TrimSpace(strings.TrimLeft(p, "*#> ")))
	if l == "" || strings.HasPrefix(l, "\"") || strings.HasPrefix(l, "“") {
		return false
	}
	for _, s := range legacyPreambleStarts {
		if strings.HasPrefix(l, s) {
			return true
		}
	}
	if strings.Contains(l, "the user") && !strings.ContainsAny(l, "\"“") {
		return true
	}
	return l == "---" || strings.HasPrefix(l, "scene:") || strings.HasPrefix(l, "continuation")
}

// Scenes saved before the mode was renamed (<id>-roleplay.json) still load.
func TestLarpReadsRoleplayScenes(t *testing.T) {
	srv := fakeserver.New(t, fakeserver.Response{Content: "Mira nods."})
	s, _ := newSession(t, srv, false)
	s.SessionID = "20261201-120000"
	dir := filepath.Join(s.Root, ".reppu", "sessions")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, s.SessionID+"-roleplay.json"),
		[]byte(`{"scenario":{"me":"Kai","char":"Mira","context":""},"history":[{"role":"user","content":"Hi."},{"role":"assistant","content":"Hello."}]}`), 0o600)
	if err := s.Larp(context.Background(), "Evening."); err != nil {
		t.Fatal(err)
	}
	if n := len(fakeserver.Messages(srv.Last())); n != 4 {
		t.Fatalf("sent %d messages, want system + old exchange + line", n)
	}
	st := s.loadLarp()
	if st.Scenario.Char != "Mira" || len(st.History) != 4 {
		t.Fatalf("state %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, s.SessionID+"-larp.json")); err != nil {
		t.Fatal("not saved under the new name")
	}
}

func TestLarpImagePrompt(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Content: "\"You're late,\" Mira says, tossing him a wrench."},
		fakeserver.Response{Content: "Here is the prompt:\n\nA medium shot of a woman in her thirties with a shaved head and a scarred leather coat, handing a wrench to a young pilot on a rain-soaked dock at night, realistic photo, cinematic lighting."},
	)
	s, _ := newSession(t, srv, true)
	ctx := context.Background()
	if err := s.do(ctx, "larp", "/image"); err == nil || !strings.Contains(err.Error(), "no scene yet") {
		t.Fatalf("/image before any scene: %v", err)
	}
	if err := s.ScenarioCommand("me: Kai, a rookie pilot | char: Mira, smuggler captain | context: the docks at night"); err != nil {
		t.Fatal(err)
	}
	if err := s.Larp(ctx, "Sorry, the tram broke down."); err != nil {
		t.Fatal(err)
	}
	if err := s.do(ctx, "larp", "/image focus on the wrench"); err != nil {
		t.Fatal(err)
	}
	req := srv.Last()
	msgs := fakeserver.Messages(req)
	if len(msgs) != 2 || !strings.Contains(msgs[0]["content"].(string), "text-to-image model") {
		t.Fatalf("messages: %v", msgs)
	}
	user := msgs[1]["content"].(string)
	for _, want := range []string{"- Mira: Mira, smuggler captain", "- Kai: Kai, a rookie pilot", "Kai: Sorry, the tram broke down.",
		"tossing him a wrench", "following this guidance: focus on the wrench", "Never use the characters' names"} {
		if !strings.Contains(user, want) {
			t.Fatalf("image request lacks %q:\n%s", want, user)
		}
	}
	if req["temperature"].(float64) != 0.7 {
		t.Fatalf("temperature %v", req["temperature"])
	}
	if out := s.LastOutput("larp"); !strings.HasPrefix(out, "A medium shot of a woman") {
		t.Fatalf("preamble not dropped or output missing: %q", out)
	}
	if st := s.loadLarp(); len(st.History) != 2 {
		t.Fatalf("/image changed the conversation: %+v", st.History)
	}
}
