// Package fakeserver is a test-only OpenAI-compatible server that replays
// scripted streaming responses, so the agent loop can be tested end to end
// without a model.
package fakeserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Call is a scripted tool call.
type Call struct {
	Name string
	Args string // JSON arguments
}

// Response is one scripted completion.
type Response struct {
	Reasoning string
	Content   string
	Calls     []Call
	Finish    string // default: "tool_calls" if Calls, else "stop"
	Prompt    int    // usage.prompt_tokens (default: computed from request size)
	Cached    int    // usage.prompt_tokens_details.cached_tokens (default: computed prefix)
	NoUsage   bool
	Raw       string // if set, written verbatim as the SSE body
	Status    int    // if set, return this HTTP status with Content as body
	// ChunkDelay, if set, pauses after each streamed chunk (for cancel tests).
	ChunkDelay time.Duration
	// Func, if set, computes the response from the request.
	Func func(req map[string]any) Response
}

// Server is a scripted fake backend.
type Server struct {
	*httptest.Server
	mu        sync.Mutex
	script    []Response
	Requests  []map[string]any // decoded request bodies
	RawBodies [][]byte
	lastBody  []byte
	// Default is used when the script is exhausted.
	Default *Response
	// Strict rejects requests (HTTP 400, like strict OpenAI-compatible
	// servers) whose tool results do not pair up with assistant tool calls.
	Strict bool
}

// ValidateToolPairs reports the first message that breaks the tool-call
// pairing rules: every assistant tool call needs a result before the next
// non-tool message, and every tool result needs a pending call.
func ValidateToolPairs(msgs []map[string]any) error {
	pending := map[string]bool{}
	var order []string
	for i, m := range msgs {
		role, _ := m["role"].(string)
		if role == "tool" {
			id, _ := m["tool_call_id"].(string)
			if !pending[id] {
				return fmt.Errorf("messages[%d]: tool result %q does not answer a pending tool call", i, id)
			}
			delete(pending, id)
			continue
		}
		if len(pending) > 0 {
			var missing []string
			for _, id := range order {
				if pending[id] {
					missing = append(missing, id)
				}
			}
			return fmt.Errorf("messages[%d]: tool calls %v have no tool result", i, missing)
		}
		pending, order = map[string]bool{}, nil
		if role == "assistant" {
			tcs, _ := m["tool_calls"].([]any)
			for _, tc := range tcs {
				tm, _ := tc.(map[string]any)
				id, _ := tm["id"].(string)
				pending[id] = true
				order = append(order, id)
			}
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("tool calls %v have no tool result", order)
	}
	return nil
}

// New starts a fake server with the given script.
func New(t testing.TB, script ...Response) *Server {
	s := &Server{script: script}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"object":"list","data":[{"id":"fake-model","object":"model","max_model_len":32768}]}`)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"status":"ok"}`) })
	mux.HandleFunc("/v1/chat/completions", s.chat)
	s.Server = httptest.NewServer(mux)
	if t != nil {
		t.Cleanup(s.Close)
	}
	return s
}

// URL returns the /v1 base URL.
func (s *Server) BaseURL() string { return s.Server.URL + "/v1" }

// HostPort returns the listener address.
func (s *Server) HostPort() string { return strings.TrimPrefix(s.Server.URL, "http://") }

// Push appends responses to the script.
func (s *Server) Push(rs ...Response) {
	s.mu.Lock()
	s.script = append(s.script, rs...)
	s.mu.Unlock()
}

// Remaining returns the number of unused scripted responses.
func (s *Server) Remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.script)
}

// Last returns the last decoded request.
func (s *Server) Last() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Requests) == 0 {
		return nil
	}
	return s.Requests[len(s.Requests)-1]
}

