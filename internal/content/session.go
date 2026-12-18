package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reppu/internal/llm"
	"reppu/internal/modes"
	"reppu/internal/safety"
)

// Settings are the mode-related parts of the configuration.
type Settings struct {
	MaxOutput int
	Budget    int
	// Modes are the loaded modes (nil: the built-ins).
	Modes *modes.Set
}

// Session runs mode commands: the steps in the mode files. It holds what
// they share: the backend, the terminal, project memory and the session.
type Session struct {
	Root       string
	Client     Backend
	SendEffort bool
	Set        Settings
	Mem        *Memory
	Backups    *safety.Backups
	UI         UI
	// Log writes to the session transcript (may be nil).
	Log func(typ string, v any)
	// OnResult, if set, sees every finished request (for /session).
	OnResult func(*llm.Result)
	// Effort per mode name.
	Effort map[string]string
	// Docs is the AGENTS.md/REPPU.md excerpt that withMemory adds.
	Docs string
	// SessionID names the session: a mode's session state is kept next to
	// its transcript. "" keeps it in .reppu/.
	SessionID string
	// NeedClient connects to the backend when there is no client yet.
	NeedClient func() error
	// Agent runs an "agent:" step (the coding agent lives in Go).
	Agent func(ctx context.Context, action, arg string) error

	lastOut map[string]string // by mode name
	attach  string
	// lastReq and lastReply are the latest streamed request and its answer
	// (for the session title).
	lastReq   *llm.Request
	lastReply string
}

// NewSession returns a session.
func NewSession(root string, b Backend, set Settings, mem *Memory, backups *safety.Backups, ui UI) *Session {
	if set.Modes == nil {
		set.Modes = modes.Defaults()
	}
	s := &Session{Root: root, Client: b, Set: set, Mem: mem, Backups: backups, UI: ui,
		Effort: map[string]string{}, lastOut: map[string]string{}}
	for name, m := range set.Modes.Modes {
		if m.Effort != "" {
			s.Effort[name] = m.Effort
		}
	}
	return s
}

func (s *Session) log(typ string, v any) {
	if s.Log != nil {
		s.Log(typ, v)
	}
}

func (s *Session) counted(res *llm.Result) {
	if s.OnResult != nil && res != nil {
		s.OnResult(res)
	}
}

// LastOutput returns the latest output of a mode (for the session title
// and the code agent's echo check).
func (s *Session) LastOutput(mode string) string { return s.lastOut[mode] }

// SetLastOutput records the latest output of a mode.
func (s *Session) SetLastOutput(mode, text string) { s.lastOut[mode] = text }

// Attach sets text to attach to the next command only.
func (s *Session) Attach(text string) { s.attach = text }

// TakeAttachment returns and clears the pending attachment.
func (s *Session) TakeAttachment() string {
	a := s.attach
	s.attach = ""
	return a
}

// Clear forgets what belongs to the session in memory (latest outputs, a
// pending attachment, the last request); the caller switches sessions.
func (s *Session) Clear() {
	s.lastOut = map[string]string{}
	s.attach = ""
	s.lastReq, s.lastReply = nil, ""
}

// LastRequest returns the latest streamed request followed by its answer,
// so a follow-up request shares its prompt prefix (and the server's prompt
// cache).
func (s *Session) LastRequest() (llm.Request, bool) {
	if s.lastReq == nil {
		return llm.Request{}, false
	}
	req := *s.lastReq
	req.Messages = append(append([]llm.Message(nil), req.Messages...), llm.Message{Role: "assistant", Content: s.lastReply})
	return req, true
}

// Remember adds a fact.
func (s *Session) Remember(fact string) error {
	fact = strings.TrimSpace(fact)
	if fact == "" {
		return errors.New("usage: /remember TEXT")
	}
	s.Mem.Facts = append(s.Mem.Facts, fact)
	if err := s.Mem.Save(); err != nil {
		return err
	}
	s.UI.Info("remembered: " + fact)
	return nil
}

// withMemory adds the project notes and memory to a system prompt, unless
// the mode says memory: false.
func (s *Session) withMemory(m *modes.Mode, role string) string {
	if !m.UsesMemory() {
		return role
	}
	var sb strings.Builder
	sb.WriteString(role)
	if s.Docs != "" {
		sb.WriteString("\n\n## Project notes\n" + s.Docs)
	}
	if mem := s.Mem.Render(); mem != "" {
		sb.WriteString("\n\n## Project memory\n" + mem)
	}
	return sb.String()
}

func (s *Session) temp(m *modes.Mode) float64 {
	if m.Temperature != nil {
		return *m.Temperature
	}
	return 0.7
}

func (s *Session) effortFor(m *modes.Mode) string {
	if e := s.Effort[m.Name]; e != "" {
		return e
	}
	return "low"
}

// stream runs a streaming text request and prints it.
func (s *Session) stream(ctx context.Context, m *modes.Mode, req llm.Request, f *paragraphFilter) (*llm.Result, error) {
	thinking := 0
	started := false
	s.UI.Busy("thinking…", func() int { return thinking })
	res, err := s.Client.Stream(ctx, req, func(ev llm.Event) error {
		if ev.Reasoning != "" {
			thinking++
		}
		if ev.Content != "" {
			text := ev.Content
			if f != nil {
				text = f.Write(text)
			}
			if text != "" {
				started = true
				s.UI.Stream(text)
			}
		}
		return nil
	})
	if f != nil {
		if rest := f.Flush(); rest != "" {
			started = true
			s.UI.Stream(rest)
		}
	}
	if started {
		s.UI.Stream("\n")
	}
	s.UI.Done(res, "")
	s.counted(res)
	if err == nil && res != nil {
		r := req
		s.lastReq, s.lastReply = &r, res.Content
	}
	s.log("content_request", map[string]any{"mode": m.Name, "messages": req.Messages})
	if res != nil {
		s.log("content_response", map[string]any{"mode": m.Name, "content": res.Content, "reasoning": res.Reasoning, "finish": res.FinishReason, "usage": res.Usage})
	}
	return res, err
}

