package modes

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Step is one instruction of a command. Exactly one action key is set
// (if/then/else count as one). Text values are Go text/template templates;
// see the README ("Writing a mode") for the data and functions they get.
type Step struct {
	If   string  `yaml:"if"`
	Then []*Step `yaml:"then"`
	Else []*Step `yaml:"else"`

	Set          KVs               `yaml:"set"`      // path: template
	Append       *AppendSpec       `yaml:"append"`   // add a value to a list
	Pop          string            `yaml:"pop"`      // remove a list's last item
	Truncate     *TruncateSpec     `yaml:"truncate"` // shorten a list
	Copy         *CopySpec         `yaml:"copy"`     // deep copy a value
	Merge        *CopySpec         `yaml:"merge"`    // copy a map's keys into another map
	Clear        string            `yaml:"clear"`    // remove a value
	Fail         string            `yaml:"fail"`     // stop with this error
	Return       bool              `yaml:"return"`   // stop (a pending model error is returned)
	Info         string            `yaml:"info"`
	Warn         string            `yaml:"warn"`
	Print        string            `yaml:"print"`
	Ask          *AskSpec          `yaml:"ask"`
	Trim         *TrimSpec         `yaml:"trim"` // drop a message list's oldest exchanges to fit the budget
	Read         *ReadSpec         `yaml:"read"`
	Write        *WriteSpec        `yaml:"write"`
	EditFile     string            `yaml:"edit_file"`
	EditMessages *EditMessagesSpec `yaml:"edit_messages"`
	EditText     *EditTextSpec     `yaml:"edit_text"`
	ParseFields  *ParseFieldsSpec  `yaml:"parse_fields"`
	Output       *string           `yaml:"output"` // the mode's latest output (titles, echo check)
	Save         bool              `yaml:"save"`
	Call         string            `yaml:"call"`
	Agent        string            `yaml:"agent"`
}

// KV is one entry of an ordered mapping.
type KV struct{ Key, Value string }

// KVs is a mapping that keeps the file's order.
type KVs []KV

// UnmarshalYAML keeps the order of the keys.
func (k *KVs) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: set: needs a mapping (path: template)", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		var v string
		if err := n.Content[i+1].Decode(&v); err != nil {
			return fmt.Errorf("line %d: set.%s: %v", n.Content[i+1].Line, n.Content[i].Value, err)
		}
		*k = append(*k, KV{n.Content[i].Value, v})
	}
	return nil
}

// AppendSpec adds Value (a template, or a mapping of templates) to a list.
type AppendSpec struct {
	To    string `yaml:"to"`
	Value any    `yaml:"value"`
}

// TruncateSpec shortens a list to To items, or to its last KeepLast items.
type TruncateSpec struct {
	List     string `yaml:"list"`
	To       string `yaml:"to"`
	KeepLast string `yaml:"keep_last"`
}

// CopySpec copies From to To.
type CopySpec struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

// MsgSpec is one message of a request.
type MsgSpec struct {
	Role    string `yaml:"role"`
	Content string `yaml:"content"`
}

// AskSpec is a model request. The reply is in .reply (text, raw, finish,
// cancelled, dropped). An error before any text stops the command; a
// cancel after some text sets .reply.cancelled, the steps go on, and the
// error is returned when the command ends.
type AskSpec struct {
	System       string      `yaml:"system"`         // sent first unless empty
	History      string      `yaml:"history"`        // a message list (path), sent next
	Messages     []MsgSpec   `yaml:"messages"`       // sent last
	AppendToLast string      `yaml:"append_to_last"` // added to the last message, this request only
	Filter       *FilterSpec `yaml:"filter"`
	Temperature  string      `yaml:"temperature"` // default: the mode's
	Effort       string      `yaml:"effort"`      // default: the mode's /effort
}

// TrimSpec drops the oldest exchanges of a message list until it and
// Reserve characters fit 85% of the budget. Notice is shown (with
// .dropped) when something was dropped.
type TrimSpec struct {
	List    string `yaml:"list"`
	Reserve string `yaml:"reserve"`
	Notice  string `yaml:"notice"`
}

// FilterSpec holds back the start of a streamed reply and drops leading
// paragraphs while Drop renders true (with .p, the paragraph): at most Max
// paragraphs, deciding after Hold bytes at the latest.
type FilterSpec struct {
	Drop string `yaml:"drop"`
	Hold int    `yaml:"hold"`
	Max  int    `yaml:"max"`
}

