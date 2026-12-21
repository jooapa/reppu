package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reppu/internal/config"
	"reppu/internal/ctx"
	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes/modestest"
	"reppu/internal/safety"
	"reppu/internal/store"
	"reppu/internal/tools"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__sandbox" {
		os.Exit(safety.SandboxMain(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "__keeper" {
		os.Exit(KeeperMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

type harness struct {
	t      *testing.T
	srv    *fakeserver.Server
	app    *App
	root   string
	out    *os.File
	stdin  *os.File
	paths  config.Paths
	cfg    *config.Config
	tools  bool
	schema bool
}

func (h *harness) output() string {
	data, _ := os.ReadFile(h.out.Name())
	return string(data)
}

type hopt struct {
	titles         bool // name sessions (an extra request)
	tools          bool
	nonInteractive bool
	stdin          string
	budget         int
	mode           string
	resume         bool
	root           string
	maxSteps       int
	effortAuto     bool
}

func newHarness(t *testing.T, o hopt, script ...fakeserver.Response) *harness {
	t.Helper()
	srv := fakeserver.New(t, script...)
	srv.Strict = true // reject unpaired tool calls/results like strict servers
	root := o.root
	if root == "" {
		root = t.TempDir()
	}
	base := t.TempDir()
	paths := config.Paths{ConfigDir: filepath.Join(base, "config"), StateDir: filepath.Join(base, "state"), CacheDir: filepath.Join(base, "cache")}
	modestest.Install(t, filepath.Join(paths.ConfigDir, "modes"))
	cfg := config.Default()
	cfg.DefaultMode = "code"  // these tests drive the code agent
	cfg.SessionTitles = false // scripted replies are not for titles
	tl := config.CapFalse
	if o.tools {
		tl = config.CapTrue
	}
	cfg.Backends = map[string]config.Backend{"fake": {URL: srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: tl, StartHint: "start-fake"}}
	cfg.DefaultBackend = "fake"
	cfg.SessionTitles = o.titles
	if o.budget > 0 {
		cfg.BudgetTokens = o.budget
	}
	if o.maxSteps > 0 {
		cfg.MaxSteps = o.maxSteps
	}
	out, _ := os.CreateTemp(base, "out")
	in, _ := os.CreateTemp(base, "in")
	in.WriteString(o.stdin)
	in.Seek(0, 0)
	self, _ := os.Executable()
	app, err := NewApp(Options{Root: root, Cfg: cfg, Paths: paths, NonInteractive: o.nonInteractive, Mode: o.mode, Resume: o.resume,
		Stdin: in, Stdout: out, Stderr: out, SandboxSelf: self, Answers: in})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	if !o.effortAuto { // a fixed effort, so requests do not depend on the wording
		app.Modes.Get("code").Effort = "high"
		app.resetEfforts()
		app.applyMode()
	}
	if err := app.Connect(context.Background(), "fake"); err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, srv: srv, app: app, root: app.Root, out: out, stdin: in, paths: paths, cfg: cfg, tools: o.tools}
}

func call(name string, args map[string]any) fakeserver.Call {
	b, _ := json.Marshal(args)
	return fakeserver.Call{Name: name, Args: string(b)}
}

func (h *harness) run(line string) error {
	_, err := h.app.RunInput(context.Background(), line)
	return err
}

func toolMessages(req map[string]any) []string {
	var out []string
	for _, m := range fakeserver.Messages(req) {
		if m["role"] == "tool" {
			out = append(out, m["content"].(string))
		}
	}
	return out
}

func goAvailable() bool {
	_, err := exec.LookPath("go")
	return err == nil
}

func TestEndToEndCreateBuildRun(t *testing.T) {
	if !goAvailable() {
		t.Skip("go not installed")
	}
	h := newHarness(t, hopt{tools: true, stdin: "y\n"},
		fakeserver.Response{Reasoning: "I'll write the program.", Calls: []fakeserver.Call{
			call("write", map[string]any{"path": "go.mod", "content": "module hello\n\ngo 1.22\n"}),
			call("write", map[string]any{"path": "hello.go", "content": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hello from reppu\") }\n"}),
		}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "go build -o hello . && ./hello"})}},
		fakeserver.Response{Content: "Done: hello.go builds and prints a greeting."},
	)
	if err := h.run("create a hello world program in Go, build it and run it"); err != nil {
		t.Fatal(err)
	}
	reqs := h.srv.Requests
	if len(reqs) != 3 {
		t.Fatalf("requests: %d", len(reqs))
	}
	tm := toolMessages(reqs[2])
	if len(tm) != 3 || !strings.HasPrefix(tm[0], "wrote go.mod") || !strings.Contains(tm[2], "hello from reppu") || !strings.HasPrefix(tm[2], "exit=0") {
		t.Fatalf("tool results: %q", tm)
	}
	out := h.output()
	for _, want := range []string{"· write hello.go", "run go build -o hello . && ./hello → ok", "Done: hello.go builds", "tok/s"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	// Request shape.
	r0 := reqs[0]
	if r0["stream"] != true || r0["model"] != "fake-model" || r0["stream_options"].(map[string]any)["include_usage"] != true || r0["max_tokens"].(float64) != 16384 {
		t.Fatalf("request fields: %v", r0)
	}
	if _, ok := r0["tools"]; !ok {
		t.Fatal("tools not sent")
	}
	// No thinking text is sent back.
	for _, m := range fakeserver.Messages(reqs[1]) {
		if _, ok := m["reasoning_content"]; ok || strings.Contains(fmt.Sprint(m["content"]), "I'll write the program.") {
			t.Fatal("reasoning sent back to the model")
		}
	}
	// Transcript has full records.
	recs, _ := store.ReadSession(h.root, h.app.Sess.ID)
	types := map[string]int{}
	for _, r := range recs {
		types[r.Type]++
	}
	if types["tool"] != 3 || types["request"] != 3 || types["response"] != 3 || types["context"] != 1 {
		t.Fatalf("transcript types: %v", types)
	}
	// Undo/diff.
	h.run("/diff")
	if !strings.Contains(h.output(), "+++ b/hello.go") {
		t.Fatal("/diff")
	}
	h.run("/undo")
	if _, err := os.Stat(filepath.Join(h.root, "hello.go")); !os.IsNotExist(err) {
		t.Fatal("/undo did not remove hello.go")
	}
	if !strings.Contains(h.app.Agent.pendingNotes[0], "undid") {
		t.Fatal("undo note missing")
	}
}

func TestPrefixStabilityAndCache(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{call("read", map[string]any{"path": "a.txt"})}},
		fakeserver.Response{Content: "It says hi."},
		fakeserver.Response{Content: "Second answer."},
	)
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("hi\n"), 0o644)
	h.run("what is in a.txt?")
	h.run("thanks")
	bodies := h.srv.RawBodies
	for i := 1; i < len(bodies); i++ {
		var prev, cur struct {
			Messages []json.RawMessage `json:"messages"`
		}
		json.Unmarshal(bodies[i-1], &prev)
		json.Unmarshal(bodies[i], &cur)
		for j := range prev.Messages {
			if !bytes.Equal(prev.Messages[j], cur.Messages[j]) {
				t.Fatalf("request %d message %d changed:\n%s\n%s", i, j, prev.Messages[j], cur.Messages[j])
			}
		}
	}
	// The fake server reports cached tokens from the common prefix.
	if h.app.Agent.CacheRatio() < 0.8 {
		t.Fatalf("cache ratio %.2f", h.app.Agent.CacheRatio())
	}
	if !strings.Contains(h.app.StatusLine(), "cache ") {
		t.Fatal("status line lacks cache ratio")
	}
}

