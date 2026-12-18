// Package ctx is the context engine: prompt assembly with a byte-stable
// prefix, token budget, stale-output eviction, compaction and the project map.
package ctx

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"reppu/internal/llm"
	"reppu/internal/tools"
)

// State is the eviction state of a tool result.
type State int

// Tool result states.
const (
	Full State = iota
	Stub
	Dropped
)

// Item is one message in the recent-turns block.
type Item struct {
	ID    int         `json:"id"`
	Turn  int         `json:"turn"`
	Step  int         `json:"step"` // tool call sequence number (tool items)
	Msg   llm.Message `json:"msg"`
	Full  string      `json:"full,omitempty"` // original tool output
	State State       `json:"state,omitempty"`
	Tool  string      `json:"tool,omitempty"`
	Path  string      `json:"path,omitempty"`
	Start int         `json:"start,omitempty"`
	End   int         `json:"end,omitempty"`
	Total int         `json:"total,omitempty"`
	Exit  int         `json:"exit,omitempty"`
	Tail  string      `json:"tail,omitempty"`
	Cmd   string      `json:"cmd,omitempty"`
}

// Engine assembles prompts.
type Engine struct {
	Core      string // [1] fixed instructions
	TextMode  bool   // tools described in text ([2] inside the system message)
	TextTools string
	Memory    string // [3]
	Map       string // [4]
	Summary   string // [5]
	Items     []Item // [6]
	Tools     []llm.Tool
	Budget    int

	factor float64
	nextID int
	turn   int
	// WrittenAfter reports whether path was written after tool step.
	WrittenAfter func(path string, step int) bool
}

// New returns an engine with the given fixed instructions and budget.
func New(core string, budget int) *Engine {
	return &Engine{Core: core, Budget: budget, factor: 1}
}

// Turn returns the current user turn number.
func (e *Engine) Turn() int { return e.turn }

// SystemText returns blocks [1]–[5] as one system message. Its bytes change
// only when one of the blocks truly changes.
func (e *Engine) SystemText() string {
	var sb strings.Builder
	sb.WriteString(e.Core)
	if e.TextMode && e.TextTools != "" {
		sb.WriteString("\n\n")
		sb.WriteString(e.TextTools)
	}
	if e.Memory != "" {
		sb.WriteString("\n\n## Project memory\n")
		sb.WriteString(e.Memory)
	}
	if e.Map != "" {
		sb.WriteString("\n\n## Project map\n")
		sb.WriteString(e.Map)
	}
	if e.Summary != "" {
		sb.WriteString("\n\n## Summary of earlier conversation\n")
		sb.WriteString(e.Summary)
	}
	return sb.String()
}

// AddUser starts a new user turn.
func (e *Engine) AddUser(content string) {
	e.turn++
	e.add(Item{Turn: e.turn, Msg: llm.Message{Role: "user", Content: content}})
}

// AddAssistant records an assistant message (never the thinking text).
func (e *Engine) AddAssistant(content string, calls []llm.ToolCall) {
	e.add(Item{Turn: e.turn, Msg: llm.Message{Role: "assistant", Content: content, ToolCalls: calls}})
}

// AddTool records a tool result for call id.
func (e *Engine) AddTool(callID string, r tools.Result, step int) {
	e.add(Item{Turn: e.turn, Step: step, Msg: llm.Message{Role: "tool", ToolCallID: callID, Content: r.Output},
		Full: r.Output, Tool: r.Tool, Path: r.Path, Start: r.Start, End: r.End, Total: r.Total, Exit: r.Exit, Tail: r.Tail, Cmd: r.Command})
}

// AppendToLastTool adds a note to the most recent tool result (used for
// "file changed outside reppu" notices between steps).
func (e *Engine) AppendToLastTool(note string) bool {
	for i := len(e.Items) - 1; i >= 0; i-- {
		if e.Items[i].Msg.Role == "tool" {
			e.Items[i].Msg.Content += "\n" + note
			e.Items[i].Full += "\n" + note
			return true
		}
		if e.Items[i].Msg.Role == "user" {
			break
		}
	}
	return false
}

func (e *Engine) add(it Item) {
	e.nextID++
	it.ID = e.nextID
	e.Items = append(e.Items, it)
}

