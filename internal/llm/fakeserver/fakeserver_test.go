package fakeserver

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReplay(t *testing.T) {
	s := New(t, Response{Reasoning: "r", Content: "hello", Calls: []Call{{Name: "read", Args: `{"path":"a"}`}}})
	body := `{"model":"m","stream":true,"messages":[{"role":"user","content":"x"}]}`
	resp, err := http.Post(s.BaseURL()+"/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	out := string(data)
	for _, want := range []string{`"reasoning_content":"r"`, `"content":"hello"`, `"name":"read"`, `"finish_reason":"tool_calls"`, `"prompt_tokens"`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream missing %s", want)
		}
	}
	if s.Remaining() != 0 || len(s.Requests) != 1 || LastUserContent(s.Last()) != "x" {
		t.Fatal("bookkeeping")
	}
	// Exhausted script and non-streaming.
	resp, _ = http.Post(s.BaseURL()+"/chat/completions", "application/json", strings.NewReader(`{"stream":false,"messages":[]}`))
	var v map[string]any
	json.NewDecoder(resp.Body).Decode(&v)
	resp.Body.Close()
	if !strings.Contains(strings.ToLower(v["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)), "exhausted") {
		t.Fatal("exhausted response")
	}
	// Status responses.
	s.Push(Response{Status: 503, Content: "busy"})
	resp, _ = http.Post(s.BaseURL()+"/chat/completions", "application/json", strings.NewReader(`{}`))
	if resp.StatusCode != 503 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp, _ = http.Get(s.BaseURL() + "/models")
	data, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(data), "fake-model") {
		t.Fatal("models")
	}
}

func TestValidateToolPairs(t *testing.T) {
	call := func(id string) map[string]any { return map[string]any{"id": id} }
	ok := []map[string]any{
		{"role": "system"}, {"role": "user"},
		{"role": "assistant", "tool_calls": []any{call("a"), call("b")}},
		{"role": "tool", "tool_call_id": "a"}, {"role": "tool", "tool_call_id": "b"},
		{"role": "assistant"}, {"role": "user"},
	}
	if err := ValidateToolPairs(ok); err != nil {
		t.Fatal(err)
	}
	missing := append([]map[string]any(nil), ok[:4]...)
	missing = append(missing, map[string]any{"role": "user"})
	if err := ValidateToolPairs(missing); err == nil {
		t.Fatal("missing result accepted")
	}
	orphan := []map[string]any{{"role": "user"}, {"role": "assistant"}, {"role": "tool", "tool_call_id": "text_0"}}
	if err := ValidateToolPairs(orphan); err == nil {
		t.Fatal("orphan result accepted")
	}
}