func TestApprovalFlows(t *testing.T) {
	h := newHarness(t, hopt{tools: true, stdin: "n\nnot now\na\n"},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "touch x.txt"})}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "touch y.txt"})}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "touch z.txt"})}},
		fakeserver.Response{Content: "ok"},
	)
	h.run("touch files")
	reqs := h.srv.Requests
	if tm := toolMessages(reqs[1]); tm[0] != "user denied: not now" {
		t.Fatalf("deny: %q", tm)
	}
	if tm := toolMessages(reqs[2]); !strings.HasPrefix(tm[1], "exit=0") {
		t.Fatalf("always: %q", tm)
	}
	// The always answer was saved; the third touch ran without asking.
	rules := store.LoadProjectRules(h.paths.ConfigDir, h.root)
	if len(rules.Allow) != 1 || rules.Allow[0] != "touch" {
		t.Fatalf("rules: %+v", rules)
	}
	if tm := toolMessages(reqs[3]); !strings.HasPrefix(tm[2], "exit=0") {
		t.Fatalf("allowlisted: %q", tm)
	}
	for _, f := range []string{"y.txt", "z.txt"} {
		if _, err := os.Stat(filepath.Join(h.root, f)); err != nil {
			t.Errorf("%s missing", f)
		}
	}
	if _, err := os.Stat(filepath.Join(h.root, "x.txt")); err == nil {
		t.Error("denied command ran")
	}
	// /deny makes a pattern refuse without asking.
	h.run("/deny touch")
	h.srv.Push(fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "touch w.txt"})}}, fakeserver.Response{Content: "ok"})
	h.run("again")
	if tm := toolMessages(h.srv.Last()); !strings.Contains(tm[len(tm)-1], "denied by rule") {
		t.Fatalf("deny rule: %q", tm)
	}
}

