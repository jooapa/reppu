package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes"
	"reppu/internal/modes/modestest"
	"reppu/internal/store"
)

func TestYAMLModesThroughApp(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla"},
		fakeserver.Response{Content: "Arr, hello."},
		fakeserver.Response{Content: "Hello."},
	)
	dir := filepath.Join(h.paths.ConfigDir, "modes")
	if _, err := os.Stat(filepath.Join(dir, "larp.reppu.yaml")); err != nil {
		t.Fatalf("built-in modes not installed: %v", err)
	}
	// A mode of your own: the chat file with another prompt and a command.
	pirate := strings.NewReplacer(
		"description: plain questions and answers", "description: talks like a pirate",
		"temperature: 0.7", "temperature: 1.3",
		"memory: true", "memory: false",
		"system: You are a helpful, concise assistant in a terminal. Answer plainly. Use short paragraphs and code blocks only when useful.", "system: Talk like a pirate.",
	).Replace(string(modestest.File(t, "chat.reppu.yaml"))) +
		"  - name: ctx\n    help: edit it\n    steps:\n      - edit_messages: {list: state.history}\n"
	os.WriteFile(filepath.Join(dir, "pirate.reppu.yaml"), []byte(pirate), 0o600)
	os.WriteFile(filepath.Join(dir, "broken.reppu.yaml"), []byte("description: x\n"), 0o600)
	// The next input notices the new files (no reload command).
	if err := h.run("/mode reload"); err == nil {
		t.Fatal("/mode reload accepted")
	}
	if !strings.Contains(h.output(), "input: is missing") || !strings.Contains(h.output(), "mode files changed") {
		t.Fatal("broken mode not reported")
	}
	if err := h.run("/mode pirate"); err != nil {
		t.Fatal(err)
	}
	if err := h.run("hello"); err != nil {
		t.Fatal(err)
	}
	req := h.srv.Last()
	msgs := fakeserver.Messages(req)
	if msgs[0]["content"] != "Talk like a pirate." || req["temperature"].(float64) != 1.3 {
		t.Fatalf("pirate request %v", req)
	}
	// Vanilla sends only the conversation, and its own history.
	h.run("/mode vanilla")
	if err := h.run("hello"); err != nil {
		t.Fatal(err)
	}
	if msgs := fakeserver.Messages(h.srv.Last()); len(msgs) != 1 || msgs[0]["role"] != "user" {
		t.Fatalf("vanilla sent %v", msgs)
	}
	// A mode command used elsewhere says where it works.
	if err := h.run("/scenario char: Mira"); err == nil || !strings.Contains(err.Error(), "larp mode") {
		t.Fatalf("/scenario in vanilla: %v", err)
	}
	if err := h.run("/mode nope"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	// The help lists the active mode's own commands.
	h.run("/mode pirate")
	h.run("/help")
	if out := h.output(); !strings.Contains(out, "In pirate mode: talks like a pirate") || !strings.Contains(out, "/ctx") {
		t.Fatal("help does not list the mode commands")
	}
	// A reload keeps this session's /effort unless the file changed it.
	h.run("/effort xhigh")
	os.WriteFile(filepath.Join(dir, "other.reppu.yaml"), []byte(pirate), 0o600)
	h.run("/help")
	if h.app.Content.Effort["pirate"] != "xhigh" || h.app.Content.Effort["other"] != "low" {
		t.Fatalf("efforts after reload: %v", h.app.Content.Effort)
	}
	// A mode file that disappears drops back to vanilla at the next input.
	os.Remove(filepath.Join(dir, "pirate.reppu.yaml"))
	h.run("/help")
	if h.app.Mode != "vanilla" {
		t.Fatalf("mode %s after its file was removed", h.app.Mode)
	}
}

// The code mode file sets the agent's prompt.
func TestCodeModeFileSetsPrompt(t *testing.T) {
	h := newHarness(t, hopt{tools: true, mode: "code"})
	if !strings.Contains(h.app.Agent.Eng.Core, "You are reppu, a careful coding agent") || !strings.Contains(h.app.Agent.Eng.Core, "Project root: "+h.root) {
		t.Fatalf("core prompt: %q", h.app.Agent.Eng.Core)
	}
	if h.app.Agent.Temperature != 0.3 {
		t.Fatalf("temperature %v", h.app.Agent.Temperature)
	}
	if h.app.Agent.Eng.Core != CorePrompt(h.app.Modes.Get("code"), h.root) {
		t.Fatal("CorePrompt differs from the mode file")
	}
}

