package agent

import "syscall"

// setParentDeathSignal makes the kernel send SIGTERM to the process when
// Reppu dies. It survives exec, so it reaches the server that a start
// script execs into.
func setParentDeathSignal(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGTERM }
