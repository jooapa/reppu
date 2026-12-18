//go:build !linux

package safety

import (
	"errors"
	"fmt"
	"os"
)

// LandlockABI returns 0: Landlock exists only on Linux.
func LandlockABI() int { return 0 }

// SandboxRules lists the paths a sandboxed command may use.
type SandboxRules struct {
	ReadExec  []string
	ReadWrite []string
}

// DefaultRules returns an empty rule set on this platform.
func DefaultRules(root string) SandboxRules { return SandboxRules{} }

// Restrict always fails on this platform.
func Restrict(rules SandboxRules, allowNet bool) error {
	return errors.New("landlock is only available on Linux")
}

// SandboxMain reports that sandboxing is unsupported.
func SandboxMain(args []string) int {
	fmt.Fprintln(os.Stderr, "reppu sandbox: not supported on this platform")
	return 126
}
