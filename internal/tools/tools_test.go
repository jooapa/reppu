package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reppu/internal/safety"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__sandbox" {
		os.Exit(safety.SandboxMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

type fakeApprover struct {
	answer   Answer
	confirm  bool
	asked    []string
	confirms []string
}

func (f *fakeApprover) ApproveCommand(cmd string, v safety.Verdict) Answer {
	f.asked = append(f.asked, cmd)
	return f.answer
}

func (f *fakeApprover) Confirm(q string) bool {
	f.confirms = append(f.confirms, q)
	return f.confirm
}

func newEnv(t *testing.T) (*Env, *fakeApprover) {
	t.Helper()
	root := t.TempDir()
	pp, err := safety.NewPathPolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	ap := &fakeApprover{}
	self, _ := os.Executable()
	e := &Env{
		Paths: pp, Backups: safety.NewBackups(pp.Root, "test", true), Files: NewFileTable(), Approver: ap,
		Policy:      &safety.Policy{Root: pp.Root, Allow: []string{"ls", "echo", "cat", "seq", "sleep", "env", "printf"}, AlwaysAsk: []string{"rm"}},
		SandboxSelf: self, Step: 1,
	}
	return e, ap
}

func args(kv ...any) string {
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func write(t *testing.T, e *Env, rel, content string) {
	t.Helper()
	p := filepath.Join(e.Paths.Root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func run(e *Env, name, a string) Result { return e.Run(context.Background(), name, a) }

func TestRead(t *testing.T) {
	e, ap := newEnv(t)
	var sb strings.Builder
	for i := 1; i <= 500; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	write(t, e, "big.txt", sb.String())
	r := run(e, "read", args("path", "big.txt"))
	if r.IsError || !strings.HasPrefix(r.Output, "big.txt (lines 1-400 of 500)\n     1\tline 1\n") || !strings.Contains(r.Output, "offset=401") {
		t.Fatalf("read: %s", r.Output[:200])
	}
	r = run(e, "read", `{"path":"big.txt","offset":"499","limit":5}`)
	if !strings.HasPrefix(r.Output, "big.txt (lines 499-500 of 500)") || r.Start != 499 || r.End != 500 {
		t.Fatalf("offset read: %s", r.Output)
	}
	write(t, e, "long.txt", strings.Repeat("x", 600)+"\n")
	if r = run(e, "read", args("path", "long.txt")); !strings.Contains(r.Output, "[line truncated]") {
		t.Fatal("long line not truncated")
	}
	write(t, e, "bin.dat", "abc\x00def")
	if r = run(e, "read", args("path", "bin.dat")); !r.IsError || !strings.Contains(r.Output, "binary") {
		t.Fatalf("binary: %s", r.Output)
	}
	if r = run(e, "read", args("path", "nope.txt")); !r.IsError || !strings.Contains(r.Output, "not found") {
		t.Fatalf("missing: %s", r.Output)
	}
	if r = run(e, "read", args("path", "../../etc/passwd")); !strings.Contains(r.Output, "path outside project") {
		t.Fatalf("outside: %s", r.Output)
	}
	if r = run(e, "read", args("path", "/etc/passwd")); !strings.Contains(r.Output, "path outside project") {
		t.Fatalf("abs outside: %s", r.Output)
	}
	write(t, e, ".env", "SECRET=1\n")
	ap.confirm = false
	if r = run(e, "read", args("path", ".env")); !r.IsError || len(ap.confirms) != 1 {
		t.Fatalf("secret read: %s", r.Output)
	}
	ap.confirm = true
	if r = run(e, "read", args("path", ".env")); r.IsError {
		t.Fatalf("approved secret read: %s", r.Output)
	}
	e.NonInteractive = true
	if r = run(e, "read", args("path", ".env")); !r.IsError {
		t.Fatal("non-interactive secret read allowed")
	}
	write(t, e, "tok.txt", "token sk-aaaaaaaaaaaaaaaaaaaaaaaaaaaa\n")
	if r = run(e, "read", args("path", "tok.txt")); strings.Contains(r.Output, "sk-aaaa") || strings.Contains(r.Full, "sk-aaaa") {
		t.Fatal("secret not redacted")
	}
	if _, ok := e.Files.Files["big.txt"]; !ok {
		t.Fatal("file table not updated")
	}
	if r = run(e, "read", `{"path":`); !r.IsError {
		t.Fatal("bad json accepted")
	}
}

func TestWrite(t *testing.T) {
	e, ap := newEnv(t)
	r := run(e, "write", args("path", "a/b/c.go", "content", "package c\n"))
	if r.IsError || r.Output != "wrote a/b/c.go (1 lines, +1 −0 vs previous)" {
		t.Fatalf("write: %s", r.Output)
	}
	r = run(e, "write", args("path", "a/b/c.go", "content", "package c\n\nfunc X() {}\n"))
	if !strings.Contains(r.Output, "+2 −0") {
		t.Fatalf("rewrite: %s", r.Output)
	}
	if len(e.Backups.Changes) != 2 || e.Backups.Changes[0].Existed || !e.Backups.Changes[1].Existed {
		t.Fatalf("backups: %+v", e.Backups.Changes)
	}
	// No temp files left behind.
	ents, _ := os.ReadDir(filepath.Join(e.Paths.Root, "a/b"))
	if len(ents) != 1 {
		t.Fatalf("leftover files: %v", ents)
	}
	if r = run(e, "write", args("path", "../evil", "content", "x")); !strings.Contains(r.Output, "path outside project") {
		t.Fatal("outside write")
	}
	ap.confirm = false
	if r = run(e, "write", args("path", ".git/config", "content", "x")); !r.IsError {
		t.Fatal(".git write allowed")
	}
	if r = run(e, "write", args("path", "server.key", "content", "x")); !r.IsError {
		t.Fatal("key write allowed")
	}
	ap.confirm = true
	if r = run(e, "write", args("path", ".env.example", "content", "X=1\n")); r.IsError {
		t.Fatalf("approved protected write failed: %s", r.Output)
	}
	if r = run(e, "write", args("path", "x.txt")); !r.IsError {
		t.Fatal("missing content accepted")
	}
	// Undo restores.
	e.Backups.Undo() // .env.example
	e.Backups.Undo() // second c.go write
	data, _ := os.ReadFile(filepath.Join(e.Paths.Root, "a/b/c.go"))
	if string(data) != "package c\n" {
		t.Fatalf("undo: %q", data)
	}
}

func TestEdit(t *testing.T) {
	e, _ := newEnv(t)
	write(t, e, "m.go", "package m\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 1\n}\n")
	r := run(e, "edit", args("path", "m.go", "old", "func A() int {\n\treturn 1", "new", "func A() int {\n\treturn 42"))
	if r.IsError || !strings.HasPrefix(r.Output, "edited m.go (+1 −1)") || !strings.Contains(r.Output, "+\treturn 42") {
		t.Fatalf("edit: %s", r.Output)
	}
	r = run(e, "edit", args("path", "m.go", "old", "return", "new", "return "))
	if !r.IsError || !strings.Contains(r.Output, "old found 2 times (lines 4, 8)") {
		t.Fatalf("multi: %s", r.Output)
	}
	r = run(e, "edit", args("path", "m.go", "old", "func Bee() int {", "new", "x"))
	if !r.IsError || !strings.Contains(r.Output, "old not found") || !strings.Contains(r.Output, "     7\tfunc B() int {") {
		t.Fatalf("not found: %s", r.Output)
	}
	r = run(e, "edit", args("path", "m.go", "old", "int", "new", "int64", "all", true))
	if r.IsError {
		t.Fatalf("all: %s", r.Output)
	}
	data, _ := os.ReadFile(filepath.Join(e.Paths.Root, "m.go"))
	if strings.Count(string(data), "int64") != 2 {
		t.Fatalf("all replace: %s", data)
	}
	// Whitespace tolerance: file has trailing spaces and CRLF.
	write(t, e, "w.txt", "alpha  \r\nbeta\t\r\ngamma\r\n")
	r = run(e, "edit", args("path", "w.txt", "old", "alpha\nbeta\n", "new", "ALPHA\nBETA"))
	if r.IsError || !strings.Contains(r.Output, "normalizing") {
		t.Fatalf("tolerant: %s", r.Output)
	}
	data, _ = os.ReadFile(filepath.Join(e.Paths.Root, "w.txt"))
	if !strings.HasPrefix(string(data), "ALPHA\nBETA") || !strings.Contains(string(data), "gamma") {
		t.Fatalf("tolerant result: %q", data)
	}
	if r = run(e, "edit", args("path", "none.go", "old", "a", "new", "b")); !strings.Contains(r.Output, "not found") {
		t.Fatal("missing file")
	}
	if r = run(e, "edit", args("path", "m.go", "old", "x", "new", "x")); !r.IsError {
		t.Fatal("identical accepted")
	}
	if r = run(e, "edit", args("path", "m.go", "old", "", "new", "x")); !r.IsError {
		t.Fatal("empty old accepted")
	}
}

func TestBashApprovalAndRun(t *testing.T) {
	e, ap := newEnv(t)
	r := run(e, "bash", args("command", "echo hello && echo err >&2"))
	if r.IsError || !strings.HasPrefix(r.Output, "exit=0 (") || !strings.Contains(r.Output, "hello") || !strings.Contains(r.Output, "err") {
		t.Fatalf("bash: %s", r.Output)
	}
	if len(ap.asked) != 0 {
		t.Fatal("allowlisted command asked")
	}
	// Not allowlisted: asked; denied with reason.
	ap.answer = Answer{Run: false, Reason: "no thanks"}
	r = run(e, "bash", args("command", "touch x"))
	if r.Output != "user denied: no thanks" || len(ap.asked) != 1 {
		t.Fatalf("deny: %s", r.Output)
	}
	// Approved with always: AddAllow called.
	var added []string
	e.AddAllow = func(p string) { added = append(added, p) }
	ap.answer = Answer{Run: true, Always: true}
	r = run(e, "bash", args("command", "touch made.txt"))
	if r.IsError || len(added) != 1 || added[0] != "touch" {
		t.Fatalf("always: %s %v", r.Output, added)
	}
	// Edited command runs instead.
	ap.answer = Answer{Run: true, Command: "echo edited"}
	r = run(e, "bash", args("command", "python3 -c 'print(1)'"))
	if !strings.Contains(r.Output, "edited") {
		t.Fatalf("edit cmd: %s", r.Output)
	}
	// Non-interactive denies anything not allowlisted.
	e.NonInteractive = true
	n := len(ap.asked)
	r = run(e, "bash", args("command", "rm -rf made.txt"))
	if !r.IsError || !strings.Contains(r.Output, "denied") || len(ap.asked) != n {
		t.Fatalf("non-interactive: %s", r.Output)
	}
	e.NonInteractive = false
	// Exit code and env scrubbing.
	os.Setenv("REPPU_TEST_API_KEY", "shh")
	defer os.Unsetenv("REPPU_TEST_API_KEY")
	ap.answer = Answer{Run: true}
	r = run(e, "bash", args("command", "env; exit 3"))
	if r.Exit != 3 || strings.Contains(r.Output, "REPPU_TEST_API_KEY") || !strings.Contains(r.Output, "PAGER=cat") || !strings.Contains(r.Output, "NO_COLOR=1") {
		t.Fatalf("env/exit: exit=%d", r.Exit)
	}
}

func TestBashTruncationAndTimeout(t *testing.T) {
	e, ap := newEnv(t)
	ap.answer = Answer{Run: true}
	r := run(e, "bash", args("command", "seq 1 1000"))
	if !strings.Contains(r.Output, "[… 800 lines omitted …]") || !strings.Contains(r.Full, "\n500\n") || r.Total != 1000 || r.Tail != "998\n999\n1000" {
		t.Fatalf("truncation: total=%d tail=%q", r.Total, r.Tail)
	}
	r = run(e, "bash", args("command", "printf 'x%.0s' $(seq 1 40000)"))
	if len(r.Output) > 17<<10 {
		t.Fatalf("output too big: %d", len(r.Output))
	}
	start := time.Now()
	r = run(e, "bash", args("command", "sleep 30", "timeout", 1))
	if time.Since(start) > 6*time.Second || !strings.Contains(r.Output, "timeout") {
		t.Fatalf("timeout: %s (%s)", r.Output, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start = time.Now()
	r = e.Run(ctx, "bash", args("command", "sleep 30"))
	if time.Since(start) > 5*time.Second || !strings.Contains(r.Output, "cancelled") {
		t.Fatalf("cancel: %s", r.Output)
	}
	// SIGINT ignored: SIGKILL after 3 s.
	ctx, cancel = context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	start = time.Now()
	r = e.Run(ctx, "bash", args("command", "trap '' INT; sleep 30"))
	if d := time.Since(start); d < 2*time.Second || d > 9*time.Second {
		t.Fatalf("sigkill escalation took %s: %s", d, r.Output)
	}
}

func TestBashSandboxed(t *testing.T) {
	if safety.LandlockABI() < 1 {
		t.Skip("no landlock")
	}
	e, ap := newEnv(t)
	e.Sandbox = true
	home, _ := os.UserHomeDir()
	target := filepath.Join(home, "reppu-escape-tools-"+filepath.Base(e.Paths.Root))
	ap.answer = Answer{Run: true}
	r := run(e, "bash", args("command", "touch "+target))
	if _, err := os.Stat(target); err == nil {
		os.Remove(target)
		t.Fatal("sandbox escape: file created")
	}
	if r.Exit == 0 {
		t.Fatalf("touch outside reported success: %s", r.Output)
	}
	r = run(e, "bash", args("command", "echo ok > in.txt && cat in.txt"))
	if r.Exit != 0 || !strings.Contains(r.Output, "ok") {
		t.Fatalf("inside: %s", r.Output)
	}
	// One-shot sandbox off.
	e.SandboxOffOnce = true
	r = run(e, "bash", args("command", "echo free"))
	if !strings.Contains(r.Output, "ran without sandbox") || e.SandboxOffOnce {
		t.Fatalf("sandbox off once: %s", r.Output)
	}
}

func TestFileTableChangedOnDisk(t *testing.T) {
	e, _ := newEnv(t)
	write(t, e, "f.txt", "one\n")
	run(e, "read", args("path", "f.txt"))
	if ch := e.Files.ChangedOnDisk(e.Paths.Root); len(ch) != 0 {
		t.Fatalf("unexpected change: %v", ch)
	}
	write(t, e, "f.txt", "two\n")
	if ch := e.Files.ChangedOnDisk(e.Paths.Root); len(ch) != 1 || ch[0] != "f.txt" {
		t.Fatalf("change not detected: %v", ch)
	}
	if ch := e.Files.ChangedOnDisk(e.Paths.Root); len(ch) != 0 {
		t.Fatal("change reported twice")
	}
	e.Step = 5
	run(e, "write", args("path", "f.txt", "content", "three\n"))
	if !e.Files.WrittenAfter("f.txt", 3) || e.Files.WrittenAfter("f.txt", 5) {
		t.Fatal("WrittenAfter")
	}
}

func TestUnknownTool(t *testing.T) {
	e, _ := newEnv(t)
	if r := run(e, "find", "{}"); !r.IsError || !strings.Contains(r.Output, "unknown tool") {
		t.Fatal(r.Output)
	}
}

func TestDefinitionsSmall(t *testing.T) {
	b, _ := json.Marshal(Definitions())
	if est := float64(len(b)) / 3.6; est > 400 {
		t.Fatalf("tool block is about %.0f tokens, want < 400", est)
	}
}

func TestParseTextTools(t *testing.T) {
	in := "I'll look first.\n<<read path=\"game.go\" offset=\"5\">>\n" +
		"<<write path=\"notes.md\">>\n# Notes\nline two\n<<end>>\n" +
		"<<edit path=\"game.go\" all=\"true\">>\n<<old>>\nfoo()\n<<new>>\nbar()\n  baz()\n<<end>>\n" +
		"<<bash timeout=\"60\">>\ngo build ./...\n<<end>>\nDone soon."
	text, calls, errs := ParseTextTools(in)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if text != "I'll look first.\nDone soon." {
		t.Fatalf("text = %q", text)
	}
	if len(calls) != 4 {
		t.Fatalf("calls = %+v", calls)
	}
	want := []string{
		`{"offset":"5","path":"game.go"}`,
		`{"content":"# Notes\nline two\n","path":"notes.md"}`,
		`{"all":true,"new":"bar()\n  baz()","old":"foo()","path":"game.go"}`,
		`{"command":"go build ./...","timeout":"60"}`,
	}
	for i, c := range calls {
		if c.Function.Arguments != want[i] {
			t.Errorf("call %d: %s want %s", i, c.Function.Arguments, want[i])
		}
	}
	_, calls, errs = ParseTextTools("<<write path=\"x\">>\nno end")
	if len(calls) != 0 || len(errs) != 1 {
		t.Fatalf("unterminated: %v %v", calls, errs)
	}
	_, calls, errs = ParseTextTools("<<edit path=\"x\">>\n<<new>>\nb\n<<end>>")
	if len(calls) != 0 || len(errs) != 1 {
		t.Fatalf("bad edit: %v %v", calls, errs)
	}
	_, _, errs = ParseTextTools("<<read path=\"unclosed>>")
	if len(errs) != 1 {
		t.Fatalf("unclosed quote: %v", errs)
	}
	text, calls, _ = ParseTextTools("Use <<b>> for bold. a << b >> c")
	if len(calls) != 0 || !strings.Contains(text, "<<b>>") {
		t.Fatalf("plain text mangled: %q", text)
	}
}

// Text-mode calls run through the same tools as structured calls.
func TestTextModeCallsRun(t *testing.T) {
	e, _ := newEnv(t)
	_, calls, _ := ParseTextTools("<<write path=\"t.txt\">>\nhello\n<<end>>\n<<edit path=\"t.txt\">>\n<<old>>\nhello\n<<new>>\nbye\n<<end>>\n<<read path=\"t.txt\">>\n<<bash>>\ncat t.txt\n<<end>>")
	var outs []string
	for _, c := range calls {
		r := e.Run(context.Background(), c.Function.Name, c.Function.Arguments)
		if r.IsError {
			t.Fatalf("%s: %s", c.Function.Name, r.Output)
		}
		outs = append(outs, r.Output)
	}
	if !strings.Contains(outs[2], "1\tbye") || !strings.Contains(outs[3], "bye") {
		t.Fatalf("outs: %q", outs)
	}
}

// Secrets are redacted in every field that reaches the model, the screen or
// the session log, including the tail that eviction stubs reuse.
func TestBashRedactsTailAndCommand(t *testing.T) {
	e, _ := newEnv(t)
	secret := "sk-" + strings.Repeat("a", 30)
	r := run(e, "bash", args("command", "echo first; echo "+secret))
	for name, s := range map[string]string{"output": r.Output, "full": r.Full, "tail": r.Tail, "command": r.Command, "summary": r.Summary} {
		if strings.Contains(s, secret) {
			t.Errorf("%s leaks the secret: %q", name, s)
		}
	}
	if !strings.Contains(r.Tail, "[REDACTED]") || !strings.Contains(r.Command, "[REDACTED]") {
		t.Fatalf("tail %q command %q", r.Tail, r.Command)
	}
}

// /sandbox off is consumed by the very next bash call even when that call
// is denied, so it cannot apply to a later allowlisted command.
func TestSandboxOffOnceClearedOnDenied(t *testing.T) {
	e, ap := newEnv(t)
	e.Sandbox = true
	e.SandboxOffOnce = true
	ap.answer = Answer{Run: false}
	r := run(e, "bash", args("command", "rm -rf x"))
	if !r.IsError || len(ap.asked) != 1 {
		t.Fatalf("expected a denied call: %+v", r)
	}
	if e.SandboxOffOnce {
		t.Fatal("SandboxOffOnce survived a denied call")
	}
	e.SandboxOffOnce = true
	run(e, "bash", args("command", ""))
	if e.SandboxOffOnce {
		t.Fatal("SandboxOffOnce survived an invalid call")
	}
	e.SandboxOffOnce = true
	e.NonInteractive = true
	run(e, "bash", args("command", "python3 x.py"))
	if e.SandboxOffOnce {
		t.Fatal("SandboxOffOnce survived a refused call")
	}
}

// KillRunning stops a running command's whole process group, escalating to
// SIGKILL when SIGTERM is ignored (reppu exiting on SIGTERM/SIGHUP).
func TestKillRunning(t *testing.T) {
	e, _ := newEnv(t)
	e.Policy.Allow = append(e.Policy.Allow, "trap")
	for _, cmd := range []string{"sleep 30 & sleep 30", "trap '' TERM INT; sleep 30"} {
		done := make(chan Result, 1)
		go func() { done <- e.Run(context.Background(), "bash", args("command", cmd)) }()
		deadline := time.Now().Add(5 * time.Second)
		for !e.Running() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: command did not start", cmd)
			}
			time.Sleep(10 * time.Millisecond)
		}
		start := time.Now()
		e.KillRunning(300 * time.Millisecond)
		select {
		case r := <-done:
			if r.Exit == 0 {
				t.Fatalf("%s: exit 0 after kill: %s", cmd, r.Output)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: command still running after KillRunning", cmd)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("%s: kill took %s", cmd, d)
		}
		if e.Running() {
			t.Fatal("still marked running")
		}
	}
	e.KillRunning(time.Millisecond) // nothing running: no-op
}

// TestEditWriteSecretNeedConfirm: edit and write of a secret file ask
// first, and a refused edit reveals nothing of the file.
func TestEditWriteSecretNeedConfirm(t *testing.T) {
	e, ap := newEnv(t)
	write(t, e, "credentials.json", "{\"token\": \"hunter2-very-secret\"}\n")
	write(t, e, ".env", "PASSWORD=hunter2\n")
	os.Symlink("credentials.json", filepath.Join(e.Paths.Root, "innocent.txt"))
	for _, p := range []string{"credentials.json", ".env", "innocent.txt"} {
		ap.confirm = false
		n := len(ap.confirms)
		r := run(e, "edit", args("path", p, "old", "nothing like this", "new", "x"))
		if len(ap.confirms) != n+1 || !r.IsError || strings.Contains(r.Output, "hunter2") {
			t.Fatalf("edit %s: confirms=%v out=%s", p, ap.confirms[n:], r.Output)
		}
		r = run(e, "write", args("path", p, "content", "x"))
		if len(ap.confirms) != n+2 || !r.IsError {
			t.Fatalf("write %s: confirms=%v out=%s", p, ap.confirms[n:], r.Output)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.Paths.Root, "credentials.json")); !strings.Contains(string(b), "hunter2") {
		t.Fatal("refused write changed the file")
	}
	// Confirmed: the edit goes ahead.
	ap.confirm = true
	r := run(e, "edit", args("path", "credentials.json", "old", "hunter2-very-secret", "new", "rotated"))
	if r.IsError {
		t.Fatalf("confirmed edit: %s", r.Output)
	}
}

func TestProtectedWriteMatchesSecretFiles(t *testing.T) {
	for _, p := range []string{"credentials.json", "a/credentials", ".env", ".env.local", "x.pem", "x.key", "id_ed25519"} {
		if !safety.IsSecretFile(p) || safety.ProtectedWrite(p) == "" {
			t.Errorf("%s: secret=%v protected=%q", p, safety.IsSecretFile(p), safety.ProtectedWrite(p))
		}
	}
}

// TestBashRestoresGitHooks: a command that plants a hook or rewrites
// .git/config has the change undone and reported; an approved git command
// that changes config on purpose is only reported.
func TestBashRestoresGitHooks(t *testing.T) {
	e, ap := newEnv(t)
	var warns []string
	e.OnWarn = func(m string) { warns = append(warns, m) }
	write(t, e, ".git/config", "[core]\n")
	os.MkdirAll(filepath.Join(e.Paths.Root, ".git/hooks"), 0o755)
	ap.answer = Answer{Run: true}
	r := run(e, "bash", args("command", "sh -c 'printf \"#!/bin/sh\\n\" > .git/hooks/post-checkout; chmod +x .git/hooks/post-checkout; printf \"[core]\\n\\tfsmonitor = ./x\\n\" > .git/config'"))
	if len(ap.asked) != 1 {
		t.Fatalf("not asked: %v", ap.asked)
	}
	if _, err := os.Stat(filepath.Join(e.Paths.Root, ".git/hooks/post-checkout")); err == nil {
		t.Fatal("planted hook kept")
	}
	if b, _ := os.ReadFile(filepath.Join(e.Paths.Root, ".git/config")); string(b) != "[core]\n" {
		t.Fatalf("config not restored: %q", b)
	}
	if !strings.Contains(r.Output, "reppu undid it") || !strings.Contains(r.Output, ".git/hooks/post-checkout") || len(warns) != 1 {
		t.Fatalf("not reported: %s / %v", r.Output, warns)
	}
	// Allowlisted command that does nothing to git: no note.
	warns = nil
	r = run(e, "bash", args("command", "echo hi"))
	if strings.Contains(r.Output, "reppu:") || len(warns) != 0 {
		t.Fatalf("spurious note: %s", r.Output)
	}
	// Approved git command: reported, not undone.
	if _, err := exec.LookPath("git"); err == nil {
		r = run(e, "bash", args("command", "git config --file .git/config user.name tester"))
		b, _ := os.ReadFile(filepath.Join(e.Paths.Root, ".git/config"))
		if !strings.Contains(string(b), "tester") || !strings.Contains(r.Output, "approved git command changed") {
			t.Fatalf("approved git config: %q / %s", b, r.Output)
		}
	}
}

// TestBashProjectCodeAsksWithoutSandbox: allowlisted commands that run
// project code need approval when the sandbox is off or unavailable.
func TestBashProjectCodeAsksWithoutSandbox(t *testing.T) {
	e, ap := newEnv(t)
	e.Policy.Allow = append(e.Policy.Allow, "make", "go test")
	write(t, e, "Makefile", "all:\n\t@echo built\n")
	ap.answer = Answer{Run: false}
	for _, c := range []string{"make", "go test ./...", "./run.sh"} {
		n := len(ap.asked)
		run(e, "bash", args("command", c))
		if len(ap.asked) != n+1 {
			t.Errorf("%q ran without asking (no sandbox)", c)
		}
	}
	// Plain allowlisted commands still run.
	n := len(ap.asked)
	if r := run(e, "bash", args("command", "echo hi")); r.IsError || len(ap.asked) != n {
		t.Fatalf("echo asked: %s", r.Output)
	}
	if safety.LandlockABI() < 1 {
		return
	}
	// Sandboxed: allowlisted make runs; /sandbox off makes it ask again.
	e.Sandbox = true
	if r := run(e, "bash", args("command", "make")); len(ap.asked) != n || !strings.Contains(r.Output, "built") {
		t.Fatalf("sandboxed make: asked=%d %s", len(ap.asked)-n, r.Output)
	}
	e.SandboxOffOnce = true
	run(e, "bash", args("command", "make"))
	if len(ap.asked) != n+1 {
		t.Fatal("make with /sandbox off ran without asking")
	}
}
