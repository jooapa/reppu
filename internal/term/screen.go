package term

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Screen is the full-screen interactive view: the conversation on top, an
// input box and a status bar at the bottom. It uses the terminal's
// alternate screen, so the terminal looks exactly as before when Reppu
// exits. Everything written to it (io.Writer) goes into the conversation.
type Screen struct {
	in, out *os.File
	fd      int

	// Hist, Complete and Paste serve the main input, as in Reader.
	Hist     History
	Complete Completer
	Paste    func() (insert, msg string)
	// OnInterrupt is called for Ctrl+C or Esc while a turn runs.
	OnInterrupt func() bool

	mu sync.Mutex
	// conversation
	lines   []*tline
	curLine int  // line the next text goes to
	cr      bool // a carriage return: the next text replaces the line
	follow  bool // show the newest rows
	top     int  // first row shown when not following
	viewH   int  // rows of conversation in the last frame
	allRows int  // wrapped rows of the conversation in the last frame
	convW   int  // width the conversation was wrapped for
	sel     selection
	// input
	ed         Editor
	reading    bool // ReadInput is waiting
	res        chan readResult
	q          *question
	queued     []string
	histLoaded bool
	// status
	st         Status
	busy       string // what the model is doing ("thinking…"), "" when idle
	genStart   time.Time
	firstTok   time.Time
	tokens     int
	writing    bool // content (not thinking) has arrived
	liveLbl    func() string
	liveTail   func() []string
	last       string // stats of the last finished request or turn
	flash      string // a short note in the status bar ("copied …")
	flashUntil time.Time

	// terminal
	started, stopped, suspended bool
	state                       *State
	prev                        []string // last frame, for redrawing only changed rows
	kick                        chan struct{}
	quit                        chan struct{}
	pause                       chan chan struct{}
	resume                      chan struct{}
	winch                       chan os.Signal
	readDone                    chan struct{}
	wg                          sync.WaitGroup
}

// Status is what the status bar shows besides the activity.
type Status struct {
	Mode      string
	ModeColor string // the mode's color spec
	Model     string // "" = not connected
	Title     string // the session's title, left in the top bar
	Right     string // effort, session totals and the like, right in the top bar
}

type tline struct {
	text  string
	rows  []string
	width int // width rows were wrapped for; 0 = stale
}

type readResult struct {
	text string
	err  error
}

type question struct {
	prompt  string
	choices []Completion // a list to pick from (Choose)
	sel     int
	key     bool // a single key, not a line
	ed      Editor
	ch      chan readResult
	line    int // conversation line of a key question
}

// KeyAction is returned by ReadInput for a shortcut: "mode-next",
// "mode-prev" or "servers". The text typed so far stays in the box.
type KeyAction struct{ Name string }

func (a *KeyAction) Error() string { return "key " + a.Name }

const maxLines = 20000

// NewScreen returns a screen for a terminal; Start shows it.
func NewScreen(in, out *os.File) *Screen {
	s := &Screen{in: in, out: out, fd: int(in.Fd()), follow: true,
		kick: make(chan struct{}, 1), quit: make(chan struct{}),
		pause: make(chan chan struct{}), resume: make(chan struct{}), readDone: make(chan struct{})}
	s.lines = []*tline{{}}
	return s
}

var (
	activeMu     sync.Mutex
	activeScreen *Screen
)

func setActive(s *Screen) {
	activeMu.Lock()
	activeScreen = s
	activeMu.Unlock()
}

func active() *Screen {
	activeMu.Lock()
	defer activeMu.Unlock()
	return activeScreen
}

const (
	enterSeq = "\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[>1u\x1b[H\x1b[2J"
	leaveSeq = "\x1b[<u\x1b[?2004l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[0m\x1b[?25h\x1b[?1049l"
)

// Start switches to the alternate screen and starts reading keys.
func (s *Screen) Start() error {
	st, err := MakeRaw(s.fd)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.state, s.started = st, true
	s.mu.Unlock()
	io.WriteString(s.out, enterSeq)
	SetRestoreHook(s.Stop)
	setActive(s)
	s.winch = make(chan os.Signal, 1)
	signal.Notify(s.winch, syscall.SIGWINCH)
	s.wg.Add(2)
	go s.readLoop()
	go s.drawLoop()
	s.dirty()
	return nil
}

// Stop leaves the alternate screen and restores the terminal. It is safe
// to call more than once.
func (s *Screen) Stop() {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.quit)
	if !s.suspended {
		io.WriteString(s.out, leaveSeq)
	}
	Restore(s.fd, s.state)
	s.mu.Unlock()
	if s.winch != nil {
		signal.Stop(s.winch)
	}
	setActive(nil)
}

