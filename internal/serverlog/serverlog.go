// Package serverlog finds and reads the log of a local AI server: a log
// file, or the systemd journal of the service it runs in.
package serverlog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Source is where a server's log can be read.
type Source struct {
	File string // a log file
	Unit string // or a systemd unit (journalctl)
	User bool   // the unit is a user unit (journalctl --user)
	Desc string // where it came from, for the user
}

func (s Source) String() string {
	if s.Unit != "" {
		if s.User {
			return "journalctl --user -u " + s.Unit
		}
		return "journalctl -u " + s.Unit
	}
	return s.File
}

// ErrNoLog means no readable log was found.
var ErrNoLog = errors.New("no log found")

// procRoot is /proc (tests replace it).
var procRoot = "/proc"

// ForPort looks for the log of the process listening on a local TCP port:
// a regular file its stdout or stderr goes to, else the systemd service it
// runs in. Only processes of this user can be inspected.
func ForPort(port int) (Source, error) {
	pid, err := listener(port)
	if err != nil {
		return Source{}, err
	}
	name := comm(pid)
	for _, fd := range []string{"2", "1"} {
		target, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "fd", fd))
		if err != nil || !filepath.IsAbs(target) || strings.HasPrefix(target, "/dev/") {
			continue
		}
		if fi, err := os.Stat(target); err == nil && fi.Mode().IsRegular() {
			return Source{File: target, Desc: fmt.Sprintf("the output file of %s (pid %d)", name, pid)}, nil
		}
	}
	if unit, user := unitOf(pid); unit != "" {
		return Source{Unit: unit, User: user, Desc: fmt.Sprintf("the journal of %s (pid %d)", unit, pid)}, nil
	}
	return Source{}, fmt.Errorf("%w: %s (pid %d) writes to a terminal or pipe that Reppu cannot read; start it from Reppu (backends.NAME.start) or point backends.NAME.log at its log file", ErrNoLog, name, pid)
}

// listener returns the pid of this user's process that listens on port.
func listener(port int) (int, error) {
	inodes := map[string]bool{}
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		data, err := os.ReadFile(filepath.Join(procRoot, f))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fs := strings.Fields(line)
			if len(fs) < 10 || fs[3] != "0A" { // 0A: LISTEN
				continue
			}
			_, hexPort, ok := strings.Cut(fs[1], ":")
			if p, err := strconv.ParseInt(hexPort, 16, 32); ok && err == nil && int(p) == port {
				inodes[fs[9]] = true
			}
		}
	}
	if len(inodes) == 0 {
		return 0, fmt.Errorf("%w: nothing listens on port %d", ErrNoLog, port)
	}
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, err
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(procRoot, e.Name(), "fd"))
		if err != nil {
			continue // another user's process
		}
		for _, fd := range fds {
			t, err := os.Readlink(filepath.Join(procRoot, e.Name(), "fd", fd.Name()))
			if err == nil && strings.HasPrefix(t, "socket:[") && inodes[strings.TrimSuffix(strings.TrimPrefix(t, "socket:["), "]")] {
				return pid, nil
			}
		}
	}
	return 0, fmt.Errorf("%w: the server on port %d belongs to another user (a system service?); point backends.NAME.log at its log file", ErrNoLog, port)
}

// comm is a process's name.
func comm(pid int) string {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
	if err != nil {
		return "the server"
	}
	return strings.TrimSpace(string(b))
}

// unitOf returns the systemd service a process runs in, and whether it is
// a user service.
func unitOf(pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(b), "\n") {
		_, path, ok := strings.Cut(line, "::")
		if !ok {
			continue
		}
		parts := strings.Split(path, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			if strings.HasSuffix(parts[i], ".service") && !strings.HasPrefix(parts[i], "user@") {
				return parts[i], strings.Contains(path, "/user@")
			}
		}
	}
	return "", false
}

// Tail returns the last n lines of the log.
func (s Source) Tail(ctx context.Context, n int) ([]string, error) {
	if s.Unit != "" {
		out, err := exec.CommandContext(ctx, "journalctl", s.journalArgs("-n", strconv.Itoa(n))...).Output()
		if err != nil {
			return nil, fmt.Errorf("journalctl: %v (reading a system service's journal may need the systemd-journal group)", err)
		}
		return lines(out), nil
	}
	f, err := os.Open(s.File)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Read at most the last 256 KB: enough for n lines of any sane log.
	const most = 256 << 10
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := max(fi.Size()-most, 0)
	data := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(data, off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if off > 0 {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:] // drop the cut first line
		}
	}
	ls := lines(data)
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return ls, nil
}

// Follow calls fn for each new line until ctx is done.
func (s Source) Follow(ctx context.Context, fn func(string)) error {
	if s.Unit != "" {
		cmd := exec.CommandContext(ctx, "journalctl", s.journalArgs("-f", "-n", "0")...)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			fn(clean(sc.Text()))
		}
		_ = cmd.Wait()
		return ctx.Err()
	}
	f, err := os.Open(s.File)
	if err != nil {
		return err
	}
	defer func() { f.Close() }()
	pos, _ := f.Seek(0, io.SeekEnd)
	var partial []byte
	buf := make([]byte, 64<<10)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if fi, err := os.Stat(s.File); err == nil && fi.Size() < pos {
			// Truncated or replaced (a restarted server): read from the start.
			f.Close()
			if f, err = os.Open(s.File); err != nil {
				return err
			}
			pos, partial = 0, nil
		}
		for {
			n, err := f.ReadAt(buf, pos)
			pos += int64(n)
			data := append(partial, buf[:n]...)
			i := bytes.LastIndexByte(data, '\n')
			if i >= 0 {
				for _, l := range lines(data[:i+1]) {
					fn(l)
				}
				partial = append([]byte(nil), data[i+1:]...)
			} else {
				partial = data
			}
			if err != nil || n < len(buf) {
				break
			}
		}
	}
}

func (s Source) journalArgs(extra ...string) []string {
	args := []string{"--no-pager", "-o", "cat"}
	if s.User {
		args = append(args, "--user")
	}
	return append(append(args, "-u", s.Unit), extra...)
}

// lines splits text into lines without terminal control sequences.
func lines(b []byte) []string {
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	for i, l := range out {
		out[i] = clean(l)
	}
	return out
}

// clean drops carriage-return progress output and escape sequences, which
// would otherwise move the cursor or recolor the screen.
func clean(l string) string {
	if i := strings.LastIndexByte(strings.TrimRight(l, "\r"), '\r'); i >= 0 {
		l = l[i+1:]
	}
	var sb strings.Builder
	for i := 0; i < len(l); i++ {
		c := l[i]
		if c == 0x1b {
			// Skip ESC [ ... final byte, or ESC + one byte.
			if i+1 < len(l) && l[i+1] == '[' {
				i += 2
				for i < len(l) && (l[i] < 0x40 || l[i] > 0x7e) {
					i++
				}
			} else {
				i++
			}
			continue
		}
		if c == '\t' {
			sb.WriteString("    ")
			continue
		}
		if c < 0x20 || c == 0x7f {
			continue
		}
		sb.WriteByte(c)
	}
	return sb.String()
}
