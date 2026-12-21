package term

import "strings"

// Completion is one entry of the slash-command menu.
type Completion struct {
	Text    string // full replacement for the input line, e.g. "/mode story"
	Desc    string // short description shown next to it
	Final   bool   // true when the command needs no further arguments
	NoSpace bool   // do not add a space after accepting (e.g. a directory)
	// Accent is an SGR foreground (like "38;5;6") for the name: commands
	// that come from the current mode are shown in the mode's color.
	Accent string
}

// Completer returns completions for the current input line. It is called
// only for single-line input with the cursor at the end that starts with "/"
// or whose last word starts with "@" (file mentions).
type Completer func(line string) []Completion

// MaxMenuRows is the most menu entries drawn at once.
const MaxMenuRows = 8

// Menu returns the visible completion menu and the selected index.
func (e *Editor) Menu() ([]Completion, int) { return e.menu, e.sel }

// refreshMenu recomputes the menu after the buffer changed.
func (e *Editor) refreshMenu() {
	text := string(e.buf)
	if e.Complete == nil || e.pasting || e.pos != len(e.buf) ||
		!completable(text) || strings.ContainsRune(text, '\n') {
		e.menu, e.sel, e.menuFor = nil, 0, ""
		return
	}
	if text == e.menuFor {
		return // unchanged text: keep the menu as it is (also when Esc closed it)
	}
	e.menu = e.Complete(text)
	e.menuFor = text
	e.sel = 0
	// If the typed text already equals an entry exactly, the menu adds
	// nothing for it; keep the menu only if other entries remain.
	if len(e.menu) == 1 && strings.TrimSpace(text) == e.menu[0].Text {
		e.menu = nil
	}
}

// completable reports whether text is a slash command or ends in an @mention.
func completable(text string) bool {
	if strings.HasPrefix(text, "/") {
		return true
	}
	return strings.HasPrefix(lastWord(text), "@")
}

// lastWord returns the text after the last space or tab.
func lastWord(text string) string {
	if i := strings.LastIndexAny(text, " \t"); i >= 0 {
		return text[i+1:]
	}
	return text
}

// accept replaces the buffer with the selected completion.
func (e *Editor) accept() Completion {
	c := e.menu[e.sel]
	t := c.Text
	if !c.Final && !c.NoSpace {
		t += " "
	}
	e.buf = []rune(t)
	e.pos = len(e.buf)
	return c
}

// Handle applies one key, including completion-menu keys.
func (e *Editor) Handle(k Key) Action {
	if !e.pasting && len(e.menu) > 0 {
		switch k.Kind {
		case KeyTab:
			e.accept()
			e.refreshMenu()
			return ActNone
		case KeyUp:
			e.sel = (e.sel - 1 + len(e.menu)) % len(e.menu)
			return ActNone
		case KeyDown:
			e.sel = (e.sel + 1) % len(e.menu)
			return ActNone
		case KeyEsc:
			e.menu = nil // stays closed until the text changes
			return ActNone
		case KeyEnter:
			if strings.TrimSpace(string(e.buf)) != e.menu[e.sel].Text {
				c := e.accept()
				if c.Final {
					e.menu = nil
					return ActSubmit
				}
				e.refreshMenu()
				return ActNone
			}
		}
	}
	if !e.pasting && k.Kind == KeyTab && completable(string(e.buf)) {
		return ActNone // no completions: ignore Tab instead of inserting spaces
	}
	act := e.handleKey(k)
	if act == ActSubmit || act == ActEOF || act == ActInterrupt {
		e.menu = nil
		return act
	}
	e.refreshMenu()
	return act
}