// legacyCorePrompt is the code prompt before it moved to code.reppu.yaml.
func legacyCorePrompt(root string) string {
	return `You are reppu, a careful coding agent running on the user's machine. You work inside one project directory and act only through your tools.

Project root: ` + root + `

How to work:
- Read before you edit. Use edit for small changes (old must match the file exactly once); use write for new files or full rewrites.
- Paths are relative to the project root. Never touch files outside it.
- Use bash for builds, tests and running programs. Commands run non-interactively with a timeout; avoid commands that wait for input. Network access is blocked.
- After changing code, build or test it when that is possible, and fix what fails.
- Do only what the latest user message asks. Do not repeat earlier answers or files.
- Old tool results may be shortened to one-line stubs; read the file again if you need it.
- Keep answers short: say what you did and the result. No long explanations unless asked.
- When the task is done, reply with a brief summary and no tool calls.`
}

func TestCorePromptGolden(t *testing.T) {
	code := modestest.Set(t).Get("code")
	for _, root := range []string{"/home/u/p", "/x y"} {
		if CorePrompt(code, root) != legacyCorePrompt(root) {
			t.Fatalf("code prompt differs:\n%q\n%q", CorePrompt(code, root), legacyCorePrompt(root))
		}
	}
}

func TestNewAndResumeSessions(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla"},
		fakeserver.Response{Content: "Hi there."},
		fakeserver.Response{Content: "Mira looks up."},
	)
	if err := h.run("hello vanilla"); err != nil {
		t.Fatal(err)
	}
	h.run("/mode larp")
	h.run("/scenario char: Mira | me: Kai")
	if err := h.run("Evening, captain."); err != nil {
		t.Fatal(err)
	}
	first := h.app.Sess.ID
	if _, err := os.Stat(filepath.Join(h.root, ".reppu", "sessions", first+"-larp.json")); err != nil {
		t.Fatalf("larp state not next to the transcript: %v", err)
	}

	// /new: blank, in the same mode.
	h.run("/new")
	if h.app.Sess.ID == first || h.app.Mode != "larp" {
		t.Fatalf("after /new: session %s mode %s", h.app.Sess.ID, h.app.Mode)
	}
	if err := h.run("/show"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.output(), "no conversation yet") {
		t.Fatal("the new session has the old scene")
	}
	h.run("/mode vanilla")
	if n := len(chatHistory(h.app)); n != 0 {
		t.Fatalf("the new session has %d vanilla messages", n)
	}

	// /resume lists only sessions where something was done: the new one
	// is still empty.
	empty := h.app.Sess.ID
	h.run("/resume")
	out := h.output()
	if !strings.Contains(out, " 1  ") || strings.Contains(out, " 2  ") || !strings.Contains(out, "hello vanilla") || !strings.Contains(out, "2 msgs") {
		t.Fatalf("resume list:\n%s", out)
	}
	if err := h.run("/resume 9"); err == nil {
		t.Fatal("bad number accepted")
	}
	if err := h.run("/resume 1"); err != nil {
		t.Fatal(err)
	}
	// Leaving the empty session deletes it.
	if _, err := os.Stat(filepath.Join(h.root, ".reppu", "sessions", empty+".jsonl")); err == nil {
		t.Fatal("the empty session was kept")
	}
	if h.app.Sess.ID != first || h.app.Mode != "larp" {
		t.Fatalf("resumed session %s mode %s", h.app.Sess.ID, h.app.Mode)
	}
	h.run("/show")
	if !strings.Contains(h.output(), "Mira looks up.") {
		t.Fatal("the scene did not come back")
	}
	h.run("/mode vanilla")
	if hist := chatHistory(h.app); len(hist) != 2 || hist[1].Content != "Hi there." {
		t.Fatalf("vanilla history %v", hist)
	}
	// Completion offers the sessions by number.
	if cs := h.app.Complete("/resume "); len(cs) != 1 || !strings.Contains(cs[0].Desc, "msgs") {
		t.Fatalf("/resume completion %+v", cs)
	}
}