// Suspend gives the terminal to another program (an editor).
func (s *Screen) Suspend() {
	ack := make(chan struct{})
	select {
	case s.pause <- ack:
		<-ack
	case <-s.readDone:
	case <-s.quit:
		return
	}
	s.mu.Lock()
	s.suspended = true
	io.WriteString(s.out, leaveSeq)
	Restore(s.fd, s.state)
	s.mu.Unlock()
}

// Resume takes the terminal back after Suspend.
func (s *Screen) Resume() {
	s.mu.Lock()
	if st, err := MakeRaw(s.fd); err == nil {
		s.state = st
	}
	io.WriteString(s.out, enterSeq)
	s.suspended = false
	s.prev = nil
	s.mu.Unlock()
	select {
	case s.resume <- struct{}{}:
	case <-s.readDone:
	case <-s.quit:
	}
	s.dirty()
}

func (s *Screen) dirty() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// ---- conversation ----

// Write adds text to the conversation. It understands newlines, colors
// (SGR), "\r" and the erase sequences the Markdown renderer uses.
func (s *Screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.write(string(p))
	s.mu.Unlock()
	s.dirty()
	return len(p), nil
}

func (s *Screen) write(str string) {
	for i := 0; i < len(str); {
		switch c := str[i]; c {
		case '\n':
			s.cr = false
			if s.curLine < len(s.lines)-1 {
				s.curLine++
			} else {
				s.lines = append(s.lines, &tline{})
				s.curLine = len(s.lines) - 1
			}
			i++
		case '\r':
			s.cr = true
			i++
		case 0x1b:
			if i+1 >= len(str) || str[i+1] != '[' {
				i += 2
				continue
			}
			j := i + 2
			for j < len(str) && (str[j] < 0x40 || str[j] > 0x7e) {
				j++
			}
			if j >= len(str) {
				return
			}
			params, final := str[i+2:j], str[j]
			switch final {
			case 'm':
				s.text(str[i : j+1])
			case 'A':
				n := 1
				fmt.Sscanf(params, "%d", &n)
				s.curLine = max(0, s.curLine-n)
			case 'J':
				if s.cr {
					s.setLine(s.curLine, "")
				}
				s.lines = s.lines[:s.curLine+1]
			case 'K':
				if s.cr {
					s.setLine(s.curLine, "")
				}
			}
			i = j + 1
		default:
			j := i
			for j < len(str) && str[j] != '\n' && str[j] != '\r' && str[j] != 0x1b {
				j++
			}
			s.text(str[i:j])
			i = j
		}
	}
	if over := len(s.lines) - maxLines; over > 0 {
		s.sel = selection{}
		s.lines = s.lines[over:]
		s.curLine = max(0, s.curLine-over)
	}
}

func (s *Screen) setLine(i int, t string) {
	s.lines[i].text = t
	s.lines[i].width = 0
}

func (s *Screen) text(t string) {
	if s.cr {
		s.cr = false
		s.setLine(s.curLine, "")
	}
	l := s.lines[s.curLine]
	l.text += t
	l.width = 0
}

// atLineStart reports whether the current line is empty.
func (s *Screen) atLineStart() bool {
	return s.cr || s.lines[s.curLine].text == ""
}

// Clear empties the conversation.
func (s *Screen) Clear() {
	s.mu.Lock()
	s.lines, s.curLine, s.cr, s.follow = []*tline{{}}, 0, false, true
	s.sel = selection{}
	s.mu.Unlock()
	s.dirty()
}

// EchoUser shows a message the user sent.
func (s *Screen) EchoUser(text string) {
	s.mu.Lock()
	s.echoUser(text)
	s.mu.Unlock()
	s.dirty()
}

func (s *Screen) echoUser(text string) {
	fg, _ := ModeColor(s.st.Mode, s.st.ModeColor)
	if !s.atLineStart() {
		s.write("\n")
	}
	if s.curLine > 0 && strings.TrimSpace(stripANSI(s.lines[s.curLine-1].text)) != "" {
		s.write("\n")
	}
	for i, l := range strings.Split(Visible(text, true), "\n") {
		mark := "  "
		if i == 0 {
			mark = "\x1b[1;" + fg + "m›\x1b[0m "
		}
		s.write(mark + "\x1b[1m" + l + "\x1b[0m\n")
	}
	s.write("\n")
	s.follow = true
}

// ---- status ----

