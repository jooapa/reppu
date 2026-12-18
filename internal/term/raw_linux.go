//go:build linux

package term

import (
	"runtime"
	"syscall"
	"unsafe"
)

// State is a saved terminal state.
type State struct {
	t syscall.Termios
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

// IsTerminal reports whether fd is a terminal.
func IsTerminal(fd int) bool {
	var t syscall.Termios
	return ioctl(fd, syscall.TCGETS, unsafe.Pointer(&t)) == nil
}

// MakeRaw puts fd into raw mode and returns the previous state.
func MakeRaw(fd int) (*State, error) {
	var old syscall.Termios
	if err := ioctl(fd, syscall.TCGETS, unsafe.Pointer(&old)); err != nil {
		return nil, err
	}
	t := old
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	if err := ioctl(fd, syscall.TCSETS, unsafe.Pointer(&t)); err != nil {
		return nil, err
	}
	return &State{t: old}, nil
}

// Restore restores a saved state.
func Restore(fd int, st *State) error {
	if st == nil {
		return nil
	}
	return ioctl(fd, syscall.TCSETS, unsafe.Pointer(&st.t))
}

// Size returns the terminal width and height (80x24 if unknown).
func Size(fd int) (int, int) {
	var ws struct{ Row, Col, X, Y uint16 }
	if err := ioctl(fd, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); err != nil || ws.Col == 0 {
		return 80, 24
	}
	return int(ws.Col), int(ws.Row)
}

// Readable reports whether fd has input within ms milliseconds.
func Readable(fd int, ms int) bool {
	var set syscall.FdSet
	set.Bits[fd/64] |= 1 << (uint(fd) % 64)
	tv := syscall.NsecToTimeval(int64(ms) * 1e6)
	n, err := syscall.Select(fd+1, &set, nil, nil, &tv)
	return err == nil && n > 0
}

// tcflsh is the TCFLSH ioctl request on the architectures that use the
// generic Linux ioctl numbers; syscall does not export it.
const (
	tcflsh   = 0x540B
	tciflush = 0
)

// FlushInput discards input typed but not yet read (TCIFLUSH), so keys
// pressed before a question was shown cannot answer it.
func FlushInput(fd int) error {
	switch runtime.GOARCH {
	case "amd64", "arm64", "386", "arm", "riscv64", "loong64", "s390x":
	default:
		return nil // ppc64, mips use other request numbers
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), tcflsh, tciflush)
	if errno != 0 {
		return errno
	}
	return nil
}
