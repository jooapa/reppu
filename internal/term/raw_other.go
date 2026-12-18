//go:build !linux

package term

import "errors"

// State is a saved terminal state.
type State struct{}

// IsTerminal reports false: raw mode is implemented for Linux only.
func IsTerminal(fd int) bool { return false }

// MakeRaw is unsupported on this platform.
func MakeRaw(fd int) (*State, error) { return nil, errors.New("raw mode not supported") }

// Restore does nothing on this platform.
func Restore(fd int, st *State) error { return nil }

// Size returns a default size.
func Size(fd int) (int, int) { return 80, 24 }

// Readable reports true so callers fall back to a blocking read.
func Readable(fd int, ms int) bool { return true }

// FlushInput does nothing on this platform.
func FlushInput(fd int) error { return nil }