func TestNonInteractiveDenies(t *testing.T) {
	h := newHarness(t, hopt{tools: true, nonInteractive: true},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "rm -rf src"}), call("bash", map[string]any{"command": "ls"})}},
		fakeserver.Response{Content: "ok"},
	)
	os.MkdirAll(filepath.Join(h.root, "src"), 0o755)
	if code := h.app.RunOnce(context.Background(), "clean up"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	tm := toolMessages(h.srv.Last())
	if !strings.Contains(tm[0], "denied") || !strings.HasPrefix(tm[1], "exit=0") {
		t.Fatalf("results: %q", tm)
	}
	if _, err := os.Stat(filepath.Join(h.root, "src")); err != nil {
		t.Fatal("rm ran in -p mode")
	}
}

func TestPathPolicyThroughAgent(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{
			call("read", map[string]any{"path": "../../etc/passwd"}),
			call("write", map[string]any{"path": "/tmp/reppu-evil.txt", "content": "x"}),
			call("edit", map[string]any{"path": "nope.go", "old": "a", "new": "b"}),
		}},
		fakeserver.Response{Content: "sorry"},
	)
	h.run("misbehave")
	tm := toolMessages(h.srv.Last())
	if !strings.Contains(tm[0], "path outside project") || !strings.Contains(tm[1], "path outside project") || !strings.Contains(tm[2], "not found") {
		t.Fatalf("results: %q", tm)
	}
	if _, err := os.Stat("/tmp/reppu-evil.txt"); err == nil {
		os.Remove("/tmp/reppu-evil.txt")
		t.Fatal("wrote outside")
	}
}

func TestLoopDetectionInAgent(t *testing.T) {
	read := call("read", map[string]any{"path": "a.txt"})
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{read}},
		fakeserver.Response{Calls: []fakeserver.Call{read}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "ls"})}},
		fakeserver.Response{Calls: []fakeserver.Call{read}},
		fakeserver.Response{Content: "never reached"},
	)
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("hi\n"), 0o644)
	err := h.run("read it")
	if err == nil || !strings.Contains(err.Error(), "repeated tool call") {
		t.Fatalf("err = %v", err)
	}
	tm := toolMessages(h.srv.Requests[2])
	if tm[1] != RepeatNote {
		t.Fatalf("repeat note: %q", tm)
	}
	if h.srv.Remaining() != 1 {
		t.Fatal("turn did not stop at the third identical call")
	}
	// A build after an edit is not a repeat.
	var d LoopDetector
	d.ResetTurn()
	if d.Check("bash", `{"command":"go build"}`, 0) != RunCall || d.Check("bash", `{"command": "go build"}`, 1) != RunCall || d.Check("bash", `{"command":"go build"}`, 2) != RunCall {
		t.Fatal("build-fix-build flagged")
	}
	if d.Check("bash", `{"command":"go build"}`, 2) != SkipCall {
		t.Fatal("immediate repeat not skipped")
	}
}

func longText(seed string, words int) string {
	var sb strings.Builder
	for i := 0; i < words; i++ {
		fmt.Fprintf(&sb, "%s%d ", seed, i%97+i/97)
	}
	return sb.String()
}

func TestEchoDetection(t *testing.T) {
	story := longText("w", 260)
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Content: story},
		fakeserver.Response{Content: story}, // echo -> retry with note
		fakeserver.Response{Content: "Here is the game plan instead."},
	)
	h.run("write a story")
	if err := h.run("now build a game"); err != nil {
		t.Fatal(err)
	}
	reqs := h.srv.Requests
	if len(reqs) != 3 || fakeserver.LastContent(reqs[2]) != EchoNote {
		t.Fatalf("echo retry: %d requests, last %q", len(reqs), fakeserver.LastContent(reqs[2]))
	}
	// The note is transient: the next turn does not contain it.
	h.srv.Push(fakeserver.Response{Content: "fine"})
	h.run("ok")
	for _, m := range fakeserver.Messages(h.srv.Last()) {
		if m["content"] == EchoNote {
			t.Fatal("echo note persisted")
		}
	}
	// Twice in a row: stop and report.
	h.srv.Push(fakeserver.Response{Content: story}, fakeserver.Response{Content: story})
	if err := h.run("again a game"); err == nil || !strings.Contains(err.Error(), "repeated") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunawayRepetition(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Content: "Start. " + strings.Repeat("The loop goes on and on and on forever, again. ", 30)},
	)
	if err := h.run("talk"); err == nil || !strings.Contains(err.Error(), "repetition") {
		t.Fatalf("err = %v", err)
	}
	if !Runaway(strings.Repeat("abcdefghij0123456789klmnopqrstuvwxyz!@#$%^&*()ABCD", 4)) {
		t.Fatal("runaway not detected")
	}
	if Runaway(strings.Repeat("=", 400)) || Runaway(longText("x", 100)) {
		t.Fatal("false positive")
	}
}

