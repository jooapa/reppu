package term

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Out writes styled text. Colors are used only for terminals when NO_COLOR
// is unset.
type Out struct {
	W     io.Writer
	Color bool
	TTY   bool
	// Live, when set, shows spinners and live lines (a Screen).
	Live interface {
		StartLive(label func() string, tail func() []string)
		StopLive()
		LiveActive() bool
	}
	mu sync.Mutex
	// spinner state
	spinCancel context.CancelFunc
	spinDone   chan struct{}
	spinLabel  func() string
}

// NewOut returns an Out for f.
func NewOut(f *os.File) *Out {
	tty := IsTerminal(int(f.Fd()))
	_, noColor := os.LookupEnv("NO_COLOR")
	return &Out{W: f, TTY: tty, Color: tty && !noColor}
}

func (o *Out) style(code, s string) string {
	if !o.Color || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// Dim, Bold, Red, Green, Yellow and Cyan wrap s in a color.
func (o *Out) Dim(s string) string    { return o.style("2", s) }
func (o *Out) Bold(s string) string   { return o.style("1", s) }
func (o *Out) Red(s string) string    { return o.style("31", s) }
func (o *Out) Green(s string) string  { return o.style("32", s) }
func (o *Out) Yellow(s string) string { return o.style("33", s) }
func (o *Out) Cyan(s string) string   { return o.style("36", s) }

// Print writes s, stopping the spinner first.
func (o *Out) Print(s string) {
	if o.Live == nil {
		o.StopSpinner()
	}
	o.mu.Lock()
	io.WriteString(o.W, s)
	o.mu.Unlock()
}

// Printf formats and writes.
func (o *Out) Printf(format string, a ...any) { o.Print(fmt.Sprintf(format, a...)) }

// Println writes s and a newline.
func (o *Out) Println(s string) { o.Print(s + "\n") }

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// StartSpinner shows an animated status line (TTY only) until StopSpinner
// or the next Print. label is called on each frame.
func (o *Out) StartSpinner(ctx context.Context, label func() string) {
	o.StartLive(ctx, label, nil)
}

// StartLive is StartSpinner with optional live lines drawn above the
// spinner line (for example the tail of a running command's output). tail
// is called on each frame; its lines are cut to the terminal width.
func (o *Out) StartLive(ctx context.Context, label func() string, tail func() []string) {
	if o.Live != nil {
		o.Live.StartLive(label, tail)
		return
	}
	if !o.TTY {
		return
	}
	o.StopSpinner()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	o.mu.Lock()
	o.spinCancel, o.spinDone, o.spinLabel = cancel, done, label
	o.mu.Unlock()
	go func() {
		defer close(done)
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		drawn := 0 // live lines currently on screen above the spinner line
		clear := func() string {
			if drawn > 0 {
				return fmt.Sprintf("\r\x1b[%dA\x1b[J", drawn)
			}
			return "\r\x1b[K"
		}
		for i := 0; ; i++ {
			var lines []string
			if tail != nil {
				lines = tail()
			}
			w := 80
			if f, ok := o.W.(*os.File); ok {
				w, _ = Size(int(f.Fd()))
			}
			var sb strings.Builder
			sb.WriteString(clear())
			for _, l := range lines {
				sb.WriteString(o.Dim(fitWidth("  │ "+l, w-1)) + "\r\n")
			}
			sb.WriteString(o.Dim(fitWidth(spinFrames[i%len(spinFrames)]+" "+label(), w-1)))
			o.mu.Lock()
			io.WriteString(o.W, sb.String())
			o.mu.Unlock()
			drawn = len(lines)
			select {
			case <-ctx.Done():
				o.mu.Lock()
				io.WriteString(o.W, clear())
				o.mu.Unlock()
				return
			case <-t.C:
			}
		}
	}()
}

// fitWidth cuts s to at most w runes.
func fitWidth(s string, w int) string {
	if w < 1 {
		w = 1
	}
	if r := []rune(s); len(r) > w {
		return string(r[:w])
	}
	return s
}

// StopSpinner stops and clears the spinner, if running.
func (o *Out) StopSpinner() {
	if o.Live != nil {
		o.Live.StopLive()
		return
	}
	o.mu.Lock()
	cancel, done := o.spinCancel, o.spinDone
	o.spinCancel, o.spinDone = nil, nil
	o.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// SpinnerActive reports whether a spinner is running.
func (o *Out) SpinnerActive() bool {
	if o.Live != nil {
		return o.Live.LiveActive()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.spinCancel != nil
}

// FmtTokens renders 6234 as 6.2K.
func FmtTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	}
	return fmt.Sprint(n)
}
