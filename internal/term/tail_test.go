package term

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTailBufferKeepsLastLines(t *testing.T) {
	tb := NewTailBuffer(3)
	tb.Write([]byte("one\ntwo\nthree\nfour\nfi"))
	got := strings.Join(tb.Lines(), "|")
	if got != "three|four|fi" {
		t.Fatalf("got %q", got)
	}
}

func TestTailBufferProgressAndEscapes(t *testing.T) {
	tb := NewTailBuffer(5)
	tb.Write([]byte("\x1b[32mok\x1b[0m pkg\n10%\r50%\r100%\n\x1b]0;title\x07done\tx\n"))
	got := strings.Join(tb.Lines(), "|")
	if got != "ok pkg|100%|done    x" {
		t.Fatalf("got %q", got)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestStartLiveDrawsTailAndClears(t *testing.T) {
	buf := &syncBuf{}
	o := &Out{W: buf, TTY: true}
	tb := NewTailBuffer(5)
	tb.Write([]byte("compiling a\ncompiling b\n"))
	o.StartLive(context.Background(), func() string { return "running go build" }, tb.Lines)
	time.Sleep(150 * time.Millisecond)
	o.StopSpinner()
	s := buf.String()
	if !strings.Contains(s, "  │ compiling a") || !strings.Contains(s, "  │ compiling b") || !strings.Contains(s, "running go build") {
		t.Fatalf("live frame missing content: %q", s)
	}
	if !strings.HasSuffix(s, "\r\x1b[2A\x1b[J") {
		t.Fatalf("live lines not cleared at the end: %q", s[max(0, len(s)-40):])
	}
}
