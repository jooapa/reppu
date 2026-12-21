package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"reppu/internal/config"
	"reppu/internal/discover"
	"reppu/internal/llm"
	"reppu/internal/term"
	"reppu/internal/tools"
)

// findServers looks for running servers (tests replace it).
var findServers = discover.Find

// AddRunning adds the running servers that are not in the config to
// cfg.Backends, for this run only, and returns all running servers.
func AddRunning(c context.Context, cfg *config.Config) []discover.Server {
	list := findServers(c, cfg.Backends)
	for _, s := range list {
		if _, dup := cfg.Backends[s.Name]; s.Found && !dup {
			cfg.Backends[s.Name] = s.Backend
		}
	}
	return list
}

// serverDesc describes a running server in one line.
func serverDesc(s discover.Server, current string) string {
	parts := []string{s.Kind}
	if s.Loading {
		parts = append(parts, "still loading its model")
	} else {
		parts = append(parts, clipRunes(filepath.Base(s.Model), 50))
		if s.Context > 0 {
			parts = append(parts, fmt.Sprintf("%dK context", s.Context/1024))
		}
		if s.Vision == llm.VisionYes {
			parts = append(parts, "images")
		}
	}
	d := strings.Join(parts, " · ")
	if s.Name == current {
		d += "  (current)"
	}
	return d
}

// serverLines renders the numbered server list.
func serverLines(list []discover.Server, current string) []string {
	w := 0
	for _, s := range list {
		w = max(w, len(s.Name))
	}
	var out []string
	for i, s := range list {
		out = append(out, fmt.Sprintf("  %d  %-*s  %s", i+1, w, s.Name, serverDesc(s, current)))
	}
	return out
}

// pickServer finds a server by its number in the list or by name.
func pickServer(list []discover.Server, arg string) (discover.Server, bool) {
	if n, err := strconv.Atoi(arg); err == nil {
		if n >= 1 && n <= len(list) {
			return list[n-1], true
		}
		return discover.Server{}, false
	}
	for _, s := range list {
		if s.Name == arg {
			return s, true
		}
	}
	return discover.Server{}, false
}

// readPlain reads a line without history and completion.
func (app *App) readPlain(prompt string) (string, error) {
	hist, complete, paste := app.In.Hist, app.In.Complete, app.In.Paste
	app.In.Hist, app.In.Complete, app.In.Paste = nil, nil, nil
	defer func() { app.In.Hist, app.In.Complete, app.In.Paste = hist, complete, paste }()
	return app.In.ReadLine(prompt)
}

// backendCommand is /backend: list the running servers, or switch.
func (app *App) backendCommand(c context.Context, arg string) error {
	ui := app.UI
	if arg == "" && app.Screen != nil {
		app.serverPicker(c)
		return nil
	}
	if sub, rest, _ := strings.Cut(arg, " "); sub == "start" || sub == "stop" {
		return app.backendStartStop(c, sub, strings.TrimSpace(rest))
	}
	if arg == "" {
		app.servers = AddRunning(c, app.Cfg)
		if len(app.servers) == 0 {
			ui.Info("no AI server is running (current backend: " + app.BackendName + ")")
			return nil
		}
		ui.Info("running servers (/backend N switches):")
		for _, l := range serverLines(app.servers, app.BackendName) {
			ui.Out.Println(l)
		}
		return nil
	}
	if _, err := strconv.Atoi(arg); err == nil {
		if app.servers == nil {
			app.servers = AddRunning(c, app.Cfg)
		}
		s, ok := pickServer(app.servers, arg)
		if !ok {
			return fmt.Errorf("no server %s in the list; /backend shows it", arg)
		}
		arg = s.Name
	} else if _, ok := app.Cfg.Backends[arg]; !ok {
		app.servers = AddRunning(c, app.Cfg)
	}
	old := app.BackendName
	if err := app.Connect(c, arg); err != nil {
		app.BackendName = old
		if app.offerStartFor(c, arg, err) {
			return nil
		}
		return err
	}
	caps := app.Caps()
	ui.Info(fmt.Sprintf("backend %s · model %s · tools %v · images %s", arg, caps.Model, caps.Tools, visionText(app.Client.Vision)))
	return nil
}

func visionText(v llm.Vision) string {
	switch v {
	case llm.VisionYes:
		return "yes"
	case llm.VisionNo:
		return "no"
	}
	return "unknown"
}

// loadImage returns the stored copy of an attached image.
func (app *App) loadImage(file string) ([]byte, error) {
	return os.ReadFile(filepath.Join(app.Root, tools.ImageDir, filepath.Base(file)))
}

// fitBudget keeps the prompt budget inside the server's context, leaving a
// quarter for the answer.
func (app *App) fitBudget(serverContext int) {
	budget := app.Cfg.BudgetTokens
	if limit := serverContext * 3 / 4; limit > 0 && limit < budget {
		budget = limit
		app.UI.Info(fmt.Sprintf("the server's context is %dK: using a prompt budget of %s tokens", serverContext/1024, fmtK(budget)))
	}
	app.Agent.Eng.Budget = budget
	app.Content.Set.Budget = budget
}

// modelCommand is /model: list the server's models, or switch to one (for
// servers that serve several).
func (app *App) modelCommand(c context.Context, arg string) error {
	if app.Client == nil {
		return errors.New("not connected to a server (Ctrl+B or /backend)")
	}
	list, err := app.Client.Models(c)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errors.New(app.BackendName + " lists no models")
	}
	cur := app.Client.Model
	desc := func(m llm.ModelInfo) string {
		var parts []string
		if m.OwnedBy != "" {
			parts = append(parts, m.OwnedBy)
		}
		if n := m.Context(); n > 0 {
			parts = append(parts, fmt.Sprintf("%dK context", n/1024))
		}
		d := strings.Join(parts, " · ")
		if m.ID == cur {
			d += "  (current)"
		}
		return d
	}
	pick := ""
	switch {
	case arg != "":
		for i, m := range list {
			if m.ID == arg || strconv.Itoa(i+1) == arg {
				pick = m.ID
			}
		}
		if pick == "" {
			return fmt.Errorf("%s has no model %q (/model lists them)", app.BackendName, arg)
		}
	case app.Screen != nil:
		items := make([]term.Completion, len(list))
		sel := 0
		for i, m := range list {
			items[i] = term.Completion{Text: m.ID, Desc: desc(m)}
			if m.ID == cur {
				sel = i
			}
		}
		n := app.Screen.Choose("model:", items, sel)
		if n < 0 {
			return nil
		}
		pick = list[n].ID
	default:
		app.UI.Info("models of " + app.BackendName + " (/model N switches):")
		for i, m := range list {
			app.UI.Out.Println(fmt.Sprintf("  %d  %s  %s", i+1, m.ID, desc(m)))
		}
		return nil
	}
	if pick == cur {
		return nil
	}
	name := app.BackendName
	b := app.Cfg.Backends[name]
	old := b.Model
	b.Model = pick // for this run; the config file keeps its own value
	app.Cfg.Backends[name] = b
	if err := app.Connect(c, name); err != nil {
		b.Model = old
		app.Cfg.Backends[name] = b
		return err
	}
	app.UI.Info("model " + pick)
	return nil
}