func TestSessionTitle(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla", titles: true},
		fakeserver.Response{Content: "Snapshots keep old versions."},
		fakeserver.Response{Content: "\"Btrfs Snapshot Basics.\""},
		fakeserver.Response{Content: "Yes."},
	)
	if err := h.run("how do btrfs snapshots work"); err != nil {
		t.Fatal(err)
	}
	if h.app.title != "Btrfs Snapshot Basics" {
		t.Fatalf("title %q", h.app.title)
	}
	// The title request repeats the conversation, then asks: same prefix.
	m := fakeserver.Messages(h.srv.Last())
	if len(m) != 3 || m[0]["content"] != "how do btrfs snapshots work" || m[1]["content"] != "Snapshots keep old versions." || m[2]["content"] != titleAsk {
		t.Fatalf("title request %v", m)
	}
	if r := h.srv.Last(); r["max_tokens"].(float64) != 32 || r["reasoning_effort"] != "off" {
		t.Fatalf("title request settings %v", r)
	}
	// Only once per session.
	h.run("really?")
	if h.app.title != "Btrfs Snapshot Basics" || len(fakeserver.Messages(h.srv.Last())) != 3 {
		t.Fatal("asked for a title again")
	}
	if !strings.Contains(h.app.StatusLine(), "Btrfs Snapshot Basics") {
		t.Fatal("status line lacks the title")
	}
	// /session title renames; /resume shows titles and brings them back.
	h.run("/session title Snapshots chat")
	first := h.app.Sess.ID
	h.run("/new")
	if h.app.title != "" {
		t.Fatal("/new kept the title")
	}
	h.run("/resume")
	if !strings.Contains(h.output(), "Snapshots chat") {
		t.Fatalf("list lacks the title:\n%s", h.output())
	}
	h.run("/resume 1") // the new session is empty, so it is not listed
	if h.app.Sess.ID != first || h.app.title != "Snapshots chat" {
		t.Fatalf("resumed %s title %q", h.app.Sess.ID, h.app.title)
	}
}

func TestCleanTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Title: **Mira at the Docks**.\nextra": "Mira at the Docks",
		"  “A Storm Hits”  ":                   "A Storm Hits",
		"":                                     "",
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestStatsForgetEffortDelete(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla", stdin: "y\n"},
		fakeserver.Response{Content: "One."},
		fakeserver.Response{Content: "Two."},
	)
	// /stats counts content-mode requests.
	h.run("first")
	h.run("/session")
	if !strings.Contains(h.output(), "requests 1") {
		t.Fatalf("stats:\n%s", h.output())
	}
	// Old commands are simply unknown.
	for _, old := range []string{"/forget 1", "/char list", "/stats", "/title x", "/think show", "/use story"} {
		if err := h.run(old); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("%s: %v", old, err)
		}
	}
	// /effort is saved with the session and comes back on /resume.
	h.run("/effort high")
	h.run("/mode code")
	h.run("/effort xhigh")
	first := h.app.Sess.ID
	h.run("/new")
	if h.app.Content.Effort["vanilla"] != "low" || h.app.Content.Effort["code"] != "high" || h.app.Agent.Effort != "high" {
		t.Fatalf("/new kept efforts: vanilla %q code %q", h.app.Content.Effort["vanilla"], h.app.Agent.Effort)
	}
	h.run("/mode vanilla")
	h.run("second") // something done: the new session counts
	h.run("/resume 2")
	if h.app.Sess.ID != first || h.app.Content.Effort["vanilla"] != "high" || h.app.Agent.Effort != "xhigh" || h.app.Agent.EffortAuto {
		t.Fatalf("resumed efforts: vanilla %q code %q auto %v", h.app.Content.Effort["vanilla"], h.app.Agent.Effort, h.app.Agent.EffortAuto)
	}
	// /session del: not the current session; another one after a yes.
	other, cur, oth := "", 0, 0
	for i, s := range h.app.listSessions(20) {
		if s.ID == first {
			cur = i + 1
		} else {
			other, oth = s.ID, i+1
		}
	}
	if err := h.run(fmt.Sprintf("/session del %d", cur)); err == nil {
		t.Fatal("deleted the current session")
	}
	os.WriteFile(filepath.Join(h.root, ".reppu", "sessions", other+"-larp.json"), []byte("{}"), 0o600)
	if err := h.run(fmt.Sprintf("/session del %d", oth)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{other + ".jsonl", other + "-larp.json"} {
		if _, err := os.Stat(filepath.Join(h.root, ".reppu", "sessions", f)); err == nil {
			t.Fatalf("%s still there", f)
		}
	}
	if n := len(h.app.listSessions(20)); n != 1 {
		t.Fatalf("%d sessions left", n)
	}
}

