package ctx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reppu/internal/llm"
	"reppu/internal/tools"
)

func newEngine() *Engine {
	e := New("You are reppu.", 16000)
	e.Tools = tools.Definitions()
	e.Memory = "Facts: x"
	e.Map = "main.go (10 lines): main()"
	return e
}

func call(name, args string) []llm.ToolCall {
	return []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}}
}

func TestPrefixStability(t *testing.T) {
	e := newEngine()
	e.AddUser("hello")
	a, _ := json.Marshal(e.Messages())
	b, _ := json.Marshal(e.Messages())
	if !bytes.Equal(a, b) {
		t.Fatal("two builds differ")
	}
	e.AddAssistant("", call("read", `{"path":"main.go"}`))
	e.AddTool("c1", tools.Result{Tool: "read", Path: "main.go", Output: "main.go (lines 1-1 of 1)\n     1\tpackage main"}, 1)
	c, _ := json.Marshal(e.Messages())
	// The previous request (minus the closing bracket) must be a byte prefix.
	if !bytes.HasPrefix(c, a[:len(a)-1]) {
		t.Fatalf("prefix not stable:\n%s\n%s", a, c)
	}
	// Transient extras do not change the stored state.
	d, _ := json.Marshal(e.Messages(llm.Message{Role: "user", Content: "note"}))
	if !bytes.HasPrefix(d, c[:len(c)-1]) {
		t.Fatal("extra changed prefix")
	}
	if e2, _ := json.Marshal(e.Messages()); !bytes.Equal(e2, c) {
		t.Fatal("extras leaked into state")
	}
}

func TestTextModeMessages(t *testing.T) {
	e := newEngine()
	e.TextMode = true
	e.TextTools = tools.TextModeInstructions
	e.AddUser("go")
	e.AddAssistant("<<read path=\"a.go\">>", call("read", `{"path":"a.go"}`))
	e.AddTool("text_0", tools.Result{Tool: "read", Path: "a.go", Output: "A"}, 1)
	e.AddTool("text_1", tools.Result{Tool: "bash", Command: "ls", Output: "B"}, 2)
	ms := e.Messages()
	if len(ms) != 4 || ms[3].Role != "user" || !strings.HasPrefix(ms[3].Content, "[tool results]\n--- read a.go ---\nA\n\n--- bash: ls ---\nB") {
		t.Fatalf("text mode messages: %+v", ms)
	}
	if len(ms[2].ToolCalls) != 0 || !strings.Contains(ms[0].Content, "<<write") {
		t.Fatal("text mode must not send tool_calls and must describe tools")
	}
	if e.RequestTools() != nil {
		t.Fatal("tools sent in text mode")
	}
}

func TestEvictionOrder(t *testing.T) {
	e := newEngine()
	written := map[string]int{}
	e.WrittenAfter = func(p string, step int) bool { return written[p] > step }
	step := 0
	read := func(p string) {
		step++
		e.AddAssistant("", call("read", `{}`))
		e.AddTool("c", tools.Result{Tool: "read", Path: p, Output: strings.Repeat("x", 4000), Start: 1, End: 100, Total: 100}, step)
	}
	bash := func(cmd string) {
		step++
		e.AddAssistant("", call("bash", `{}`))
		e.AddTool("c", tools.Result{Tool: "bash", Command: cmd, Output: "exit=0\n" + strings.Repeat("y\n", 300), Exit: 0, Total: 300, Tail: "y\ny\ny"}, step)
	}
	e.AddUser("t1")
	read("a.go") // 1: superseded by write at 3
	read("b.go") // 2: old (turn 1) -> stub at turn 4
	bash("go build")
	written["a.go"] = 10
	e.AddUser("t2")
	bash("go test") // turn 2 -> stub at turn 4
	e.AddUser("t3")
	read("c.go") // turn 3 recent
	e.AddUser("t4")
	bash("go vet") // most recent bash, keep
	read("d.go")   // most recent read, keep
	n := e.Evict(false)
	states := map[string]State{}
	contents := map[string]string{}
	for _, it := range e.Items {
		if it.Msg.Role == "tool" {
			key := it.Path
			if key == "" {
				key = it.Cmd
			}
			states[key] = it.State
			contents[key] = it.Msg.Content
		}
	}
	want := map[string]State{"a.go": Stub, "b.go": Stub, "go build": Stub, "go test": Stub, "c.go": Full, "go vet": Full, "d.go": Full}
	for k, w := range want {
		if states[k] != w {
			t.Errorf("%s: state %v want %v (%s)", k, states[k], w, contents[k])
		}
	}
	if n != 4 {
		t.Errorf("changed %d want 4", n)
	}
	if !strings.Contains(contents["a.go"], "superseded") || !strings.Contains(contents["b.go"], "evicted; read again if needed") {
		t.Errorf("stub text: %q / %q", contents["a.go"], contents["b.go"])
	}
	if !strings.HasPrefix(contents["go build"], "[bash go build — exit=0, 300 lines; tail: y y y]") {
		t.Errorf("bash stub: %q", contents["go build"])
	}
	// Second pass changes nothing (stable).
	if n := e.Evict(false); n != 0 {
		t.Errorf("second pass changed %d", n)
	}
	// Aggressive stubs c.go too but keeps the latest of each tool.
	e.Evict(true)
	for _, it := range e.Items {
		if it.Path == "c.go" && it.State != Stub {
			t.Error("aggressive did not stub c.go")
		}
		if (it.Path == "d.go" || it.Cmd == "go vet") && it.State != Full {
			t.Error("aggressive stubbed the latest result")
		}
	}
	// Full output is kept for /show and the transcript.
	for _, it := range e.Items {
		if it.Msg.Role == "tool" && len(it.Full) < 500 {
			t.Error("full output lost")
		}
	}
}

