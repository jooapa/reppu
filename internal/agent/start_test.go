package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"reppu/internal/config"
	"reppu/internal/discover"
)

func TestStartAndStopServer(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["srv"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse,
		Start: "echo started; exec sleep 60", OnExit: "stop"}
	if err := h.app.startAndConnect(context.Background(), "srv"); err != nil {
		t.Fatal(err)
	}
	s := h.app.started["srv"]
	if s == nil || !s.running() || h.app.BackendName != "srv" {
		t.Fatalf("not started/connected: %+v %s", s, h.app.BackendName)
	}
	time.Sleep(100 * time.Millisecond)
	if data, _ := os.ReadFile(s.log); !strings.Contains(string(data), "started") {
		t.Fatalf("log: %q", data)
	}
	h.app.serverOnExit() // on_exit: stop
	if s.running() {
		t.Fatal("still running after on_exit stop")
	}
}

func TestStartCommandFails(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["dead"] = config.Backend{URL: "http://127.0.0.1:1/v1", Model: "auto", Start: "echo boom >&2; exit 3"}
	err := h.app.startServer(context.Background(), "dead")
	if err == nil || !strings.Contains(err.Error(), "exited") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if err := h.app.startServer(context.Background(), "fake"); err == nil || !strings.Contains(err.Error(), "no start command") {
		t.Fatalf("no start command: %v", err)
	}
}

func TestStopOnlyOwnServers(t *testing.T) {
	h := newHarness(t, hopt{})
	err := h.app.backendStartStop(context.Background(), "stop", "fake")
	if err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("err %v", err)
	}
	b := h.cfg.Backends["fake"]
	b.OnExit = "stop"
	h.cfg.Backends["fake"] = b
	h.app.serverOnExit() // nothing to stop, no panic
}

func TestSleepServer(t *testing.T) {
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sleep" {
			n.Add(1)
		}
	}))
	defer ts.Close()
	h := newHarness(t, hopt{})
	h.cfg.Backends["s"] = config.Backend{URL: ts.URL + "/v1", Model: "m", OnExit: "sleep"}
	h.cfg.Backends["unused"] = config.Backend{URL: ts.URL + "/v1", Model: "m", OnExit: "sleep"}
	h.app.used["s"] = true
	h.app.serverOnExit()
	h.app.serverOnExit() // once only
	if n.Load() != 1 {
		t.Fatalf("sleep requests: %d, want 1 (only the used backend, once)", n.Load())
	}
}

func TestModelCommand(t *testing.T) {
	h := newHarness(t, hopt{})
	stubServers(t, []discover.Server{{Name: "fake", Kind: "fake", Model: "fake-model"}})
	h.cfg.Backends["other"] = config.Backend{URL: "http://127.0.0.1:1/v1", Model: "big-model", Start: "true"}
	if err := h.app.modelCommand(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	out := h.output()
	for _, want := range []string{"1  fake-model  fake · 32K context  (current)", "2  big-model   other · not running · starts with: true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list lacks %q:\n%s", want, out)
		}
	}
	if err := h.app.modelCommand(context.Background(), "1"); err != nil { // the current one: nothing to do
		t.Fatal(err)
	}
	if err := h.app.modelCommand(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("err %v", err)
	}
}

func TestSwitchReleasesOld(t *testing.T) {
	for _, keep := range []bool{false, true} {
		h := newHarness(t, hopt{})
		a := config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "exec sleep 60", OnExit: "stop"}
		if keep {
			a.OnSwitch = "keep"
		}
		h.cfg.Backends["a"] = a
		h.cfg.Backends["b"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "exec sleep 60", OnExit: "stop"}
		if err := h.app.startAndConnect(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		if err := h.app.switchTo(context.Background(), modelChoice{backend: "b"}); err != nil {
			t.Fatal(err)
		}
		if h.app.BackendName != "b" || h.app.started["b"] == nil {
			t.Fatalf("not on b: %s", h.app.BackendName)
		}
		if running := h.app.started["a"].running(); running != keep {
			t.Fatalf("keep=%v: a running=%v", keep, running)
		}
		h.app.serverOnExit()
	}
}