func TestOutputBudgetGuard(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Reasoning: strings.Repeat("hmm ", 50), Finish: "length"},
		fakeserver.Response{Content: "Answer after lowering effort."},
	)
	h.app.Agent.Effort = "xhigh"
	if err := h.run("hard question"); err != nil {
		t.Fatal(err)
	}
	if h.srv.Requests[0]["reasoning_effort"] != "xhigh" || h.srv.Requests[1]["reasoning_effort"] != "high" {
		t.Fatalf("efforts: %v %v", h.srv.Requests[0]["reasoning_effort"], h.srv.Requests[1]["reasoning_effort"])
	}
	if !strings.Contains(h.output(), "retrying with effort high") {
		t.Fatal("user not told")
	}
	// Cut-off answer: reported, no retry.
	h.srv.Push(fakeserver.Response{Content: "partial answ", Finish: "length"})
	if err := h.run("more"); err == nil || !strings.Contains(h.output(), "cut off") {
		t.Fatalf("cut-off: %v", err)
	}
	// Thinking over 60% of the budget warns.
	h.app.Agent.MaxOutput = 10
	h.srv.Push(fakeserver.Response{Reasoning: strings.Repeat("abcdefg", 10), Content: "ok"})
	h.run("think")
	if !strings.Contains(h.output(), "over 60%") {
		t.Fatal("no 60% warning")
	}
}

func TestTextModeFallback(t *testing.T) {
	if !goAvailable() {
		t.Skip("go not installed")
	}
	h := newHarness(t, hopt{tools: false},
		fakeserver.Response{Content: "Creating files.\n<<write path=\"go.mod\">>\nmodule hello\n\ngo 1.22\n<<end>>\n<<write path=\"hello.go\">>\npackage main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"text mode hello\") }\n<<end>>\n<<bash>>\ngo build -o hello . && ./hello\n<<end>>"},
		fakeserver.Response{Content: "<<edit path=\"hello.go\">>\n<<old>>\ntext mode hello\n<<new>>\nedited hello\n<<end>>\n<<read path=\"hello.go\">>"},
		fakeserver.Response{Content: "Done."},
	)
	h.app.Env.Policy.Allow = append(h.app.Env.Policy.Allow, "./hello")
	// go build -o inside the project is allowlisted; outside it asks.
	if v := h.app.Env.Policy.Check("go build -o /usr/local/bin/x ."); v.Decision != safety.Ask {
		t.Fatalf("go build -o outside: %v", v.Decision)
	}
	if err := h.run("make hello"); err != nil {
		t.Fatal(err)
	}
	r0 := h.srv.Requests[0]
	if _, ok := r0["tools"]; ok {
		t.Fatal("tools sent in text mode")
	}
	sys := fakeserver.Messages(r0)[0]["content"].(string)
	if !strings.Contains(sys, "<<write path=") {
		t.Fatal("text-mode instructions missing")
	}
	last := fakeserver.LastUserContent(h.srv.Requests[1])
	if !strings.HasPrefix(last, "[tool results]\n--- write go.mod ---\nwrote go.mod") || !strings.Contains(last, "text mode hello") {
		t.Fatalf("results message: %s", last)
	}
	last = fakeserver.LastUserContent(h.srv.Requests[2])
	if !strings.Contains(last, "edited hello (+1 −1)") && !strings.Contains(last, "edited hello.go") {
		t.Fatalf("edit result: %s", last)
	}
	if !strings.Contains(last, "--- read hello.go ---") {
		t.Fatalf("read result: %s", last)
	}
	data, _ := os.ReadFile(filepath.Join(h.root, "hello.go"))
	if !strings.Contains(string(data), "edited hello") {
		t.Fatal("edit not applied")
	}
	// Tool blocks are not printed to the screen.
	out := h.output()
	if strings.Contains(out, "<<write") || !strings.Contains(out, "Creating files.") {
		t.Fatalf("screen output:\n%s", out)
	}
}