// SetStatus sets the mode, model and session totals shown in the bar.
func (s *Screen) SetStatus(st Status) {
	s.mu.Lock()
	s.st = st
	s.mu.Unlock()
	s.dirty()
}

// Busy shows that the model is working on a request.
func (s *Screen) Busy(label string) {
	s.mu.Lock()
	if s.busy == "" {
		s.genStart, s.firstTok, s.tokens, s.writing = time.Now(), time.Time{}, 0, false
	}
	s.busy = label
	s.mu.Unlock()
	s.dirty()
}

// Token counts one streamed piece of a reply (thinking or text).
func (s *Screen) Token(reasoning bool) {
	s.mu.Lock()
	if s.firstTok.IsZero() {
		s.firstTok = time.Now()
	}
	s.tokens++
	if !reasoning {
		s.writing = true
	}
	s.mu.Unlock()
}

// Done ends a request; summary, if not empty, replaces the last stats.
func (s *Screen) Done(summary string) {
	s.mu.Lock()
	s.busy = ""
	if summary != "" {
		s.last = summary + " · " + time.Now().Format("15:04:05")
		if s.st.Model != "" {
			s.last += " · " + s.st.Model
		}
	}
	s.mu.Unlock()
	s.dirty()
}

// StartLive shows label (and tail lines above the box) until StopLive.
func (s *Screen) StartLive(label func() string, tail func() []string) {
	s.mu.Lock()
	s.liveLbl, s.liveTail = label, tail
	s.mu.Unlock()
	s.dirty()
}

// StopLive ends StartLive.
func (s *Screen) StopLive() {
	s.mu.Lock()
	changed := s.liveLbl != nil
	s.liveLbl, s.liveTail = nil, nil
	s.mu.Unlock()
	if changed {
		s.dirty()
	}
}

// LiveActive reports whether StartLive is showing.
func (s *Screen) LiveActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveLbl != nil
}

// Width is the conversation's width in columns.
func (s *Screen) Width() int {
	w, _ := Size(int(s.out.Fd()))
	return max(w-1, 10)
}

// ---- input ----

// ReadInput waits for the next message in the input box. It returns
// io.EOF (Ctrl+D), ErrInterrupt (Ctrl+C) or a *KeyAction.
func (s *Screen) ReadInput() (string, error) {
	s.mu.Lock()
	if len(s.queued) > 0 {
		t := s.queued[0]
		s.queued = s.queued[1:]
		s.echoUser(t)
		s.mu.Unlock()
		s.dirty()
		return t, nil
	}
	s.reading = true
	s.res = make(chan readResult, 1)
	ch := s.res
	s.mu.Unlock()
	s.dirty()
	r := <-ch
	return r.text, r.err
}

// ReadLine asks a question answered with a line typed in the box.
func (s *Screen) ReadLine(prompt, initial string) (string, error) {
	q := &question{prompt: Visible(strings.TrimSpace(prompt), false) + " ", ch: make(chan readResult, 1)}
	q.ed.Reset(initial)
	s.mu.Lock()
	s.q = q
	s.follow = true
	s.mu.Unlock()
	s.dirty()
	r := <-q.ch
	return r.text, r.err
}

// Choose shows items as a menu under the input box: arrows move, Enter
// picks, a digit picks that entry, Esc or Ctrl+C cancels (-1).
func (s *Screen) Choose(prompt string, items []Completion, sel int) int {
	if len(items) == 0 {
		return -1
	}
	q := &question{prompt: Visible(strings.TrimSpace(prompt), false), choices: items, sel: max(0, min(sel, len(items)-1)), ch: make(chan readResult, 1)}
	s.mu.Lock()
	s.q = q
	s.mu.Unlock()
	s.dirty()
	r := <-q.ch
	if r.err != nil {
		return -1
	}
	n := -1
	fmt.Sscanf(r.text, "%d", &n)
	return n
}

// ReadKey asks a single-key question; the question is shown in the
// conversation. Keys typed before it appeared are discarded. Ctrl+C or
// Esc returns 0, Enter '\n'.
func (s *Screen) ReadKey(prompt string) rune {
	_ = FlushInput(s.fd)
	q := &question{key: true, ch: make(chan readResult, 1)}
	s.mu.Lock()
	if !s.atLineStart() {
		s.write("\n")
	}
	s.write(prompt)
	q.line = s.curLine
	s.q = q
	s.follow = true
	s.mu.Unlock()
	s.dirty()
	r := <-q.ch
	c, _ := utf8.DecodeRuneInString(r.text)
	return c
}

