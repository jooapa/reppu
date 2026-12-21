package serverlog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTailAndClean(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.log")
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		sb.WriteString("line " + string(rune('a'+i%26)) + "\n")
	}
	sb.WriteString("\x1b[32mgreen\x1b[0m\tdone\n")
	sb.WriteString("loading 10%\rloading 100%\n")
	os.WriteFile(p, []byte(sb.String()), 0o600)
	ls, err := Source{File: p}.Tail(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"line v", "green    done", "loading 100%"}
	if strings.Join(ls, "|") != strings.Join(want, "|") {
		t.Fatalf("tail %q, want %q", ls, want)
	}
}

func TestFollow(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.log")
	os.WriteFile(p, []byte("old\n"), 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := make(chan string, 10)
	go Source{File: p}.Follow(ctx, func(l string) { got <- l })
	time.Sleep(400 * time.Millisecond)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("new 1\nhalf")
	f.Close()
	if l := <-got; l != "new 1" {
		t.Fatalf("got %q", l)
	}
	f, _ = os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(" line\n")
	f.Close()
	if l := <-got; l != "half line" {
		t.Fatalf("got %q", l)
	}
	os.WriteFile(p, []byte("restarted\n"), 0o600) // truncated: a new run
	if l := <-got; l != "restarted" {
		t.Fatalf("after truncation got %q", l)
	}
}

func TestForPort(t *testing.T) {
	root := t.TempDir()
	procRoot = root
	defer func() { procRoot = "/proc" }()
	os.MkdirAll(filepath.Join(root, "net"), 0o700)
	// port 8087 = 1F97, LISTEN (0A), inode 4242.
	os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:1F97 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4242 1\n"), 0o600)
	log := filepath.Join(root, "server.log")
	os.WriteFile(log, []byte("hello\n"), 0o600)
	pid := filepath.Join(root, "123")
	os.MkdirAll(filepath.Join(pid, "fd"), 0o700)
	os.WriteFile(filepath.Join(pid, "comm"), []byte("llama-server\n"), 0o600)
	os.Symlink("socket:[4242]", filepath.Join(pid, "fd", "5"))
	os.Symlink("/dev/pts/3", filepath.Join(pid, "fd", "1"))
	os.Symlink(log, filepath.Join(pid, "fd", "2"))
	src, err := ForPort(8087)
	if err != nil || src.File != log || !strings.Contains(src.Desc, "llama-server (pid 123)") {
		t.Fatalf("file: %+v %v", src, err)
	}
	// stderr to a terminal, running in a user service: the journal.
	os.Remove(filepath.Join(pid, "fd", "2"))
	os.Symlink("/dev/pts/3", filepath.Join(pid, "fd", "2"))
	os.WriteFile(filepath.Join(pid, "cgroup"), []byte("0::/user.slice/user-1000.slice/user@1000.service/app.slice/ollama.service\n"), 0o600)
	src, err = ForPort(8087)
	if err != nil || src.Unit != "ollama.service" || !src.User || src.String() != "journalctl --user -u ollama.service" {
		t.Fatalf("unit: %+v %v", src, err)
	}
	// A terminal and no service: explained.
	os.WriteFile(filepath.Join(pid, "cgroup"), []byte("0::/user.slice/user-1000.slice/session-2.scope\n"), 0o600)
	if _, err = ForPort(8087); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("tty: %v", err)
	}
	if _, err = ForPort(9999); err == nil || !strings.Contains(err.Error(), "nothing listens") {
		t.Fatalf("no listener: %v", err)
	}
}
