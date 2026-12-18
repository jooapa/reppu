// Package content runs mode files (the steps of their commands) and keeps
// the shared project memory.
package content

import (
	"context"

	"reppu/internal/llm"
)

// Backend is the part of the LLM client content modes need.
type Backend interface {
	Stream(ctx context.Context, req llm.Request, onEvent func(llm.Event) error) (*llm.Result, error)
}

// UI is what content modes need from the terminal.
type UI interface {
	Stream(s string)                      // answer text as it arrives
	Info(s string)                        // dim status line
	Warn(s string)                        // warning line
	Confirm(q string) bool                // yes/no question
	Busy(label string, tokens func() int) // show a spinner until the next output
	Done(res *llm.Result, label string)   // stats after a request
	EditFile(path string) error           // open $EDITOR
	Choose(q string, keys string) rune    // single-key choice
}