func TestDuplicateReadDropped(t *testing.T) {
	e := newEngine()
	e.AddUser("x")
	e.AddAssistant("", call("read", `{}`))
	e.AddTool("c", tools.Result{Tool: "read", Path: "a.go", Output: "old", Start: 1, End: 10}, 1)
	e.AddAssistant("", call("read", `{}`))
	e.AddTool("c", tools.Result{Tool: "read", Path: "a.go", Output: "new", Start: 1, End: 10}, 2)
	e.Evict(false)
	if e.Items[2].State != Dropped || e.Items[4].State != Full {
		t.Fatalf("states: %v %v", e.Items[2].State, e.Items[4].State)
	}
}

func TestCalibration(t *testing.T) {
	e := newEngine()
	e.AddUser(strings.Repeat("word ", 1000))
	raw := e.RawEstimate()
	before := e.Estimate()
	for i := 0; i < 20; i++ {
		e.Calibrate(raw, int(raw*1.5))
	}
	after := e.Estimate()
	if after < int(float64(before)*1.45) || after > int(float64(before)*1.55) {
		t.Fatalf("calibration: before %d after %d", before, after)
	}
	f := e.Factor()
	e.Calibrate(raw, int(raw*100)) // absurd ratio ignored
	if e.Factor() != f {
		t.Fatal("outlier not ignored")
	}
	// One step of EMA with alpha 0.3.
	e2 := newEngine()
	e2.Calibrate(100, 200)
	if got := e2.Factor(); got < 1.29 || got > 1.31 {
		t.Fatalf("ema step = %v", got)
	}
}

func TestCompactionCut(t *testing.T) {
	e := newEngine()
	if e.CompactCut() != 0 {
		t.Fatal("cut on empty")
	}
	for i := 1; i <= 4; i++ {
		e.AddUser(fmt.Sprintf("u%d", i))
		e.AddAssistant(fmt.Sprintf("a%d", i), nil)
	}
	cut := e.CompactCut()
	if e.Items[cut].Msg.Content != "u3" {
		t.Fatalf("cut at %q", e.Items[cut].Msg.Content)
	}
	tr := e.Transcript(cut)
	if !strings.Contains(tr, "USER: u1") || strings.Contains(tr, "u3") {
		t.Fatalf("transcript: %s", tr)
	}
	sysBefore := e.SystemText()
	e.ApplySummary("Summary text", cut)
	if len(e.Items) != 4 || e.Summary != "Summary text" || !strings.Contains(e.SystemText(), "Summary text") || !strings.HasPrefix(e.SystemText(), sysBefore) {
		t.Fatal("apply summary")
	}
	// Snapshot round trip.
	snap := e.Snapshot()
	b, _ := json.Marshal(snap)
	var s2 Snapshot
	json.Unmarshal(b, &s2)
	e3 := newEngine()
	e3.Restore(s2)
	m1, _ := json.Marshal(e.Messages())
	m2, _ := json.Marshal(e3.Messages())
	if !bytes.Equal(m1, m2) || e3.Turn() != 4 {
		t.Fatal("restore mismatch")
	}
}