func TestCompactionAndEviction(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "line %03d of the big file with some filler text here\n", i)
	}
	h := newHarness(t, hopt{tools: true, budget: 4000},
		fakeserver.Response{Calls: []fakeserver.Call{call("read", map[string]any{"path": "big.txt"})}},
		fakeserver.Response{Content: "read it"},
		fakeserver.Response{Content: "turn two done"},
		fakeserver.Response{Content: "SUMMARY: user had me read big.txt."}, // non-stream summary
		fakeserver.Response{Content: "turn three done"},
	)
	os.WriteFile(filepath.Join(h.root, "big.txt"), []byte(sb.String()), 0o644)
	h.run("one")
	h.run("two")
	if err := h.run("three"); err != nil {
		t.Fatal(err)
	}
	var summaryReq map[string]any
	for _, r := range h.srv.Requests {
		if r["stream"] == false {
			summaryReq = r
		}
	}
	if summaryReq == nil {
		t.Fatal("no summary request")
	}
	if summaryReq["max_tokens"].(float64) != 800 || summaryReq["reasoning_effort"] != "off" || summaryReq["temperature"].(float64) != 0.2 {
		t.Fatalf("summary request: %v", summaryReq)
	}
	if !strings.Contains(fakeserver.LastUserContent(summaryReq), SummaryPrompt) || !strings.Contains(fakeserver.LastUserContent(summaryReq), "USER: one") {
		t.Fatal("summary prompt")
	}
	last := h.srv.Last()
	ms := fakeserver.Messages(last)
	if !strings.Contains(ms[0]["content"].(string), "SUMMARY: user had me read big.txt.") {
		t.Fatal("summary not in system block")
	}
	if ms[1]["content"] != "two" {
		t.Fatalf("kept turns start with %v", ms[1]["content"])
	}
	if h.app.Agent.Eng.Estimate() > 3400 {
		t.Fatalf("still over budget: %d", h.app.Agent.Eng.Estimate())
	}
	// The full transcript keeps everything.
	recs, _ := store.ReadSession(h.root, h.app.Sess.ID)
	found := false
	for _, r := range recs {
		if r.Type == "tool" && strings.Contains(string(r.Data), "line 299 of the big file") {
			found = true
		}
	}
	if !found {
		t.Fatal("full tool output missing from transcript")
	}
}

func TestCancelKeepsPartial(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: longText("word", 300), ChunkDelay: 5 * time.Millisecond})
	c, cancel := context.WithCancel(context.Background())
	h.app.UI.Out.W = &cancelWriter{w: h.out, after: 3, cancel: cancel}
	out := h.app.Agent.RunTurn(c, "talk")
	if !out.Cancelled {
		t.Fatalf("outcome %+v", out)
	}
	last := h.app.Agent.Eng.Items[len(h.app.Agent.Eng.Items)-1]
	if last.Msg.Role != "assistant" || !strings.HasSuffix(last.Msg.Content, "[cancelled]") {
		t.Fatalf("last item %+v", last.Msg)
	}
}

type cancelWriter struct {
	w      *os.File
	n      int
	after  int
	cancel func()
}

func (c *cancelWriter) Write(p []byte) (int, error) {
	c.n++
	if c.n == c.after {
		c.cancel()
	}
	return c.w.Write(p)
}

func TestUnreachableExitCode(t *testing.T) {
	base := t.TempDir()
	modestest.Install(t, filepath.Join(base, "modes"))
	cfg := config.Default()
	cfg.DefaultMode = "code"  // these tests drive the code agent
	cfg.SessionTitles = false // scripted replies are not for titles
	cfg.Backends["local"] = config.Backend{URL: "http://127.0.0.1:1/v1", Model: "m", Effort: config.CapTrue, Tools: config.CapTrue, StartHint: "start-my-server"}
	out, _ := os.CreateTemp(base, "out")
	app, err := NewApp(Options{Root: t.TempDir(), Cfg: cfg, Paths: config.Paths{ConfigDir: base, StateDir: base, CacheDir: base},
		NonInteractive: true, Stdin: out, Stdout: out, Stderr: out})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	start := time.Now()
	if code := app.RunOnce(context.Background(), "hi"); code != 3 {
		t.Fatalf("exit %d", code)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("too slow")
	}
	data, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(data), "local is not running at 127.0.0.1:1. Start it with: start-my-server") {
		t.Fatalf("message: %s", data)
	}
}

func TestResume(t *testing.T) {
	root := t.TempDir()
	h := newHarness(t, hopt{tools: true, root: root}, fakeserver.Response{Content: "first answer"})
	h.run("first question")
	h.app.Close()
	time.Sleep(10 * time.Millisecond)
	h2 := newHarness(t, hopt{tools: true, root: root, resume: true}, fakeserver.Response{Content: "second"})
	h2.run("second question")
	ms := fakeserver.Messages(h2.srv.Last())
	if len(ms) != 4 || ms[1]["content"] != "first question" || ms[2]["content"] != "first answer" {
		t.Fatalf("resumed messages: %v", ms)
	}
}

