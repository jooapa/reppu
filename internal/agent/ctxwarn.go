package agent

import (
	"fmt"

	"reppu/internal/llm"
)

// contextUse estimates how full the context is: the agent's context in an
// agent mode, the saved conversation in a mode that keeps one. ok is false
// when the mode keeps no conversation.
func (app *App) contextUse() (used, budget int, ok bool) {
	m := app.mode()
	if m.Agent {
		return app.Agent.Eng.Estimate(), app.Agent.Eng.Budget, app.Agent.Eng.Budget > 0
	}
	if !m.SessionState() || app.Content == nil || app.Content.Set.Budget <= 0 {
		return 0, 0, false
	}
	var msgs []llm.Message
	msgs = app.Content.History(m)
	if len(msgs) == 0 {
		return 0, app.Content.Set.Budget, true
	}
	n := 0
	for _, msg := range msgs {
		n += app.Agent.Eng.EstimateText(msg.Content) + 4
	}
	return n, app.Content.Set.Budget, true
}

// ctxLabel is the status bar's context meter ("" when there is none).
func (app *App) ctxLabel() string {
	used, budget, ok := app.contextUse()
	if !ok || budget <= 0 {
		return ""
	}
	l := fmt.Sprintf("ctx %s/%s", fmtK(used), fmtK(budget))
	if used*100 >= budget*80 {
		l += fmt.Sprintf(" (%d%%)", used*100/budget)
	}
	return l
}

// warnContext warns once when the context passes 80% of the budget, and
// again only after it went back under 70% (after /compact, /new, ...).
func (app *App) warnContext() {
	used, budget, ok := app.contextUse()
	if !ok || budget <= 0 {
		return
	}
	pct := used * 100 / budget
	switch {
	case pct < 70:
		app.ctxWarned = false
	case pct >= 80 && !app.ctxWarned:
		app.ctxWarned = true
		advice := "older messages will be left out to make room; /new starts fresh"
		if app.mode().Agent {
			advice = "/compact summarizes older turns, /new starts fresh"
		}
		app.UI.Warn(fmt.Sprintf("context is %d%% full (%s of %s tokens): %s", pct, fmtK(used), fmtK(budget), advice))
	}
}