func TestBreakdown(t *testing.T) {
	e := newEngine()
	e.AddUser("hi")
	ps := e.Breakdown()
	if len(ps) < 5 || !strings.HasPrefix(ps[0].Name, "[1]") {
		t.Fatalf("%+v", ps)
	}
}

func TestIgnore(t *testing.T) {
	ig := &Ignore{}
	ig.Parse("", "*.log\n/build-out/\nsecret/\n!keep.log\ndocs/**/*.tmp\n/root.txt\n")
	cases := []struct {
		p   string
		dir bool
		ig  bool
	}{
		{"a.log", false, true},
		{"x/y/a.log", false, true},
		{"keep.log", false, false},
		{"build-out", true, true},
		{"x/build-out", true, false},
		{"secret", true, true},
		{"secret", false, false},
		{"a/secret", true, true},
		{"docs/a/b/c.tmp", false, true},
		{"docs/c.tmp", false, true},
		{"root.txt", false, true},
		{"sub/root.txt", false, false},
		{"main.go", false, false},
	}
	for _, c := range cases {
		if got := ig.Match(c.p, c.dir); got != c.ig {
			t.Errorf("%s dir=%v: %v want %v", c.p, c.dir, got, c.ig)
		}
	}
}

func TestProjectMap(t *testing.T) {
	root := t.TempDir()
	w := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	w("main.go", "package main\n\ntype Game struct{}\n\nfunc (g *Game) Update() {}\nfunc main() {}\n")
	w("tool.py", "class Foo:\n    def bar(self): pass\ndef baz(): pass\n")
	w("web/app.js", "export function start() {}\nexport const VERSION = 1\nclass Widget {}\n")
	w("lib.c", "#include <stdio.h>\nstatic int helper(int x)\n{\n  return x;\n}\nint main(void) {\n  if (x) {}\n}\n")
	w("conf.json", `{"name": "x", "nested": {"a": 1}, "list": [1]}`)
	w("ignored.log", "x\n")
	w(".gitignore", "*.log\n")
	w("node_modules/x.js", "function no() {}\n")
	w(".reppu/memory.json", "{}")
	w("bin.dat", "a\x00b")
	pm := BuildMap(root)
	want := []string{
		"main.go (6 lines): type Game, Update(), main()",
		"tool.py (3 lines): Foo, baz",
		"web/app.js (3 lines): start, VERSION, Widget",
		"lib.c (8 lines): helper(), main()",
		"conf.json (1 lines): name, nested, list",
	}
	for _, s := range want {
		if !strings.Contains(pm.Text, s) {
			t.Errorf("map missing %q:\n%s", s, pm.Text)
		}
	}
	for _, s := range []string{"ignored.log", "node_modules", ".reppu", "bin.dat"} {
		if strings.Contains(pm.Text, s) {
			t.Errorf("map contains %q", s)
		}
	}
	if BuildMap(root).Text != pm.Text {
		t.Fatal("map not deterministic")
	}
	if f := pm.ChangedFraction(root); f != 0 {
		t.Fatalf("changed fraction %v", f)
	}
	time.Sleep(10 * time.Millisecond)
	w("main.go", "package main\n")
	w("new.go", "package main\n")
	if f := pm.ChangedFraction(root); f < 0.2 {
		t.Fatalf("changed fraction %v", f)
	}
}

func TestProjectMapCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 400; i++ {
		d := filepath.Join(root, fmt.Sprintf("pkg%d", i%20))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, fmt.Sprintf("file_with_long_name_%d.go", i)), []byte(fmt.Sprintf("package p\nfunc F%d() {}\nfunc G%d() {}\n", i, i)), 0o644)
	}
	pm := BuildMap(root)
	if rawTokens(len(pm.Text)) > mapTokenCap+5 {
		t.Fatalf("map too big: %.0f tokens", rawTokens(len(pm.Text)))
	}
	if !strings.Contains(pm.Text, "Directories (file counts):") || !strings.Contains(pm.Text, "pkg0/ 20") {
		t.Fatalf("compact map:\n%s", pm.Text[:300])
	}
}