func (s *Screen) readLoop() {
	defer s.wg.Done()
	defer close(s.readDone)
	buf := make([]byte, 4096)
	var p KeyParser
	for {
		select {
		case <-s.quit:
			return
		case ack := <-s.pause:
			ack <- struct{}{}
			select {
			case <-s.resume:
			case <-s.quit:
				return
			}
			continue
		default:
		}
		if !Readable(s.fd, 50) {
			continue
		}
		n, err := s.in.Read(buf)
		if err != nil || n == 0 {
			s.mu.Lock()
			s.deliverEOF()
			s.mu.Unlock()
			return
		}
		keys := p.Feed(buf[:n])
		if p.Pending() && !Readable(s.fd, 40) {
			keys = append(keys, p.Flush()...)
		}
		for _, k := range keys {
			s.handle(k)
		}
		s.dirty()
	}
}

func (s *Screen) deliverEOF() {
	if s.q != nil {
		s.q.ch <- readResult{err: io.EOF}
		s.q = nil
	}
	if s.reading {
		s.reading = false
		s.res <- readResult{err: io.EOF}
	}
}

// handle applies one key. Callbacks run without the lock held.
func (s *Screen) handle(k Key) {
	var after func()
	s.mu.Lock()
	switch k.Kind {
	case KeyMouseDown, KeyMouseDrag, KeyMouseUp, KeyWheelUp, KeyWheelDown, KeyPgUp, KeyPgDn:
	default:
		if !s.sel.dragging {
			s.sel = selection{} // a key press drops the highlight
		}
	}
	switch {
	case k.Kind == KeyMouseDown || k.Kind == KeyMouseDrag || k.Kind == KeyMouseUp:
		after = s.mouse(k)
	case s.scrollKey(k):
	case s.q != nil && s.q.key:
		s.answerKey(k)
	case s.q != nil && s.q.choices != nil:
		s.chooseKey(k)
	case s.q != nil:
		after = s.lineKey(k)
	default:
		after = s.inputKey(k)
	}
	s.mu.Unlock()
	if after != nil {
		after()
	}
}

func (s *Screen) scrollKey(k Key) bool {
	step := 0
	page := max(1, s.viewH-2)
	switch k.Kind {
	case KeyWheelUp:
		step = -3
	case KeyWheelDown:
		step = 3
	case KeyPgUp:
		step = -page
	case KeyPgDn:
		step = page
	default:
		return false
	}
	s.scrollBy(step)
	return true
}

// scrollBy moves the conversation view by step rows.
func (s *Screen) scrollBy(step int) {
	total := s.totalRows(s.Width())
	maxTop := max(0, total-s.viewH)
	if s.follow {
		s.top = maxTop
	}
	s.top = min(max(0, s.top+step), maxTop)
	s.follow = s.top >= maxTop
}

func (s *Screen) answerKey(k Key) {
	var ans string
	var shown string
	switch k.Kind {
	case KeyCtrlC, KeyEsc, KeyCtrlD:
		shown = "cancelled"
	case KeyEnter:
		ans, shown = "\n", "⏎"
	case KeyRune:
		r := []rune(strings.ToLower(string(k.R)))[0]
		ans, shown = string(r), string(r)
	default:
		return
	}
	q := s.q
	s.q = nil
	if q.line < len(s.lines) {
		l := s.lines[q.line]
		l.text += "\x1b[1m" + shown + "\x1b[0m"
		l.width = 0
	}
	s.write("\n")
	q.ch <- readResult{text: ans}
}

func (s *Screen) chooseKey(k Key) {
	q := s.q
	pick := -1
	switch k.Kind {
	case KeyUp:
		q.sel = (q.sel - 1 + len(q.choices)) % len(q.choices)
	case KeyDown, KeyTab:
		q.sel = (q.sel + 1) % len(q.choices)
	case KeyEnter:
		pick = q.sel
	case KeyEsc, KeyCtrlC, KeyCtrlD:
		s.q = nil
		q.ch <- readResult{err: ErrInterrupt}
	case KeyRune:
		if k.R >= '1' && k.R <= '9' && int(k.R-'1') < len(q.choices) {
			pick = int(k.R - '1')
		}
	}
	if pick >= 0 {
		s.q = nil
		s.write("\x1b[2m" + q.prompt + "\x1b[0m " + Visible(q.choices[pick].Text, false) + "\n")
		q.ch <- readResult{text: fmt.Sprint(pick)}
	}
}

