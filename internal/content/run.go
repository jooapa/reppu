package content

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/template"

	"reppu/internal/llm"
	"reppu/internal/modes"
	"reppu/internal/safety"
)

// errReturn ends a command early (the "return" step).
var errReturn = errors.New("return")

// maxDepth limits routine calls, so a routine that calls itself stops.
const maxDepth = 32

// runner runs one command of a mode.
type runner struct {
	s       *Session
	m       *modes.Mode
	ctx     context.Context
	data    map[string]any
	pending error // a model error after partial text, returned at the end
}

// Run runs a command of mode m: cmd's steps with args. input is true for
// plain (non-slash) input, whose text is never read for a count.
func (s *Session) Run(ctx context.Context, m *modes.Mode, cmd *modes.Command, args string, input bool) error {
	n, rest := cmd.Count, args
	if !input {
		n, rest = ParseCount(args, cmd.Count)
	}
	var opts []any
	for _, o := range cmd.Options {
		opts = append(opts, o.Name)
	}
	r := &runner{s: s, m: m, ctx: ctx}
	r.data = map[string]any{
		"args":       args,
		"n":          n,
		"rest":       rest,
		"options":    opts,
		"attachment": s.TakeAttachment(),
		"state":      s.loadState(m),
		"settings":   m.Settings,
		"mode":       map[string]any{"name": m.Name, "description": m.Description},
		"config":     map[string]any{"max_output": s.Set.MaxOutput, "budget": s.Set.Budget},
		"reply":      map[string]any{"text": "", "raw": "", "finish": "", "cancelled": false, "dropped": 0},
		"dropped":    0,
		"edited":     false,
	}
	m.Bind(r.funcs())
	err := r.steps(cmd.Steps, 0)
	if errors.Is(err, errReturn) {
		err = nil
	}
	if err == nil {
		err = r.pending
	}
	return err
}

// ParseCount reads a leading number ("3 more text"); def when there is none.
func ParseCount(arg string, def int) (int, string) {
	f := strings.Fields(arg)
	if len(f) > 0 {
		if n, err := strconv.Atoi(f[0]); err == nil && strconv.Itoa(n) == f[0] {
			return n, strings.TrimSpace(strings.TrimPrefix(arg, f[0]))
		}
	}
	return def, arg
}

// funcs are the template functions that need this run.
func (r *runner) funcs() template.FuncMap {
	return template.FuncMap{
		"withMemory": func(role string) string { return r.s.withMemory(r.m, role) },
		"tmpl": func(name string, data ...any) string {
			if len(data) > 0 {
				return r.m.Render(name, data[0])
			}
			return r.m.Render(name, r.data)
		},
		"hasTemplate": r.m.HasTemplate,
		"rel":         r.s.rel,
		"hasCJK":      HasCJK,
		"mostlyLatin": MostlyLatin,
		"overlap":     func(a, b string) float64 { return Overlap(a, Shingles(b)) },
		"letterWords": func(s string) int { return len(Words(s)) },
	}
}

// text renders a template of the mode with the run's data.
func (r *runner) text(t string) (string, error) { return r.m.Exec(t, r.data) }

// truthy reports whether a rendered condition holds.
func truthy(s string) bool {
	switch strings.TrimSpace(s) {
	case "", "false", "0", "<nil>":
		return false
	}
	return true
}

