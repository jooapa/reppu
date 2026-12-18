package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"reppu/internal/content"
	"reppu/internal/ctx"
	"reppu/internal/llm"
	"reppu/internal/modes"
	"reppu/internal/safety"
	"reppu/internal/store"
	"reppu/internal/tools"
)

// UI is everything the agent needs from the terminal.
type UI interface {
	content.UI
	tools.Approver
	Thinking(s string)  // thinking text (only when shown)
	ToolLine(s string)  // one dim line per tool action
	Stats(line string)  // stats after a turn
	ShowThinking() bool // whether thinking text is streamed
}

// CorePrompt returns block [1]: the system prompt of agent mode m ("" when
// there is no agent mode).
func CorePrompt(m *modes.Mode, root string) string {
	if m == nil {
		return ""
	}
	return m.Render("system", map[string]string{"root": root})
}

// Totals are session statistics.
type Totals struct {
	Requests         int
	PromptTokens     int
	CachedTokens     int
	CompletionTokens int
	GenTime          time.Duration
	WallTime         time.Duration
}

// Agent runs code-mode turns.
type Agent struct {
	// lastReq is the latest request sent (for the session title).
	lastReq *llm.Request

	Client      *llm.Client
	Eng         *ctx.Engine
	Env         *tools.Env
	UI          UI
	Sess        *store.Session
	BackendName string
	TextMode    bool
	SendEffort  bool
	Effort      string // explicit effort (used when EffortAuto is false)
	EffortAuto  bool
	MaxSteps    int
	MaxOutput   int
	Temperature float64
	// NonInteractive stops at max_steps instead of asking.
	NonInteractive bool

	Map                    *ctx.ProjectMap
	Root                   string
	Totals                 Totals
	Results                []tools.Result // for /show (most recent last, capped)
	LastPrompt, LastCached int
	LastEffort             string

	loop            LoopDetector
	echo            EchoDetector
	toolSeq         int
	fileVersion     int
	diskPrint       string // ctx.Fingerprint of the project at the last check
	stepsSinceEvict int
	pendingNotes    []string
	attach          string
}

// Outcome describes how a turn ended.
type Outcome struct {
	Text      string
	Done      bool // finished normally
	Cancelled bool
	Err       error
}

// NotRunNote is the tool result recorded for a call that was not run
// because the turn ended first (why: "cancelled" or "stopped").
func NotRunNote(why string) string { return "not run (" + why + ")" }

var (
	errEcho    = errors.New("echo")
	errRunaway = errors.New("runaway repetition")
)

// RecordOutput feeds text produced elsewhere in the session (content
// modes) to the echo detector.
func (a *Agent) RecordOutput(text string) { a.echo.Add(text) }

// Note queues a note for the model, sent with the next user message.
func (a *Agent) Note(s string) { a.pendingNotes = append(a.pendingNotes, s) }

// Attach adds text to the next user message only.
func (a *Agent) Attach(s string) { a.attach = s }

func (a *Agent) log(typ string, v any) {
	if a.Sess != nil {
		_ = a.Sess.Log(typ, v)
	}
}

func (a *Agent) effortFor(input string) string {
	if !a.EffortAuto {
		return a.Effort
	}
	return AutoEffort(input)
}

// fileChanges returns notes for files changed outside reppu's tools.
func (a *Agent) fileChanges() []string {
	var notes []string
	for _, p := range a.Env.Files.ChangedOnDisk(a.Root) {
		a.UI.Warn(fmt.Sprintf("%s changed outside reppu; I will re-read it", p))
		notes = append(notes, fmt.Sprintf("[note] %s changed on disk outside your tools since you last saw it; read it again before editing it.", p))
	}
	if len(notes) > 0 {
		// The model is told to read the file again: that read is not a
		// repeat of the earlier one, so the loop detector must not skip it.
		a.fileVersion++
	}
	return notes
}

func (a *Agent) refreshMap() {
	if a.Map == nil {
		return
	}
	if a.Map.ChangedFraction(a.Root) > 0.2 {
		a.Map = ctx.BuildMap(a.Root)
		a.Eng.Map = a.Map.Text
		a.log("map", map[string]any{"files": a.Map.Files})
	}
}

