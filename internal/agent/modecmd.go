package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reppu/internal/config"
	"reppu/internal/modes"
)

// newModeTemplate starts a mode that /mode edit NAME creates.
const newModeTemplate = `# A new Reppu mode. The file name is the mode name. Everything the mode
# does is written below as steps. README.md, "Writing a mode", lists
# every step and template function.
description: my own chat mode
temperature: 0.7
effort: low
memory: false   # true: withMemory adds the project notes and memory

state:
  scope: session   # saved with the session; "project" keeps it for the project
  init:
    history: []

templates:
  system: You are a helpful assistant.

# What plain input does.
input:
  steps:
    - append: {to: state.history, value: {role: user, content: "{{.args}}"}}
    - trim: {list: state.history, reserve: "0"}
    - ask:
        system: '{{withMemory (tmpl "system")}}'
        history: state.history
    - if: "{{not .reply.text}}"
      then:
        - fail: the model returned no text
    - append: {to: state.history, value: {role: assistant, content: "{{.reply.raw}}"}}
    - output: "{{.reply.raw}}"
    - save: true

commands:
  - name: context
    help: open the conversation in the editor
    steps:
      - edit_messages: {list: state.history}
      - if: "{{.edited}}"
        then:
          - save: true
`

// modeCommand handles /mode [NAME | edit [NAME] | list].
func (app *App) modeCommand(arg string) error {
	sub, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	rest = strings.TrimSpace(rest)
	switch sub {
	case "", "list":
		app.listModes()
		return nil
	case "edit":
		return app.editMode(rest)
	case "add":
		return app.addMode(rest)
	}
	if rest != "" || app.Modes.Get(sub) == nil {
		return fmt.Errorf("unknown mode %q (modes: %s; /mode edit %s creates it)", arg, strings.Join(app.Modes.Names(), ", "), sub)
	}
	app.Mode = sub
	app.applyMode()
	app.Sess.Log("mode", map[string]string{"mode": sub})
	if app.Screen != nil {
		// Each mode has its own conversation: show this one.
		app.Screen.Clear()
		app.UI.Info("mode " + sub + " · " + app.mode().Description)
		app.showHistory()
		return nil
	}
	app.UI.Info("mode " + sub)
	return nil
}

// addMode is /mode add FILE|URL [NAME]: show what the mode can do, ask,
// install it and switch to it.
func (app *App) addMode(arg string) error {
	f := strings.Fields(arg)
	if len(f) == 0 || len(f) > 2 {
		return errors.New("usage: /mode add FILE|URL [NAME]")
	}
	src := f[0]
	if !strings.Contains(src, "://") {
		if strings.HasPrefix(src, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				src = filepath.Join(home, src[2:])
			}
		} else if !filepath.IsAbs(src) {
			src = filepath.Join(app.Root, src)
		}
	}
	data, name, err := modes.Fetch(context.Background(), src)
	if err != nil {
		return err
	}
	if len(f) == 2 {
		name = f[1]
	}
	if err := modes.CheckName(name); err != nil {
		return fmt.Errorf("%v (give one: /mode add %s NAME)", err, f[0])
	}
	m, err := modes.Parse(name, data)
	if err != nil {
		return fmt.Errorf("%s does not load: %v", f[0], err)
	}
	for _, l := range modes.Summary(m) {
		app.UI.Info(l)
	}
	if app.Modes.Dir == "" {
		return errors.New("there is no modes folder to install into")
	}
	dir := app.Modes.Dir
	q := "install mode " + name + "?"
	replace := false
	if app.Modes.Get(name) != nil {
		if name == "vanilla" {
			return errors.New("vanilla is built in: give the new mode another name (/mode add " + f[0] + " NAME)")
		}
		q, replace = "replace your mode "+name+" with this one?", true
	}
	if !app.UI.Confirm(q) {
		app.UI.Info("nothing installed")
		return nil
	}
	path, err := modes.Add(dir, name, data, replace)
	if err != nil {
		return err
	}
	app.reloadModes()
	app.UI.Info("installed " + path)
	return app.modeCommand(name)
}

func (app *App) listModes() {
	var sb strings.Builder
	for _, n := range app.Modes.Names() {
		m := app.Modes.Get(n)
		mark := " "
		if n == app.Mode {
			mark = "*"
		}
		kind := "steps"
		if m.Agent {
			kind = "agent"
		}
		fmt.Fprintf(&sb, " %s %-12s %-6s %s\n", mark, n, kind, m.Description)
	}
	fmt.Fprintf(&sb, "   files: %s\n", app.modesDir())
	app.UI.Raw(sb.String())
}

// reloadIfChanged reads the mode files again when the folder changed, for
// example after editing a file outside Reppu.
func (app *App) reloadIfChanged() {
	if app.Modes == nil || app.Modes.Dir == "" || modes.Fingerprint(app.Modes.Dir) == app.Modes.Stamp {
		return
	}
	app.reloadModes()
	app.UI.Info("mode files changed; read them again")
}

// reloadModes reads the mode files again. A mode that disappeared or broke
// falls back to vanilla.
func (app *App) reloadModes() {
	if app.Modes.Dir == "" {
		return
	}
	set, warns := modes.Load(app.Modes.Dir)
	for _, w := range warns {
		app.UI.Warn(w)
	}
	// A changed effort in a file wins; an /effort of this session stays
	// for modes whose file did not change it.
	for name, m := range set.Modes {
		if old := app.Modes.Get(name); old == nil || old.Effort != m.Effort {
			app.Content.Effort[name] = m.Effort
			if app.effortFlag != "" {
				app.Content.Effort[name] = app.effortFlag
			}
		}
	}
	app.Modes = set
	app.Content.Set.Modes = set
	if set.Get(app.Mode) == nil {
		app.UI.Warn(fmt.Sprintf("mode %s is gone; now in vanilla", app.Mode))
		app.Mode = "vanilla"
		app.Sess.Log("mode", map[string]string{"mode": app.Mode})
	}
	app.applyMode()
}