func (r *runner) steps(steps []*modes.Step, depth int) error {
	for _, st := range steps {
		if err := r.step(st, depth); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) step(st *modes.Step, depth int) error {
	s := r.s
	switch {
	case st.If != "":
		c, err := r.text(st.If)
		if err != nil {
			return err
		}
		if truthy(c) {
			return r.steps(st.Then, depth)
		}
		return r.steps(st.Else, depth)
	case len(st.Set) > 0:
		for _, kv := range st.Set {
			v, err := r.text(kv.Value)
			if err != nil {
				return err
			}
			r.put(kv.Key, v)
		}
	case st.Append != nil:
		v, err := r.value(st.Append.Value)
		if err != nil {
			return err
		}
		list, _ := r.get(st.Append.To).([]any)
		r.put(st.Append.To, append(append([]any(nil), list...), v))
	case st.Pop != "":
		if list, _ := r.get(st.Pop).([]any); len(list) > 0 {
			r.put(st.Pop, append([]any(nil), list[:len(list)-1]...))
		}
	case st.Truncate != nil:
		list, _ := r.get(st.Truncate.List).([]any)
		if st.Truncate.To != "" {
			t, err := r.text(st.Truncate.To)
			if err != nil {
				return err
			}
			n := max(0, min(modes.Int(t), len(list)))
			list = list[:n]
		} else {
			t, err := r.text(st.Truncate.KeepLast)
			if err != nil {
				return err
			}
			if n := modes.Int(t); n >= 0 && n < len(list) {
				list = list[len(list)-n:]
			}
		}
		r.put(st.Truncate.List, append([]any(nil), list...))
	case st.Copy != nil:
		r.put(st.Copy.To, deepCopy(r.get(st.Copy.From)))
	case st.Merge != nil:
		from, _ := r.get(st.Merge.From).(map[string]any)
		into, _ := r.get(st.Merge.To).(map[string]any)
		if into == nil {
			into = map[string]any{}
		}
		for k, v := range from {
			into[k] = deepCopy(v)
		}
		r.put(st.Merge.To, into)
	case st.Clear != "":
		r.del(st.Clear)
	case st.Fail != "":
		msg, err := r.text(st.Fail)
		if err != nil {
			return err
		}
		return errors.New(msg)
	case st.Return:
		return errReturn
	case st.Info != "":
		t, err := r.text(st.Info)
		if err != nil {
			return err
		}
		s.UI.Info(t)
	case st.Warn != "":
		t, err := r.text(st.Warn)
		if err != nil {
			return err
		}
		s.UI.Warn(t)
	case st.Print != "":
		t, err := r.text(st.Print)
		if err != nil {
			return err
		}
		s.UI.Stream(t)
	case st.Ask != nil:
		return r.ask(st.Ask)
	case st.Trim != nil:
		res, err := r.text(st.Trim.Reserve)
		if err != nil {
			return err
		}
		h, dropped := trimHistory(toMessages(r.get(st.Trim.List)), s.Set.Budget, modes.Int(res))
		r.put(st.Trim.List, fromMessages(h))
		r.data["dropped"] = dropped
		if dropped > 0 {
			t, err := r.text(st.Trim.Notice)
			if err != nil {
				return err
			}
			if t != "" {
				s.UI.Info(t)
			}
		}
	case st.Read != nil:
		f, err := r.text(st.Read.File)
		if err != nil {
			return err
		}
		abs, rel, err := s.contentFile(f)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(abs)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		r.put(st.Read.Into, string(data))
	case st.Write != nil:
		f, err := r.text(st.Write.File)
		if err != nil {
			return err
		}
		content, err := r.text(st.Write.Content)
		if err != nil {
			return err
		}
		abs, rel, err := s.contentFile(f)
		if err != nil {
			return err
		}
		if s.Backups != nil {
			if err := s.Backups.Save(rel); err != nil {
				return err
			}
		}
		return safety.AtomicWrite(abs, []byte(content), 0o644)
	case st.EditFile != "":
		f, err := r.text(st.EditFile)
		if err != nil {
			return err
		}
		abs, rel, err := s.contentFile(f)
		if err != nil {
			return err
		}
		if s.Backups != nil {
			_ = s.Backups.Save(rel)
		}
		return s.UI.EditFile(abs)
	case st.EditMessages != nil:
		return r.editMessages(st.EditMessages)
	case st.EditText != nil:
		return r.editText(st.EditText)
	case st.ParseFields != nil:
		return r.parseFields(st.ParseFields)
	case st.Output != nil:
		t, err := r.text(*st.Output)
		if err != nil {
			return err
		}
		s.lastOut[r.m.Name] = t
	case st.Save:
		st, _ := r.data["state"].(map[string]any)
		return s.saveState(r.m, st)
	case st.Call != "":
		if depth >= maxDepth {
			return fmt.Errorf("routine %s: calls nest too deep", st.Call)
		}
		return r.steps(r.m.Routines[st.Call], depth+1)
	case st.Agent != "":
		if s.Agent == nil {
			return errors.New("there is no agent here")
		}
		args, _ := r.data["args"].(string)
		return s.Agent(r.ctx, st.Agent, args)
	}
	return nil
}

// value renders an append value: text, or a mapping of texts.
func (r *runner) value(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return r.text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			ev, err := r.value(e)
			if err != nil {
				return nil, err
			}
			out[k] = ev
		}
		return out, nil
	}
	return v, nil
}