// RunTurn handles one user message in code mode.
func (a *Agent) RunTurn(c context.Context, input string) Outcome {
	start := time.Now()
	before := a.Totals
	a.loop.ResetTurn()
	if a.Root != "" {
		a.diskPrint = ctx.Fingerprint(a.Root)
	}
	effort := a.effortFor(input)
	user := input
	notes := append(a.pendingNotes, a.fileChanges()...)
	a.pendingNotes = nil
	if a.attach != "" {
		user = a.attach + "\n\n" + user
		a.attach = ""
	}
	if len(notes) > 0 {
		user = strings.Join(notes, "\n") + "\n\n" + user
	}
	a.refreshMap()
	a.Eng.AddUser(user)
	a.log("user", map[string]any{"content": user, "effort": effort})
	out := a.loopSteps(c, effort)
	a.Totals.WallTime += time.Since(start)
	a.printStats(before, time.Since(start))
	a.log("context", a.Eng.Snapshot())
	return out
}

func (a *Agent) printStats(before Totals, wall time.Duration) {
	comp := a.Totals.CompletionTokens - before.CompletionTokens
	gen := a.Totals.GenTime - before.GenTime
	if a.Totals.Requests == before.Requests {
		return
	}
	tps := 0.0
	if gen > 0 {
		tps = float64(comp) / gen.Seconds()
	}
	a.UI.Stats(fmt.Sprintf("%.1fs · %d tokens · %.1f tok/s · prompt %s (%s cached)",
		wall.Seconds(), comp, tps, fmtK(a.LastPrompt), fmtK(a.LastCached)))
}

func fmtK(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

func (a *Agent) loopSteps(c context.Context, effort string) Outcome {
	echoRetried, lengthRetried := false, false
	var extra []llm.Message
	var lastText string
	maxSteps := a.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 25
	}
	for step := 1; ; step++ {
		if step > maxSteps {
			if a.NonInteractive || !a.UI.Confirm(fmt.Sprintf("reached %d steps. Continue?", maxSteps)) {
				a.UI.Warn(fmt.Sprintf("stopped after %d steps", maxSteps))
				return Outcome{Text: lastText, Err: fmt.Errorf("stopped after %d steps", maxSteps)}
			}
			step = 1
		}
		if step > 1 {
			if notes := a.fileChanges(); len(notes) > 0 {
				if !a.Eng.AppendToLastTool(strings.Join(notes, "\n")) {
					a.pendingNotes = append(a.pendingNotes, notes...)
				}
			}
		}
		a.maybeCompact(c, extra...)
		res, err := a.request(c, effort, extra)
		extra = nil
		switch {
		case errors.Is(err, errEcho):
			if !echoRetried {
				echoRetried = true
				a.UI.Warn("the answer was repeating earlier text; retrying once")
				extra = []llm.Message{{Role: "user", Content: EchoNote}}
				step--
				continue
			}
			a.UI.Warn("the model keeps repeating earlier text; stopped")
			return Outcome{Err: errors.New("model repeated earlier text twice")}
		case errors.Is(err, errRunaway):
			partial := ""
			if res != nil {
				partial = res.Content
			}
			a.Eng.AddAssistant(strings.TrimSpace(partial)+" [stopped: repetition]", nil)
			a.UI.Warn("the model started repeating itself; stopped this answer")
			return Outcome{Err: errRunaway}
		case err != nil && c.Err() != nil:
			partial := ""
			if res != nil {
				partial = res.Content
			}
			a.Eng.AddAssistant(strings.TrimSpace(partial+" [cancelled]"), nil)
			a.log("cancelled", map[string]any{"partial": partial})
			return Outcome{Text: partial, Cancelled: true}
		case err != nil:
			return Outcome{Err: err}
		}
		calls := res.ToolCalls
		text := res.Content
		var parseErrs []string
		if a.TextMode {
			text, calls, parseErrs = tools.ParseTextTools(res.Content)
		}
		if res.FinishReason == "length" && strings.TrimSpace(res.Content) == "" && len(calls) == 0 {
			if !lengthRetried && effort != "off" {
				lengthRetried = true
				low := LowerEffort(effort)
				a.UI.Warn(fmt.Sprintf("thinking used the whole output budget; retrying with effort %s", low))
				effort = low
				step--
				continue
			}
			a.UI.Warn("the output was cut off before any answer. Try a lower /effort or a higher max_output_tokens.")
			return Outcome{Err: errors.New("output cut off")}
		}
		stored := res.Content
		if a.TextMode {
			a.Eng.AddAssistant(stored, nil)
		} else {
			a.Eng.AddAssistant(stored, calls)
		}
		a.echo.Add(text)
		if strings.TrimSpace(text) != "" {
			lastText = text
		}
		if res.FinishReason == "length" && len(calls) == 0 {
			a.UI.Warn("the answer was cut off (output limit). Try a lower /effort or a higher max_output_tokens.")
			return Outcome{Text: text, Err: errors.New("output cut off")}
		}
		if len(calls) == 0 && len(parseErrs) == 0 {
			return Outcome{Text: text, Done: true}
		}
		for _, pe := range parseErrs {
			a.toolSeq++
			r := tools.Result{Tool: "parse", Output: "error: " + pe, IsError: true}
			a.Eng.AddTool("", r, a.toolSeq)
			a.UI.ToolLine("tool block error: " + pe)
		}
		for i, call := range calls {
			if c.Err() != nil {
				a.notRun(calls[i:], "cancelled")
				return Outcome{Cancelled: true}
			}
			verdict := a.loop.Check(call.Function.Name, call.Function.Arguments, a.fileVersion)
			if verdict == StopTurn {
				a.Eng.AddTool(call.ID, tools.Result{Tool: call.Function.Name, Output: "Stopped: this exact call was made three times."}, a.toolSeq)
				a.notRun(calls[i+1:], "stopped")
				a.UI.Warn(fmt.Sprintf("the model called %s with the same arguments three times; stopped the turn", call.Function.Name))
				return Outcome{Err: errors.New("repeated tool call")}
			}
			a.toolSeq++
			a.Env.Step = a.toolSeq
			var r tools.Result
			if verdict == SkipCall {
				r = tools.Result{Tool: call.Function.Name, Output: RepeatNote, Summary: call.Function.Name + " (repeated call skipped)"}
			} else {
				r = a.Env.Run(c, call.Function.Name, call.Function.Arguments)
				switch {
				case (r.Tool == "write" || r.Tool == "edit") && !r.IsError:
					a.fileVersion++
				case r.Tool == "bash" && r.Command != "":
					// A command may have changed files (gofmt -w, go get,
					// sed -i): then the next build is not a repeat.
					a.noteDiskChanges()
				}
			}
			a.Eng.AddTool(call.ID, r, a.toolSeq)
			a.UI.ToolLine(r.Summary)
			a.Results = append(a.Results, r)
			if len(a.Results) > 100 {
				a.Results = a.Results[len(a.Results)-100:]
			}
			a.log("tool", map[string]any{"id": call.ID, "name": call.Function.Name, "args": safety.Redact(call.Function.Arguments), "output": r.Full, "error": r.IsError})
		}
		a.stepsSinceEvict++
	}
}

