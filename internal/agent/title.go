package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"reppu/internal/llm"
	"reppu/internal/modes"
)

// Session titles: after the first exchange of a session the model is asked
// for a short title (config "session_titles", on by default). The request
// repeats the one just answered and adds the question at the end, so a
// server with a prompt cache only reads the few new tokens and keeps the
// conversation cached for the next turn.

const titleAsk = "Reply with only a short title for this conversation so far: 2 to 6 words, no quotes, no punctuation at the end."

// maybeTitle names the session once, after a successful first exchange.
// Failure is silent: /resume then shows the first message instead.
func (app *App) maybeTitle(c context.Context, m *modes.Mode, text string) {
	if !app.Cfg.SessionTitles || app.title != "" || app.titleTried || app.Client == nil || c.Err() != nil {
		return
	}
	app.titleTried = true
	var (
		req llm.Request
		ok  bool
	)
	if m.Agent {
		req, ok = app.Agent.LastRequest(app.Content.LastOutput(m.Name))
	} else {
		req, ok = app.Content.LastRequest()
	}
	if ok {
		req.Messages = append(req.Messages, llm.Message{Role: "user", Content: titleAsk})
		if len(req.Tools) > 0 {
			req.ToolChoice = "none"
		}
	} else {
		// Modes without a chat request: name it from the input.
		req = llm.Request{Messages: []llm.Message{{Role: "user",
			Content: "A writing session starts with this request:\n\n" + clipRunes(text, 2000) + "\n\n" + titleAsk}}}
	}
	req.MaxTokens = 32
	req.Temperature = llm.Float(0.3)
	req.ReasoningEffort = ""
	if app.Agent.SendEffort {
		req.ReasoningEffort = "off"
	}
	cc, cancel := context.WithTimeout(c, 90*time.Second)
	defer cancel()
	app.UI.Busy("naming the session…", nil)
	res, err := app.Client.Complete(cc, req)
	app.UI.Done(nil, "quiet")
	app.Agent.Count(res)
	if err != nil || res == nil {
		app.Sess.Log("title_error", map[string]string{"error": errString(err)})
		return
	}
	if t := cleanTitle(res.Content); t != "" {
		app.setTitle(t)
		app.UI.Info("session: " + t)
	}
}

func errString(err error) string {
	if err == nil {
		return "no result"
	}
	return err.Error()
}

// cleanTitle keeps the first line of a reply, without quotes, a "Title:"
// label, markdown or end punctuation, at most 60 characters.
func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if l := strings.ToLower(s); strings.HasPrefix(l, "title:") {
		s = strings.TrimSpace(s[len("title:"):])
	}
	for prev := ""; prev != s; {
		prev = s
		s = strings.Trim(s, "\"'“”‘’`*#_ ")
		s = strings.TrimRight(s, ".!?:;, ")
	}
	s = strings.Join(strings.Fields(s), " ")
	return clipRunes(s, 60)
}

func (app *App) setTitle(t string) {
	app.title = t
	app.titleTried = true
	app.sessCache = nil
	app.Sess.Log("title", map[string]string{"title": t})
}

// titleCommand handles /session title TEXT.
func (app *App) titleCommand(arg string) error {
	t := cleanTitle(arg)
	if t == "" {
		return errors.New("usage: /session title TEXT")
	}
	app.setTitle(t)
	app.UI.Info("session: " + t)
	return nil
}