func TestMaxSteps(t *testing.T) {
	var script []fakeserver.Response
	for i := 0; i < 4; i++ {
		script = append(script, fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": fmt.Sprintf("echo %d", i)})}})
	}
	h := newHarness(t, hopt{tools: true, maxSteps: 3, nonInteractive: true}, script...)
	err := h.run("loop")
	if err == nil || !strings.Contains(err.Error(), "stopped after 3 steps") || len(h.srv.Requests) != 3 {
		t.Fatalf("err=%v requests=%d", err, len(h.srv.Requests))
	}
}

func TestAutoEffort(t *testing.T) {
	cases := map[string]string{
		"rename foo to bar in main.go": "low",
		"fix the typo in README.md":    "low",
		"change maxSpeed to 10":        "low",
		"add a pause menu with settings and a save system to the game, with tests and docs for everything in it": "high",
		"why is the sky blue?": "high",
		"add tests":            "high",
	}
	for in, want := range cases {
		if got := AutoEffort(in); got != want {
			t.Errorf("%q: %s want %s", in, got, want)
		}
	}
	h := newHarness(t, hopt{tools: true, effortAuto: true}, fakeserver.Response{Content: "ok"}, fakeserver.Response{Content: "ok"})
	h.run("rename foo to bar in main.go")
	h.run("explain the architecture of this project in detail")
	if h.srv.Requests[0]["reasoning_effort"] != "low" || h.srv.Requests[1]["reasoning_effort"] != "high" {
		t.Fatalf("auto effort: %v %v", h.srv.Requests[0]["reasoning_effort"], h.srv.Requests[1]["reasoning_effort"])
	}
}

func TestFileChangedOutside(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{call("read", map[string]any{"path": "a.txt"})}},
		fakeserver.Response{Content: "ok"},
		fakeserver.Response{Content: "ok2"},
	)
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("one\n"), 0o644)
	h.run("read a")
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("two\n"), 0o644)
	h.run("next")
	if !strings.Contains(fakeserver.LastUserContent(h.srv.Last()), "a.txt changed on disk outside your tools") {
		t.Fatal("no note to model")
	}
	if !strings.Contains(h.output(), "a.txt changed outside reppu; I will re-read it") {
		t.Fatal("user not warned")
	}
}

func TestSlashCommands(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "echo hi"})}}, fakeserver.Response{Content: "done"})
	h.run("say hi")
	for _, c := range []string{"/help", "/context", "/session", "/show", "/show 1", "/effort low", "/remember The ship is the Kestrel", "/allow", "/backend"} {
		if err := h.run(c); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	out := h.output()
	for _, want := range []string{"/mode [NAME]", "[1] core instructions", "requests 2", "exit=0", "effort low"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if !strings.Contains(h.app.Agent.Eng.Memory, "The ship is the Kestrel") {
		t.Fatal("/remember not in memory block")
	}
	if err := h.run("/bogus"); err == nil {
		t.Fatal("unknown command accepted")
	}
	if err := h.run("/mode nope"); err == nil {
		t.Fatal("bad mode accepted")
	}
	if cont, _ := h.app.RunInput(context.Background(), "/quit"); cont {
		t.Fatal("/quit did not end")
	}
	h.run("/new")
	if len(h.app.Agent.Eng.Items) != 0 || !strings.Contains(h.app.Agent.Eng.Memory, "Kestrel") {
		t.Fatal("/new")
	}
}

func TestContentModesThroughApp(t *testing.T) {
	h := newHarness(t, hopt{tools: true, mode: "story"},
		fakeserver.Response{Content: "Mira waited on the dock, arms crossed, as the stranger finally arrived an hour late."},
	)
	h.app.Mem.Characters["Mira"] = "smuggler captain"
	h.app.Mem.Save()
	if err := h.run("Mira meets a late stranger"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(h.root, "story.md"))
	if !strings.Contains(string(data), "Mira waited") {
		t.Fatal("story not written")
	}
	if !strings.Contains(fakeserver.Messages(h.srv.Last())[0]["content"].(string), "Mira: smuggler captain") {
		t.Fatal("memory characters not in the story prompt")
	}
	// Dialogue mode is gone.
	for _, c := range []string{"/mode dialogue", "/gen 2", "/fromstory", "/validate"} {
		if err := h.run(c); err == nil {
			t.Errorf("%s accepted", c)
		}
	}
	h.run("/show")
	if !strings.Contains(h.output(), "Mira waited") {
		t.Fatal("/show")
	}
}

func TestEngineEstimateUsesSnapshot(t *testing.T) {
	e := ctx.New("core", 16000)
	e.AddUser("x")
	if e.Estimate() <= 0 {
		t.Fatal("estimate")
	}
}

// A StopTurn in the middle of a multi-call message must still answer every
// tool call id, or strict servers reject the next request.
func TestStopTurnAnswersEveryCall(t *testing.T) {
	read := call("read", map[string]any{"path": "a.txt"})
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{read, read, read, call("bash", map[string]any{"command": "ls"})}},
		fakeserver.Response{Content: "next turn works"},
	)
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("hi\n"), 0o644)
	if err := h.run("read it"); err == nil || !strings.Contains(err.Error(), "repeated tool call") {
		t.Fatalf("err = %v", err)
	}
	if err := h.run("go on"); err != nil {
		t.Fatalf("next turn after stop: %v", err)
	}
	tm := toolMessages(h.srv.Last())
	if len(tm) != 4 || tm[3] != NotRunNote("stopped") {
		t.Fatalf("tool results: %q", tm)
	}
}