func TestStopCurrent(t *testing.T) {
	h := newHarness(t, hopt{})
	// Not started by Reppu and no /sleep (the fake server answers 404).
	if err := h.app.stopCurrent(context.Background()); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("err %v", err)
	}
	h.cfg.Backends["s"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "exec sleep 60"}
	if err := h.app.startAndConnect(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
	if err := h.app.stopCurrent(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.app.started["s"].running() || h.app.Client != nil {
		t.Fatal("still running or connected")
	}
}

func TestContextWarning(t *testing.T) {
	h := newHarness(t, hopt{})
	h.app.Agent.Eng.Budget = 1000
	h.app.Agent.Eng.Summary = strings.Repeat("word ", 900)
	if l := h.app.ctxLabel(); !strings.Contains(l, "%)") {
		t.Fatalf("label %q", l)
	}
	h.app.warnContext()
	h.app.warnContext() // once
	if c := strings.Count(h.output(), "context is"); c != 1 {
		t.Fatalf("warnings: %d\n%s", c, h.output())
	}
}

func TestLogCommand(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["srv"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse,
		Start: "echo first; echo second; exec sleep 60", OnExit: "stop"}
	if err := h.app.startAndConnect(context.Background(), "srv"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := h.app.logCommand(context.Background(), "1"); err != nil {
		t.Fatal(err)
	}
	if out := h.output(); !strings.Contains(out, "log of srv") || !strings.Contains(out, "second") || strings.Contains(out, "first\n") {
		t.Fatalf("output:\n%s", out)
	}
	// A configured log file, for a server Reppu did not start.
	lf := filepath.Join(t.TempDir(), "fake.log")
	os.WriteFile(lf, []byte("from the file\n"), 0o600)
	b := h.cfg.Backends["fake"]
	b.Log = lf
	h.cfg.Backends["fake"] = b
	if err := h.app.logCommand(context.Background(), "fake"); err != nil || !strings.Contains(h.output(), "from the file") {
		t.Fatalf("configured log: %v\n%s", err, h.output())
	}
	if err := h.app.logCommand(context.Background(), "nosuch"); err == nil {
		t.Fatal("unknown backend accepted")
	}
	h.app.serverOnExit()
}

func TestExitStopsStartedServerByDefault(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["d"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "exec sleep 60"}
	if err := h.app.startAndConnect(context.Background(), "d"); err != nil {
		t.Fatal(err)
	}
	h.app.serverOnExit() // no on_exit set: stop
	if h.app.started["d"].running() {
		t.Fatal("a server Reppu started outlived it")
	}
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 150; i++ {
		if !alive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("pid %d still running", pid)
}

func TestKeepAndAdoptServer(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["k"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "echo hello from k; exec sleep 60"}
	if err := h.app.startAndConnect(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	pid := h.app.started["k"].pid
	if pid <= 0 {
		t.Fatal("no server pid")
	}
	h.app.keep = map[string]bool{"k": true}
	h.app.serverOnExit()
	time.Sleep(300 * time.Millisecond)
	if !alive(pid) {
		t.Fatal("the kept server stopped")
	}
	// The next reppu takes it over: log, stop and all.
	h.app.started, h.app.keep, h.app.exited = nil, nil, false
	h.app.adoptServers()
	s := h.app.started["k"]
	if s == nil || !s.adopted || s.pid != pid || !s.running() {
		t.Fatalf("not adopted: %+v", s)
	}
	if _, err := os.Stat(h.app.keptFile("k")); !os.IsNotExist(err) {
		t.Fatal("the record of the kept server was not removed")
	}
	if err := h.app.logCommand(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if out := h.output(); !strings.Contains(out, "hello from k") {
		t.Fatalf("log of the adopted server:\n%s", out)
	}
	h.app.serverOnExit() // not kept this time: stopped
	waitGone(t, pid)
}

func TestServerStopsWhenReppuDies(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["d"] = config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapFalse, Start: "exec sleep 60"}
	if err := h.app.startAndConnect(context.Background(), "d"); err != nil {
		t.Fatal(err)
	}
	pid := h.app.started["d"].pid
	h.app.started["d"].ctl.Close() // what the kernel does when Reppu dies
	waitGone(t, pid)
}

func TestStaleKeptRecordIgnored(t *testing.T) {
	h := newHarness(t, hopt{})
	h.cfg.Backends["x"] = config.Backend{URL: h.srv.BaseURL(), Start: "true"}
	os.MkdirAll(h.app.serversDir(), 0o700)
	// The pid exists (this test) but its start time does not match.
	os.WriteFile(h.app.keptFile("x"), []byte(fmt.Sprintf(`{"pid":%d,"pgid":%d,"start_time":"1"}`, os.Getpid(), os.Getpid())), 0o600)
	h.app.adoptServers()
	if h.app.started["x"] != nil {
		t.Fatal("adopted a process that is not the server")
	}
}