func (s *Screen) lineKey(k Key) func() {
	q := s.q
	if k.Kind == KeyCtrlV {
		k = Key{Kind: KeyUnknown}
	}
	switch q.ed.Handle(k) {
	case ActSubmit:
		s.q = nil
		text := q.ed.Text()
		if !s.atLineStart() {
			s.write("\n")
		}
		s.write("\x1b[2m" + q.prompt + "\x1b[0m" + Visible(text, false) + "\n")
		q.ch <- readResult{text: text}
	case ActEOF:
		s.q = nil
		q.ch <- readResult{err: io.EOF}
	case ActInterrupt:
		s.q = nil
		q.ch <- readResult{err: ErrInterrupt}
	}
	return nil
}

func (s *Screen) inputKey(k Key) func() {
	e := &s.ed
	e.Complete = s.Complete
	menuOpen := len(e.menu) > 0
	if !s.reading {
		// A turn runs: keys go to the box (type-ahead); Enter queues it.
		switch k.Kind {
		case KeyCtrlC:
			return s.interrupt()
		case KeyEsc:
			if !menuOpen {
				return s.interrupt()
			}
		case KeyTab, KeyShiftTab, KeyCtrlB, KeyCtrlL:
			if !menuOpen || k.Kind != KeyTab {
				return nil
			}
		case KeyCtrlD:
			if len(e.buf) == 0 {
				return nil
			}
		}
	} else {
		switch {
		case k.Kind == KeyTab && !menuOpen && !e.pasting && !completable(e.Text()):
			return s.action("mode-next")
		case k.Kind == KeyShiftTab:
			return s.action("mode-prev")
		case k.Kind == KeyCtrlB:
			return s.action("servers")
		}
	}
	if !s.histLoaded && s.Hist != nil {
		e.History = s.Hist.All()
		e.histIdx = len(e.History)
		s.histLoaded = true
	}
	if k.Kind == KeyCtrlC && len(e.buf) > 0 {
		e.Reset("") // Ctrl+C clears typed text first
		return nil
	}
	switch e.Handle(k) {
	case ActSubmit:
		text := e.Text()
		if s.Hist != nil && strings.TrimSpace(text) != "" {
			_ = s.Hist.Add(text)
			e.History = append(e.History, text)
		}
		e.Reset("")
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if !s.reading {
			s.queued = append(s.queued, text)
			return nil
		}
		s.echoUser(text)
		s.reading = false
		s.res <- readResult{text: text}
	case ActEOF:
		if s.reading {
			s.reading = false
			s.res <- readResult{err: io.EOF}
		}
	case ActInterrupt:
		if s.reading {
			s.reading = false
			s.res <- readResult{err: ErrInterrupt}
		}
	case ActClear:
		s.lines, s.curLine, s.cr, s.follow = []*tline{{}}, 0, false, true
		s.sel = selection{}
	case ActPaste:
		paste := s.Paste
		if paste == nil {
			return nil
		}
		return func() {
			text, msg := paste()
			if msg != "" {
				s.Write([]byte("  \x1b[2m" + msg + "\x1b[0m\n"))
			}
			s.mu.Lock()
			s.ed.Insert(text)
			s.mu.Unlock()
			s.dirty()
		}
	}
	return nil
}

func (s *Screen) interrupt() func() {
	f := s.OnInterrupt
	if f == nil {
		return nil
	}
	return func() { f() }
}

func (s *Screen) action(name string) func() {
	s.reading = false
	s.res <- readResult{err: &KeyAction{Name: name}}
	return nil
}

// ---- drawing ----

func (s *Screen) drawLoop() {
	defer s.wg.Done()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last time.Time
	for {
		select {
		case <-s.quit:
			return
		case <-s.winch:
			s.mu.Lock()
			s.prev = nil
			s.sel = selection{}
			s.mu.Unlock()
		case <-s.kick:
			if d := time.Since(last); d < 16*time.Millisecond {
				time.Sleep(16*time.Millisecond - d)
			}
		case <-tick.C:
			s.mu.Lock()
			animate := s.busy != "" || s.liveLbl != nil || !s.reading || s.flash != ""
			s.mu.Unlock()
			if !animate {
				continue
			}
		}
		s.mu.Lock()
		if !s.suspended && !s.stopped {
			s.draw()
		}
		s.mu.Unlock()
		last = time.Now()
	}
}

func (s *Screen) totalRows(w int) int {
	n := 0
	for _, l := range s.lines {
		n += len(s.rowsOf(l, w))
	}
	return n
}

func (s *Screen) rowsOf(l *tline, w int) []string {
	if l.width != w {
		l.rows = WrapStyled(l.text, w)
		l.width = w
	}
	return l.rows
}

