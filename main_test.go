package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"reppu/internal/llm/fakeserver"
	"reppu/internal/modes/modestest"
)

// buildBinary builds reppu into a temp dir once per test.
func buildBinary(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	bin := filepath.Join(t.TempDir(), "reppu")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func call(name string, args map[string]any) fakeserver.Call {
	b, _ := json.Marshal(args)
	return fakeserver.Call{Name: name, Args: string(b)}
}

func setupEnv(t *testing.T, url string, extraAllow []string) []string {
	t.Helper()
	xdg := t.TempDir()
	cfgDir := filepath.Join(xdg, "config", "reppu")
	os.MkdirAll(cfgDir, 0o700)
	modestest.Install(t, filepath.Join(cfgDir, "modes"))
	cfg := map[string]any{
		"default_backend": "fake",
		"session_titles":  false,
		"backends":        map[string]any{"fake": map[string]any{"url": url, "model": "auto", "tools": true, "schema": true, "effort": true, "start_hint": "fake-serve"}},
	}
	if extraAllow != nil {
		cfg["approval"] = map[string]any{"allow": extraAllow,
			"always_ask": []string{"rm", "git push", "git reset", "git checkout", "sudo", "curl", "wget", "ssh", "dd", "mkfs"},
			"sandbox":    "landlock"}
	}
	b, _ := json.Marshal(cfg)
	os.WriteFile(filepath.Join(cfgDir, "config.json"), b, 0o600)
	env := os.Environ()
	return append(env, "XDG_CONFIG_HOME="+filepath.Join(xdg, "config"), "XDG_STATE_HOME="+filepath.Join(xdg, "state"),
		"XDG_CACHE_HOME="+filepath.Join(xdg, "cache"), "NO_COLOR=1")
}

// Smoke run: -p mode creates a tiny Go program, builds it and runs it.
func TestSmokePrintMode(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeserver.New(t,
		fakeserver.Response{Reasoning: "plan", Calls: []fakeserver.Call{
			call("write", map[string]any{"path": "go.mod", "content": "module tiny\n\ngo 1.22\n"}),
			call("write", map[string]any{"path": "main.go", "content": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"tiny ok\") }\n"}),
		}},
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "go build -o tiny . && ./tiny"})}},
		fakeserver.Response{Content: "Built and ran tiny: it prints tiny ok."},
	)
	allow := []string{"ls", "cat", "go build", "go vet", "./tiny"}
	env := setupEnv(t, srv.BaseURL(), allow)
	proj := t.TempDir()
	cmd := exec.Command(bin, "-C", proj, "--mode", "code", "-p", "create a tiny Go program, build it and run it")
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("reppu -p failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Built and ran tiny") {
		t.Fatalf("stdout: %s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "run go build -o tiny . && ./tiny → ok") {
		t.Fatalf("stderr: %s\nlast request: %s", stderr.String(), srv.RawBodies[len(srv.RawBodies)-1])
	}
	tm := ""
	for _, m := range fakeserver.Messages(srv.Last()) {
		if m["role"] == "tool" {
			tm += m["content"].(string) + "\n"
		}
	}
	if !strings.Contains(tm, "tiny ok") {
		t.Fatalf("tool results: %s", tm)
	}
	if _, err := os.Stat(filepath.Join(proj, "tiny")); err != nil {
		t.Fatal("binary not built")
	}
	// The session transcript exists with private permissions.
	ents, _ := os.ReadDir(filepath.Join(proj, ".reppu", "sessions"))
	if len(ents) != 1 {
		t.Fatalf("sessions: %v", ents)
	}
	st, _ := os.Stat(filepath.Join(proj, ".reppu", "sessions", ents[0].Name()))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("transcript mode %v", st.Mode())
	}
}

// Interactive flow through non-TTY stdin without a controlling terminal: the
// approval prompt is answered "no" and the next line is a task, not an
// answer ("add tests" must not become [a]lways).
func TestSmokeInteractivePipe(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeserver.New(t,
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "mkdir -p out && echo made > out/x.txt"})}},
		fakeserver.Response{Content: "Could not create out/x.txt."},
		fakeserver.Response{Content: "Tests added."},
	)
	env := setupEnv(t, srv.BaseURL(), nil)
	proj := t.TempDir()
	cmd := exec.Command(bin, "-C", proj, "--mode", "code")
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no /dev/tty
	cmd.Stdin = strings.NewReader("/help\nmake a file\nadd tests\n/diff\n/session\n/mode story\n/quit\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exit: %v\n%s", err, out)
	}
	s := string(out)
	for _, want := range []string{"/mode [NAME]", "In code mode: agent with file and command tools", "no terminal to ask", "Could not create out/x.txt.", "Tests added.", "requests 3", "mode story"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, "out", "x.txt")); err == nil {
		t.Fatal("command ran without approval")
	}
	if got := fakeserver.LastUserContent(srv.Last()); got != "add tests" {
		t.Fatalf("last task = %q", got)
	}
}