// ReadSpec reads a project file into a variable ("" when missing).
type ReadSpec struct {
	File string `yaml:"file"`
	Into string `yaml:"into"`
}

// WriteSpec writes a project file (backed up first for /undo).
type WriteSpec struct {
	File    string `yaml:"file"`
	Content string `yaml:"content"`
}

// EditMessagesSpec opens a message list in the editor. With System, the
// system prompt is editable too: it is kept in System only when it differs
// from DefaultSystem. Afterwards .edited is true when something was saved.
type EditMessagesSpec struct {
	List          string `yaml:"list"`
	System        string `yaml:"system"`
	DefaultSystem string `yaml:"default_system"`
	Title         string `yaml:"title"`
	// ShowSystem, without System, is a system prompt shown at the top as a
	// read-only note (changed elsewhere, e.g. with /system).
	ShowSystem string `yaml:"show_system"`
}

// EditTextSpec opens one text value in the editor (like a system prompt).
// Afterwards .edited is true when it changed.
type EditTextSpec struct {
	Value string `yaml:"value"` // the path of the text
	Title string `yaml:"title"` // what it is, shown at the top
}

// ParseFieldsSpec reads "key: value | key: value" (or new lines) into a
// map at Into. Fields maps each key to the words that mean it. Unknown is
// the error for a part without a known key (.bad is the part), Empty the
// error when nothing was given.
type ParseFieldsSpec struct {
	Text    string              `yaml:"text"`
	Into    string              `yaml:"into"`
	Fields  map[string][]string `yaml:"fields"`
	Unknown string              `yaml:"unknown"`
	Empty   string              `yaml:"empty"`
}

var pathRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z0-9_]+)*$`)

// action names the action keys that are set.
func (s *Step) actions() []string {
	var a []string
	add := func(on bool, name string) {
		if on {
			a = append(a, name)
		}
	}
	add(s.If != "", "if")
	add(len(s.Set) > 0, "set")
	add(s.Append != nil, "append")
	add(s.Pop != "", "pop")
	add(s.Truncate != nil, "truncate")
	add(s.Copy != nil, "copy")
	add(s.Merge != nil, "merge")
	add(s.Clear != "", "clear")
	add(s.Fail != "", "fail")
	add(s.Return, "return")
	add(s.Info != "", "info")
	add(s.Warn != "", "warn")
	add(s.Print != "", "print")
	add(s.Ask != nil, "ask")
	add(s.Trim != nil, "trim")
	add(s.Read != nil, "read")
	add(s.Write != nil, "write")
	add(s.EditFile != "", "edit_file")
	add(s.EditMessages != nil, "edit_messages")
	add(s.EditText != nil, "edit_text")
	add(s.ParseFields != nil, "parse_fields")
	add(s.Output != nil, "output")
	add(s.Save, "save")
	add(s.Call != "", "call")
	add(s.Agent != "", "agent")
	return a
}

func (m *Mode) checkPath(where, p string) error {
	if !pathRe.MatchString(p) {
		return fmt.Errorf("%s: %q is not a path (like state.history or name)", where, p)
	}
	return nil
}

// checkSteps validates steps and compiles their templates.
func (m *Mode) checkSteps(where string, steps []*Step) error {
	for i, s := range steps {
		w := fmt.Sprintf("%s step %d", where, i+1)
		if s == nil {
			return fmt.Errorf("%s: empty step", w)
		}
		acts := s.actions()
		if len(acts) != 1 {
			if len(acts) == 0 {
				return fmt.Errorf("%s: no action (if, set, ask, ...)", w)
			}
			return fmt.Errorf("%s: one action per step, got %s", w, strings.Join(acts, ", "))
		}
		if acts[0] != "if" && (s.Then != nil || s.Else != nil) {
			return fmt.Errorf("%s: then/else belong to an if", w)
		}
		w += " (" + acts[0] + ")"
		if err := m.checkStep(w, acts[0], s); err != nil {
			return err
		}
	}
	return nil
}

func (m *Mode) checkStep(w, act string, s *Step) error {
	c := func(texts ...string) error {
		for _, t := range texts {
			if err := m.compile(w, t); err != nil {
				return err
			}
		}
		return nil
	}
	p := func(paths ...string) error {
		for _, x := range paths {
			if err := m.checkPath(w, x); err != nil {
				return err
			}
		}
		return nil
	}
	switch act {
	case "if":
		if err := c(s.If); err != nil {
			return err
		}
		if err := m.checkSteps(w+" then", s.Then); err != nil {
			return err
		}
		return m.checkSteps(w+" else", s.Else)
	case "set":
		for _, kv := range s.Set {
			if err := p(kv.Key); err != nil {
				return err
			}
			if err := c(kv.Value); err != nil {
				return err
			}
		}
	case "append":
		if err := p(s.Append.To); err != nil {
			return err
		}
		return m.checkValue(w, s.Append.Value)
	case "pop":
		return p(s.Pop)
	case "clear":
		return p(s.Clear)
	case "truncate":
		if (s.Truncate.To == "") == (s.Truncate.KeepLast == "") {
			return fmt.Errorf("%s: give to or keep_last", w)
		}
		if err := p(s.Truncate.List); err != nil {
			return err
		}
		return c(s.Truncate.To, s.Truncate.KeepLast)
	case "copy", "merge":
		cs := s.Copy
		if cs == nil {
			cs = s.Merge
		}
		return p(cs.From, cs.To)
	case "fail":
		return c(s.Fail)
	case "info":
		return c(s.Info)
	case "warn":
		return c(s.Warn)
	case "print":
		return c(s.Print)
	case "output":
		return c(*s.Output)
	case "ask":
		a := s.Ask
		if a.System == "" && a.History == "" && len(a.Messages) == 0 {
			return fmt.Errorf("%s: nothing to send (system, history or messages)", w)
		}
		if a.History != "" {
			if err := p(a.History); err != nil {
				return err
			}
		}
		for _, msg := range a.Messages {
			if msg.Role != "system" && msg.Role != "user" && msg.Role != "assistant" {
				return fmt.Errorf("%s: message role must be system, user or assistant, got %q", w, msg.Role)
			}
			if err := c(msg.Content); err != nil {
				return err
			}
		}
		if a.Filter != nil {
			if a.Filter.Drop == "" || a.Filter.Hold <= 0 || a.Filter.Max <= 0 {
				return fmt.Errorf("%s: filter needs drop, hold and max", w)
			}
			if err := c(a.Filter.Drop); err != nil {
				return err
			}
		}
		return c(a.System, a.AppendToLast, a.Temperature, a.Effort)
	case "trim":
		if err := p(s.Trim.List); err != nil {
			return err
		}
		return c(s.Trim.Reserve, s.Trim.Notice)
	case "read":
		if err := p(s.Read.Into); err != nil {
			return err
		}
		return c(s.Read.File)
	case "write":
		return c(s.Write.File, s.Write.Content)
	case "edit_file":
		return c(s.EditFile)
	case "edit_messages":
		e := s.EditMessages
		if err := p(e.List); err != nil {
			return err
		}
		if e.System != "" {
			if err := p(e.System); err != nil {
				return err
			}
		}
		return c(e.DefaultSystem, e.Title, e.ShowSystem)
	case "edit_text":
		if err := p(s.EditText.Value); err != nil {
			return err
		}
		return c(s.EditText.Title)
	case "parse_fields":
		f := s.ParseFields
		if len(f.Fields) == 0 {
			return fmt.Errorf("%s: fields is empty", w)
		}
		if err := p(f.Into); err != nil {
			return err
		}
		return c(f.Text, f.Unknown, f.Empty)
	case "call":
		if _, ok := m.Routines[s.Call]; !ok {
			return fmt.Errorf("%s: no routine %q", w, s.Call)
		}
	case "agent":
		if !m.Agent {
			return fmt.Errorf("%s: agent steps need agent: true", w)
		}
		if !slices.Contains(AgentActions, s.Agent) {
			return fmt.Errorf("%s: agent action must be one of %s", w, strings.Join(AgentActions, ", "))
		}
	}
	return nil
}

// checkValue compiles the templates of an append value.
func (m *Mode) checkValue(w string, v any) error {
	switch x := v.(type) {
	case string:
		return m.compile(w, x)
	case map[string]any:
		for _, k := range sortedKeys(x) {
			if err := m.checkValue(w, x[k]); err != nil {
				return err
			}
		}
	case nil:
		return fmt.Errorf("%s: value is missing", w)
	default:
		return fmt.Errorf("%s: value must be text or a mapping of text", w)
	}
	return nil
}
