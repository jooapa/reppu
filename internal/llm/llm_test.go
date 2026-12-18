package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"reppu/internal/llm/fakeserver"
)

func parseAll(t *testing.T, r io.Reader) (*Accumulator, []Event) {
	t.Helper()
	var acc Accumulator
	var evs []Event
	err := ReadSSE(r, func(d []byte) error {
		ev, err := acc.Feed(d)
		evs = append(evs, ev)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	acc.Finish()
	return &acc, evs
}

func TestRecordedToolCall(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "testdata", "toolcall.sse"))
	if err != nil {
		t.Skip("recorded stream not available:", err)
	}
	defer f.Close()
	acc, _ := parseAll(t, iotest.OneByteReader(f))
	calls := acc.ToolCalls()
	if len(calls) != 1 || calls[0].Function.Name != "read" || !strings.Contains(calls[0].Function.Arguments, `"path"`) {
		t.Fatalf("calls = %+v", calls)
	}
	if acc.FinishReason != "tool_calls" || acc.Usage == nil || acc.Usage.PromptTokens == 0 {
		t.Fatalf("finish=%q usage=%+v", acc.FinishReason, acc.Usage)
	}
	if !strings.HasPrefix(calls[0].ID, "call_") {
		t.Fatalf("id = %q", calls[0].ID)
	}
}

func TestRecordedReasoning(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "testdata", "reasoning.sse"))
	if err != nil {
		t.Skip("recorded stream not available:", err)
	}
	defer f.Close()
	acc, _ := parseAll(t, iotest.HalfReader(f))
	if acc.Reasoning == "" || acc.Content == "" || acc.FinishReason != "stop" {
		t.Fatalf("reasoning=%q content=%q finish=%q", acc.Reasoning, acc.Content, acc.FinishReason)
	}
}

func TestSSEEdgeCases(t *testing.T) {
	stream := ": keep-alive comment\r\n\r\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\r\n\r\n" +
		"data: {\"choices\":[]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"reasoning\":\"hmm\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n" +
		"data:{\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"b\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":\"\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"pa\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"th\\\":\\\"x\\\"}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"AFTER DONE\"}}]}\n\n"
	acc, _ := parseAll(t, iotest.OneByteReader(strings.NewReader(stream)))
	if acc.Content != "Hello" || acc.Reasoning != "hmm" {
		t.Fatalf("content=%q reasoning=%q", acc.Content, acc.Reasoning)
	}
	calls := acc.ToolCalls()
	if len(calls) != 2 || calls[0].Function.Name != "read" || calls[0].Function.Arguments != `{"path":"x"}` || calls[1].Function.Arguments != "{}" {
		t.Fatalf("calls = %+v", calls)
	}
	if acc.Usage != nil {
		t.Fatal("expected missing usage to stay nil")
	}
}

func TestSSENoTrailingNewline(t *testing.T) {
	acc, _ := parseAll(t, strings.NewReader(`data: {"choices":[{"delta":{"content":"x"}}]}`))
	if acc.Content != "x" {
		t.Fatalf("got %q", acc.Content)
	}
}

func TestSSELineTooLong(t *testing.T) {
	big := "data: " + strings.Repeat("a", MaxLine+10) + "\n\n"
	err := ReadSSE(strings.NewReader(big), func([]byte) error { return nil })
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("err = %v", err)
	}
}

func TestSSEBadJSON(t *testing.T) {
	var acc Accumulator
	err := ReadSSE(strings.NewReader("data: {nope\n\n"), func(d []byte) error { _, e := acc.Feed(d); return e })
	if err == nil {
		t.Fatal("expected error")
	}
}

func newTestClient(srv *httptest.Server) *Client {
	hp := strings.TrimPrefix(srv.URL, "http://")
	c := NewClient("test", srv.URL+"/v1", "m", "start-it", 2*time.Second, []string{hp})
	c.RetryDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	return c
}

func TestStreamAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12,\"prompt_tokens_details\":{\"cached_tokens\":9}}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := newTestClient(srv)
	var got string
	res, err := c.Stream(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}}, func(ev Event) error {
		got += ev.Content
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "hi" || res.Usage.CacheRatio() != 0.9 || res.FinishReason != "stop" {
		t.Fatalf("got=%q res=%+v", got, res)
	}
}

func TestStall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	c := newTestClient(srv)
	c.StallTimeout = 200 * time.Millisecond
	res, err := c.Stream(context.Background(), Request{}, nil)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("err = %v", err)
	}
	if res == nil || res.Content != "hi" {
		t.Fatalf("partial = %+v", res)
	}
}

func TestCancelKeepsPartial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := newTestClient(srv)
	ctx, cancel := context.WithCancel(context.Background())
	res, err := c.Stream(ctx, Request{}, func(ev Event) error {
		if ev.Content != "" {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || res.Content != "part" || !res.Cancelled {
		t.Fatalf("err=%v res=%+v", err, res)
	}
}

func TestHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("e", 2000), 500)
	}))
	defer srv.Close()
	_, err := newTestClient(srv).Stream(context.Background(), Request{}, nil)
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 500 || len(he.Body) > 500 {
		t.Fatalf("err = %v", err)
	}
}

func TestUnreachableWithRetries(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	c := NewClient("local", "http://"+addr+"/v1", "m", "start-my-server", time.Second, []string{addr})
	c.RetryDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	start := time.Now()
	_, err := c.Stream(context.Background(), Request{}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v", err)
	}
	want := "local is not running at " + addr + ". Start it with: start-my-server"
	if ue.Error() != want {
		t.Fatalf("msg = %q", ue.Error())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("too slow")
	}
}

func TestDialRestriction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := NewClient("x", srv.URL+"/v1", "m", "", time.Second, []string{"127.0.0.1:1"})
	_, err := c.Models(context.Background())
	if !errors.Is(err, ErrDialBlocked) {
		t.Fatalf("err = %v", err)
	}
}

func TestHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:8080/v1": "127.0.0.1:8080", "http://localhost/v1": "localhost:80", "https://h/v1": "h:443",
	} {
		if got, _ := HostPort(in); got != want {
			t.Errorf("%s: %s want %s", in, got, want)
		}
	}
}

func TestCapsCache(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "caps.json")
	c := LoadCapsCache(p)
	c.Entries[CapsKey("u", "m")] = Caps{Model: "m", Tools: true}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if !LoadCapsCache(p).Entries[CapsKey("u", "m")].Tools {
		t.Fatal("not persisted")
	}
}

func TestProbes(t *testing.T) {
	srv := fakeserver.New(t,
		fakeserver.Response{Calls: []fakeserver.Call{{Name: "ping", Args: `{"x":1}`}}},
		fakeserver.Response{Content: "I cannot call tools."},
	)
	c := NewClient("fake", srv.BaseURL(), "auto", "", time.Second, []string{srv.HostPort()})
	c.SendEffort = true
	model, maxLen, err := c.ResolveModel(context.Background())
	if err != nil || model != "fake-model" || maxLen != 32768 {
		t.Fatalf("resolve: %s %d %v", model, maxLen, err)
	}
	if ok, err := c.ProbeTools(context.Background()); !ok || err != nil {
		t.Fatalf("tools probe: %v %v", ok, err)
	}
	req := srv.Last()
	if req["tool_choice"] != "required" || req["max_tokens"].(float64) != 64 || req["reasoning_effort"] != "off" || req["stream"] != false {
		t.Fatalf("tools probe request: %v", req)
	}
	if ok, _ := c.ProbeTools(context.Background()); ok {
		t.Fatal("text answer counted as tool support")
	}
	// Probes stay cheap.
	for _, b := range srv.RawBodies {
		if len(b) > 900 {
			t.Fatalf("probe request too large: %d bytes", len(b))
		}
	}
}