// get reads a path like state.history or name ("" parts are missing).
func (r *runner) get(path string) any {
	var cur any = r.data
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

// put writes a path, creating the maps on the way.
func (r *runner) put(path string, v any) {
	keys := strings.Split(path, ".")
	cur := r.data
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[k] = next
		}
		cur = next
	}
	cur[keys[len(keys)-1]] = v
}

// del removes a path.
func (r *runner) del(path string) {
	keys := strings.Split(path, ".")
	cur := r.data
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return
		}
		cur = next
	}
	delete(cur, keys[len(keys)-1])
}

// ask sends a request and puts the reply in .reply.
func (r *runner) ask(a *modes.AskSpec) error {
	s := r.s
	if s.NeedClient != nil {
		if err := s.NeedClient(); err != nil {
			return err
		}
	}
	if s.Client == nil {
		return errors.New("not connected to a backend")
	}
	var msgs []llm.Message
	sys, err := r.text(a.System)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sys) != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: sys})
	}
	if a.History != "" {
		msgs = append(msgs, toMessages(r.get(a.History))...)
	}
	for _, ms := range a.Messages {
		c, err := r.text(ms.Content)
		if err != nil {
			return err
		}
		msgs = append(msgs, llm.Message{Role: ms.Role, Content: c})
	}
	if extra, err := r.text(a.AppendToLast); err != nil {
		return err
	} else if extra != "" && len(msgs) > 0 {
		msgs[len(msgs)-1].Content += extra
	}
	if len(msgs) == 0 {
		return errors.New("nothing to send")
	}
	req := llm.Request{Messages: msgs, MaxTokens: s.Set.MaxOutput, Temperature: llm.Float(s.temp(r.m))}
	if a.Temperature != "" {
		t, err := r.text(a.Temperature)
		if err != nil {
			return err
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			req.Temperature = llm.Float(f)
		}
	}
	if s.SendEffort {
		req.ReasoningEffort = s.effortFor(r.m)
		if a.Effort != "" {
			e, err := r.text(a.Effort)
			if err != nil {
				return err
			}
			req.ReasoningEffort = strings.TrimSpace(e)
		}
	}
	var f *paragraphFilter
	if a.Filter != nil {
		f = &paragraphFilter{hold: a.Filter.Hold, max: a.Filter.Max, drop: func(p string) bool {
			saved := r.data["p"]
			r.data["p"] = p
			out, err := r.text(a.Filter.Drop)
			r.data["p"] = saved
			return err == nil && truthy(out)
		}}
	}
	res, err := s.stream(r.ctx, r.m, req, f)
	raw := ""
	finish := ""
	if res != nil {
		raw, finish = res.Content, res.FinishReason
	}
	if err != nil && strings.TrimSpace(raw) == "" {
		return err
	}
	text := strings.TrimSpace(raw)
	dropped := 0
	if f != nil && f.dropped > 0 {
		dropped = f.dropped
		text = strings.TrimSpace(f.kept.String())
	}
	r.data["reply"] = map[string]any{"text": text, "raw": raw, "finish": finish, "cancelled": err != nil, "dropped": dropped}
	if err != nil {
		r.pending = err
	}
	return nil
}

// editMessages opens a message list (and maybe a system prompt) in the
// editor and keeps what is saved.
func (r *runner) editMessages(e *modes.EditMessagesSpec) error {
	s := r.s
	title, err := r.text(e.Title)
	if err != nil {
		return err
	}
	if title == "" {
		title = r.m.Name
	}
	var sys *string
	def := ""
	if e.System != "" {
		if def, err = r.text(e.DefaultSystem); err != nil {
			return err
		}
		cur := def
		if v, ok := r.get(e.System).(string); ok && r.has(e.System) {
			cur = v
		}
		sys = &cur
	}
	r.data["edited"] = false
	text := FormatContext(title, sys, toMessages(r.get(e.List)))
	if sys == nil && e.ShowSystem != "" {
		shown, err := r.text(e.ShowSystem)
		if err != nil {
			return err
		}
		head, rest, _ := strings.Cut(text, "\n")
		text = head + "\n" + systemNote(shown) + rest
	}
	parsed, err := s.editContext(text, sys != nil)
	if err != nil || parsed == nil {
		return err
	}
	r.put(e.List, fromMessages(parsed.Messages))
	if sys != nil {
		newSys := ""
		if parsed.System != nil {
			newSys = *parsed.System
		}
		if newSys == def {
			r.del(e.System) // unchanged: keep following the mode file
		} else {
			r.put(e.System, newSys)
		}
	}
	r.data["edited"] = true
	return nil
}

