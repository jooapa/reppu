package agent

import (
	"context"
	"os"
	"path/filepath"
	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes/modestest"
	"strings"
	"testing"
)

func texts(app *App, line string) []string {
	var out []string
	for _, c := range app.Complete(line) {
		out = append(out, c.Text)
	}
	return out
}

func TestCompleteListsModeSpecificCommands(t *testing.T) {
	app := &App{Mode: "code", Modes: modestest.Set(t)}
	all := strings.Join(texts(app, "/"), " ")
	for _, want := range []string{"/help", "/mode", "/effort", "/quit"} {
		if !strings.Contains(all, want) {
			t.Errorf("code mode missing %s: %s", want, all)
		}
	}
	if strings.Contains(all, "/scenario") || strings.Contains(all, "/auto") {
		t.Errorf("larp commands shown in code mode: %s", all)
	}
	app.Mode = "larp"
	all = strings.Join(texts(app, "/"), " ")
	for _, want := range []string{"/scenario", "/auto", "/restart", "/retry"} {
		if !strings.Contains(all, want) {
			t.Errorf("larp mode missing %s", want)
		}
	}
	if strings.Contains(all, "/diff") {
		t.Errorf("code commands shown in larp mode: %s", all)
	}
	if n := strings.Count(all, "/show "); n > 1 {
		t.Errorf("/show listed %d times", n)
	}
}

func TestCompleteArguments(t *testing.T) {
	app := &App{Mode: "code", Modes: modestest.Set(t)}
	if got := strings.Join(texts(app, "/mode s"), ","); got != "/mode story" {
		t.Fatalf("/mode s -> %q", got)
	}
	if got := strings.Join(texts(app, "/effort "), ","); got != "/effort off,/effort low,/effort high,/effort xhigh,/effort auto" {
		t.Fatalf("/effort -> %q", got)
	}
	if got := texts(app, "/remember something"); got != nil {
		t.Fatalf("free-text args should not complete: %v", got)
	}
	// /auto offers the larp mode's paces and wants a direction after them.
	app.Mode = "larp"
	cs := app.Complete("/auto ")
	if len(cs) != 3 || cs[0].Text != "/auto short" || cs[0].Final || cs[2].Desc != "slow, many paragraphs, pauses and filler" {
		t.Fatalf("/auto -> %+v", cs)
	}
	app.Mode = "code"
	for _, c := range app.Complete("/char ") {
		if (c.Text == "/char list") != c.Final {
			t.Fatalf("%s final=%v", c.Text, c.Final)
		}
	}
}

func TestCompleteFiles(t *testing.T) {
	h := newHarness(t, hopt{tools: true})
	root := h.app.Env.Paths.Root
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o600)
	os.WriteFile(filepath.Join(root, "make.sh"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(root, "maps"), 0o700)
	os.WriteFile(filepath.Join(root, "maps", "level1.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(root, ".hidden"), []byte("x"), 0o600)

	got := texts(h.app, "fix @ma")
	if strings.Join(got, ",") != "fix @maps/,fix @main.go,fix @make.sh" {
		t.Fatalf("@ma -> %v", got)
	}
	for _, c := range h.app.Complete("fix @ma") {
		if c.Text == "fix @maps/" && !c.NoSpace {
			t.Fatal("directory completion should not add a space")
		}
	}
	if got := texts(h.app, "fix @maps/l"); strings.Join(got, ",") != "fix @maps/level1.json" {
		t.Fatalf("@maps/l -> %v", got)
	}
	if got := texts(h.app, "@"); strings.Contains(strings.Join(got, ","), ".hidden") {
		t.Fatalf("hidden file listed without a dot prefix: %v", got)
	}
	if got := texts(h.app, "@../"); got != nil {
		t.Fatalf("outside the project must not complete: %v", got)
	}
}

func TestMentionAttachesFileToRequest(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: "ok"})
	os.WriteFile(filepath.Join(h.app.Env.Paths.Root, "notes.txt"), []byte("the secret word is pineapple\n"), 0o600)
	if err := h.app.task(context.Background(), "what does @notes.txt say?"); err != nil {
		t.Fatal(err)
	}
	user := fakeserver.LastUserContent(h.srv.Last())
	if !strings.Contains(user, "### notes.txt (1 lines)") || !strings.Contains(user, "pineapple") || !strings.Contains(user, "what does @notes.txt say?") {
		t.Fatalf("attachment not in request:\n%s", user)
	}
}

func TestResumeRestoresChatAndMode(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: "Paris."})
	if err := h.run("/mode chat"); err != nil {
		t.Fatal(err)
	}
	if err := h.run("capital of France?"); err != nil {
		t.Fatal(err)
	}
	h.app.Close()

	h2 := newHarness(t, hopt{tools: true, resume: true, root: h.root}, fakeserver.Response{Content: "About 2 million."})
	if h2.app.Mode != "chat" {
		t.Fatalf("mode not resumed: %q", h2.app.Mode)
	}
	hist := chatHistory(h2.app)
	if len(hist) != 2 || hist[0].Content != "capital of France?" || hist[1].Content != "Paris." {
		t.Fatalf("chat not resumed: %+v", hist)
	}
	if err := h2.run("and its population?"); err != nil {
		t.Fatal(err)
	}
	ms := fakeserver.Messages(h2.srv.Last())
	if len(ms) != 4 || ms[1]["content"] != "capital of France?" || ms[2]["content"] != "Paris." {
		t.Fatalf("resumed chat not sent to the model: %v", ms)
	}
	if !strings.Contains(h2.output(), "resumed session") || !strings.Contains(h2.output(), "chat 2 messages") {
		t.Fatalf("no resume note:\n%s", h2.output())
	}

	// --mode overrides the resumed mode.
	h3 := newHarness(t, hopt{tools: true, resume: true, root: h.root, mode: "story"})
	if h3.app.Mode != "story" {
		t.Fatalf("--mode should win over the resumed mode: %q", h3.app.Mode)
	}
}
