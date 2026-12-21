package agent

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"reppu/internal/term"
)

// cmdSpec describes one slash command for completion.
type cmdSpec struct {
	name string   // without the slash
	args string   // argument hint shown in the menu, "" if none
	desc string   // short description
	opts []string // fixed argument values, completed after "/name "
	// optDesc describes opts; needMore marks options that take more text.
	optDesc  map[string]string
	needMore bool
	accent   string // the mode's color, for commands that come from the mode
}

// commandSpecs are the built-in commands of every mode. Everything else
// comes from the active mode's file.
var commandSpecs = []cmdSpec{
	{name: "help", desc: "list commands"},
	{name: "mode", args: "NAME", desc: "switch mode, or edit a mode file"},
	{name: "new", desc: "new blank session (memory and project files are kept)"},
	{name: "resume", args: "[N]", desc: "list recent sessions, or resume one"},
	{name: "session", args: "[title TEXT | del N]", desc: "this session's title and totals", opts: []string{"title", "del"}},
	{name: "memory", desc: "characters, facts and notes, in the editor"},
	{name: "remember", args: "TEXT", desc: "add one fact to memory"},
	{name: "effort", args: "LEVEL", desc: "thinking effort", opts: []string{"off", "low", "high", "xhigh", "auto"}},
	{name: "config", desc: "settings, in the editor"},
	{name: "backend", args: "[NAME|N|start|stop]", desc: "list running servers, switch, or start/stop a configured one"},
	{name: "model", args: "[NAME|N|stop]", desc: "pick a model from all your servers (starts its server); stop frees the current one", opts: []string{"stop"}},
	{name: "log", args: "[NAME] [N] [follow]", desc: "show the server's log, or follow it live", opts: []string{"follow"}},
	{name: "quit", desc: "exit (also Ctrl+D)"},
}

// optionDesc describes fixed argument values of built-in commands.
var optionDesc = map[string]string{
	"effort off": "no thinking, fastest", "effort low": "short thinking",
	"effort high": "thinks things through", "effort xhigh": "longest thinking, slowest",
	"effort auto":   "pick low or high per message (code modes)",
	"mode edit":     "edit a mode file (NAME, or the current mode)",
	"mode add":      "install a mode file from a path or URL",
	"log follow":    "show new lines as they come, until Esc",
	"model stop":    "stop the current model's server (or let it sleep) to free memory",
	"session title": "rename this session", "session del": "delete a saved session (number from /resume)",
}

// optionsFor returns the fixed argument values for a command, including
// dynamic ones such as backend and mode names.
func (app *App) optionsFor(s cmdSpec) []string {
	switch {
	case s.name == "backend" && app.Cfg != nil:
		var names []string
		for n := range app.Cfg.Backends {
			names = append(names, n)
		}
		sort.Strings(names)
		return names
	case s.name == "mode" && app.Modes != nil:
		return append(app.Modes.Names(), "edit", "add")
	case s.name == "resume" && app.Root != "":
		var out []string
		for i := range app.recentSessions(20) {
			out = append(out, strconv.Itoa(i+1))
		}
		return out
	}
	return s.opts
}

// optionHelp describes one option value in the menu.
func (app *App) optionHelp(s cmdSpec, o string) string {
	if d, ok := s.optDesc[o]; ok {
		return d
	}
	if s.name == "resume" && app.Root != "" {
		if n, err := strconv.Atoi(o); err == nil {
			if list := app.recentSessions(20); n >= 1 && n <= len(list) {
				return list[n-1].Mod.Format("Jan 02 15:04") + " · " + list[n-1].line()
			}
		}
	}
	if s.name == "mode" && app.Modes != nil {
		if m := app.Modes.Get(o); m != nil {
			return m.Description
		}
	}
	return optionDesc[s.name+" "+o]
}

