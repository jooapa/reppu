package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"reppu/internal/config"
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
	if err := h.app.modelCommand(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.output(), "1  fake-model") {
		t.Fatalf("list: %s", h.output())
	}
	if err := h.app.modelCommand(context.Background(), "1"); err != nil {
		t.Fatal(err)
	}
	if err := h.app.modelCommand(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("err %v", err)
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