// notRun records a result for each call that will not run because the turn
// ends early, so every tool call id in the history has a result (strict
// servers reject the next request otherwise).
func (a *Agent) notRun(calls []llm.ToolCall, why string) {
	for _, call := range calls {
		a.Eng.AddTool(call.ID, tools.Result{Tool: call.Function.Name, Output: NotRunNote(why)}, a.toolSeq)
		a.log("tool", map[string]any{"id": call.ID, "name": call.Function.Name, "args": safety.Redact(call.Function.Arguments), "output": NotRunNote(why), "error": true})
	}
}

// noteDiskChanges bumps the loop detector's file version when the project
// files changed since the last check.
func (a *Agent) noteDiskChanges() {
	if a.Root == "" {
		return
	}
	fp := ctx.Fingerprint(a.Root)
	if fp != a.diskPrint {
		a.diskPrint = fp
		a.fileVersion++
	}
}

// maybeCompact applies eviction and compaction when the prompt is near the
// budget, and eviction every 10 steps.
func (a *Agent) maybeCompact(c context.Context, extra ...llm.Message) {
	over := a.Eng.OverThreshold(extra...)
	if over || a.stepsSinceEvict >= 10 {
		a.stepsSinceEvict = 0
		if n := a.Eng.Evict(false); n > 0 {
			a.UI.Info(fmt.Sprintf("context: shortened %d old tool outputs", n))
			a.log("evict", map[string]any{"changed": n, "aggressive": false})
		}
	}
	if !a.Eng.OverThreshold(extra...) {
		return
	}
	if n := a.Eng.Evict(true); n > 0 {
		a.UI.Info(fmt.Sprintf("context: shortened %d more tool outputs", n))
		a.log("evict", map[string]any{"changed": n, "aggressive": true})
	}
	if !a.Eng.OverThreshold(extra...) {
		return
	}
	if err := a.Compact(c); err != nil && !errors.Is(err, ctx.ErrNothingToCompact) {
		a.UI.Warn("compaction failed: " + err.Error())
	}
}

