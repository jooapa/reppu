// Package agent runs the coding agent loop, the interactive session and
// loop/repetition detection.
package agent

import (
	"encoding/json"
	"strings"

	"reppu/internal/content"
)

// LoopVerdict is the loop detector's decision for a tool call.
type LoopVerdict int

// Verdicts.
const (
	RunCall  LoopVerdict = iota // execute normally
	SkipCall                    // identical to the previous call: do not run
	StopTurn                    // third identical call in this turn: stop
)

// RepeatNote is the tool result injected for a skipped repeated call.
const RepeatNote = "You already did this; the result is above. Do something different or finish."

// EchoNote is injected when the model repeats earlier text.
const EchoNote = "Do not repeat earlier text. Do exactly what the latest user message asks."

// LoopDetector finds repeated tool calls within a turn. Calls count as
// identical when tool, arguments and the project state (number of file
// changes so far) are the same, so build-fix-build cycles are not flagged.
type LoopDetector struct {
	last   string
	counts map[string]int
}

// ResetTurn clears per-turn state.
func (d *LoopDetector) ResetTurn() {
	d.last = ""
	d.counts = map[string]int{}
}

func canonicalArgs(args string) string {
	var v any
	if json.Unmarshal([]byte(args), &v) != nil {
		return strings.TrimSpace(args)
	}
	b, _ := json.Marshal(v) // map keys are sorted
	return string(b)
}

// Check records a call and returns what to do with it. version is a counter
// of file changes made so far.
func (d *LoopDetector) Check(name, args string, version int) LoopVerdict {
	if d.counts == nil {
		d.counts = map[string]int{}
	}
	sig := name + "\x00" + canonicalArgs(args) + "\x00" + itoa(version)
	d.counts[sig]++
	prev := d.last
	d.last = sig
	if d.counts[sig] >= 3 {
		return StopTurn
	}
	if sig == prev {
		return SkipCall
	}
	return RunCall
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// EchoDetector compares new assistant text with earlier assistant messages.
type EchoDetector struct {
	past []map[string]bool
}

// Add records an assistant message.
func (e *EchoDetector) Add(text string) {
	if len(content.Words(text)) < 50 {
		return
	}
	e.past = append(e.past, content.Shingles(text))
	if len(e.past) > 200 {
		e.past = e.past[len(e.past)-200:]
	}
}

// Echoes reports whether text (over 200 words) shares at least 60% of its
// 8-word shingles with any earlier assistant message.
func (e *EchoDetector) Echoes(text string) bool {
	if len(content.Words(text)) <= 200 {
		return false
	}
	for _, p := range e.past {
		if content.Overlap(text, p) >= 0.6 {
			return true
		}
	}
	return false
}

// Runaway reports whether the last 400 characters of s contain the same
// substring of 50+ characters three times.
func Runaway(s string) bool {
	r := []rune(s)
	if len(r) < 150 {
		return false
	}
	if len(r) > 400 {
		r = r[len(r)-400:]
	}
	w := string(r)
	rs := []rune(w)
	for i := 0; i+50 <= len(rs); i++ {
		sub := string(rs[i : i+50])
		if lowDiversity(sub) {
			continue
		}
		if strings.Count(w, sub) >= 3 {
			return true
		}
	}
	return false
}

// lowDiversity skips separator lines and indentation runs.
func lowDiversity(s string) bool {
	seen := map[rune]bool{}
	for _, c := range s {
		seen[c] = true
		if len(seen) >= 8 {
			return false
		}
	}
	return true
}

// AutoEffort picks low for short concrete edits, high otherwise.
func AutoEffort(msg string) string {
	words := strings.Fields(msg)
	if len(words) >= 25 || len(words) == 0 {
		return "high"
	}
	verbs := []string{"rename", "change", "fix", "replace", "add", "remove", "delete", "edit", "update", "set", "move", "insert", "append", "bump", "make"}
	hasVerb := false
	for _, w := range words {
		lw := strings.Trim(strings.ToLower(w), ".,:;!?\"'`")
		for _, v := range verbs {
			if lw == v {
				hasVerb = true
			}
		}
	}
	if !hasVerb {
		return "high"
	}
	// A file name or a code symbol (identifier with a dot, underscore,
	// parentheses or mixed case).
	for _, w := range words {
		t := strings.Trim(w, ".,:;!?\"'`")
		if strings.Contains(t, ".") && len(t) > 2 && !strings.HasSuffix(t, ".") {
			return "low"
		}
		if strings.ContainsAny(t, "_()/") || strings.HasPrefix(w, "`") {
			return "low"
		}
		if hasInnerUpper(t) {
			return "low"
		}
	}
	return "high"
}

func hasInnerUpper(s string) bool {
	for i, c := range s {
		if i > 0 && c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

// LowerEffort returns the next lower effort level.
func LowerEffort(e string) string {
	switch e {
	case "xhigh":
		return "high"
	case "high":
		return "low"
	}
	return "off"
}
