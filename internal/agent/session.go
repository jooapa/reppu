package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"reppu/internal/config"
	"reppu/internal/ctx"
	"reppu/internal/safety"
	"reppu/internal/store"
)

// A session holds everything you did in one sitting: the code agent's
// context, every mode's saved state (like vanilla's history) and the last
// mode. It is all saved as you go, so /resume can bring
// it back. Project files (like story.md) and project memory are
// shared by every session.

// switchSession closes the current session and opens id. With restore,
// the session's saved state is loaded; otherwise it starts blank.
func (app *App) switchSession(id string, restore bool) error {
	s, err := store.OpenSession(app.Root, id)
	if err != nil {
		return err
	}
	app.endSession()
	if app.Screen != nil {
		app.Screen.Clear()
		defer func() {
			if restore {
				app.showHistory()
			}
		}()
	}
	app.Sess = s
	app.Agent.Sess = s
	app.Content.Log = func(typ string, v any) { _ = s.Log(typ, v) }
	app.Content.SessionID = id
	app.Content.Clear()
	app.Agent.lastReq = nil
	app.title, app.titleTried = "", false
	app.resetEfforts()
	app.sessCache = nil
	app.Backups = safety.NewBackups(app.Root, id, app.Cfg.Backups)
	app.Env.Backups = app.Backups
	app.Content.Backups = app.Backups
	app.Agent.Eng.Reset()
	app.Agent.Map = ctx.BuildMap(app.Root)
	app.Agent.Eng.Map = app.Agent.Map.Text
	app.Agent.Totals = Totals{}
	app.Agent.Results = nil
	app.Agent.LastPrompt, app.Agent.LastCached = 0, 0
	app.Env.SandboxOffOnce = false // /sandbox off does not carry into another session
	app.refreshMemory()
	if restore {
		fromFlag := app.modeFromFlag
		app.modeFromFlag = false // an explicit /resume brings the mode back too
		app.resume(id)
		app.modeFromFlag = fromFlag
	}
	s.Log("start", map[string]any{"root": app.Root, "backend": app.BackendName, "mode": app.Mode, "resumed": restore})
	return nil
}

// sessionSummary describes a saved session for the /resume list.
type sessionSummary struct {
	ID     string
	Mod    time.Time
	Mode   string
	Inputs int
	First  string // first thing typed
	Title  string
	// Done: something happened in it (a message, a model request, a
	// command that saved state). Only those count as sessions.
	Done bool
	read bool // the transcript could be read
}

// doneRecords are the transcript records that mean work was done. Opening
// a session, switching modes or setting the effort do not count.
var doneRecords = map[string]bool{"input": true, "request": true, "content_request": true, "tool": true, "title": true}

// stateFiles are the names of the modes' session state files.
func (app *App) stateFiles() []string {
	var out []string
	for _, m := range app.Modes.Modes {
		if m.SessionState() {
			out = append(out, m.StateFile())
			if m.State.PreviousFile != "" {
				out = append(out, m.State.PreviousFile)
			}
		}
	}
	return out
}

// endSession closes the current transcript; a session in which nothing was
// done is deleted, so it never shows up in /resume.
func (app *App) endSession() {
	if app.Sess == nil {
		return
	}
	app.Sess.Log("end", map[string]any{"totals": app.Agent.Totals})
	app.Sess.Close()
	id := app.Sess.ID
	if !sessionIDRe.MatchString(id) {
		return
	}
	if sum := summarize(app.Root, store.SessionInfo{ID: id}, app.stateFiles()); !sum.Done && sum.read {
		os.Remove(filepath.Join(store.SessionsDir(app.Root), id+".jsonl"))
		app.sessCache = nil
	}
}

func summarize(root string, info store.SessionInfo, stateFiles []string) sessionSummary {
	sum := sessionSummary{ID: info.ID, Mod: info.Mod}
	recs, err := store.ReadSession(root, info.ID)
	if err != nil {
		return sum
	}
	sum.read = true
	// Mode state saved for the session (e.g. a /scenario) counts too.
	for _, f := range stateFiles {
		if _, err := os.Lstat(filepath.Join(store.SessionsDir(root), info.ID+"-"+f)); err == nil {
			sum.Done = true
		}
	}
	for _, r := range recs {
		if doneRecords[r.Type] {
			sum.Done = true
		}
		switch r.Type {
		case "input":
			var in struct{ Text string }
			if json.Unmarshal(r.Data, &in) == nil {
				sum.Inputs++
				if sum.First == "" {
					sum.First = in.Text
				}
			}
		case "title":
			var tr struct{ Title string }
			if json.Unmarshal(r.Data, &tr) == nil {
				sum.Title = tr.Title
			}
		case "mode", "start":
			var m struct{ Mode string }
			if json.Unmarshal(r.Data, &m) == nil && m.Mode != "" {
				sum.Mode = m.Mode
			}
		}
	}
	return sum
}

// recentSessions summarizes the newest sessions, at most n. Completion asks
// for each menu line; a two-second cache keeps that to one read.
func (app *App) recentSessions(n int) []sessionSummary {
	if app.sessCache != nil && time.Since(app.sessCacheAt) < 2*time.Second && app.sessCacheN == n {
		return app.sessCache
	}
	defer func() { app.sessCacheAt, app.sessCacheN = time.Now(), n }()
	app.sessCache = app.listSessions(n)
	return app.sessCache
}

