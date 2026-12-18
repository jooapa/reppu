// Package modes loads Reppu's modes: *.reppu.yaml files that hold a mode's
// whole behaviour. A mode is a list of commands, and each command is a list
// of steps (ask the model, change the saved state, write a file, ...). The
// steps run in internal/content; this package parses and checks them.
//
// Modes live in ~/.config/reppu/modes/. The first run writes the built-in
// mode (vanilla) there; after that the folder is the user's. vanilla is
// always available, even when its file is gone. Other modes (chat, code,
// larp, story) are not part of Reppu; the user copies them in.
package modes

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"reppu/internal/term"
	"slices"
	"sort"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// Suffix is the file name ending of a mode file.
const Suffix = ".reppu.yaml"

//go:embed defaults/*.reppu.yaml
var defaultFS embed.FS

// Reserved are the built-in commands of every mode; a mode may not take
// them over, so a broken mode file can never lock the user out.
var Reserved = []string{"help", "quit", "exit", "q", "mode", "modes", "new", "resume", "session", "memory", "remember",
	"effort", "config", "backend"}

// AgentActions are what an "agent:" step may call in an agent mode.
var AgentActions = []string{"task", "context", "show", "undo", "diff", "compact", "allow", "deny", "sandbox"}

// Option is a fixed argument value of a command, shown in the menu.
type Option struct {
	Name string `yaml:"name"`
	Help string `yaml:"help"`
}

// Command is a slash command (or the plain-input handler) and its steps.
type Command struct {
	Name    string   `yaml:"name"`
	Args    string   `yaml:"args"`
	Help    string   `yaml:"help"`
	Count   int      `yaml:"count"` // default of .n; a leading number in the arguments sets it
	Options []Option `yaml:"options"`
	More    bool     `yaml:"more"` // text follows the option (menu hint)
	Steps   []*Step  `yaml:"steps"`
}

// StateSpec is a mode's saved state: a JSON document in .reppu/.
type StateSpec struct {
	File  string         `yaml:"file"`  // file name (default: mode name + ".json")
	Scope string         `yaml:"scope"` // session (default) or project
	Init  map[string]any `yaml:"init"`  // the state before anything was saved
	// PreviousFile is read when File does not exist yet (after a rename).
	PreviousFile string `yaml:"previous_file"`
}

// Mode is one loaded mode file.
type Mode struct {
	Name        string             `yaml:"-"` // from the file name
	Path        string             `yaml:"-"` // "" for built-in
	Description string             `yaml:"description"`
	Color       string             `yaml:"color"` // the mode's color in the input box and status bar
	Agent       bool               `yaml:"agent"` // the coding agent: tools, approval, sandbox
	Temperature *float64           `yaml:"temperature"`
	Effort      string             `yaml:"effort"`
	Memory      *bool              `yaml:"memory"` // what withMemory adds
	State       *StateSpec         `yaml:"state"`
	Settings    map[string]any     `yaml:"settings"`
	Templates   map[string]string  `yaml:"templates"`
	Routines    map[string][]*Step `yaml:"routines"`
	Input       *Command           `yaml:"input"`
	Commands    []Command          `yaml:"commands"`
	tmpl        *template.Template // every template of the mode, in one set
	texts       map[string]*template.Template
}

// UsesMemory reports whether withMemory adds the project notes and memory.
func (m *Mode) UsesMemory() bool { return m.Memory == nil || *m.Memory }

// Command returns the mode's command with that name.
func (m *Mode) Command(name string) (Command, bool) {
	for _, c := range m.Commands {
		if c.Name == name {
			return c, true
		}
	}
	return Command{}, false
}

// StateFile returns the state file name ("" when the mode has no state).
func (m *Mode) StateFile() string {
	if m.State == nil {
		return ""
	}
	if m.State.File != "" {
		return m.State.File
	}
	return m.Name + ".json"
}

// SessionState reports whether the state belongs to the session.
func (m *Mode) SessionState() bool { return m.State != nil && m.State.Scope != "project" }

// Render renders a named template of the mode with data ("" when missing).
func (m *Mode) Render(name string, data any) string {
	if m.tmpl == nil || m.tmpl.Lookup(name) == nil {
		return ""
	}
	var b strings.Builder
	if err := m.tmpl.ExecuteTemplate(&b, name, data); err != nil {
		return ""
	}
	return clean(b.String())
}