func (s *Screen) draw() {
	W, H := Size(int(s.out.Fd()))
	if W < 10 || H < 6 {
		return
	}
	frame, cr, cc, showCur := s.frame(W, H)
	var sb strings.Builder
	sb.WriteString("\x1b[?2026h\x1b[?25l")
	if len(s.prev) != len(frame) {
		s.prev = nil
		sb.WriteString("\x1b[0m\x1b[2J")
	}
	for i, row := range frame {
		if s.prev != nil && s.prev[i] == row {
			continue
		}
		fmt.Fprintf(&sb, "\x1b[%d;1H\x1b[0m%s\x1b[0m\x1b[K", i+1, row)
	}
	s.prev = frame
	if showCur {
		fmt.Fprintf(&sb, "\x1b[%d;%dH\x1b[?25h", cr+1, cc+1)
	}
	sb.WriteString("\x1b[?2026l")
	io.WriteString(s.out, sb.String())
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// frame composes the screen: conversation, live lines, input box, menu and
// status bar. It returns the rows and where the cursor goes.
func (s *Screen) frame(W, H int) (rows []string, curRow, curCol int, showCur bool) {
	fg, _ := ModeColor(s.st.Mode, s.st.ModeColor)
	border := "\x1b[" + fg + "m"
	if !s.reading && s.q == nil {
		border = "\x1b[2m"
	}
	inner := W - 4
	// The box's content.
	var boxRows []string
	cr, cc := -1, 0
	switch {
	case s.q != nil && s.q.key:
		boxRows = []string{"\x1b[2mwaiting for your answer above · Esc cancels\x1b[0m"}
	case s.q != nil && s.q.choices != nil:
		boxRows = []string{"\x1b[1m" + cut(s.q.prompt, inner/2) + "\x1b[0m " + cut(s.q.choices[s.q.sel].Text, inner/2-1)}
	default:
		e, prompt := &s.ed, "› "
		if s.q != nil {
			e, prompt = &s.q.ed, s.q.prompt
		}
		pw := DisplayWidth(prompt)
		if pw > inner/2 {
			prompt = string([]rune(prompt)[:inner/2-1]) + " "
			pw = DisplayWidth(prompt)
		}
		lines, r, c := InputRows(e.buf, e.pos, inner-pw)
		maxRows := max(1, min(len(lines), (H-4)/3))
		first := 0
		if r >= maxRows {
			first = r - maxRows + 1
		}
		pfx := "\x1b[1;" + fg + "m" + prompt + "\x1b[0m"
		if s.q != nil {
			pfx = "\x1b[1m" + prompt + "\x1b[0m"
		}
		for i := first; i < first+maxRows; i++ {
			p := strings.Repeat(" ", pw)
			if i == 0 {
				p = pfx
			}
			boxRows = append(boxRows, p+lines[i])
		}
		if len(e.buf) == 0 && s.q == nil {
			hint := "Type a message · / commands · @ files · Tab mode · Ctrl+B server"
			if !s.reading {
				hint = "Esc or Ctrl+C stops · type ahead, Enter queues it"
			}
			boxRows[0] = pfx + "\x1b[2m" + cut(hint, inner-pw) + "\x1b[0m"
		}
		cr, cc = r-first, pw+c
	}
	label := ""
	if s.st.Mode != "" {
		label = "─ " + s.st.Mode + " "
	}
	topBorder := border + "╭" + label + strings.Repeat("─", max(0, W-2-DisplayWidth(label))) + "╮\x1b[0m"
	box := []string{topBorder}
	for _, r := range boxRows {
		pad := max(0, inner-DisplayWidth(stripANSI(r)))
		box = append(box, border+"│\x1b[0m "+r+"\x1b[0m"+strings.Repeat(" ", pad)+" "+border+"│\x1b[0m")
	}
	box = append(box, border+"╰"+strings.Repeat("─", W-2)+"╯\x1b[0m")
	// Menu and status.
	var menu []string
	switch {
	case s.q == nil:
		m, sel := s.ed.Menu()
		menu = menuLines(m, sel, W)
	case s.q.choices != nil:
		menu = menuLines(s.q.choices, s.q.sel, W)
		menu = append(menu, "\x1b[2m  ↑↓ select · Enter choose · 1-9 pick · Esc cancel\x1b[0m")
	}
	status := s.statusLine(W)
	var live []string
	if s.liveTail != nil {
		for _, l := range s.liveTail() {
			live = append(live, "\x1b[2m  │ "+cut(Visible(l, false), W-5)+"\x1b[0m")
		}
	}
	viewH := H - 1 - len(box) - len(menu) - 1 - len(live)
	if viewH < 1 {
		menu = nil
		live = nil
		viewH = max(0, H-1-len(box)-1)
	}
	s.viewH = viewH
	// Conversation rows.
	cw := W - 1
	var all []string
	for _, l := range s.lines {
		all = append(all, s.rowsOf(l, cw)...)
	}
	for len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	maxTop := max(0, len(all)-viewH)
	if s.follow || s.top > maxTop {
		s.top = maxTop
		s.follow = true
	}
	s.allRows, s.convW = len(all), cw
	view := all[s.top:min(len(all), s.top+viewH)]
	if s.sel.on {
		view = append([]string(nil), view...)
		for i := range view {
			if from, to, ok := s.sel.cols(s.top + i); ok {
				view[i] = highlightCols(view[i], from, to)
			}
		}
	}
	rows = make([]string, 0, H)
	rows = append(rows, s.topBar(W))
	rows = append(rows, view...)
	for len(rows) < viewH {
		rows = append(rows, "")
	}
	rows = append(rows, live...)
	boxTop := len(rows)
	rows = append(rows, box...)
	rows = append(rows, menu...)
	rows = append(rows, status)
	if cr >= 0 {
		return rows, boxTop + 1 + cr, 2 + cc, true
	}
	return rows, 0, 0, false
}

func (s *Screen) statusLine(W int) string {
	_, bg := ModeColor(s.st.Mode, s.st.ModeColor)
	frame := spinner[int(time.Now().UnixMilli()/100)%len(spinner)]
	if s.flash != "" && !time.Now().Before(s.flashUntil) {
		s.flash = ""
	}
	var act string
	switch {
	case s.liveLbl != nil:
		act = frame + " " + s.liveLbl()
	case s.busy != "":
		label := s.busy
		if s.writing {
			label = "writing…"
		}
		act = fmt.Sprintf("%s %s %.0fs", frame, label, time.Since(s.genStart).Seconds())
		if s.tokens > 0 {
			act += fmt.Sprintf(" · %d tokens", s.tokens)
			if d := time.Since(s.firstTok).Seconds(); d > 0.5 {
				act += fmt.Sprintf(" · %.1f tok/s", float64(s.tokens)/d)
			}
		}
	case s.flash != "" && time.Now().Before(s.flashUntil):
		act = s.flash
	case s.q != nil:
		act = "waiting for your answer"
	case !s.reading:
		act = frame + " working…"
	case s.last != "":
		act = "✓ " + s.last
	default:
		act = "ready"
	}
	switch {
	case s.st.Model != "" && !strings.HasPrefix(act, "✓"):
		act += " · " + s.st.Model
	case s.st.Model == "" && s.busy == "" && s.liveLbl == nil:
		act += " · no server (Ctrl+B)"
	}
	if n := len(s.queued); n > 0 {
		act += fmt.Sprintf(" · %d queued", n)
	}
	if !s.follow {
		act += " · ↑ scrolled (PgDn)"
	}
	mode := ""
	if s.st.Mode != "" {
		mode = "\x1b[1;30;" + bg + "m " + s.st.Mode + " \x1b[0m "
	}
	return mode + cut(act, W-DisplayWidth(stripANSI(mode))-1)
}

// topBar shows the session: its title on the left, effort and totals on
// the right.
func (s *Screen) topBar(W int) string {
	const bar = "\x1b[48;5;236;38;5;250m"
	title := s.st.Title
	if title == "" {
		title = "new session"
	}
	left := " \x1b[1mReppu\x1b[22m · " + title
	right := s.st.Right
	if right != "" {
		right += " "
	}
	lw := DisplayWidth(stripANSI(left))
	if lw+DisplayWidth(right)+2 > W {
		right = cut(right, max(0, W-lw-2))
	}
	if lw > W {
		left, lw = cut(" Reppu · "+title, W), W
	}
	gap := max(0, W-lw-DisplayWidth(right))
	return bar + left + strings.Repeat(" ", gap) + right + "\x1b[0m"
}

// cut shortens s to w columns with an ellipsis.
func cut(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if DisplayWidth(s) <= w {
		return s
	}
	var sb strings.Builder
	n := 0
	for _, r := range s {
		rw := runeWidth(r)
		if n+rw > w-1 {
			break
		}
		sb.WriteRune(r)
		n += rw
	}
	return sb.String() + "…"
}

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// ---- wrapping ----

// InputRows word-wraps the input buffer to width columns. It returns the
// rendered rows and the cursor's row and column.
func InputRows(buf []rune, pos, width int) (rows []string, curRow, curCol int) {
	width = max(width, 4)
	curRow, curCol = -1, 0
	start := 0
	for start <= len(buf) {
		end := start
		for end < len(buf) && buf[end] != '\n' {
			end++
		}
		line := buf[start:end]
		breaks := wrapPoints(line, width)
		for i, b := range breaks {
			e := len(line)
			if i+1 < len(breaks) {
				e = breaks[i+1]
			}
			seg := line[b:e]
			var sb strings.Builder
			col := 0
			for j, r := range seg {
				if start+b+j == pos {
					curRow, curCol = len(rows), col
				}
				if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
					r = controlPicture(r)
				}
				if col+cellWidth(r) > width {
					continue // a trailing space past the edge
				}
				sb.WriteRune(r)
				col += cellWidth(r)
			}
			if start+e == pos && i == len(breaks)-1 {
				curRow, curCol = len(rows), col
			}
			rows = append(rows, sb.String())
		}
		start = end + 1
	}
	if curRow < 0 {
		curRow, curCol = len(rows)-1, 0
	}
	if curCol >= width {
		rows = append(rows, "")
		curRow, curCol = curRow+1, 0
	}
	return rows, curRow, curCol
}