// Ctrl+C during one call of a multi-call message answers the rest as not
// run, so the next request is valid.
func TestCancelAnswersRemainingCalls(t *testing.T) {
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{
			call("bash", map[string]any{"command": "sleep 20"}),
			call("read", map[string]any{"path": "a.txt"}),
			call("read", map[string]any{"path": "b.txt"}),
		}},
		fakeserver.Response{Content: "fine"},
	)
	h.app.Env.Policy.Allow = append(h.app.Env.Policy.Allow, "sleep")
	c, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { time.Sleep(400 * time.Millisecond); cancel() }()
	if out := h.app.Agent.RunTurn(c, "slow"); !out.Cancelled {
		t.Fatalf("outcome %+v", out)
	}
	if err := h.run("again"); err != nil {
		t.Fatalf("next turn after cancel: %v", err)
	}
	tm := toolMessages(h.srv.Last())
	if len(tm) != 3 || tm[1] != NotRunNote("cancelled") || tm[2] != NotRunNote("cancelled") {
		t.Fatalf("tool results: %q", tm)
	}
}

// A saved context with unanswered tool calls (from an older reppu or a
// crash) is repaired on --resume.
func TestResumeRepairsUnansweredCalls(t *testing.T) {
	root := t.TempDir()
	h := newHarness(t, hopt{tools: true, root: root})
	eng := h.app.Agent.Eng
	eng.AddUser("first")
	eng.AddAssistant("", []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}},
		{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: `{"path":"y"}`}}})
	eng.AddTool("c1", tools.Result{Tool: "read", Output: "x"}, 1)
	h.app.Sess.Log("context", eng.Snapshot())
	h.app.Close()
	time.Sleep(10 * time.Millisecond)
	h2 := newHarness(t, hopt{tools: true, root: root, resume: true}, fakeserver.Response{Content: "ok"})
	if err := h2.run("second"); err != nil {
		t.Fatalf("resumed turn: %v", err)
	}
}

// Switching from a text-mode backend to one with structured tools (or
// resuming a text-mode session there) folds the text-mode tool results into
// user messages instead of sending orphan tool messages.
func TestTextModeHistoryToStructuredTools(t *testing.T) {
	root := t.TempDir()
	h := newHarness(t, hopt{tools: false, root: root},
		fakeserver.Response{Content: "Listing.\n<<bash>>\nls\n<<end>>"},
		fakeserver.Response{Content: "Done listing."},
	)
	if err := h.run("list files"); err != nil {
		t.Fatal(err)
	}
	// Same server, now with structured tools.
	b := h.cfg.Backends["fake"]
	b.Tools = config.CapTrue
	h.cfg.Backends["fake"] = b
	if err := h.app.Connect(context.Background(), "fake"); err != nil {
		t.Fatal(err)
	}
	h.srv.Push(fakeserver.Response{Content: "structured ok"})
	if err := h.run("next"); err != nil {
		t.Fatalf("after switching to tools: %v", err)
	}
	ms := fakeserver.Messages(h.srv.Last())
	found := false
	for _, m := range ms {
		if m["role"] == "user" && strings.Contains(m["content"].(string), "[tool results]") {
			found = true
		}
	}
	if !found {
		t.Fatalf("text-mode results not folded: %v", ms)
	}
	// Resuming the text-mode session on a structured-tools backend.
	h.app.Close()
	time.Sleep(10 * time.Millisecond)
	h3 := newHarness(t, hopt{tools: false, root: root},
		fakeserver.Response{Content: "<<bash>>\nls\n<<end>>"}, fakeserver.Response{Content: "listed"})
	if err := h3.run("list again"); err != nil {
		t.Fatal(err)
	}
	h3.app.Close()
	time.Sleep(10 * time.Millisecond)
	h4 := newHarness(t, hopt{tools: true, root: root, resume: true}, fakeserver.Response{Content: "resumed ok"})
	if err := h4.run("after resume"); err != nil {
		t.Fatalf("resumed text-mode session with tools: %v", err)
	}
}

