//go:build linux

package term

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// openPty opens a pseudo-terminal pair with the standard library only.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no /dev/ptmx:", err)
	}
	var unlock int32
	if err := ioctl(int(m.Fd()), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		m.Close()
		t.Skip("unlockpt:", err)
	}
	var n uint32
	if err := ioctl(int(m.Fd()), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		m.Close()
		t.Skip("ptsname:", err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		t.Skip("open pts:", err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}

// TestReadKeyIgnoresTypeAhead: a key typed before the question is shown
// does not answer it.
func TestReadKeyIgnoresTypeAhead(t *testing.T) {
	m, s := openPty(t)
	go io.Copy(io.Discard, m) // drain the prompt echo
	r := NewReader(s, s, nil)
	if !r.TTY {
		t.Skip("pty not detected as terminal")
	}
	m.Write([]byte("y")) // typed ahead
	time.Sleep(100 * time.Millisecond)
	go func() {
		time.Sleep(300 * time.Millisecond)
		m.Write([]byte("n"))
	}()
	if k := r.ReadKey("? run: rm -rf / [y/n] "); k != 'n' {
		t.Fatalf("got %q, want the key pressed after the prompt ('n')", k)
	}
}