func cellWidth(r rune) int {
	if w := runeWidth(r); w > 0 {
		return w
	}
	return 1
}

// wrapPoints returns where each row of line starts, breaking after spaces
// when a word does not fit.
func wrapPoints(line []rune, width int) []int {
	starts := []int{0}
	col, brk := 0, -1
	for i, r := range line {
		w := cellWidth(r)
		if col+w > width && col > 0 {
			if r == ' ' {
				brk = i + 1
				col += w
				continue
			}
			s := i
			if brk > starts[len(starts)-1] && brk <= i {
				s = brk
			}
			starts = append(starts, s)
			col = 0
			for _, x := range line[s:i] {
				col += cellWidth(x)
			}
			brk = -1
		}
		col += w
		if r == ' ' {
			brk = i + 1
		}
	}
	return starts
}

// WrapStyled wraps a line with color codes to rows of at most width
// columns, at spaces where possible. Each row ends with a reset and the
// next one starts with the colors still in effect.
func WrapStyled(line string, width int) []string {
	if line == "" {
		return []string{""}
	}
	type cell struct {
		s     string // the text, with any color codes before it
		w     int
		space bool
		sgr   string // colors in effect after it
	}
	var cells []cell
	active, pending := "", ""
	col := 0
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			j := i + 1
			if j < len(line) && line[j] == '[' {
				j++
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j < len(line) {
					seq := line[i : j+1]
					if line[j] == 'm' {
						pending += seq
						if seq == "\x1b[0m" || seq == "\x1b[m" {
							active = ""
						} else {
							active += seq
						}
					}
					i = j + 1
					continue
				}
			}
			i = len(line)
			continue
		}
		r, n := utf8.DecodeRuneInString(line[i:])
		i += n
		if r == '\t' {
			k := 4 - col%4
			for ; k > 0; k-- {
				cells = append(cells, cell{s: pending + " ", w: 1, space: true, sgr: active})
				pending = ""
				col++
			}
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		w := runeWidth(r)
		cells = append(cells, cell{s: pending + string(r), w: w, space: r == ' ', sgr: active})
		pending = ""
		col += w
	}
	var rows []string
	var sb strings.Builder
	start, colw, brk := 0, 0, -1
	prefix := ""
	flush := func(a, b int) {
		sb.Reset()
		sb.WriteString(prefix)
		used := 0
		for _, c := range cells[a:b] {
			if used+c.w > width {
				break // spaces hanging past the edge
			}
			sb.WriteString(c.s)
			used += c.w
		}
		if pending != "" && b == len(cells) {
			sb.WriteString(pending)
		}
		rows = append(rows, sb.String()+"\x1b[0m")
		if b > 0 {
			prefix = cells[b-1].sgr
		}
	}
	for i := 0; i < len(cells); i++ {
		c := cells[i]
		if colw+c.w > width && colw > 0 {
			if c.space {
				brk = i + 1
				continue
			}
			end := i
			if brk > start && brk <= i {
				end = brk
			}
			flush(start, end)
			start = end
			for start < len(cells) && start < i && cells[start].space {
				start++
			}
			colw = 0
			for _, x := range cells[start:i] {
				colw += x.w
			}
			brk = -1
		}
		if i >= start {
			colw += c.w
		}
		if c.space {
			brk = i + 1
		}
	}
	flush(start, len(cells))
	return rows
}