// contentFile resolves a file a mode reads or writes through the path
// policy at use time: it must stay inside the project (symlinks included)
// and must not be a protected path (.git, backups, secret files), because
// model text is written there.
func (s *Session) contentFile(p string) (abs, rel string, err error) {
	if strings.TrimSpace(p) == "" {
		return "", "", errors.New("no file name")
	}
	pp, err := safety.NewPathPolicy(s.Root)
	if err != nil {
		return "", "", err
	}
	abs, rel, err = pp.Resolve(p)
	if err != nil {
		return "", "", fmt.Errorf("content file %q: %w", p, err)
	}
	if why := safety.ProtectedWrite(rel); why != "" {
		return "", "", fmt.Errorf("content file %q is a protected path (%s)", p, why)
	}
	// Reppu's own files (state, memory, approval rules) are changed only by
	// reppu itself, never by a mode's steps.
	if r := filepath.ToSlash(rel); r == ".reppu" || strings.HasPrefix(r, ".reppu/") {
		return "", "", fmt.Errorf("content file %q is in .reppu/, which belongs to reppu", p)
	}
	return abs, rel, nil
}

// rel returns a file's project-relative path for messages.
func (s *Session) rel(p string) string {
	if _, rel, err := s.contentFile(p); err == nil {
		return rel
	}
	return p
}

// statePath is where a mode's state is kept: next to the session's
// transcript for session state, in .reppu/ for project state.
func (s *Session) statePath(m *modes.Mode) string { return s.stateFilePath(m, m.StateFile()) }

func (s *Session) stateFilePath(m *modes.Mode, name string) string {
	if m.SessionState() && s.SessionID != "" {
		return filepath.Join(s.Root, ".reppu", "sessions", s.SessionID+"-"+name)
	}
	return filepath.Join(s.Root, ".reppu", name)
}

// loadState reads a mode's state; missing keys come from state.init.
func (s *Session) loadState(m *modes.Mode) map[string]any {
	st := map[string]any{}
	if m.State == nil {
		return st
	}
	data, err := os.ReadFile(s.statePath(m))
	if errors.Is(err, os.ErrNotExist) && m.State.PreviousFile != "" {
		data, err = os.ReadFile(s.stateFilePath(m, m.State.PreviousFile))
	}
	if err == nil {
		_ = json.Unmarshal(data, &st)
		if st == nil {
			st = map[string]any{}
		}
	}
	for k, v := range m.State.Init {
		if _, ok := st[k]; !ok {
			st[k] = deepCopy(v)
		}
	}
	return st
}

// saveState writes a mode's state.
func (s *Session) saveState(m *modes.Mode, st map[string]any) error {
	if m.State == nil {
		return errors.New("this mode has no state: (add one to save)")
	}
	data, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return err
	}
	return safety.WritePrivate(s.Root, s.statePath(m), data)
}

// History returns a mode's saved message list (state.history), for tests
// and the session list.
func (s *Session) History(m *modes.Mode) []llm.Message {
	return toMessages(s.loadState(m)["history"])
}

// ChatRecord is what transcripts of older versions kept of a chat mode.
type ChatRecord struct {
	Mode     string        `json:"mode"`
	System   *string       `json:"system,omitempty"`
	Messages []llm.Message `json:"messages"`
}

// ImportChat turns a chat record of an older transcript into the mode's
// session state, unless the session already has state for that mode.
func (s *Session) ImportChat(r ChatRecord) bool {
	m := s.Set.Modes.Get(r.Mode)
	if m == nil || !m.SessionState() {
		return false
	}
	if _, err := os.Stat(s.statePath(m)); err == nil {
		return false
	}
	st := s.loadState(m)
	st["history"] = fromMessages(r.Messages)
	if r.System != nil {
		st["system"] = *r.System
	}
	return s.saveState(m, st) == nil
}

// trimHistory drops the oldest exchanges so the history and fixed bytes
// fit 85% of the budget (estimated at 3.6 bytes per token). The newest
// message is always kept and the result never starts with an assistant
// message.
func trimHistory(h []llm.Message, budget, fixed int) ([]llm.Message, int) {
	limit := int(float64(budget)*0.85*3.6) - fixed
	size := func() int {
		n := 0
		for _, m := range h {
			n += len(m.Content) + 16 + llm.CountImages(m.Content)*llm.ImageTokens*18/5
		}
		return n
	}
	dropped := 0
	for size() > limit && len(h) > 1 {
		h = h[1:]
		for len(h) > 1 && h[0].Role != "user" {
			h = h[1:]
		}
		dropped++
	}
	for len(h) > 0 && h[0].Role != "user" {
		h = h[1:]
	}
	return h, dropped
}

// toMessages reads a state list of {role, content} maps.
func toMessages(v any) []llm.Message {
	var out []llm.Message
	list, _ := v.([]any)
	for _, x := range list {
		mm, ok := x.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		content, _ := mm["content"].(string)
		out = append(out, llm.Message{Role: role, Content: content})
	}
	return out
}

// fromMessages turns messages into a state list.
func fromMessages(ms []llm.Message) []any {
	out := make([]any, 0, len(ms))
	for _, m := range ms {
		out = append(out, map[string]any{"role": m.Role, "content": m.Content})
	}
	return out
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}