func TestExitCodes(t *testing.T) {
	bin := buildBinary(t)
	run := func(env []string, args ...string) (int, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, _ := cmd.CombinedOutput()
		return cmd.ProcessState.ExitCode(), string(out)
	}
	env := setupEnv(t, "http://127.0.0.1:1/v1", nil)
	if code, _ := run(env, "--bogus"); code != 2 {
		t.Errorf("usage error exit %d", code)
	}
	if code, _ := run(env, "-p"); code != 2 {
		t.Errorf("-p without task exit %d", code)
	}
	if code, out := run(env, "--version"); code != 0 || !strings.HasPrefix(out, "reppu ") {
		t.Errorf("version: %d %s", code, out)
	}
	code, out := run(env, "-C", t.TempDir(), "-p", "hello")
	if code != 3 || !strings.Contains(out, "fake is not running at 127.0.0.1:1. Start it with: fake-serve") {
		t.Errorf("unreachable: %d %s", code, out)
	}
	if code, _ := run(env, "--mode", "poetry"); code != 2 {
		t.Errorf("bad mode exit %d", code)
	}
}

// SIGTERM while a command runs: reppu stops the command's process group
// (it does not get the signal itself) before exiting.
func TestSigtermKillsRunningCommand(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeserver.New(t,
		fakeserver.Response{Calls: []fakeserver.Call{call("bash", map[string]any{"command": "echo $$ > pid.txt; sleep 60"})}},
	)
	allow := []string{"ls", "cat", "echo", "sleep", "go build", "go test"}
	env := setupEnv(t, srv.BaseURL(), allow)
	proj := t.TempDir()
	cmd := exec.Command(bin, "-C", proj, "--mode", "code")
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, _ := cmd.StdinPipe()
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdin.Write([]byte("run the slow thing\n"))
	pidFile := filepath.Join(proj, "pid.txt")
	var pid int
	for i := 0; i < 200 && pid == 0; i++ {
		time.Sleep(25 * time.Millisecond)
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	if pid == 0 {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("command did not start:\n%s", out.String())
	}
	cmd.Process.Signal(syscall.SIGTERM)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("reppu did not exit on SIGTERM")
	}
	for i := 0; ; i++ {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			break
		}
		if i > 100 {
			syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatalf("command %d outlived reppu", pid)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestModeCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "cfg"))
	good := filepath.Join(dir, "tiny.reppu.yaml")
	os.WriteFile(good, []byte("description: tiny\ninput:\n  steps:\n    - info: hi\n"), 0o600)
	bad := filepath.Join(dir, "bad.reppu.yaml")
	os.WriteFile(bad, []byte("description: bad\n"), 0o600)
	var out, errOut strings.Builder
	if code := modeMain([]string{"check", good, bad}, strings.NewReader(""), &out, &errOut); code != 1 ||
		!strings.Contains(out.String(), "✓") || !strings.Contains(errOut.String(), "input: is missing") {
		t.Fatalf("check: %d %q %q", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := modeMain([]string{"add", good}, strings.NewReader("n\n"), &out, &errOut); code != 1 || !strings.Contains(out.String(), "nothing installed") {
		t.Fatalf("add declined: %d %q", code, out.String())
	}
	if code := modeMain([]string{"add", good}, strings.NewReader("y\n"), &out, &errOut); code != 0 {
		t.Fatalf("add: %d %q %q", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "cfg", "reppu", "modes", "tiny.reppu.yaml")); err != nil {
		t.Fatal(err)
	}
	if code := modeMain([]string{"add", "-y", good}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "--replace") {
		t.Fatalf("add over existing with -y: %d %q", code, errOut.String())
	}
	if code := modeMain([]string{"add", "-y", "--replace", "-n", "other", good}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("add as other: %d %q", code, errOut.String())
	}
}