// SummaryPrompt is the compaction instruction.
const SummaryPrompt = "Summarize this coding session for your future self: goals, decisions, files changed and why, open problems, next steps. Max 300 words. No code unless essential."

// Compact summarizes all turns except the last two user turns.
func (a *Agent) Compact(c context.Context) error {
	cut := a.Eng.CompactCut()
	if cut == 0 {
		return ctx.ErrNothingToCompact
	}
	before := a.Eng.Estimate()
	transcript := a.Eng.Transcript(cut)
	req := llm.Request{
		Messages: []llm.Message{
			{Role: "system", Content: "You write compact, factual summaries of coding sessions."},
			{Role: "user", Content: transcript + "\n\n" + SummaryPrompt},
		},
		MaxTokens: 800, Temperature: llm.Float(0.2),
	}
	if a.SendEffort {
		req.ReasoningEffort = "off"
	}
	a.UI.Busy("summarizing the session…", nil)
	res, err := a.Client.Complete(c, req)
	a.UI.Done(res, "quiet")
	if err != nil {
		return err
	}
	sum := strings.TrimSpace(res.Content)
	if sum == "" {
		return errors.New("empty summary")
	}
	a.Eng.ApplySummary(sum, cut)
	a.log("summary", map[string]any{"summary": sum, "cut": cut})
	a.UI.Info(fmt.Sprintf("context: compacted %s → %s tokens", fmtK(before), fmtK(a.Eng.Estimate())))
	return nil
}

// textFilter hides tool blocks while streaming text-mode output.
type textFilter struct {
	line    strings.Builder
	inBlock bool
	partial bool // part of the current line was already printed
	out     func(string)
}

func (f *textFilter) write(s string) {
	for _, r := range s {
		if r == '\n' {
			f.endLine()
			continue
		}
		f.line.WriteRune(r)
	}
	// Print a partial line early when it clearly is not a marker.
	l := f.line.String()
	if !f.inBlock && (f.partial || (len(strings.TrimSpace(l)) >= 2 && !strings.HasPrefix(strings.TrimSpace(l), "<<"))) && l != "" {
		f.out(l)
		f.line.Reset()
		f.partial = true
	}
}

func (f *textFilter) endLine() {
	l := f.line.String()
	f.line.Reset()
	t := strings.TrimSpace(l)
	switch {
	case f.partial:
		f.out(l + "\n")
	case f.inBlock:
		if t == "<<end>>" {
			f.inBlock = false
		}
	case strings.HasPrefix(t, "<<") && strings.HasSuffix(t, ">>"):
		name := strings.Fields(strings.Trim(t, "<>"))
		if len(name) > 0 && (name[0] == "write" || name[0] == "edit" || name[0] == "bash") {
			f.inBlock = true
		}
	default:
		f.out(l + "\n")
	}
	f.partial = false
}

