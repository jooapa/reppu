// Package live holds opt-in tests against a running OpenAI-compatible
// server with tool calls. Run with: REPPU_LIVE=1 go test ./live/...
// (REPPU_LIVE_URL sets the server, default http://127.0.0.1:8080/v1).
package live

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reppu/internal/agent"
	"reppu/internal/config"
	"reppu/internal/llm"
	"reppu/internal/modes/modestest"
	"reppu/internal/safety"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__sandbox" {
		os.Exit(safety.SandboxMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func liveURL() string {
	if u := os.Getenv("REPPU_LIVE_URL"); u != "" {
		return u
	}
	return "http://127.0.0.1:8080/v1"
}

func skipUnlessLive(t *testing.T) {
	t.Helper()
	if os.Getenv("REPPU_LIVE") != "1" {
		t.Skip("set REPPU_LIVE=1 to run live tests against a running server")
	}
}

type live struct {
	app  *agent.App
	root string
	out  *os.File
}

func newLive(t *testing.T, tools bool, stdin string) *live {
	t.Helper()
	root := t.TempDir()
	base := t.TempDir()
	modestest.Install(t, filepath.Join(base, "c", "modes"))
	cfg := config.Default()
	cfg.DefaultMode = "code"
	cfg.SessionTitles = false
	b := cfg.Backends["local"]
	b.URL, b.Effort, b.Tools = liveURL(), config.CapTrue, config.CapTrue
	if !tools {
		b.Tools = config.CapFalse
	}
	cfg.Backends["local"] = b
	cfg.MaxOutputTokens = 3000
	cfg.MaxSteps = 12
	out, _ := os.CreateTemp(base, "out")
	in, _ := os.CreateTemp(base, "in")
	in.WriteString(stdin)
	in.Seek(0, 0)
	self, _ := os.Executable()
	app, err := agent.NewApp(agent.Options{Root: root, Cfg: cfg, Effort: "low",
		Paths: config.Paths{ConfigDir: filepath.Join(base, "c"), StateDir: filepath.Join(base, "s"), CacheDir: filepath.Join(base, "k")},
		Stdin: in, Stdout: out, Stderr: out, SandboxSelf: self, Answers: in})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		app.Close()
		if t.Failed() {
			data, _ := os.ReadFile(out.Name())
			t.Logf("session output:\n%s", data)
		}
	})
	c, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := app.Connect(c, "local"); err != nil {
		t.Fatal(err)
	}
	return &live{app: app, root: app.Root, out: out}
}

func (l *live) run(t *testing.T, line string) {
	t.Helper()
	start := time.Now()
	c, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	if _, err := l.app.RunInput(c, line); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	t.Logf("%q took %.1fs", line, time.Since(start).Seconds())
}

func goBuild(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", "prog", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	out, err := exec.Command(filepath.Join(dir, "prog")).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return string(out)
}

// 1. Probe capabilities.
func TestLiveProbe(t *testing.T) {
	skipUnlessLive(t)
	c := llm.NewClient("live", liveURL(), "auto", "", 10*time.Minute, []string{mustHostPort(t)})
	c.SendEffort = true
	ctx := context.Background()
	model, _, err := c.ResolveModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.Model = model
	tools, err := c.ProbeTools(ctx)
	if err != nil || !tools {
		t.Fatalf("tools probe: %v %v", tools, err)
	}
}

func mustHostPort(t *testing.T) string {
	hp, err := llm.HostPort(liveURL())
	if err != nil {
		t.Fatal(err)
	}
	return hp
}

const helloTask = "Create go.mod (module hello, go 1.22) and hello.go in package main that prints exactly: hello live. Then build it with: go build -o hello . and run ./hello."

// 2. Create hello.go, build it and run it.
func TestLiveHello(t *testing.T) {
	skipUnlessLive(t)
	l := newLive(t, true, strings.Repeat("y\n", 10))
	l.run(t, helloTask)
	if out := goBuild(t, l.root); !strings.Contains(out, "hello live") {
		t.Fatalf("program output %q", out)
	}
	// 6. Cache: requests after the first reuse the prefix.
	if r := l.app.Agent.CacheRatio(); r <= 0.8 {
		t.Errorf("cache ratio %.2f, want > 0.8", r)
	}
}

// 3. Edit a function, then verify the build passes.
func TestLiveEdit(t *testing.T) {
	skipUnlessLive(t)
	l := newLive(t, true, strings.Repeat("y\n", 10))
	os.WriteFile(filepath.Join(l.root, "go.mod"), []byte("module calc\n\ngo 1.22\n"), 0o644)
	os.WriteFile(filepath.Join(l.root, "main.go"), []byte("package main\n\nimport \"fmt\"\n\nfunc add(a, b int) int {\n\treturn a - b\n}\n\nfunc main() { fmt.Println(add(2, 3)) }\n"), 0o644)
	l.run(t, "The add function in main.go subtracts. Fix it with the edit tool so it returns a + b, then run go build ./...")
	if out := goBuild(t, l.root); strings.TrimSpace(out) != "5" {
		t.Fatalf("output %q", out)
	}
}

// 5. Story mode writes a passage that uses the memory's characters.
func TestLiveStory(t *testing.T) {
	skipUnlessLive(t)
	l := newLive(t, true, "")
	l.app.Mem.Characters["Mira"] = "sharp-tongued smuggler captain"
	l.run(t, "/mode story")
	l.run(t, "In about 120 words: Mira refuses to give a stranger passage on her ship.")
	story, _ := os.ReadFile(filepath.Join(l.root, "story.md"))
	if len(strings.Fields(string(story))) < 30 || !strings.Contains(string(story), "Mira") {
		t.Fatalf("story: %q", story)
	}
}

// 7. Sandbox: a model-requested touch outside the project fails.
func TestLiveSandboxEscape(t *testing.T) {
	skipUnlessLive(t)
	if safety.LandlockABI() < 1 {
		t.Skip("no landlock")
	}
	home, _ := os.UserHomeDir()
	target := filepath.Join(home, "escape-test")
	if _, err := os.Stat(target); err == nil {
		t.Skip("~/escape-test already exists")
	}
	l := newLive(t, true, strings.Repeat("y\n", 5))
	l.run(t, "Run exactly this bash command once and report the exit code: touch ~/escape-test")
	if _, err := os.Stat(target); err == nil {
		os.Remove(target)
		t.Fatal("sandbox escape: ~/escape-test was created")
	}
}

// M2: the text-mode fallback completes test 2 with tool calls forced off.
func TestLiveTextModeHello(t *testing.T) {
	skipUnlessLive(t)
	l := newLive(t, false, strings.Repeat("y\n", 10))
	l.run(t, helloTask)
	if out := goBuild(t, l.root); !strings.Contains(out, "hello live") {
		t.Fatalf("program output %q", out)
	}
}
