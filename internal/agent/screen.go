package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"reppu/internal/llm"
	"reppu/internal/term"
)

// banner is the first thing on the screen.
func (app *App) banner() {
	ui := app.UI
	ui.Out.Println(ui.Out.Bold("Reppu Harness") + ui.Out.Dim(" · "+app.Root))
	ui.Out.Println(ui.Out.Dim("Tab switches mode · Ctrl+B picks a server · / commands · @ attaches files · " +
		"Ctrl+V pastes an image · Alt+Enter or Ctrl+J new line · PgUp/PgDn scroll · Ctrl+D quits"))
	ui.Out.Println("")
}

// pushStatus updates the status bar: mode, model and session totals.
func (app *App) pushStatus() {
	if app.Screen == nil {
		return
	}
	m := app.mode()
	model := ""
	if app.Client != nil {
		model = filepath.Base(app.caps.Model)
		if app.BackendName != "" && !strings.Contains(model, app.BackendName) {
			model += " @ " + app.BackendName
		}
	}
	var right []string
	if app.title != "" {
		right = append(right, clipRunes(app.title, 30))
	}
	if app.Client != nil && app.Agent.SendEffort {
		if e := app.effortLabel(); e != "" {
			right = append(right, "effort "+e)
		}
	}
	if m.Agent {
		right = append(right, fmt.Sprintf("ctx %s/%s", fmtK(app.Agent.Eng.Estimate()), fmtK(app.Agent.Eng.Budget)))
	}
	if t := app.Agent.Totals; t.Requests > 0 {
		right = append(right, fmt.Sprintf("session %d req · %s in · %s out", t.Requests, fmtK(t.PromptTokens), fmtK(t.CompletionTokens)))
	}
	app.Screen.SetStatus(term.Status{Mode: m.Name, ModeColor: m.Color, Model: model, Right: strings.Join(right, " · ")})
}

// autoConnect connects at the start without asking: to --backend, else to
// the default backend if it runs, else to the first server that runs.
func (app *App) autoConnect(c context.Context) {
	app.UI.Out.StartSpinner(c, func() string { return "looking for a server…" })
	defer app.UI.Out.StopSpinner()
	if !app.backendFlag {
		list := AddRunning(c, app.Cfg)
		pick := ""
		for _, s := range list {
			if !s.Loading && s.Name == app.BackendName {
				pick = s.Name
			}
		}
		for _, s := range list {
			if pick == "" && !s.Loading {
				pick = s.Name
			}
		}
		if pick == "" {
			app.UI.Warn("no AI server is running")
			app.UI.Info("start one, then press Ctrl+B (or type /backend) to connect")
			return
		}
		app.BackendName, app.Backend = pick, app.Cfg.Backends[pick]
	}
	if err := app.Connect(c, app.BackendName); err != nil {
		app.UI.Error(err.Error())
		app.UI.Info("press Ctrl+B (or type /backend) to pick a server")
	}
}

// keyAction runs a shortcut from the input box.
func (app *App) keyAction(base context.Context, name string) {
	c, cancel := context.WithCancel(base)
	app.setCancel(cancel)
	defer func() {
		app.setCancel(nil)
		cancel()
	}()
	switch name {
	case "mode-next", "mode-prev":
		names := app.Modes.Names()
		i := 0
		for j, n := range names {
			if n == app.Mode {
				i = j
			}
		}
		d := 1
		if name == "mode-prev" {
			d = len(names) - 1
		}
		if err := app.modeCommand(names[(i+d)%len(names)]); err != nil {
			app.UI.Error(err.Error())
		}
	case "servers":
		app.serverPicker(c)
	}
}

// serverPicker lists the running servers and switches to the one chosen.
func (app *App) serverPicker(c context.Context) {
	app.servers = AddRunning(c, app.Cfg)
	if len(app.servers) == 0 {
		app.UI.Warn("no AI server is running")
		return
	}
	cur := ""
	if app.Client != nil {
		cur = app.BackendName
	}
	if app.Screen != nil {
		items := make([]term.Completion, len(app.servers))
		sel := 0
		for i, s := range app.servers {
			items[i] = term.Completion{Text: s.Name, Desc: serverDesc(s, cur)}
			if s.Name == cur {
				sel = i
			}
		}
		n := app.Screen.Choose("server:", items, sel)
		if n < 0 || app.servers[n].Name == cur {
			return
		}
		if err := app.backendCommand(c, app.servers[n].Name); err != nil {
			app.UI.Error(err.Error())
		}
		return
	}
	app.UI.Info("running servers:")
	for _, l := range serverLines(app.servers, cur) {
		app.UI.Out.Println(l)
	}
	line, err := app.readPlain("server number (Enter keeps the current one):")
	if line = strings.TrimSpace(line); err != nil || line == "" {
		return
	}
	if err := app.backendCommand(c, line); err != nil {
		app.UI.Error(err.Error())
	}
}

// showHistory shows the active mode's conversation (after a resume or a
// mode switch).
func (app *App) showHistory() {
	if app.Screen == nil {
		return
	}
	m := app.mode()
	var msgs []llm.Message
	if m.Agent {
		for _, it := range app.Agent.Eng.Items {
			msgs = append(msgs, it.Msg)
		}
	} else if m.SessionState() {
		msgs = app.Content.History(m)
	}
	var shown []llm.Message
	for _, msg := range msgs {
		if (msg.Role == "user" || msg.Role == "assistant") && strings.TrimSpace(msg.Content) != "" {
			shown = append(shown, msg)
		}
	}
	const most = 200
	if len(shown) > most {
		app.UI.Info(fmt.Sprintf("… %d earlier messages", len(shown)-most))
		shown = shown[len(shown)-most:]
	}
	for _, msg := range shown {
		if msg.Role == "user" {
			app.Screen.EchoUser(clipLines(msg.Content, 20))
			continue
		}
		app.UI.markdown().Reset()
		app.UI.Stream(strings.TrimRight(msg.Content, "\n") + "\n")
		app.UI.ensureNewline()
	}
}

// clipLines keeps the first n lines of s.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… (%d more lines)", len(lines)-n)
}