func (a *Agent) request(c context.Context, effort string, extra []llm.Message) (*llm.Result, error) {
	msgs := a.Eng.Messages(extra...)
	raw := a.Eng.RawEstimate(extra...)
	req := llm.Request{
		Messages: msgs, MaxTokens: a.MaxOutput, Temperature: llm.Float(a.Temperature),
		Tools: a.Eng.RequestTools(),
	}
	if a.SendEffort {
		req.ReasoningEffort = effort
	}
	a.lastReq = &req
	a.LastEffort = effort
	a.log("request", map[string]any{"messages": len(msgs), "est_tokens": a.Eng.Estimate(extra...), "effort": effort,
		"max_tokens": req.MaxTokens, "tools": len(req.Tools), "extra": extra})
	thinking := 0
	warned := false
	started := false
	var content strings.Builder
	var reasoning strings.Builder
	lastCheck := 0
	lastRCheck := 0
	filter := &textFilter{out: func(s string) { a.UI.Stream(s) }}
	showThink := a.UI.ShowThinking()
	a.UI.Busy("thinking…", func() int { return thinking })
	reqCtx, cancel := context.WithCancel(c)
	defer cancel()
	res, err := a.Client.Stream(reqCtx, req, func(ev llm.Event) error {
		if ev.Reasoning != "" {
			thinking++
			reasoning.WriteString(ev.Reasoning)
			if showThink {
				a.UI.Thinking(ev.Reasoning)
			}
			if !warned && content.Len() == 0 && thinking > a.MaxOutput*6/10 {
				warned = true
				a.UI.Warn(fmt.Sprintf("thinking has used over 60%% of the output budget (%d tokens)", a.MaxOutput))
			}
			if reasoning.Len()-lastRCheck >= 200 {
				lastRCheck = reasoning.Len()
				if Runaway(reasoning.String()) {
					return errRunaway
				}
			}
		}
		if ev.Content != "" {
			if !started {
				started = true
			}
			content.WriteString(ev.Content)
			if a.TextMode {
				filter.write(ev.Content)
			} else {
				a.UI.Stream(ev.Content)
			}
			if content.Len()-lastCheck >= 100 {
				lastCheck = content.Len()
				s := content.String()
				if Runaway(s) {
					return errRunaway
				}
				if a.echo.Echoes(s) {
					return errEcho
				}
			}
		}
		if ev.ToolStart != "" && !a.TextMode {
			a.UI.Busy("writing "+ev.ToolStart+" call…", nil)
		}
		return nil
	})
	if a.TextMode && filter.line.Len() > 0 && !filter.inBlock {
		t := strings.TrimSpace(filter.line.String())
		if !strings.HasPrefix(t, "<<") {
			a.UI.Stream(filter.line.String())
		}
	}
	if started {
		a.UI.Stream("\n")
	}
	a.UI.Done(res, "quiet")
	if res != nil {
		a.account(res, raw)
		a.log("response", map[string]any{"content": res.Content, "reasoning": res.Reasoning, "tool_calls": res.ToolCalls,
			"finish": res.FinishReason, "usage": res.Usage, "ms": res.End.Sub(res.Start).Milliseconds()})
	}
	if err == nil && res != nil && a.echo.Echoes(res.Content) {
		return res, errEcho
	}
	return res, err
}

func (a *Agent) account(res *llm.Result, raw float64) {
	a.Totals.Requests++
	a.Totals.GenTime += res.GenDuration()
	if res.Usage == nil {
		return
	}
	u := res.Usage
	a.Totals.PromptTokens += u.PromptTokens
	a.Totals.CachedTokens += u.PromptTokensDetails.CachedTokens
	a.Totals.CompletionTokens += u.CompletionTokens
	a.LastPrompt, a.LastCached = u.PromptTokens, u.PromptTokensDetails.CachedTokens
	a.Eng.Calibrate(raw, u.PromptTokens)
}

// Count adds a request made outside code turns (content modes, session
// titles) to the totals. It does not touch the code context's cache ratio
// or token calibration.
func (a *Agent) Count(res *llm.Result) {
	if res == nil {
		return
	}
	a.Totals.Requests++
	a.Totals.GenTime += res.GenDuration()
	if !res.Start.IsZero() && !res.End.IsZero() {
		a.Totals.WallTime += res.End.Sub(res.Start)
	}
	if u := res.Usage; u != nil {
		a.Totals.PromptTokens += u.PromptTokens
		a.Totals.CachedTokens += u.PromptTokensDetails.CachedTokens
		a.Totals.CompletionTokens += u.CompletionTokens
	}
}

// CacheRatio returns the cached share of the last request's prompt.
func (a *Agent) CacheRatio() float64 {
	if a.LastPrompt == 0 {
		return 0
	}
	return float64(a.LastCached) / float64(a.LastPrompt)
}

// LastRequest returns the latest request followed by the model's final
// answer, so a follow-up request shares its prompt prefix (and the server's
// prompt cache).
func (a *Agent) LastRequest(answer string) (llm.Request, bool) {
	if a.lastReq == nil {
		return llm.Request{}, false
	}
	req := *a.lastReq
	req.Messages = append(append([]llm.Message(nil), req.Messages...), llm.Message{Role: "assistant", Content: answer})
	return req, true
}
