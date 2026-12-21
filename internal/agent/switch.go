package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"reppu/internal/llm"
	"reppu/internal/term"
)

// modelChoice is one entry of the /model menu: a model on a server.
type modelChoice struct {
	backend string
	model   string // "" = the backend's configured model
	running bool
	ctx     int
}

// modelChoices lists every model Reppu can switch to: the models of the
// running servers, then configured servers that are not running but can be
// started.
func (app *App) modelChoices(c context.Context) []modelChoice {
	list := AddRunning(c, app.Cfg)
	var out []modelChoice
	running := map[string]bool{}
	for _, s := range list {
		running[s.Name] = true
		if s.Loading {
			out = append(out, modelChoice{backend: s.Name, model: s.Model, running: true})
			continue
		}
		b := app.Cfg.Backends[s.Name]
		hp, _ := llm.HostPort(b.URL)
		cl := llm.NewClient(s.Name, b.URL, b.Model, "", 5*time.Second, []string{hp})
		pc, cancel := context.WithTimeout(c, 3*time.Second)
		models, err := cl.Models(pc)
		cancel()
		if err != nil || len(models) == 0 {
			out = append(out, modelChoice{backend: s.Name, model: s.Model, running: true, ctx: s.Context})
			continue
		}
		for _, m := range models {
			out = append(out, modelChoice{backend: s.Name, model: m.ID, running: true, ctx: m.Context()})
		}
	}
	for _, n := range app.startable(running) {
		m := app.Cfg.Backends[n].Model
		if m == "auto" {
			m = ""
		}
		out = append(out, modelChoice{backend: n, model: m})
	}
	return out
}

// label is how a model shows in the menu.
func (m modelChoice) label() string {
	if m.model == "" {
		return m.backend
	}
	return filepath.Base(m.model)
}

// modelCommand is /model: a menu of every model on every server (running
// or startable); picking one switches to it, starting its server and
// releasing the current one as on_switch says. /model stop releases the
// current model.
func (app *App) modelCommand(c context.Context, arg string) error {
	if arg == "stop" {
		return app.stopCurrent(c)
	}
	app.UI.Out.StartSpinner(c, func() string { return "looking for models…" })
	choices := app.modelChoices(c)
	app.UI.Out.StopSpinner()
	if len(choices) == 0 {
		return errors.New("no server is running and none has a start command (see backends.NAME.start)")
	}
	cur := -1
	for i, m := range choices {
		if app.Client != nil && m.running && m.backend == app.BackendName && m.model == app.Client.Model {
			cur = i
		}
	}
	desc := func(m modelChoice, i int) string {
		var parts []string
		parts = append(parts, m.backend)
		if m.running {
			if m.ctx > 0 {
				parts = append(parts, fmt.Sprintf("%dK context", m.ctx/1024))
			}
		} else {
			parts = append(parts, "not running · starts with: "+clipRunes(app.Cfg.Backends[m.backend].Start, 40))
		}
		d := strings.Join(parts, " · ")
		if i == cur {
			d += "  (current)"
		}
		return d
	}
	pick := -1
	switch {
	case arg != "":
		for i, m := range choices {
			if strconv.Itoa(i+1) == arg || m.model == arg || m.label() == arg || (m.model == "" && m.backend == arg) {
				pick = i
				break
			}
		}
		if pick < 0 {
			return fmt.Errorf("no model %q (/model lists them)", arg)
		}
	case app.Screen != nil:
		items := make([]term.Completion, 0, len(choices)+1)
		for i, m := range choices {
			items = append(items, term.Completion{Text: m.label(), Desc: desc(m, i)})
		}
		canStop := app.Client != nil
		if canStop {
			items = append(items, term.Completion{Text: "stop", Desc: "stop " + app.BackendName + " and free its memory"})
		}
		n := app.Screen.Choose("model:", items, max(cur, 0))
		if n < 0 {
			return nil
		}
		if canStop && n == len(choices) {
			return app.stopCurrent(c)
		}
		pick = n
	default:
		app.UI.Info("models (/model N switches, /model stop stops the current one):")
		w := 0
		for _, m := range choices {
			w = max(w, len([]rune(m.label())))
		}
		for i, m := range choices {
			app.UI.Out.Println(fmt.Sprintf("  %d  %-*s  %s", i+1, w, m.label(), desc(m, i)))
		}
		return nil
	}
	if pick == cur {
		return nil
	}
	return app.switchTo(c, choices[pick])
}

// switchTo connects to a model, starting its server if needed, and
// releases the model it leaves (on_switch). A server that has to be started
// gets the memory first, so the old one is released before it starts.
func (app *App) switchTo(c context.Context, m modelChoice) error {
	prev := ""
	if app.Client != nil && app.BackendName != m.backend {
		prev = app.BackendName
	}
	if !m.running {
		if prev != "" {
			app.release(prev, "switch")
		}
		if err := app.startServer(c, m.backend); err != nil {
			return err
		}
		prev = ""
	}
	if err := app.connectModel(c, m.backend, m.model); err != nil {
		return err
	}
	caps := app.Caps()
	app.UI.Info(fmt.Sprintf("model %s · on %s · tools %v · images %s", caps.Model, m.backend, caps.Tools, visionText(app.Client.Vision)))
	if prev != "" {
		app.release(prev, "switch")
	}
	return nil
}

// connectModel connects to a backend with a model it serves ("" keeps the
// configured one). The choice holds for this run; the config file keeps its
// own value.
func (app *App) connectModel(c context.Context, name, model string) error {
	b := app.Cfg.Backends[name]
	old := b.Model
	if model != "" {
		b.Model = model
		app.Cfg.Backends[name] = b
	}
	prevName := app.BackendName
	if err := app.Connect(c, name); err != nil {
		b.Model = old
		app.Cfg.Backends[name] = b
		app.BackendName = prevName
		return err
	}
	return nil
}

// release lets go of a backend's model as its on_switch (why = "switch")
// says: keep does nothing; stop stops a server Reppu started and asks
// any other to sleep; sleep asks it to sleep (POST /sleep).
func (app *App) release(name, why string) {
	b := app.Cfg.Backends[name]
	how := app.leavePolicy(name, why)
	if how == "keep" {
		return
	}
	if how == "stop" && app.started[name] != nil && app.started[name].running() {
		app.UI.Info("stopping " + name + " (on_" + why + ")")
		app.stopServer(name, 10*time.Second)
		return
	}
	if sleepServer(b.URL, 30*time.Second) {
		app.UI.Info(name + " is asleep: its memory is free until it is used again (on_" + why + ")")
	}
}

// stopCurrent is /model stop: stop the current model's server if Reppu
// started it, else ask it to sleep.
func (app *App) stopCurrent(c context.Context) error {
	name := app.BackendName
	if app.Client == nil || name == "" {
		return errors.New("no model is in use")
	}
	switch {
	case app.started[name] != nil && app.started[name].running():
		app.stopServer(name, 10*time.Second)
		app.UI.Info("stopped " + name)
	case sleepServer(app.Cfg.Backends[name].URL, 30*time.Second):
		app.UI.Info(name + " is asleep: its memory is free; the next message wakes it")
		return nil // still connected: it wakes on the next request
	default:
		return fmt.Errorf("Reppu did not start %s and it cannot sleep, so Reppu leaves it running (stop it where you started it)", name)
	}
	app.Client = nil
	app.pushStatus()
	return nil
}

// sleepServer asks a server to free its memory (POST /sleep, as Extensa
// has) and reports whether it did; servers without it answer 404.
func sleepServer(baseURL string, timeout time.Duration) bool {
	u := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1") + "/sleep"
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode/100 == 2
}