// editText opens one text value in the editor.
func (r *runner) editText(e *modes.EditTextSpec) error {
	title, err := r.text(e.Title)
	if err != nil {
		return err
	}
	cur, _ := r.get(e.Value).(string)
	r.data["edited"] = false
	v, changed, err := r.s.editValue(title, cur)
	if err != nil || !changed {
		return err
	}
	r.put(e.Value, v)
	r.data["edited"] = true
	return nil
}

// has reports whether a path exists.
func (r *runner) has(path string) bool {
	keys := strings.Split(path, ".")
	cur := r.data
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return false
		}
		cur = next
	}
	_, ok := cur[keys[len(keys)-1]]
	return ok
}

// parseFields reads "key: value | key: value" into a map.
func (r *runner) parseFields(p *modes.ParseFieldsSpec) error {
	text, err := r.text(p.Text)
	if err != nil {
		return err
	}
	key := func(w string) string {
		w = strings.ToLower(strings.TrimSpace(w))
		for k, aliases := range p.Fields {
			if w == k {
				return k
			}
			for _, a := range aliases {
				if w == a {
					return k
				}
			}
		}
		return ""
	}
	out := map[string]any{}
	for _, part := range strings.FieldsFunc(text, func(c rune) bool { return c == '|' || c == '\n' }) {
		part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "-"))
		if part == "" {
			continue
		}
		var k, v string
		if i := strings.IndexAny(part, ":="); i > 0 && key(part[:i]) != "" {
			k, v = key(part[:i]), part[i+1:]
		} else if f := strings.Fields(part); len(f) > 0 && key(f[0]) != "" {
			k, v = key(f[0]), strings.TrimSpace(part[len(f[0]):])
		} else {
			r.data["bad"] = part
			msg, err := r.text(p.Unknown)
			if err != nil {
				return err
			}
			if msg == "" {
				msg = fmt.Sprintf("cannot tell which field %q is for", part)
			}
			return errors.New(msg)
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		msg, err := r.text(p.Empty)
		if err != nil {
			return err
		}
		if msg == "" {
			msg = "nothing given"
		}
		return errors.New(msg)
	}
	r.put(p.Into, out)
	return nil
}

// paragraphFilter holds back the start of a streamed reply and drops
// leading paragraphs that drop() says are not wanted (at most max), so
// they are neither shown nor kept.
type paragraphFilter struct {
	hold, max int
	drop      func(string) bool
	pending   strings.Builder // held, not yet shown
	decided   bool            // wanted text has started: pass through
	dropped   int
	kept      strings.Builder // everything shown
}

// Write returns the text to show now.
func (f *paragraphFilter) Write(s string) string {
	if f.decided {
		f.kept.WriteString(s)
		return s
	}
	f.pending.WriteString(s)
	out := ""
	for !f.decided {
		p := f.pending.String()
		para, rest, complete := strings.Cut(strings.TrimLeft(p, " \n"), "\n\n")
		if !complete && len(p) < f.hold {
			return out // wait for the paragraph to end
		}
		if f.dropped < f.max && f.drop(para) {
			f.dropped++
			f.pending.Reset()
			if complete {
				f.pending.WriteString(rest)
			}
			continue
		}
		f.decided = true
		f.pending.Reset()
		out += p
		f.kept.WriteString(p)
	}
	return out
}

// Flush returns whatever is still held when the reply ends.
func (f *paragraphFilter) Flush() string {
	if f.decided {
		return ""
	}
	p := f.pending.String()
	f.pending.Reset()
	if f.dropped < f.max && f.drop(strings.TrimSpace(p)) {
		f.dropped++
		return ""
	}
	f.decided = true
	f.kept.WriteString(p)
	return p
}
