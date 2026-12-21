package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"reppu/internal/llm"
	"reppu/internal/term"
)

// startWait is how long Reppu waits for a started server to answer.
var startWait = 10 * time.Minute

// startedServer is a server Reppu started (or adopted: one a previous
// Reppu kept running). A keeper process watches it and stops it when Reppu
// goes away, unless Reppu tells it to keep the server.
type startedServer struct {
	pid, pgid int           // the server (sh running the start command) and its process group
	ctl       *os.File      // the keeper's control pipe: "k" keeps the server, closing stops it
	done      chan struct{} // closed when the server exits
	log       string
	command   string
	adopted   bool
}

func (s *startedServer) running() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// startable lists the backends with a start command, the default one
// first, leaving out those in skip.
func (app *App) startable(skip map[string]bool) []string {
	var out []string
	for name, b := range app.Cfg.Backends {
		if b.Start != "" && !skip[name] {
			out = append(out, name)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i] == app.Cfg.DefaultBackend) != (out[j] == app.Cfg.DefaultBackend) {
			return out[i] == app.Cfg.DefaultBackend
		}
		return out[i] < out[j]
	})
	return out
}

// offerStart asks which configured server to start when none runs, starts
// it and connects. It reports whether it connected.
func (app *App) offerStart(c context.Context) bool {
	cands := app.startable(nil)
	if len(cands) == 0 {
		return false
	}
	pick := ""
	if app.Screen != nil {
		items := make([]term.Completion, 0, len(cands)+1)
		for _, n := range cands {
			items = append(items, term.Completion{Text: n, Desc: "start it: " + clipRunes(app.Cfg.Backends[n].Start, 60)})
		}
		items = append(items, term.Completion{Text: "none", Desc: "do not start anything"})
		n := app.Screen.Choose("no AI server is running. Start one?", items, 0)
		if n < 0 || n >= len(cands) {
			return false
		}
		pick = cands[n]
	} else if app.UI.Confirm(fmt.Sprintf("no AI server is running. Start %s (%s)?", cands[0], clipRunes(app.Cfg.Backends[cands[0]].Start, 60))) {
		pick = cands[0]
	}
	if pick == "" {
		return false
	}
	return app.startAndConnect(c, pick) == nil
}

// startAndConnect starts a backend's server, waits until it answers and
// connects to it.
func (app *App) startAndConnect(c context.Context, name string) error {
	// The server about to start gets the memory: release the current one.
	if app.Client != nil && app.BackendName != "" && app.BackendName != name {
		app.release(app.BackendName, "switch")
	}
	if err := app.startServer(c, name); err != nil {
		app.UI.Error(err.Error())
		return err
	}
	old := app.BackendName
	if err := app.Connect(c, name); err != nil {
		app.BackendName = old
		app.UI.Error(err.Error())
		return err
	}
	caps := app.Caps()
	app.UI.Info(fmt.Sprintf("backend %s · model %s · tools %v · images %s", name, caps.Model, caps.Tools, visionText(app.Client.Vision)))
	return nil
}

// startServer runs a backend's start command through a keeper (so it
// stops with Reppu unless kept; see keeper.go) and waits until
// the server lists its models.
func (app *App) startServer(c context.Context, name string) error {
	b, ok := app.Cfg.Backends[name]
	if !ok {
		return fmt.Errorf("unknown backend %q", name)
	}
	if b.Start == "" {
		return fmt.Errorf("backend %s has no start command (set backends.%s.start in /config)", name, name)
	}
	if app.started == nil {
		app.started = map[string]*startedServer{}
	}
	s := app.started[name]
	if s == nil || !s.running() {
		dir := filepath.Join(app.Paths.StateDir, "servers")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		logPath := filepath.Join(dir, name+".log")
		var err error
		if s, err = app.spawnServer(name, b.Start, logPath); err != nil {
			return err
		}
		app.started[name] = s
		app.Sess.Log("server_start", map[string]string{"backend": name, "command": b.Start})
	}
	t0 := time.Now()
	app.UI.Out.StartSpinner(c, func() string {
		return fmt.Sprintf("starting %s… %ds (log: %s)", name, int(time.Since(t0).Seconds()), s.log)
	})
	defer app.UI.Out.StopSpinner()
	var allowed []string
	if hp, err := llm.HostPort(b.URL); err == nil {
		allowed = []string{hp}
	}
	client := llm.NewClient(name, b.URL, b.Model, "", 5*time.Second, allowed)
	for {
		pc, cancel := context.WithTimeout(c, 3*time.Second)
		_, _, err := client.ResolveModel(pc)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-s.done:
			return fmt.Errorf("the start command of %s exited before the server answered%s", name, logTail(s.log, 6))
		case <-c.Done():
			return fmt.Errorf("stopped waiting; %s keeps starting in the background (/backend %s connects later)", name, name)
		case <-time.After(time.Second):
		}
		if time.Since(t0) > startWait {
			return fmt.Errorf("%s did not answer within %s (log: %s)", name, startWait, s.log)
		}
	}
}