func (app *App) listSessions(n int) []sessionSummary {
	var out []sessionSummary
	files := app.stateFiles()
	for _, info := range store.ListSessions(app.Root) {
		if len(out) == n {
			break
		}
		if s := summarize(app.Root, info, files); s.Done {
			out = append(out, s)
		}
	}
	return out
}

func (s sessionSummary) line() string {
	first := strings.Join(strings.Fields(s.First), " ")
	if s.Title != "" {
		first = s.Title
	} else if first == "" {
		first = "(nothing typed)"
	}
	return fmt.Sprintf("%s · %d msgs · %s", orDash(s.Mode), s.Inputs, clipRunes(first, 50))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// clipRunes shortens s to n runes with an ellipsis.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// resumeCommand handles /resume [N|ID].
func (app *App) resumeCommand(arg string) error {
	list := app.listSessions(20)
	if arg == "" {
		if len(list) == 0 {
			app.UI.Info("no saved sessions in this project")
			return nil
		}
		var sb strings.Builder
		for i, s := range list {
			mark := " "
			if s.ID == app.Sess.ID {
				mark = "*"
			}
			fmt.Fprintf(&sb, " %s %2d  %s  %s\n", mark, i+1, s.Mod.Format("Jan 02 15:04"), s.line())
		}
		sb.WriteString("   /resume N resumes one (* is this session) · /session del N deletes one · /new starts a blank one\n")
		app.UI.Raw(sb.String())
		return nil
	}
	id := arg
	if n, err := strconv.Atoi(arg); err == nil {
		if n < 1 || n > len(list) {
			return fmt.Errorf("pick a number from 1 to %d (/resume lists them)", len(list))
		}
		id = list[n-1].ID
	}
	if id == app.Sess.ID {
		app.UI.Info("already in session " + id)
		return nil
	}
	found := false
	for _, s := range store.ListSessions(app.Root) {
		found = found || s.ID == id
	}
	if !found {
		return errors.New("no session " + id + " (/resume lists them)")
	}
	return app.switchSession(id, true)
}

// resetEfforts puts every mode's thinking effort back to its mode file (or
// --effort), as at the start of a session.
func (app *App) resetEfforts() {
	app.Content.Effort = map[string]string{}
	for name, m := range app.Modes.Modes {
		if app.effortFlag != "" {
			app.Content.Effort[name] = app.effortFlag
		} else if m.Effort != "" {
			app.Content.Effort[name] = m.Effort
		}
	}
	app.applyEffort()
}

// restoreEffort applies an /effort saved in a session.
func (app *App) restoreEffort(mode, e string) {
	if m := app.Modes.Get(mode); m != nil && (config.ValidEffort(e) || e == "auto" && m.Agent) {
		app.Content.Effort[mode] = e
		app.applyEffort()
	}
}

var sessionIDRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(-[0-9]+)?$`)

// deleteSession removes a saved session: its transcript, its modes'
// saved state and its file backups (so its changes can no longer be undone).
func (app *App) deleteSession(arg string) error {
	list := app.listSessions(20)
	n, err := strconv.Atoi(strings.TrimSpace(arg))
	if err != nil || n < 1 || n > len(list) {
		if len(list) == 0 {
			return errors.New("no saved sessions")
		}
		return fmt.Errorf("usage: /session del N, with N from 1 to %d (/resume lists them)", len(list))
	}
	s := list[n-1]
	if s.ID == app.Sess.ID {
		return errors.New("that is the session you are in; /new or /resume another one first")
	}
	if !sessionIDRe.MatchString(s.ID) {
		return fmt.Errorf("%q does not look like a Reppu session; delete it by hand", s.ID)
	}
	if !app.UI.Confirm(fmt.Sprintf("delete session %d (%s · %s)? Its transcript, saved mode state and undo backups go", n, s.Mod.Format("Jan 02 15:04"), s.line())) {
		app.UI.Info("not deleted")
		return nil
	}
	dir := store.SessionsDir(app.Root)
	files := []string{filepath.Join(dir, s.ID+".jsonl")}
	for _, f := range app.stateFiles() {
		files = append(files, filepath.Join(dir, s.ID+"-"+f))
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(app.Root, ".reppu", "backups", s.ID)); err != nil {
		return err
	}
	app.sessCache = nil
	app.UI.Info("deleted session " + s.ID)
	return nil
}

// sessionCommand handles /session [title TEXT | del N].
func (app *App) sessionCommand(arg string) error {
	sub, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	rest = strings.TrimSpace(rest)
	switch sub {
	case "":
		title := app.title
		if title == "" {
			title = "(untitled)"
		}
		app.UI.Raw(fmt.Sprintf("  %s · session %s\n", title, app.Sess.ID))
		app.showStats()
		app.UI.Info("/session title TEXT renames it · /resume lists sessions · /session del N deletes one")
		return nil
	case "title":
		if rest == "" {
			return errors.New("usage: /session title TEXT")
		}
		return app.titleCommand(rest)
	case "del", "delete", "rm":
		return app.deleteSession(rest)
	}
	return errors.New("usage: /session [title TEXT | del N]")
}
