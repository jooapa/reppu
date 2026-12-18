package llm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
)

// MaxLine is the longest SSE line accepted.
const MaxLine = 1 << 20

// ErrLineTooLong is returned for SSE lines over MaxLine.
var ErrLineTooLong = errors.New("sse line longer than 1 MiB")

// ReadSSE reads Server-Sent Events from r and calls fn with each data
// payload. It handles \r\n, comment lines, multi-line data and lines split
// across reads. It stops at "data: [DONE]" or EOF.
func ReadSSE(r io.Reader, fn func(data []byte) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var data []byte
	have := false
	flush := func() error {
		if !have {
			return nil
		}
		d := data
		data, have = nil, false
		return fn(d)
	}
	for {
		line, err := readLine(br)
		if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
			if errors.Is(err, io.EOF) {
				return flush()
			}
			return err
		}
		switch {
		case len(line) == 0:
			if e := flush(); e != nil {
				return e
			}
		case line[0] == ':':
			// comment
		default:
			field, value, _ := bytes.Cut(line, []byte(":"))
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
			if string(field) == "data" {
				if bytes.Equal(value, []byte("[DONE]")) {
					if e := flush(); e != nil {
						return e
					}
					return nil
				}
				if have {
					data = append(data, '\n')
				}
				data = append(data, value...)
				have = true
			}
		}
		if errors.Is(err, io.EOF) {
			return flush()
		}
	}
}

// readLine reads one line without its terminator (\n or \r\n).
func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, isPrefix, err := br.ReadLine()
		buf = append(buf, part...)
		if len(buf) > MaxLine {
			return nil, ErrLineTooLong
		}
		if err != nil {
			return buf, err
		}
		if !isPrefix {
			return buf, nil
		}
	}
}

// chunk is one streamed completion chunk.
type chunk struct {
	Choices []struct {
		Delta struct {
			Role             string `json:"role"`
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Event is one incremental piece of a streamed response.
type Event struct {
	Reasoning string // thinking text delta
	Content   string // answer text delta
	ToolStart string // name of a tool call that just started
	ToolArgs  int    // bytes of tool arguments received in this event
}

// Accumulator assembles a streamed response from chunks.
type Accumulator struct {
	Content      string
	Reasoning    string
	FinishReason string
	Usage        *Usage
	calls        map[int]*ToolCall
	reasonBuf    []byte
	contentBuf   []byte
	argBufs      map[int][]byte
}

// Feed parses one SSE data payload and returns the event it produced.
func (a *Accumulator) Feed(data []byte) (Event, error) {
	var c chunk
	if err := json.Unmarshal(data, &c); err != nil {
		return Event{}, fmt.Errorf("bad stream chunk: %w", err)
	}
	if c.Error != nil {
		return Event{}, fmt.Errorf("server error: %s", c.Error.Message)
	}
	if c.Usage != nil {
		u := *c.Usage
		a.Usage = &u
	}
	var ev Event
	if len(c.Choices) == 0 {
		return ev, nil
	}
	ch := c.Choices[0]
	d := ch.Delta
	if d.ReasoningContent != "" {
		ev.Reasoning = d.ReasoningContent
	} else if d.Reasoning != "" {
		ev.Reasoning = d.Reasoning
	}
	if ev.Reasoning != "" {
		a.reasonBuf = append(a.reasonBuf, ev.Reasoning...)
	}
	if d.Content != "" {
		ev.Content = d.Content
		a.contentBuf = append(a.contentBuf, d.Content...)
	}
	for _, tc := range d.ToolCalls {
		if a.calls == nil {
			a.calls = map[int]*ToolCall{}
			a.argBufs = map[int][]byte{}
		}
		call, ok := a.calls[tc.Index]
		if !ok {
			call = &ToolCall{Type: "function"}
			a.calls[tc.Index] = call
		}
		if tc.ID != "" {
			call.ID = tc.ID
		}
		if tc.Function.Name != "" {
			if call.Function.Name == "" {
				ev.ToolStart = tc.Function.Name
			}
			call.Function.Name += tc.Function.Name
		}
		a.argBufs[tc.Index] = append(a.argBufs[tc.Index], tc.Function.Arguments...)
		ev.ToolArgs += len(tc.Function.Arguments)
	}
	if ch.FinishReason != nil && *ch.FinishReason != "" {
		a.FinishReason = *ch.FinishReason
	}
	return ev, nil
}

// ContentSoFar returns the answer text received so far.
func (a *Accumulator) ContentSoFar() string { return string(a.contentBuf) }

// Finish returns the final content, reasoning and ordered tool calls.
func (a *Accumulator) Finish() {
	a.Content = string(a.contentBuf)
	a.Reasoning = string(a.reasonBuf)
}

// ToolCalls returns the assembled tool calls ordered by index.
func (a *Accumulator) ToolCalls() []ToolCall {
	idx := make([]int, 0, len(a.calls))
	for i := range a.calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	out := make([]ToolCall, 0, len(idx))
	for n, i := range idx {
		c := *a.calls[i]
		c.Function.Arguments = string(a.argBufs[i])
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", n)
		}
		if c.Function.Arguments == "" {
			c.Function.Arguments = "{}"
		}
		out = append(out, c)
	}
	return out
}