// stopServer stops a server Reppu started: SIGTERM to its process group,
// then SIGKILL after grace. It reports whether there was one to stop.
func (app *App) stopServer(name string, grace time.Duration) bool {
	s := app.started[name]
	if s == nil || !s.running() {
		return false
	}
	_ = syscall.Kill(-s.pgid, syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(grace):
		_ = syscall.Kill(-s.pgid, syscall.SIGKILL)
		<-s.done
	}
	s.ctl.Close() // the keeper has nothing left to watch
	app.Sess.Log("server_stop", map[string]string{"backend": name})
	return true
}

// serverOnExit applies each used backend's on_exit when Reppu exits.
func (app *App) serverOnExit() {
	if app.exited {
		return
	}
	app.exited = true
	names := map[string]bool{}
	for n := range app.used {
		names[n] = true
	}
	for n := range app.started {
		names[n] = true
	}
	for n := range names {
		how := app.leavePolicy(n, "exit")
		if s := app.started[n]; s != nil && s.running() && (how == "keep" || app.keep[n]) {
			if err := app.keepServer(n); err != nil {
				fmt.Fprintf(os.Stderr, "reppu: could not keep %s: %v\n", n, err)
			} else if !app.NonInteractive {
				fmt.Fprintf(os.Stderr, "reppu: %s keeps running (log: %s); the next reppu connects to it\n", n, s.log)
			}
			continue
		}
		if how == "keep" {
			continue
		}
		if s := app.started[n]; how == "stop" && s != nil && s.running() {
			if !app.NonInteractive {
				fmt.Fprintf(os.Stderr, "reppu: stopping %s…\n", n)
			}
			app.stopServer(n, 10*time.Second)
			continue
		}
		if app.used[n] {
			sleepServer(app.Cfg.Backends[n].URL, 5*time.Second)
		}
	}
}

// leavePolicy is what happens to a backend's server when Reppu leaves it (why:
// "switch" or "exit"): stop (the default), sleep or keep.
func (app *App) leavePolicy(name, why string) string {
	b := app.Cfg.Backends[name]
	how := b.OnExit
	if why == "switch" {
		how = b.OnSwitch
	}
	if how == "" {
		how = "stop"
	}
	return how
}

// backendStartStop handles /backend start [NAME] and /backend stop [NAME].
func (app *App) backendStartStop(c context.Context, sub, name string) error {
	if name == "" {
		name = app.BackendName
		if sub == "start" {
			if cands := app.startable(nil); len(cands) > 0 && (name == "" || app.Cfg.Backends[name].Start == "") {
				name = cands[0]
			}
		}
	}
	if name == "" {
		return errors.New("which backend? /backend " + sub + " NAME")
	}
	if sub == "stop" {
		if !app.stopServer(name, 10*time.Second) {
			return fmt.Errorf("Reppu did not start %s, so it does not stop it", name)
		}
		if app.BackendName == name {
			app.Client = nil
		}
		app.UI.Info("stopped " + name)
		return nil
	}
	return app.startAndConnect(c, name)
}

// logTail returns the last n lines of a log file, indented, or "".
func logTail(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return ":\n    " + strings.Join(lines, "\n    ") + "\n  (log: " + path + ")"
}