// specsForMode returns the commands available in the active mode; a mode
// command replaces a built-in one with the same name.
func (app *App) specsForMode() []cmdSpec {
	var out []cmdSpec
	seen := map[string]int{}
	add := func(s cmdSpec) {
		if i, dup := seen[s.name]; dup {
			out[i] = s
			return
		}
		seen[s.name] = len(out)
		out = append(out, s)
	}
	for _, s := range commandSpecs {
		add(s)
	}
	if app.Modes == nil {
		return out
	}
	m := app.mode()
	accent, _ := term.ModeColor(m.Name, m.Color)
	for _, c := range m.Commands {
		sp := cmdSpec{name: c.Name, args: c.Args, desc: c.Help, optDesc: map[string]string{}, accent: accent}
		for _, o := range c.Options {
			sp.opts = append(sp.opts, o.Name)
			sp.optDesc[o.Name] = o.Help
		}
		sp.needMore = c.More
		add(sp)
	}
	return out
}

// Complete returns completions for the input line: slash commands, and
// project files after "@".
func (app *App) Complete(line string) []term.Completion {
	if i := strings.LastIndexAny(line, " \t"); strings.HasPrefix(line[i+1:], "@") {
		return app.completeFile(line[:i+1], line[i+2:])
	}
	if !strings.HasPrefix(line, "/") {
		return nil
	}
	specs := app.specsForMode()
	word, rest, hasSpace := strings.Cut(line[1:], " ")
	word = strings.ToLower(word)
	if !hasSpace {
		var out []term.Completion
		for _, s := range specs {
			if !strings.HasPrefix(s.name, word) {
				continue
			}
			desc := s.desc
			if s.args != "" {
				desc = s.args + " · " + desc
			}
			out = append(out, term.Completion{Text: "/" + s.name, Desc: desc, Final: s.args == "" || strings.HasPrefix(s.args, "["), Accent: s.accent})
		}
		return out
	}
	// Argument completion for commands with fixed values.
	if strings.Contains(rest, " ") {
		return nil
	}
	for _, s := range specs {
		if s.name != word {
			continue
		}
		var out []term.Completion
		for _, o := range app.optionsFor(s) {
			if strings.HasPrefix(o, strings.ToLower(rest)) {
				final := !s.needMore && !(s.name == "mode" && (o == "edit" || o == "add")) && s.name != "session"
				out = append(out, term.Completion{Text: "/" + s.name + " " + o, Desc: app.optionHelp(s, o), Final: final, Accent: s.accent})
			}
		}
		return out
	}
	return nil
}

// completeFile lists project files and directories matching the partial
// path after "@". before is the line text before the mention.
func (app *App) completeFile(before, partial string) []term.Completion {
	if app.Env == nil || app.Env.Paths == nil {
		return nil
	}
	dir, base := "", partial
	if i := strings.LastIndex(partial, "/"); i >= 0 {
		dir, base = partial[:i+1], partial[i+1:]
	}
	abs, _, err := app.Env.Paths.Resolve(strings.TrimSuffix(dir, "/"))
	if dir == "" {
		abs, err = app.Env.Paths.Root, nil
	}
	if err != nil {
		return nil
	}
	ents, err := os.ReadDir(abs)
	if err != nil {
		return nil
	}
	var out []term.Completion
	for _, en := range ents {
		name := en.Name()
		if !strings.HasPrefix(strings.ToLower(name), strings.ToLower(base)) {
			continue
		}
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
			continue // hidden entries only when asked for
		}
		if name == ".git" || name == ".reppu" {
			continue
		}
		c := term.Completion{Text: before + "@" + dir + name}
		if en.IsDir() {
			c.Text += "/"
			c.NoSpace = true
			c.Desc = "directory"
		} else if strings.ContainsAny(dir+name, " \t") {
			c.Text = before + "@\"" + dir + name + "\""
		}
		if fi, err := en.Info(); err == nil && !en.IsDir() {
			c.Desc = fmtSize(fi.Size())
		}
		out = append(out, c)
		if len(out) >= 200 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := out[i].NoSpace, out[j].NoSpace
		if di != dj {
			return di // directories first
		}
		return out[i].Text < out[j].Text
	})
	return out
}

func fmtSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
