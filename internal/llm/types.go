// Package llm is a minimal OpenAI-compatible Chat Completions client with an
// SSE stream parser, a capability probe and a dial-restricted transport.
package llm

import "encoding/json"

// Message is one chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall is a function call requested by the model.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall holds the function name and its JSON arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool is a tool definition sent in the request.
type Tool struct {
	Type     string      `json:"type"`
	Function ToolFuncDef `json:"function"`
}

// ToolFuncDef describes a function tool.
type ToolFuncDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// StreamOptions controls usage reporting in streams.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// Request is a chat completion request. Only the fields Reppu uses are present.
type Request struct {
	Model           string         `json:"model"`
	Messages        []Message      `json:"messages"`
	MaxTokens       int            `json:"max_tokens,omitempty"`
	Temperature     *float64       `json:"temperature,omitempty"`
	Stop            []string       `json:"stop,omitempty"`
	Stream          bool           `json:"stream"`
	StreamOptions   *StreamOptions `json:"stream_options,omitempty"`
	Tools           []Tool         `json:"tools,omitempty"`
	ToolChoice      any            `json:"tool_choice,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
}

// Usage is the token accounting reported by the server.
type Usage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// CacheRatio is cached_tokens / prompt_tokens, or 0.
func (u Usage) CacheRatio() float64 {
	if u.PromptTokens == 0 {
		return 0
	}
	return float64(u.PromptTokensDetails.CachedTokens) / float64(u.PromptTokens)
}

// Float returns a pointer to f, for optional request fields.
func Float(f float64) *float64 { return &f }
