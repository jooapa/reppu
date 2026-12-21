package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"reppu/internal/term"
)

// keptServer is what Reppu writes when it exits and keeps a server it
// started running, so the next Reppu can take it over.
type keptServer struct {
	PID       int    `json:"pid"`
	PGID      int    `json:"pgid"`
	StartTime string `json:"start_time"` // from /proc, so a reused pid is not mistaken for the server
	Log       string `json:"log"`
	Command   string `json:"command"`
}

func (app *App) serversDir() string { return filepath.Join(app.Paths.StateDir, "servers") }

func (app *App) keptFile(name string) string {
	return filepath.Join(app.serversDir(), name+".json")
}

// spawnServer starts a backend's start command through a keeper (reppu
// __keeper run), in a session of its own, with its output in logPath.
func (app *App) spawnServer(name, command, logPath string) (*startedServer, error) {
	if err := os.MkdirAll(app.serversDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ctlR, ctlW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	pidR, pidW, err := os.Pipe()
	if err != nil {
		ctlR.Close()
		ctlW.Close()
		return nil, err
	}
	cmd := exec.Command(app.self, "__keeper", "run", "--", "sh", "-c", command)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.ExtraFiles = []*os.File{ctlR, pidW} // fd 3, fd 4
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	ctlR.Close()
	pidW.Close()
	if err != nil {
		ctlW.Close()
		pidR.Close()
		return nil, fmt.Errorf("could not start %s: %v", name, err)
	}
	s := &startedServer{pgid: cmd.Process.Pid, ctl: ctlW, done: make(chan struct{}), log: logPath, command: command}
	go func() {
		_ = cmd.Wait() // the keeper exits when the server does
		close(s.done)
	}()
	pidCh := make(chan int, 1)
	go func() {
		line, _ := bufio.NewReader(pidR).ReadString('\n')
		pidR.Close()
		n, _ := strconv.Atoi(strings.TrimSpace(line))
		pidCh <- n
	}()
	select {
	case s.pid = <-pidCh:
	case <-time.After(5 * time.Second):
	}
	app.Sess.Log("server_start", map[string]string{"backend": name, "command": command})
	return s, nil
}

// keepServer leaves a started server running when Reppu exits: it tells
// the keeper to let go and records the server for the next Reppu.
func (app *App) keepServer(name string) error {
	s := app.started[name]
	if s == nil || s.pid <= 0 {
		return errors.New("its process is unknown")
	}
	k := keptServer{PID: s.pid, PGID: s.pgid, StartTime: procStartTime(s.pid), Log: s.log, Command: s.command}
	data, _ := json.MarshalIndent(k, "", "  ")
	if err := os.WriteFile(app.keptFile(name), data, 0o600); err != nil {
		return err
	}
	if _, err := s.ctl.Write([]byte("k")); err != nil {
		return err
	}
	s.ctl.Close()
	app.Sess.Log("server_keep", map[string]string{"backend": name})
	return nil
}

// adoptServers takes over the servers a previous Reppu kept running: each
// gets a new keeper (reppu __keeper adopt), so it again stops with this
// Reppu unless kept again, and /log, /model stop and switching work as for
// a server this Reppu started. Records of servers that are gone are
// removed.
func (app *App) adoptServers() {
	files, _ := filepath.Glob(filepath.Join(app.serversDir(), "*.json"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		var k keptServer
		data, err := os.ReadFile(f)
		os.Remove(f) // written again if this Reppu keeps it too
		if err != nil || json.Unmarshal(data, &k) != nil || k.PID <= 1 || k.PGID <= 1 {
			continue
		}
		if _, ok := app.Cfg.Backends[name]; !ok || !alive(k.PID) || k.StartTime == "" || procStartTime(k.PID) != k.StartTime {
			continue
		}
		ctlR, ctlW, err := os.Pipe()
		if err != nil {
			continue
		}
		cmd := exec.Command(app.self, "__keeper", "adopt", strconv.Itoa(k.PGID))
		cmd.ExtraFiles = []*os.File{ctlR}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		err = cmd.Start()
		ctlR.Close()
		if err != nil {
			ctlW.Close()
			continue
		}
		go func() { _ = cmd.Wait() }()
		s := &startedServer{pid: k.PID, pgid: k.PGID, ctl: ctlW, done: make(chan struct{}), log: k.Log, command: k.Command, adopted: true}
		go func() {
			for alive(s.pid) {
				time.Sleep(time.Second)
			}
			close(s.done)
		}()
		if app.started == nil {
			app.started = map[string]*startedServer{}
		}
		app.started[name] = s
		app.Sess.Log("server_adopt", map[string]any{"backend": name, "pid": k.PID})
	}
}

// alive reports whether a process exists and is not a zombie.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil && !errors.Is(syscall.Kill(pid, 0), syscall.EPERM) {
		return false
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		if i := strings.LastIndexByte(string(b), ')'); i >= 0 && i+2 < len(b) && b[i+2] == 'Z' {
			return false
		}
	}
	return true
}

// procStartTime is a process's start time (field 22 of /proc/PID/stat),
// "" where there is no /proc.
func procStartTime(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return ""
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return ""
	}
	return f[19] // field 22 counted from the pid
}

// stoppable lists the running servers that Reppu would stop on exit.
func (app *App) stoppable() []string {
	var out []string
	for n, s := range app.started {
		if s.running() && app.leavePolicy(n, "exit") == "stop" {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// askKeepServers asks, for each server Reppu would stop on exit, whether
// to stop it (the default: Enter, Esc or Ctrl+C) or keep it running.
func (app *App) askKeepServers() {
	if app.NonInteractive {
		return
	}
	for _, n := range app.stoppable() {
		if app.keep == nil {
			app.keep = map[string]bool{}
		}
		if app.Screen != nil {
			items := []term.Completion{
				{Text: "stop", Desc: "stop it and free its memory"},
				{Text: "keep", Desc: "keep it running; the next reppu connects to it again"},
			}
			app.keep[n] = app.Screen.Choose("exiting: "+n+" is running. Stop it?", items, 0) == 1
			continue
		}
		app.keep[n] = app.UI.Confirm("keep " + n + " running after exit?")
	}
}