func TestSharedVerbs(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla"},
		fakeserver.Response{Content: "Paris."},
		fakeserver.Response{Content: "Paris, France."},
		fakeserver.Response{Content: "The ship left."},
		fakeserver.Response{Content: "The ship left at dawn."},
		fakeserver.Response{Content: "At dawn the ship left the harbour."},
	)
	// Vanilla's menu: the built-ins plus its own three verbs, nothing else.
	var names []string
	for _, c := range h.app.Complete("/") {
		names = append(names, c.Text)
	}
	want := "/help /mode /new /resume /session /memory /remember /effort /config /backend /model /log /quit /context /system /undo /retry"
	if strings.Join(names, " ") != want {
		t.Fatalf("vanilla menu:\n%s\nwant\n%s", strings.Join(names, " "), want)
	}
	// /retry in chat: the reply is replaced, the hint is sent once.
	h.run("capital of France?")
	if err := h.run("/retry be specific"); err != nil {
		t.Fatal(err)
	}
	m := fakeserver.Messages(h.srv.Last())
	if last := m[len(m)-1]["content"]; last != "capital of France?\n\n(be specific)" {
		t.Fatalf("retry sent %q", last)
	}
	if hist := chatHistory(h.app); len(hist) != 2 || hist[0].Content != "capital of France?" || hist[1].Content != "Paris, France." {
		t.Fatalf("history after retry %v", hist)
	}
	if err := h.run("/undo"); err != nil || len(chatHistory(h.app)) != 0 {
		t.Fatalf("/undo: %v %v", err, chatHistory(h.app))
	}
	// Story: /retry redoes the last passage, /rewrite the whole story.
	h.run("/mode story")
	h.run("the ship leaves")
	if err := h.run("/retry add a time"); err != nil {
		t.Fatal(err)
	}
	if err := h.run("/rewrite smoother"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(h.root, "story.md"))
	if string(data) != "At dawn the ship left the harbour.\n" {
		t.Fatalf("story %q", data)
	}
	if err := h.run("/undo"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(h.root, "story.md"))
	if string(data) != "The ship left at dawn.\n" {
		t.Fatalf("after undo %q", data)
	}
	// Code tools are not offered outside code modes.
	if err := h.run("/diff"); err == nil || !strings.Contains(err.Error(), "code mode") {
		t.Fatalf("/diff in story: %v", err)
	}
}

// chatHistory is the active mode's saved conversation (state.history).
func chatHistory(app *App) []llm.Message { return app.Content.History(app.mode()) }

// The file /mode edit NAME starts from is a working mode.
func TestNewModeTemplateParses(t *testing.T) {
	if _, err := modes.Parse("mine", []byte(newModeTemplate)); err != nil {
		t.Fatal(err)
	}
	// /mode edit NEW accepts the name and gets as far as the editor (which
	// needs a terminal); the unfinished new file is not left behind.
	h := newHarness(t, hopt{mode: "vanilla"})
	err := h.run("/mode edit pirate")
	if err == nil || !strings.Contains(err.Error(), "editor") {
		t.Fatalf("/mode edit pirate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.app.Modes.Dir, "pirate"+modes.Suffix)); err == nil {
		t.Fatal("the unedited new mode file was kept")
	}
	if err := h.run("/mode edit Bad!"); err == nil || strings.Contains(err.Error(), "editor") {
		t.Fatalf("bad name: %v", err)
	}
}

// A session counts once something was done in it; a session with only a
// /scenario (saved state, no message) counts too.
func TestEmptySessionsDoNotCount(t *testing.T) {
	h := newHarness(t, hopt{mode: "larp"})
	first := h.app.Sess.ID
	h.run("/effort high")
	h.run("/new")
	dir := filepath.Join(h.root, ".reppu", "sessions")
	if _, err := os.Stat(filepath.Join(dir, first+".jsonl")); err == nil {
		t.Fatal("an empty session was kept")
	}
	h.run("/scenario char: Mira")
	scene := h.app.Sess.ID
	h.run("/new")
	if _, err := os.Stat(filepath.Join(dir, scene+".jsonl")); err != nil {
		t.Fatal("a session with a scenario was deleted")
	}
	h.app.Close()
	if list := store.ListSessions(h.root); len(list) != 1 || list[0].ID != scene {
		t.Fatalf("sessions on disk %v", list)
	}
}

// --resume skips sessions in which nothing was done.
func TestResumeFlagSkipsEmptySessions(t *testing.T) {
	h := newHarness(t, hopt{mode: "vanilla"}, fakeserver.Response{Content: "Hi."})
	h.run("hello")
	done := h.app.Sess.ID
	h.app.Close()
	// An empty transcript from an older version, newer than the real one.
	dir := filepath.Join(h.root, ".reppu", "sessions")
	os.WriteFile(filepath.Join(dir, "29990101-000000.jsonl"), []byte(`{"type":"start","data":{"mode":"chat"}}`+"\n"), 0o600)
	h2 := newHarness(t, hopt{mode: "vanilla", root: h.root, resume: true})
	if h2.app.Sess.ID != done {
		t.Fatalf("--resume opened %s, want %s", h2.app.Sess.ID, done)
	}
}