func commonPrefix(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	// Simulate a chat template: tools first, then messages, so the prefix
	// cache covers tools plus the shared start of the messages.
	var parts struct {
		Messages json.RawMessage `json:"messages"`
		Tools    json.RawMessage `json:"tools"`
	}
	_ = json.Unmarshal(body, &parts)
	templ := append(append([]byte{}, parts.Tools...), parts.Messages...)
	s.mu.Lock()
	strict := s.Strict
	s.mu.Unlock()
	if strict {
		if err := ValidateToolPairs(Messages(req)); err != nil {
			s.mu.Lock()
			s.Requests = append(s.Requests, req)
			s.RawBodies = append(s.RawBodies, body)
			s.mu.Unlock()
			http.Error(w, "invalid messages: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	s.mu.Lock()
	s.Requests = append(s.Requests, req)
	s.RawBodies = append(s.RawBodies, body)
	prev := s.lastBody
	s.lastBody = templ
	var resp Response
	if len(s.script) > 0 {
		resp = s.script[0]
		s.script = s.script[1:]
	} else if s.Default != nil {
		resp = *s.Default
	} else {
		resp = Response{Content: "(script exhausted)"}
	}
	s.mu.Unlock()
	if resp.Func != nil {
		resp = resp.Func(req)
	}
	if resp.Status != 0 {
		http.Error(w, resp.Content, resp.Status)
		return
	}
	prompt := resp.Prompt
	if prompt == 0 {
		prompt = len(templ)/4 + 1
	}
	cached := resp.Cached
	if cached == 0 && prev != nil {
		cached = commonPrefix(prev, templ) / 4
		if cached > prompt {
			cached = prompt
		}
	}
	stream, _ := req["stream"].(bool)
	if !stream {
		s.writeJSON(w, resp, prompt, cached)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	if resp.Raw != "" {
		io.WriteString(w, resp.Raw)
		return
	}
	send := func(delta map[string]any, finish any, usage any) {
		ch := map[string]any{"id": "chatcmpl-fake", "object": "chat.completion.chunk",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		if usage != nil {
			ch["usage"] = usage
		}
		b, _ := json.Marshal(ch)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
		if resp.ChunkDelay > 0 {
			select {
			case <-time.After(resp.ChunkDelay):
			case <-r.Context().Done():
			}
		}
	}
	send(map[string]any{"role": "assistant"}, nil, nil)
	completion := 0
	for _, piece := range split(resp.Reasoning, 7) {
		send(map[string]any{"reasoning_content": piece}, nil, nil)
		completion++
	}
	for _, piece := range split(resp.Content, 11) {
		send(map[string]any{"content": piece}, nil, nil)
		if r.Context().Err() != nil {
			return
		}
		completion++
	}
	for i, c := range resp.Calls {
		send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": fmt.Sprintf("call_%d_%d", len(s.Requests), i),
			"type": "function", "function": map[string]any{"name": c.Name, "arguments": ""}}}}, nil, nil)
		for _, piece := range split(c.Args, 9) {
			send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"arguments": piece}}}}, nil, nil)
			completion++
		}
	}
	finish := resp.Finish
	if finish == "" {
		finish = "stop"
		if len(resp.Calls) > 0 {
			finish = "tool_calls"
		}
	}
	var usage any
	if !resp.NoUsage {
		usage = map[string]any{"prompt_tokens": prompt, "completion_tokens": completion + 1, "total_tokens": prompt + completion + 1,
			"prompt_tokens_details": map[string]any{"cached_tokens": cached}}
	}
	send(map[string]any{}, finish, usage)
	io.WriteString(w, "data: [DONE]\n\n")
}

func (s *Server) writeJSON(w http.ResponseWriter, resp Response, prompt, cached int) {
	msg := map[string]any{"role": "assistant", "content": resp.Content}
	if resp.Reasoning != "" {
		msg["reasoning_content"] = resp.Reasoning
	}
	if len(resp.Calls) > 0 {
		var tcs []any
		for i, c := range resp.Calls {
			tcs = append(tcs, map[string]any{"id": fmt.Sprintf("call_%d", i), "type": "function",
				"function": map[string]any{"name": c.Name, "arguments": c.Args}})
		}
		msg["tool_calls"] = tcs
	}
	finish := resp.Finish
	if finish == "" {
		finish = "stop"
	}
	out := map[string]any{"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
		"usage": map[string]any{"prompt_tokens": prompt, "completion_tokens": 5, "total_tokens": prompt + 5,
			"prompt_tokens_details": map[string]any{"cached_tokens": cached}}}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func split(s string, n int) []string {
	var out []string
	r := []rune(s)
	for len(r) > 0 {
		k := min(n, len(r))
		out = append(out, string(r[:k]))
		r = r[k:]
	}
	return out
}

// Messages returns the messages array of request i.
func Messages(req map[string]any) []map[string]any {
	ms, _ := req["messages"].([]any)
	var out []map[string]any
	for _, m := range ms {
		if mm, ok := m.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// LastUserContent returns the content of the last user message.
func LastUserContent(req map[string]any) string {
	ms := Messages(req)
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i]["role"] == "user" {
			c, _ := ms[i]["content"].(string)
			return c
		}
	}
	return ""
}

// LastContent returns the content of the last message of any role.
func LastContent(req map[string]any) string {
	ms := Messages(req)
	if len(ms) == 0 {
		return ""
	}
	c, _ := ms[len(ms)-1]["content"].(string)
	return c
}
