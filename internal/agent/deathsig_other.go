//go:build !linux

package agent

import "syscall"

// setParentDeathSignal does nothing outside Linux: a server Reppu started
// is stopped when Reppu exits normally, but not if Reppu is killed.
func setParentDeathSignal(*syscall.SysProcAttr) {}