// Messages builds the full message list, with optional transient messages
// appended for this request only.
func (e *Engine) Messages(extra ...llm.Message) []llm.Message {
	msgs := []llm.Message{{Role: "system", Content: e.SystemText()}}
	if !e.TextMode {
		for _, it := range e.Items {
			msgs = append(msgs, it.Msg)
		}
	} else {
		var pending []string
		flush := func() {
			if len(pending) > 0 {
				msgs = append(msgs, llm.Message{Role: "user", Content: tools.FormatTextResults(pending)})
				pending = nil
			}
		}
		for _, it := range e.Items {
			if it.Msg.Role == "tool" {
				pending = append(pending, textResult(it))
				continue
			}
			flush()
			m := it.Msg
			m.ToolCalls = nil
			msgs = append(msgs, m)
		}
		flush()
	}
	return append(msgs, extra...)
}

// textResult renders a tool item the way text mode shows tool results.
func textResult(it Item) string {
	label := it.Tool
	if it.Path != "" {
		label += " " + it.Path
	} else if it.Cmd != "" {
		label += ": " + oneLine(it.Cmd, 80)
	}
	return "--- " + label + " ---\n" + it.Msg.Content
}

// InterruptedNote is the result Repair records for a tool call that never
// got one.
const InterruptedNote = "not run (interrupted)"

// Repair makes the items valid for a structured-tools request, as strict
// OpenAI-compatible servers require: every assistant tool call gets a result
// before the next message (missing ones get InterruptedNote), and tool
// results that answer no pending call (text-mode history, ids like text_0)
// are folded into a user message, the way text mode sends them. It returns
// the number of items added or folded. In text mode it does nothing: there
// tool calls are not sent and results are already folded by Messages.
func (e *Engine) Repair() int {
	if e.TextMode {
		return 0
	}
	changed := 0
	out := make([]Item, 0, len(e.Items))
	var order []llm.ToolCall // calls of the last assistant message
	answered := map[string]bool{}
	var turn int
	var fold []Item
	finishCalls := func() {
		for _, c := range order {
			if answered[c.ID] {
				continue
			}
			e.nextID++
			out = append(out, Item{ID: e.nextID, Turn: turn, Tool: c.Function.Name,
				Msg: llm.Message{Role: "tool", ToolCallID: c.ID, Content: InterruptedNote}, Full: InterruptedNote})
			changed++
		}
		order, answered = nil, map[string]bool{}
	}
	folded := func() string {
		var rs []string
		for _, it := range fold {
			rs = append(rs, textResult(it))
		}
		changed += len(fold)
		fold = nil
		return tools.FormatTextResults(rs)
	}
	pendingID := func(id string) bool {
		for _, c := range order {
			if c.ID == id && !answered[id] {
				return true
			}
		}
		return false
	}
	for _, it := range e.Items {
		if it.Msg.Role == "tool" {
			if id := it.Msg.ToolCallID; id != "" && pendingID(id) {
				answered[id] = true
				out = append(out, it)
			} else {
				fold = append(fold, it)
			}
			continue
		}
		finishCalls()
		if len(fold) > 0 {
			if it.Msg.Role == "user" {
				it.Msg.Content = folded() + "\n\n" + it.Msg.Content
			} else {
				turn := fold[0].Turn
				e.nextID++
				out = append(out, Item{ID: e.nextID, Turn: turn, Msg: llm.Message{Role: "user", Content: folded()}})
			}
		}
		out = append(out, it)
		if it.Msg.Role == "assistant" {
			order, turn = it.Msg.ToolCalls, it.Turn
		}
	}
	finishCalls()
	if len(fold) > 0 {
		turn := fold[0].Turn
		e.nextID++
		out = append(out, Item{ID: e.nextID, Turn: turn, Msg: llm.Message{Role: "user", Content: folded()}})
	}
	if changed > 0 {
		e.Items = out
	}
	return changed
}

// RequestTools returns the tool definitions to send (none in text mode).
func (e *Engine) RequestTools() []llm.Tool {
	if e.TextMode {
		return nil
	}
	return e.Tools
}

// rawTokens estimates tokens as bytes / 3.6.
func rawTokens(n int) float64 { return float64(n) / 3.6 }

func (e *Engine) rawEstimate(extra ...llm.Message) float64 {
	b, _ := json.Marshal(e.Messages(extra...))
	n := len(b)
	if t := e.RequestTools(); len(t) > 0 {
		tb, _ := json.Marshal(t)
		n += len(tb)
	}
	images := 0
	for _, it := range e.Items {
		images += llm.CountImages(it.Msg.Content)
	}
	return rawTokens(n) + float64(images*llm.ImageTokens)
}

// Estimate returns the calibrated prompt token estimate.
func (e *Engine) Estimate(extra ...llm.Message) int {
	return int(e.rawEstimate(extra...)*e.factor + 0.5)
}

// EstimateText estimates tokens of a string with the current calibration.
func (e *Engine) EstimateText(s string) int { return int(rawTokens(len(s))*e.factor + 0.5) }

// Calibrate updates the correction factor from a real prompt token count
// (exponential moving average, alpha 0.3). raw is the uncalibrated estimate
// of the same prompt (see RawEstimate).
func (e *Engine) Calibrate(raw float64, actual int) {
	if raw <= 0 || actual <= 0 {
		return
	}
	ratio := float64(actual) / raw
	if ratio < 0.2 || ratio > 5 {
		return
	}
	e.factor = 0.7*e.factor + 0.3*ratio
}

// RawEstimate returns the uncalibrated estimate (for Calibrate).
func (e *Engine) RawEstimate(extra ...llm.Message) float64 { return e.rawEstimate(extra...) }

// Factor returns the calibration factor.
func (e *Engine) Factor() float64 { return e.factor }

// OverThreshold reports whether the estimate exceeds 85% of the budget.
func (e *Engine) OverThreshold(extra ...llm.Message) bool {
	return float64(e.Estimate(extra...)) > 0.85*float64(e.Budget)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func fmtK(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// Evict applies the stale-output policy in one batch and returns how many
// results changed. With aggressive set, every tool result except the most
// recent of each tool type is stubbed regardless of age.
func (e *Engine) Evict(aggressive bool) int {
	latest := map[string]int{} // tool -> index of most recent result
	for i, it := range e.Items {
		if it.Msg.Role == "tool" {
			latest[it.Tool] = i
		}
	}
	// Index of the latest full read per path, to drop older duplicates.
	lastRead := map[string]int{}
	for i, it := range e.Items {
		if it.Msg.Role == "tool" && it.Tool == "read" && it.Path != "" && it.State == Full && !strings.HasPrefix(it.Full, "error:") {
			lastRead[it.Path] = i
		}
	}
	changed := 0
	for i := range e.Items {
		it := &e.Items[i]
		if it.Msg.Role != "tool" || it.State == Dropped || latest[it.Tool] == i {
			continue
		}
		age := e.turn - it.Turn
		var newState State = it.State
		var text string
		switch it.Tool {
		case "read":
			if strings.HasPrefix(it.Full, "error:") {
				continue
			}
			superseded := e.WrittenAfter != nil && it.Path != "" && e.WrittenAfter(it.Path, it.Step)
			j, ok := lastRead[it.Path]
			switch {
			case ok && j > i && sameRange(e.Items[j], *it) && !superseded:
				newState, text = Dropped, fmt.Sprintf("[read %s — superseded by a later read]", it.Path)
			case superseded:
				newState, text = Stub, fmt.Sprintf("[read %s lines %d-%d — superseded: the file was edited later; read again if needed]", it.Path, it.Start, it.End)
			case age >= 3 || aggressive:
				text = fmt.Sprintf("[read %s lines %d-%d, %s tokens — evicted; read again if needed]", it.Path, it.Start, it.End, fmtK(e.EstimateText(it.Full)))
				newState = Stub
			}
		case "bash":
			if age >= 2 || aggressive {
				newState = Stub
				text = fmt.Sprintf("[bash %s — exit=%d, %d lines; tail: %s]", oneLine(it.Cmd, 60), it.Exit, it.Total, oneLine(it.Tail, 200))
			}
		default:
			if aggressive && len(it.Full) > 400 {
				newState = Stub
				text = fmt.Sprintf("[%s %s — output evicted]", it.Tool, it.Path)
			}
		}
		if newState != it.State && text != "" && (it.State == Full || newState == Dropped) {
			it.State = newState
			it.Msg.Content = text
			changed++
		}
	}
	return changed
}

func sameRange(a, b Item) bool {
	return a.Start <= b.Start && a.End >= b.End
}

// ErrNothingToCompact is returned when there are too few turns to summarize.
var ErrNothingToCompact = errors.New("nothing to compact yet (need more than 2 user turns)")

// CompactCut returns the index of the first item kept by compaction (the
// start of the second-to-last user turn), or 0 if nothing can be cut.
func (e *Engine) CompactCut() int {
	users := 0
	for i := len(e.Items) - 1; i >= 0; i-- {
		if e.Items[i].Msg.Role == "user" {
			users++
			if users == 2 {
				return i
			}
		}
	}
	return 0
}

// Transcript renders items[:cut] as plain text for summarization.
func (e *Engine) Transcript(cut int) string {
	var sb strings.Builder
	if e.Summary != "" {
		sb.WriteString("Earlier summary:\n")
		sb.WriteString(e.Summary)
		sb.WriteString("\n\n")
	}
	for _, it := range e.Items[:cut] {
		switch it.Msg.Role {
		case "user":
			fmt.Fprintf(&sb, "USER: %s\n", it.Msg.Content)
		case "assistant":
			if it.Msg.Content != "" {
				fmt.Fprintf(&sb, "ASSISTANT: %s\n", it.Msg.Content)
			}
			for _, c := range it.Msg.ToolCalls {
				fmt.Fprintf(&sb, "TOOL CALL %s %s\n", c.Function.Name, clip(c.Function.Arguments, 300))
			}
		case "tool":
			fmt.Fprintf(&sb, "TOOL RESULT (%s %s): %s\n", it.Tool, it.Path, clip(it.Msg.Content, 600))
		}
	}
	return sb.String()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ApplySummary replaces items[:cut] with the summary block.
func (e *Engine) ApplySummary(summary string, cut int) {
	e.Summary = strings.TrimSpace(summary)
	e.Items = append([]Item(nil), e.Items[cut:]...)
}

// Snapshot is the serializable engine state (for --resume).
type Snapshot struct {
	Summary string  `json:"summary"`
	Items   []Item  `json:"items"`
	Turn    int     `json:"turn"`
	NextID  int     `json:"next_id"`
	Factor  float64 `json:"factor"`
}

// Snapshot returns the current state.
func (e *Engine) Snapshot() Snapshot {
	return Snapshot{Summary: e.Summary, Items: e.Items, Turn: e.turn, NextID: e.nextID, Factor: e.factor}
}

// Restore loads a snapshot.
func (e *Engine) Restore(s Snapshot) {
	e.Summary, e.Items, e.turn, e.nextID = s.Summary, s.Items, s.Turn, s.NextID
	if s.Factor > 0 {
		e.factor = s.Factor
	}
}

// Reset clears conversation state (summary and items).
func (e *Engine) Reset() {
	e.Summary, e.Items, e.turn = "", nil, 0
}

// Part is one line of the /context report.
type Part struct {
	Name   string
	Tokens int
}

// Breakdown reports token use per block and per item.
func (e *Engine) Breakdown() []Part {
	var ps []Part
	add := func(name, s string) {
		if s != "" {
			ps = append(ps, Part{name, e.EstimateText(s)})
		}
	}
	add("[1] core instructions", e.Core)
	if e.TextMode {
		add("[2] tool instructions (text mode)", e.TextTools)
	} else if len(e.Tools) > 0 {
		b, _ := json.Marshal(e.Tools)
		add("[2] tool definitions", string(b))
	}
	add("[3] project memory", e.Memory)
	add("[4] project map", e.Map)
	add("[5] summary", e.Summary)
	for _, it := range e.Items {
		b, _ := json.Marshal(it.Msg)
		name := it.Msg.Role
		switch it.Msg.Role {
		case "tool":
			name = fmt.Sprintf("tool %s %s", it.Tool, it.Path)
			if it.Cmd != "" {
				name = fmt.Sprintf("tool bash: %s", oneLine(it.Cmd, 40))
			}
			switch it.State {
			case Stub:
				name += " (stub)"
			case Dropped:
				name += " (dropped)"
			}
		case "user", "assistant":
			name = fmt.Sprintf("%s: %s", it.Msg.Role, oneLine(it.Msg.Content, 40))
			if len(it.Msg.ToolCalls) > 0 {
				var ns []string
				for _, c := range it.Msg.ToolCalls {
					ns = append(ns, c.Function.Name)
				}
				name += " [calls " + strings.Join(ns, ", ") + "]"
			}
		}
		ps = append(ps, Part{fmt.Sprintf("[6] t%d %s", it.Turn, name), int(rawTokens(len(b))*e.factor + 0.5)})
	}
	return ps
}

// SortedKeys returns map keys in order (helper for stable formatting).
func SortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
