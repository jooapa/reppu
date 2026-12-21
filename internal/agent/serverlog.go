package agent

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"reppu/internal/serverlog"
)

// logSource finds where a backend's server log can be read: the output of
// a server Reppu started, the backend's log setting, the process that
// listens on its port (its log file or systemd journal), or the output a
// server Reppu started in an earlier run left behind.
func (app *App) logSource(name string) (serverlog.Source, error) {
	b, ok := app.Cfg.Backends[name]
	if !ok {
		return serverlog.Source{}, fmt.Errorf("unknown backend %q", name)
	}
	if s := app.started[name]; s != nil {
		return serverlog.Source{File: s.log, Desc: "started by Reppu"}, nil
	}
	if b.Log != "" {
		p := b.Log
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		return serverlog.Source{File: p, Desc: "backends." + name + ".log"}, nil
	}
	var portErr error
	if u, err := url.Parse(b.URL); err == nil && isLocalHost(u.Hostname()) {
		port, _ := strconv.Atoi(u.Port())
		if port == 0 {
			port = 80
		}
		src, err := serverlog.ForPort(port)
		if err == nil {
			return src, nil
		}
		portErr = err
	} else {
		portErr = fmt.Errorf("%s is on another machine: set backends.%s.log to a log file you can read here", b.URL, name)
	}
	old := filepath.Join(app.Paths.StateDir, "servers", name+".log")
	if fi, err := os.Stat(old); err == nil && fi.Size() > 0 {
		return serverlog.Source{File: old, Desc: "from when Reppu last started it (" + fi.ModTime().Format("Jan 02 15:04") + ")"}, nil
	}
	return serverlog.Source{}, portErr
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasPrefix(h, "127.")
}

// logCommand is /log [NAME] [N] [follow]: the last N lines of a server's
// log, or new lines as they come until Esc.
func (app *App) logCommand(c context.Context, arg string) error {
	name, n, follow := "", 40, false
	for _, f := range strings.Fields(arg) {
		switch v, err := strconv.Atoi(f); {
		case f == "follow" || f == "-f":
			follow = true
		case err == nil && v > 0:
			n = min(v, 2000)
		default:
			name = f
		}
	}
	if name == "" {
		name = app.BackendName
	}
	if name == "" {
		return errors.New("which server? /log NAME")
	}
	src, err := app.logSource(name)
	if err != nil {
		return err
	}
	ui := app.UI
	ls, err := src.Tail(c, n)
	if err != nil {
		return err
	}
	ui.Info(fmt.Sprintf("log of %s: %s (%s)", name, src, src.Desc))
	for _, l := range ls {
		ui.Out.Println(ui.Out.Dim(l))
	}
	if len(ls) == 0 {
		ui.Info("(empty so far)")
	}
	if !follow {
		return nil
	}
	if app.Screen != nil {
		ui.Out.StartSpinner(c, func() string { return "following the log of " + name + " · Esc stops" })
		defer ui.Out.StopSpinner()
	} else {
		ui.Info("following; Ctrl+C stops")
	}
	err = src.Follow(c, func(l string) { ui.Out.Println(ui.Out.Dim(l)) })
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