// build -> bash fix -> build -> bash fix -> build is not a loop: the bash
// fixes change files, so the builds are not identical calls.
func TestLoopDetectorBashFixes(t *testing.T) {
	check := call("bash", map[string]any{"command": "cat f.txt"})
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{check}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "echo one >> f.txt"})}},
		fakeserver.Response{Calls: []fakeserver.Call{check}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "echo two >> f.txt"})}},
		fakeserver.Response{Calls: []fakeserver.Call{check}},
		fakeserver.Response{Content: "fixed"},
	)
	os.WriteFile(filepath.Join(h.root, "f.txt"), []byte("zero\n"), 0o644)
	if err := h.run("fix it"); err != nil {
		t.Fatalf("build-fix cycle flagged: %v", err)
	}
	if h.srv.Remaining() != 0 {
		t.Fatalf("%d responses left", h.srv.Remaining())
	}
}

// With piped stdin and no terminal, an approval prompt is answered "no"
// and the next task line stays a task (it is not read as an answer).
func TestPipedStdinNeverAnswersPrompts(t *testing.T) {
	old := ttyPath
	ttyPath = filepath.Join(t.TempDir(), "no-tty")
	defer func() { ttyPath = old }()
	srv := fakeserver.New(t,
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "python3 gen.py"})}},
		fakeserver.Response{Content: "ok"},
	)
	base := t.TempDir()
	modestest.Install(t, filepath.Join(base, "modes"))
	cfg := config.Default()
	cfg.DefaultMode = "code"  // these tests drive the code agent
	cfg.SessionTitles = false // scripted replies are not for titles
	cfg.Backends = map[string]config.Backend{"fake": {URL: srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapTrue}}
	cfg.DefaultBackend = "fake"
	out, _ := os.CreateTemp(base, "out")
	in, _ := os.CreateTemp(base, "in")
	in.WriteString("add tests\n")
	in.Seek(0, 0)
	app, err := NewApp(Options{Root: t.TempDir(), Cfg: cfg, Paths: config.Paths{ConfigDir: base, StateDir: base, CacheDir: base},
		Stdin: in, Stdout: out, Stderr: out})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if app.UI.Ask != nil {
		t.Fatal("piped stdin used for answers")
	}
	if _, err := app.RunInput(context.Background(), "generate"); err != nil {
		t.Fatal(err)
	}
	if tm := toolMessages(srv.Requests[1]); len(tm) != 1 || !strings.Contains(tm[0], "no terminal") {
		t.Fatalf("tool result: %q", tm)
	}
	if len(app.Rules.Allow) != 0 {
		t.Fatalf("allowlist changed: %v", app.Rules.Allow)
	}
	if line, err := app.In.ReadLine(""); err != nil || line != "add tests" {
		t.Fatalf("next task = %q, %v", line, err)
	}
	if app.UI.Confirm("continue?") {
		t.Fatal("confirm without a terminal")
	}
}

// TestRereadAfterOutsideChangeNotSkipped: when a file changes on disk and
// the model is told to read it again, the re-read is not treated as a
// repeated call.
func TestRereadAfterOutsideChangeNotSkipped(t *testing.T) {
	read := call("read", map[string]any{"path": "a.txt"})
	var root string
	h := newHarness(t, hopt{tools: true},
		fakeserver.Response{Calls: []fakeserver.Call{read}},
		fakeserver.Response{Func: func(map[string]any) fakeserver.Response {
			os.WriteFile(filepath.Join(root, "a.txt"), []byte("two\n"), 0o644)
			return fakeserver.Response{Calls: []fakeserver.Call{read}}
		}},
		fakeserver.Response{Calls: []fakeserver.Call{read}},
		fakeserver.Response{Content: "done"},
	)
	root = h.root
	os.WriteFile(filepath.Join(h.root, "a.txt"), []byte("one\n"), 0o644)
	if err := h.run("read a twice"); err != nil {
		t.Fatalf("turn stopped: %v", err)
	}
	tm := toolMessages(h.srv.Last())
	if len(tm) != 3 || !strings.Contains(tm[2], "two") || tm[2] == RepeatNote {
		t.Fatalf("re-read after the change was skipped: %q", tm)
	}
}
