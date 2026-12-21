package agent

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

// KeeperMain runs "reppu __keeper": a small process that watches a server
// for Reppu, so the server stops when Reppu goes away (exit, kill -9, a
// crash), unless Reppu said "keep" first.
//
//	__keeper run -- CMD...   start CMD as its child; fd 3 is the control
//	                         pipe from Reppu, fd 4 gets the child's pid
//	__keeper adopt PGID      watch an already running server's process
//	                         group (a server a previous Reppu kept)
//
// Reppu holds the control pipe's write end. It writes "k" to keep the
// server; if the pipe closes without that, the keeper stops the server:
// SIGTERM to its process group, SIGKILL after 10 seconds.
func KeeperMain(args []string) int {
	// The keeper outlives everything but its own decision: Reppu stops a
	// server with SIGTERM to the whole group, and the keeper then simply
	// exits when its child does.
	// Catch rather than ignore the signals: an ignored signal stays
	// ignored in the server it starts, a caught one does not.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	go func() {
		for range sigs {
		}
	}()
	ctl := os.NewFile(3, "control")
	if ctl == nil || len(args) < 2 {
		fmt.Fprintln(os.Stderr, "reppu __keeper: run -- CMD..., or adopt PGID")
		return 2
	}
	keep := make(chan bool, 1)
	go func() {
		b, _ := io.ReadAll(ctl) // until Reppu closes it (or dies)
		keep <- len(b) > 0 && b[0] == 'k'
	}()
	switch args[0] {
	case "run":
		if args[1] != "--" || len(args) < 3 {
			return 2
		}
		cmd := exec.Command(args[2], args[3:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "reppu: could not start the server:", err)
			return 1
		}
		if pf := os.NewFile(4, "pid"); pf != nil {
			fmt.Fprintf(pf, "%d\n", cmd.Process.Pid)
			pf.Close()
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		pgid := syscall.Getpgrp()
		select {
		case <-done:
			return exitCode(cmd)
		case k := <-keep:
			if k {
				return 0 // the server runs on without us
			}
			stopGroup(pgid, func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			})
			return 0
		}
	case "adopt":
		pgid, err := strconv.Atoi(args[1])
		if err != nil || pgid <= 1 {
			return 2
		}
		gone := func() bool { return syscall.Kill(-pgid, 0) != nil }
		for {
			select {
			case k := <-keep:
				if !k {
					stopGroup(pgid, gone)
				}
				return 0
			case <-time.After(time.Second):
				if gone() {
					return 0 // the server exited by itself
				}
			}
		}
	}
	return 2
}

// stopGroup sends SIGTERM to a process group and SIGKILL if it has not
// stopped (done reports so) after 10 seconds. The keeper itself may be in
// the group: it catches SIGTERM, and SIGKILL is the last thing it sends.
func stopGroup(pgid int, done func() bool) {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	for i := 0; i < 100; i++ {
		if done() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

func exitCode(cmd *exec.Cmd) int {
	if cmd.ProcessState != nil {
		if c := cmd.ProcessState.ExitCode(); c >= 0 {
			return c
		}
	}
	return 1
}