// Exec runs one template text of the mode (compiled at load).
func (m *Mode) Exec(text string, data any) (string, error) {
	if text == "" {
		return "", nil
	}
	t := m.texts[text]
	if t == nil {
		return "", fmt.Errorf("template not compiled: %q", text)
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return clean(b.String()), nil
}

// HasTemplate reports whether the mode defines a named template.
func (m *Mode) HasTemplate(name string) bool { return m.tmpl != nil && m.tmpl.Lookup(name) != nil }

// Bind replaces the template functions that need the running session.
func (m *Mode) Bind(funcs template.FuncMap) {
	if m.tmpl != nil {
		m.tmpl.Funcs(funcs)
	}
}

// clean turns missing values ("<no value>") into empty text.
func clean(s string) string { return strings.ReplaceAll(s, "<no value>", "") }

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Parse reads one mode file.
func Parse(name string, data []byte) (*Mode, error) {
	m := &Mode{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	m.Name = name
	if err := m.check(); err != nil {
		return nil, err
	}
	return m, nil
}

// check validates the mode and compiles its templates.
func (m *Mode) check() error {
	if !nameRe.MatchString(m.Name) {
		return fmt.Errorf("mode name %q: use lowercase letters, digits, - and _", m.Name)
	}
	if slices.Contains([]string{"edit", "reload", "list"}, m.Name) {
		return fmt.Errorf("mode name %q is reserved", m.Name)
	}
	if m.Temperature != nil && (*m.Temperature < 0 || *m.Temperature > 2) {
		return fmt.Errorf("temperature must be between 0 and 2")
	}
	if m.Color != "" {
		if _, _, err := term.ParseColor(m.Color); err != nil {
			return fmt.Errorf("color: %w", err)
		}
	}
	switch m.Effort {
	case "", "off", "low", "high", "xhigh":
	case "auto":
		if !m.Agent {
			return fmt.Errorf("effort auto works in agent modes only")
		}
	default:
		return fmt.Errorf("effort must be off, low, high or xhigh, got %q", m.Effort)
	}
	if m.State != nil {
		for _, f := range []string{m.StateFile(), m.State.PreviousFile} {
			if f != "" && (strings.ContainsAny(f, `/\`) || strings.HasPrefix(f, ".")) {
				return fmt.Errorf("state: file names must be plain file names, got %q", f)
			}
		}
		if m.State.Scope != "" && m.State.Scope != "session" && m.State.Scope != "project" {
			return fmt.Errorf("state.scope must be session or project, got %q", m.State.Scope)
		}
	}
	if m.Input == nil {
		return errors.New("input: is missing (the steps that run for plain input)")
	}
	// Templates: the named ones first, so steps can call them.
	m.tmpl = template.New("").Option("missingkey=zero").Funcs(placeholderFuncs())
	m.texts = map[string]*template.Template{}
	for _, k := range sortedKeys(m.Templates) {
		if !nameRe.MatchString(k) {
			return fmt.Errorf("templates.%s: use lowercase letters, digits, - and _", k)
		}
		if _, err := m.tmpl.New(k).Parse(m.Templates[k]); err != nil {
			return fmt.Errorf("templates.%s: %v", k, err)
		}
	}
	for _, k := range sortedKeys(m.Routines) {
		if !nameRe.MatchString(k) {
			return fmt.Errorf("routines.%s: use lowercase letters, digits, - and _", k)
		}
		if err := m.checkSteps("routines."+k, m.Routines[k]); err != nil {
			return err
		}
	}
	if err := m.checkSteps("input", m.Input.Steps); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, c := range m.Commands {
		if !nameRe.MatchString(c.Name) {
			return fmt.Errorf("commands[%d]: name %q: use lowercase letters, digits, - and _", i, c.Name)
		}
		if slices.Contains(Reserved, c.Name) {
			return fmt.Errorf("commands: /%s is a built-in command and cannot be replaced", c.Name)
		}
		if seen[c.Name] {
			return fmt.Errorf("commands: /%s is defined twice", c.Name)
		}
		seen[c.Name] = true
		if c.Count < 0 {
			return fmt.Errorf("commands: /%s: count must not be negative", c.Name)
		}
		if err := m.checkSteps("/"+c.Name, c.Steps); err != nil {
			return err
		}
	}
	return nil
}

// compile parses one template text of a step (once per distinct text).
func (m *Mode) compile(where, text string) error {
	if text == "" || m.texts[text] != nil {
		return nil
	}
	t, err := m.tmpl.New(fmt.Sprintf("#%d", len(m.texts))).Parse(text)
	if err != nil {
		return fmt.Errorf("%s: %v", where, err)
	}
	m.texts[text] = t
	return nil
}

func sortedKeys[V any](mp map[string]V) []string {
	out := make([]string, 0, len(mp))
	for k := range mp {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Set is the loaded modes.
type Set struct {
	Dir   string
	Modes map[string]*Mode
	// Stamp is the folder's Fingerprint when it was loaded.
	Stamp string
}

// Fingerprint sums up the mode files in dir (names, sizes, times), so a
// change can be noticed without reading them.
func Fingerprint(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "-"
	}
	var sb strings.Builder
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), Suffix) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			fmt.Fprintf(&sb, "%s %d %d %v\n", e.Name(), fi.Size(), fi.ModTime().UnixNano(), fi.IsDir())
		}
	}
	return sb.String()
}

// Get returns a mode by name, or nil.
func (s *Set) Get(name string) *Mode {
	if s == nil {
		return nil
	}
	return s.Modes[name]
}

// Names lists the modes: vanilla first, then alphabetical.
func (s *Set) Names() []string {
	var out []string
	for n := range s.Modes {
		if n != "vanilla" {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	if _, ok := s.Modes["vanilla"]; ok {
		out = append([]string{"vanilla"}, out...)
	}
	return out
}

// FirstAgent returns the first agent mode (by Names order), or nil.
func (s *Set) FirstAgent() *Mode {
	for _, n := range s.Names() {
		if s.Modes[n].Agent {
			return s.Modes[n]
		}
	}
	return nil
}

// DefaultFiles returns the built-in mode files: file name -> contents.
func DefaultFiles() map[string][]byte {
	out := map[string][]byte{}
	ents, _ := fs.ReadDir(defaultFS, "defaults")
	for _, e := range ents {
		data, err := defaultFS.ReadFile("defaults/" + e.Name())
		if err == nil {
			out[e.Name()] = data
		}
	}
	return out
}

// Defaults returns the built-in modes, parsed.
func Defaults() *Set {
	set := &Set{Modes: map[string]*Mode{}}
	for file, data := range DefaultFiles() {
		name := strings.TrimSuffix(file, Suffix)
		m, err := Parse(name, data)
		if err != nil {
			panic("built-in mode " + file + ": " + err.Error())
		}
		set.Modes[name] = m
	}
	return set
}

// Default returns one built-in mode by name, or nil.
func Default(name string) *Mode { return Defaults().Get(name) }

// Install writes the built-in modes into dir when dir does not exist yet.
// An existing folder belongs to the user and is not touched. It reports
// whether it wrote the files.
func Install(dir string) (bool, error) {
	if _, err := os.Lstat(dir); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	for file, data := range DefaultFiles() {
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Load reads every *.reppu.yaml in dir. A broken file is skipped with a
// warning, so one typo does not stop Reppu. vanilla is added from the
// built-ins when the folder has none. A missing folder gives the built-ins.
func Load(dir string) (*Set, []string) {
	set := &Set{Dir: dir, Modes: map[string]*Mode{}, Stamp: Fingerprint(dir)}
	var warns []string
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		warns = append(warns, fmt.Sprintf("modes: %v", err))
	}
	if err != nil {
		stamp := set.Stamp
		set = Defaults()
		set.Dir, set.Stamp = dir, stamp
		return set, warns
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), Suffix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		name := strings.TrimSuffix(e.Name(), Suffix)
		m, err := LoadFile(path, name)
		if err != nil {
			warns = append(warns, err.Error())
			continue
		}
		set.Modes[name] = m
	}
	if set.Modes["vanilla"] == nil {
		set.Modes["vanilla"] = Default("vanilla")
	}
	return set, warns
}

// LoadFile reads and checks one mode file.
func LoadFile(path, name string) (*Mode, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mode %s: %v", name, err)
	}
	if len(data) > 1<<20 {
		return nil, fmt.Errorf("mode %s: %s is larger than 1 MB (skipped)", name, path)
	}
	m, err := Parse(name, data)
	if err != nil {
		return nil, fmt.Errorf("mode %s (%s): %v (skipped)", name, path, err)
	}
	m.Path = path
	return m, nil
}
