package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"reppu/internal/safety"
)

const (
	headLines     = 100
	tailLines     = 100
	maxModelBytes = 16 << 10
	captureHead   = 1 << 20 // bytes of output kept from the start
	captureTail   = 1 << 20 // bytes kept from the end
)

// capture keeps the first and last MiB of output.
type capture struct {
	head    []byte
	tail    []byte
	dropped int64
	onData  func([]byte)
}

func (c *capture) Write(p []byte) (int, error) {
	if c.onData != nil {
		c.onData(p)
	}
	n := len(p)
	if room := captureHead - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	if len(p) > 0 {
		c.tail = append(c.tail, p...)
		if over := len(c.tail) - captureTail; over > 0 {
			c.dropped += int64(over)
			c.tail = append(c.tail[:0], c.tail[over:]...)
		}
	}
	return n, nil
}

func (c *capture) String() string {
	if c.dropped > 0 {
		return string(c.head) + fmt.Sprintf("\n[… %d bytes omitted …]\n", c.dropped) + string(c.tail)
	}
	return string(c.head) + string(c.tail)
}

// TruncateOutput keeps the first and last 100 lines and at most 16 KiB.
func TruncateOutput(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > headLines+tailLines {
		omitted := len(lines) - headLines - tailLines
		lines = append(append(lines[:headLines:headLines], fmt.Sprintf("[… %d lines omitted …]", omitted)), lines[len(lines)-tailLines:]...)
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxModelBytes {
		half := maxModelBytes / 2
		out = out[:half] + fmt.Sprintf("\n[… %d bytes omitted …]\n", len(out)-maxModelBytes) + out[len(out)-half:]
	}
	return out
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (e *Env) bash(ctx context.Context, args string) Result {
	// /sandbox off applies to the very next bash call only, whatever its
	// outcome: a denied or refused call must not leave it armed for a later
	// allowlisted command.
	sandboxOff := e.SandboxOffOnce
	e.SandboxOffOnce = false
	var a struct {
		Command string  `json:"command"`
		Timeout flexInt `json:"timeout"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return errResult("bash", "", err.Error())
	}
	cmd := strings.TrimSpace(a.Command)
	if cmd == "" {
		return errResult("bash", "", "empty command")
	}
	short := oneLine(cmd, 60)
	sandbox := e.Sandbox && !sandboxOff
	v := e.Policy.Check(cmd)
	if v.Decision == safety.Allow && !sandbox {
		// Allowlisted is not enough when model-written code would run
		// with the user's full rights.
		if why := safety.RunsProjectCode(cmd); why != "" {
			v = safety.Verdict{Decision: safety.Ask, Reason: why + " and the sandbox is off"}
		}
	}
	approved := false
	switch v.Decision {
	case safety.Deny:
		return Result{Output: "user denied: " + v.Reason, Summary: "run " + short + " → denied (" + v.Reason + ")", IsError: true, Command: cmd}
	case safety.Ask:
		if e.NonInteractive || e.Approver == nil {
			return Result{Output: "denied: " + v.Reason + " (non-interactive mode runs only allowlisted commands)",
				Summary: "run " + short + " → denied (not allowlisted)", IsError: true, Command: cmd}
		}
		ans := e.Approver.ApproveCommand(cmd, v)
		if !ans.Run {
			msg := "user denied"
			if ans.Reason != "" {
				msg += ": " + ans.Reason
			}
			return Result{Output: msg, Summary: "run " + short + " → denied", IsError: true, Command: cmd}
		}
		approved = true
		if ans.Always && v.Suggest != "" && e.AddAllow != nil {
			e.AddAllow(v.Suggest)
		}
		if ans.Command != "" && ans.Command != cmd {
			cmd = ans.Command
			short = oneLine(cmd, 60)
			// An edited command is re-checked for deny rules only; the user typed it.
			if v2 := e.Policy.Check(cmd); v2.Decision == safety.Deny {
				return Result{Output: "user denied: " + v2.Reason, Summary: "run " + short + " → denied", IsError: true, Command: cmd}
			}
		}
	}
	timeout := 120 * time.Second
	if a.Timeout.Set && a.Timeout.V > 0 {
		timeout = time.Duration(min(a.Timeout.V, 3600)) * time.Second
	}
	if e.OnStart != nil {
		e.OnStart(short)
	}
	snap := safety.SnapshotGit(e.Paths.Root)
	start := time.Now()
	out, code, err := e.runCommand(ctx, cmd, timeout, sandbox)
	dur := time.Since(start)
	gitNote := e.guardGit(snap, cmd, approved)
	full := out
	status := "ok"
	if code != 0 {
		status = fmt.Sprintf("exit %d", code)
	}
	header := fmt.Sprintf("exit=%d (%.1fs)", code, dur.Seconds())
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		header += fmt.Sprintf(" [killed: timeout after %s]", timeout)
		status = "timeout"
	case errors.Is(err, context.Canceled):
		header += " [cancelled by user]"
		status = "cancelled"
	case err != nil:
		header += " [" + err.Error() + "]"
		status = "error"
	}
	if !sandbox && e.Sandbox {
		header += " [ran without sandbox]"
	}
	model := header
	if t := TruncateOutput(out); strings.TrimSpace(t) != "" {
		model += "\n" + t
	}
	if gitNote != "" {
		model += "\n" + gitNote
		full += "\n" + gitNote
	}
	return Result{
		Output: model, Full: header + "\n" + full, Command: cmd,
		Summary: fmt.Sprintf("run %s → %s (%.1fs)", short, status, dur.Seconds()),
		Exit:    code, Total: countLines(out), Tail: lastLines(out, 3), IsError: code != 0 || err != nil,
	}
}

// guardGit compares the git files that can make git run code (config,
// hooks, info/attributes; see safety.GitSnapshot) with snap. Changes are
// undone, except after a command the user approved that runs git itself
// (git init, git config): those are reported only. It returns a note for
// the tool result, or "".
func (e *Env) guardGit(snap *safety.GitSnapshot, cmd string, approved bool) string {
	var changes []safety.GitChange
	restore := !(approved && safety.InvokesGit(cmd))
	if restore {
		changes = snap.Restore()
	} else {
		changes = snap.Diff()
	}
	if len(changes) == 0 {
		return ""
	}
	var list []string
	for _, c := range changes {
		list = append(list, c.String())
	}
	var msg string
	if restore {
		msg = "the command changed git config/hooks, which git could run outside the sandbox; reppu undid it: " + strings.Join(list, ", ")
	} else {
		msg = "the approved git command changed git config/hooks: " + strings.Join(list, ", ")
	}
	if e.OnWarn != nil {
		e.OnWarn(msg)
	}
	return "[reppu: " + msg + "]"
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ; ")), " ")
	if len([]rune(s)) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

// runCommand runs cmd with /bin/bash in its own process group. On context
// cancel it sends SIGINT to the group and SIGKILL after 3 seconds.
func (e *Env) runCommand(ctx context.Context, cmd string, timeout time.Duration, sandbox bool) (string, int, error) {
	root := e.Paths.Root
	tmp := filepath.Join(root, ".reppu", "tmp")
	if err := safety.PrivateDir(root, tmp); err != nil {
		return "", -1, fmt.Errorf("temp dir: %w", err)
	}
	argv := []string{"/bin/bash", "-c", cmd}
	if sandbox {
		self := e.SandboxSelf
		pre := []string{self, "__sandbox"}
		if e.AllowNet {
			pre = append(pre, "--net")
		}
		argv = append(append(pre, root, "--"), argv...)
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = root
	c.Env = safety.CleanEnv(os.Environ(), "NO_COLOR=1", "PAGER=cat", "GIT_PAGER=cat", "TMPDIR="+tmp, "TERM=dumb")
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return "", -1, err
	}
	defer devnull.Close()
	c.Stdin = devnull
	capt := &capture{onData: e.OnOutput}
	c.Stdout = capt
	c.Stderr = capt
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.WaitDelay = 4 * time.Second
	if err := c.Start(); err != nil {
		return "", -1, fmt.Errorf("start: %w", err)
	}
	pgid := c.Process.Pid
	done := make(chan struct{})
	e.setRunning(pgid, done)
	defer e.setRunning(0, nil)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-done:
			return
		case <-tctx.Done():
		}
		_ = syscall.Kill(-pgid, syscall.SIGINT)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}()
	werr := c.Wait()
	close(done)
	<-stopped
	code := 0
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
		if code == -1 {
			code = 128 + int(syscall.SIGKILL)
			if ws, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				code = 128 + int(ws.Signal())
			}
		}
	}
	// After the main process exits, stray background children in the group
	// are cleaned up so they cannot outlive the tool call.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	if ctxErr := tctx.Err(); ctxErr != nil {
		if ctx.Err() != nil {
			return capt.String(), code, context.Canceled
		}
		return capt.String(), code, context.DeadlineExceeded
	}
	var ee *exec.ExitError
	if werr != nil && !errors.As(werr, &ee) && !errors.Is(werr, exec.ErrWaitDelay) {
		return capt.String(), code, werr
	}
	return capt.String(), code, nil
}

func (e *Env) setRunning(pgid int, done chan struct{}) {
	e.runMu.Lock()
	e.runPgid, e.runDone = pgid, done
	e.runMu.Unlock()
}

// Running reports whether a bash command is running.
func (e *Env) Running() bool {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	return e.runPgid != 0
}

// KillRunning stops the running command, if any, before reppu exits: its
// process group gets SIGTERM, then SIGKILL after grace. It returns once the
// command has exited (or a second after the SIGKILL).
func (e *Env) KillRunning(grace time.Duration) {
	e.runMu.Lock()
	pgid, done := e.runPgid, e.runDone
	e.runMu.Unlock()
	if pgid == 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(grace):
	}
	// Also reaches background children left in the group.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}