func TestProjectDocs(t *testing.T) {
	root := t.TempDir()
	if ProjectDocs(root) != "" {
		t.Fatal("expected empty")
	}
	os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(strings.Repeat("rule line\n", 2000)), 0o644)
	d := ProjectDocs(root)
	if !strings.HasPrefix(d, "From AGENTS.md:") || rawTokens(len(d)) > docTokenCap+10 || !strings.HasSuffix(d, "[… truncated]") {
		t.Fatalf("docs len %d", len(d))
	}
}

// Project docs never follow a symlink out of the project or into a secret
// file, and only regular files are read.
func TestProjectDocsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "id_rsa")
	os.WriteFile(outside, []byte("-----BEGIN OPENSSH PRIVATE KEY-----"), 0o600)
	os.Symlink(outside, filepath.Join(root, "AGENTS.md"))
	os.WriteFile(filepath.Join(root, ".env"), []byte("TOKEN=hunter2"), 0o600)
	os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "REPPU.md"))
	if d := ProjectDocs(root); d != "" {
		t.Fatalf("docs followed a symlink: %q", d)
	}
	// A symlink to a normal file inside the project is fine.
	os.Remove(filepath.Join(root, "AGENTS.md"))
	os.WriteFile(filepath.Join(root, "docs.md"), []byte("use tabs"), 0o644)
	os.Symlink(filepath.Join(root, "docs.md"), filepath.Join(root, "AGENTS.md"))
	if d := ProjectDocs(root); d != "From AGENTS.md:\nuse tabs" {
		t.Fatalf("docs = %q", d)
	}
	// A directory named like a doc is skipped (only regular files are read).
	os.Remove(filepath.Join(root, "REPPU.md"))
	os.Mkdir(filepath.Join(root, "REPPU.md"), 0o755)
	if d := ProjectDocs(root); d != "From AGENTS.md:\nuse tabs" {
		t.Fatalf("docs = %q", d)
	}
}

func TestRepairToolPairs(t *testing.T) {
	e := newEngine()
	e.AddUser("go")
	e.AddAssistant("", []llm.ToolCall{
		{ID: "a", Function: llm.FunctionCall{Name: "read"}},
		{ID: "b", Function: llm.FunctionCall{Name: "bash"}},
	})
	e.AddTool("a", tools.Result{Tool: "read", Output: "x"}, 1)
	// Text-mode history: an assistant without calls, then orphan results.
	e.AddAssistant("<<bash>>\nls\n<<end>>", nil)
	e.AddTool("text_0", tools.Result{Tool: "bash", Output: "main.go", Command: "ls"}, 2)
	e.AddTool("", tools.Result{Tool: "parse", Output: "error: x"}, 3)
	e.AddAssistant("done", nil)
	e.AddUser("next")
	e.AddAssistant("<<bash>>\nls\n<<end>>", nil)
	e.AddTool("text_0", tools.Result{Tool: "bash", Output: "a.go", Command: "ls"}, 4)
	e.AddUser("third")

	e.TextMode = true
	if e.Repair() != 0 {
		t.Fatal("text mode needs no repair")
	}
	e.TextMode = false
	if n := e.Repair(); n != 4 {
		t.Fatalf("changed %d", n)
	}
	var roles []string
	for _, m := range e.Messages() {
		roles = append(roles, m.Role)
	}
	want := "system user assistant tool tool assistant user assistant user assistant user"
	if strings.Join(roles, " ") != want {
		t.Fatalf("roles %v", roles)
	}
	ms := e.Messages()
	if ms[4].ToolCallID != "b" || ms[4].Content != InterruptedNote {
		t.Fatalf("missing result: %+v", ms[4])
	}
	if !strings.Contains(ms[6].Content, "[tool results]") || !strings.Contains(ms[6].Content, "--- bash: ls ---\nmain.go") {
		t.Fatalf("folded: %q", ms[6].Content)
	}
	if !strings.HasPrefix(ms[10].Content, "[tool results]") || !strings.HasSuffix(ms[10].Content, "third") {
		t.Fatalf("folded into user: %q", ms[10].Content)
	}
	if e.Repair() != 0 {
		t.Fatal("repair is not idempotent")
	}
}