// editMode opens a mode file in the editor, creating it when it does not
// exist, and reloads the modes. A file that does not load can be edited
// again or reverted.
func (app *App) editMode(name string) error {
	if name == "" {
		name = app.Mode
	}
	if app.Modes.Dir == "" {
		return errors.New("there is no modes folder (no config directory)")
	}
	if err := os.MkdirAll(app.Modes.Dir, 0o700); err != nil {
		return err
	}
	probe := &modes.Mode{Name: name}
	if m := app.Modes.Get(name); m != nil && m.Path != "" {
		probe = m
	}
	path := probe.Path
	if path == "" {
		if _, err := modes.Parse(name, []byte(newModeTemplate)); err != nil {
			return err // bad name
		}
		path = filepath.Join(app.Modes.Dir, name+modes.Suffix)
	}
	orig, err := os.ReadFile(path)
	existed := err == nil
	if !existed {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		orig = []byte(newModeTemplate)
		if def, ok := modes.DefaultFiles()[name+modes.Suffix]; ok {
			orig = def // a built-in whose file was deleted
		}
		if err := os.WriteFile(path, orig, 0o600); err != nil {
			return err
		}
	}
	for {
		if err := app.UI.EditFile(path); err != nil {
			if !existed {
				os.Remove(path)
			}
			return err
		}
		_, lerr := modes.LoadFile(path, name)
		if lerr == nil {
			break
		}
		app.UI.Warn(lerr.Error())
		switch app.UI.Choose("[e]dit again, [r]evert, or [k]eep the broken file? ", "erk") {
		case 'e':
			continue
		case 'k':
			app.reloadModes()
			return nil
		}
		if existed {
			if err := os.WriteFile(path, orig, 0o600); err != nil {
				return err
			}
		} else {
			os.Remove(path)
		}
		app.UI.Info("reverted " + path)
		return nil
	}
	app.reloadModes()
	if !existed {
		app.UI.Info(fmt.Sprintf("created mode %s; /mode %s switches to it", name, name))
	} else {
		app.UI.Info("saved mode " + name)
	}
	return nil
}

// modesWith returns the modes that have a command name.
func (app *App) modesWith(name string) []string {
	var out []string
	for _, n := range app.Modes.Names() {
		if _, ok := app.Modes.Get(n).Command(name); ok {
			out = append(out, n)
		}
	}
	return out
}

// editConfig opens the user config in the editor. Settings that are safe to
// change in a running session apply at once; the rest at the next start.
func (app *App) editConfig() error {
	if app.Paths.ConfigDir == "" {
		return errors.New("there is no config directory")
	}
	path := filepath.Join(app.Paths.ConfigDir, "config.json")
	if err := os.MkdirAll(app.Paths.ConfigDir, 0o700); err != nil {
		return err
	}
	orig, err := os.ReadFile(path)
	existed := err == nil
	if !existed {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		orig = []byte(fmt.Sprintf("{\n  \"editor\": %q,\n  \"default_mode\": %q,\n  \"budget_tokens\": %d,\n  \"max_output_tokens\": %d\n}\n",
			app.Cfg.Editor, app.Cfg.DefaultMode, app.Cfg.BudgetTokens, app.Cfg.MaxOutputTokens))
		if err := os.WriteFile(path, orig, 0o600); err != nil {
			return err
		}
	}
	for {
		if err := app.UI.EditFile(path); err != nil {
			return err
		}
		cfg, warns, lerr := config.Load(path, "")
		for _, w := range warns {
			app.UI.Warn(w)
		}
		if lerr == nil {
			app.applyConfig(cfg)
			app.UI.Info("config saved; backends, approval rules and default_mode apply at the next start")
			return nil
		}
		app.UI.Warn(lerr.Error())
		if app.UI.Choose("[e]dit again or [r]evert? ", "er") != 'e' {
			if existed {
				if err := os.WriteFile(path, orig, 0o600); err != nil {
					return err
				}
			} else {
				os.Remove(path)
			}
			app.UI.Info("reverted " + path)
			return nil
		}
	}
}

// applyConfig takes over the settings a running session can change.
func (app *App) applyConfig(cfg *config.Config) {
	app.Cfg.Editor = cfg.Editor
	app.UI.Editor = cfg.Editor
	app.Cfg.ThinkDisplay = cfg.ThinkDisplay
	app.UI.Think = cfg.ThinkDisplay == "show"
	app.Cfg.BudgetTokens = cfg.BudgetTokens
	app.fitBudget(app.caps.MaxModelLen)
	app.Cfg.MaxOutputTokens = cfg.MaxOutputTokens
	app.Agent.MaxOutput = cfg.MaxOutputTokens
	app.Content.Set.MaxOutput = cfg.MaxOutputTokens
	if cfg.ModesDir != app.Cfg.ModesDir {
		app.Cfg.ModesDir = cfg.ModesDir
		app.Modes.Dir = cfg.ModesDir
		if app.Modes.Dir == "" {
			app.Modes.Dir = filepath.Join(app.Paths.ConfigDir, "modes")
		}
		if _, err := modes.Install(app.Modes.Dir); err != nil {
			app.UI.Warn(err.Error())
		}
		app.reloadModes()
	}
	app.applyMode()
}
