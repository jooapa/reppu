package agent

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reppu/internal/config"
	"reppu/internal/discover"
	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
)

func stubServers(t *testing.T, lists ...[]discover.Server) {
	t.Helper()
	old := findServers
	t.Cleanup(func() { findServers = old })
	findServers = func(context.Context, map[string]config.Backend) []discover.Server {
		l := lists[0]
		if len(lists) > 1 {
			lists = lists[1:]
		}
		return l
	}
}

func answers(lines ...string) func(string) (string, error) {
	return func(string) (string, error) {
		if len(lines) == 0 {
			return "", io.EOF
		}
		l := lines[0]
		lines = lines[1:]
		return l, nil
	}
}

func TestChooseServer(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: "hi"})
	found := discover.Server{Name: "llama-8080", Kind: "llama-server", Model: "/m/gemma.gguf", Context: 32768, Vision: llm.VisionYes, Found: true,
		Backend: config.Backend{URL: h.srv.BaseURL(), Model: "auto", Effort: config.CapTrue, Tools: config.CapTrue}}
	loading := found
	loading.Loading = true
	fake := discover.Server{Name: "fake", Kind: "server", Model: "fake-model", Backend: h.cfg.Backends["fake"]}
	stubServers(t, nil, []discover.Server{fake, loading}, []discover.Server{fake, found})
	// Nothing runs; then it is loading; an empty answer and a wrong number
	// choose nothing; then 2.
	if !h.app.chooseServer(context.Background(), answers("", "2", "", "7", "2")) {
		t.Fatal("quit")
	}
	if h.app.BackendName != "llama-8080" {
		t.Fatalf("chose %q", h.app.BackendName)
	}
	for _, want := range []string{"no AI server is running", "start-fake", "still loading", "llama-server · gemma.gguf · 32K context · images", "1 to 2"} {
		if !strings.Contains(h.output(), want) {
			t.Errorf("output lacks %q:\n%s", want, h.output())
		}
	}
	if err := h.app.Connect(context.Background(), h.app.BackendName); err != nil {
		t.Fatal(err)
	}
	if err := h.run("/backend 1"); err != nil || h.app.BackendName != "fake" {
		t.Fatalf("/backend 1: %v %s", err, h.app.BackendName)
	}
	if err := h.run("/backend 9"); err == nil || h.app.BackendName != "fake" {
		t.Fatalf("/backend 9: %v", err)
	}
	if h.app.chooseServer(context.Background(), answers("q")) {
		t.Fatal("q must quit")
	}
}

func TestImageReachesServerAndHistory(t *testing.T) {
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: "A cat."}, fakeserver.Response{Content: "Orange."},
		fakeserver.Response{Content: "Seen."}, fakeserver.Response{Content: "No picture."})
	png := "\x89PNG\r\n\x1a\n0000"
	os.WriteFile(filepath.Join(h.root, "my cat.png"), []byte(png), 0o600)
	if err := h.run("/mode chat"); err != nil {
		t.Fatal(err)
	}
	if err := h.run(`what is on @"my cat.png"?`); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(h.root, "my cat.png")) // the conversation keeps its copy
	if err := h.run("what colour?"); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(h.srv.Last())
	if strings.Count(string(body), "data:image/png;base64,") != 1 {
		t.Fatalf("the follow-up lost the image: %s", body)
	}
	if hist := chatHistory(h.app); len(hist) != 4 || llm.CountImages(hist[0].Content) != 1 || strings.Contains(hist[0].Content, "base64") {
		t.Fatalf("history: %+v", hist)
	}
	// Code mode attaches images too.
	os.WriteFile(filepath.Join(h.root, "b.png"), []byte(png+"b"), 0o600)
	h.run("/mode code")
	if err := h.run("look at @b.png"); err != nil {
		t.Fatal(err)
	}
	if body, _ = json.Marshal(h.srv.Last()); !strings.Contains(string(body), "data:image/png;base64,") {
		t.Fatal("no image in code mode")
	}
	// A model without vision gets no image, and the user is told.
	h.app.Env.NoImages, h.app.Client.Vision = true, llm.VisionNo
	if err := h.run("and @b.png"); err != nil {
		t.Fatal(err)
	}
	if body, _ = json.Marshal(h.srv.Last()); strings.Contains(string(body), "base64") || !strings.Contains(h.output(), "cannot see images") {
		t.Fatal("image sent to a model without vision")
	}
}
