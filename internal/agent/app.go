package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"reppu/internal/config"
	"reppu/internal/content"
	"reppu/internal/ctx"
	"reppu/internal/discover"
	"reppu/internal/llm"
	"reppu/internal/modes"
	"reppu/internal/safety"
	"reppu/internal/store"
	"reppu/internal/term"
	"reppu/internal/tools"
)

// ErrUnknownMode is returned by NewApp for a --mode that does not exist.
var ErrUnknownMode = errors.New("unknown mode")

// Options configure an App.
type Options struct {
	Root           string
	Cfg            *config.Config
	Paths          config.Paths
	Backend        string // override
	Effort         string // override ("" = config)
	Mode           string
	Resume         bool
	NonInteractive bool
	Stdin          *os.File
	Stdout         *os.File
	Stderr         *os.File
	// SandboxSelf is the reppu binary used for "__sandbox" (default os.Executable).
	SandboxSelf string
	// Answers, if set, is read for approval answers when stdin is not a
	// terminal (tests). Without it reppu opens /dev/tty, and denies every
	// prompt when there is none.
	Answers *os.File
}

// App is one reppu session: code agent, content modes and the REPL.
type App struct {
	Cfg     *config.Config
	Paths   config.Paths
	Root    string
	Mode    string
	UI      *TermUI
	In      *term.Reader
	Hist    *store.History
	Rules   *store.ProjectRules
	Sess    *store.Session
	Agent   *Agent
	Content *content.Session
	Mem     *content.Memory
	Backups *safety.Backups
	Env     *tools.Env
	Docs    string
	Modes   *modes.Set

	BackendName    string
	backendFlag    bool              // --backend was given: no search at the start
	resumed        bool              // started with --resume
	Screen         *term.Screen      // the full-screen view (interactive terminal)
	servers        []discover.Server // the last /backend list
	modeFromFlag   bool              // --mode was given; --resume keeps it
	Backend        config.Backend
	Client         *llm.Client
	caps           llm.Caps
	NonInteractive bool
	sandboxNote    string
	tty            *os.File // /dev/tty opened for answers (piped stdin)

	started map[string]*startedServer // servers Reppu started (on_exit)
	used    map[string]bool           // backends connected this run (on_exit: sleep)
	exited  bool                      // serverOnExit ran

	ctxWarned bool            // warned that the context is nearly full
	keep      map[string]bool // servers to keep running after exit (asked on exit)
	self      string          // the reppu binary (sandbox, server keeper)

	// /resume menu cache (completion asks once per line)
	effortFlag  string // --effort for this run
	title       string // session title ("" = none yet)
	titleTried  bool   // asked the model once this session
	sessCache   []sessionSummary
	sessCacheAt time.Time
	sessCacheN  int

	mu            sync.Mutex
	cancelTurn    context.CancelFunc
	lastInterrupt time.Time
}

type histAdapter struct{ h *store.History }

func (a histAdapter) All() []string      { return append([]string(nil), a.h.Lines...) }
func (a histAdapter) Add(s string) error { return a.h.Add(s) }

// NewApp wires everything together. It does not contact the backend.
func NewApp(o Options) (*App, error) {
	pp, err := safety.NewPathPolicy(o.Root)
	if err != nil {
		return nil, err
	}
	root := pp.Root
	cfg := o.Cfg
	app := &App{Cfg: cfg, Paths: o.Paths, Root: root, Mode: cfg.DefaultMode, NonInteractive: o.NonInteractive}
	var modeWarns []string
	app.Modes, modeWarns = loadModes(cfg, o.Paths)
	if o.Mode != "" {
		if app.Modes.Get(o.Mode) == nil {
			return nil, fmt.Errorf("%w %q (modes: %s)", ErrUnknownMode, o.Mode, strings.Join(app.Modes.Names(), ", "))
		}
		app.Mode = o.Mode
		app.modeFromFlag = true
	}
	if app.Modes.Get(app.Mode) == nil {
		modeWarns = append(modeWarns, fmt.Sprintf("default_mode %q is not a mode; starting in vanilla", app.Mode))
		app.Mode = "vanilla"
	}
	if err := safety.PrivateDir(root, filepath.Join(root, ".reppu")); err != nil {
		return nil, fmt.Errorf("create .reppu: %w", err)
	}
	_ = safety.ExcludeFromGit(root)
	// Session.
	var id string
	if o.Resume {
		// The newest session in which something was done.
		if list := app.listSessions(1); len(list) > 0 {
			id = list[0].ID
		}
	}
	resumeID := id
	if id == "" {
		id = store.UniqueSessionID(root, time.Now())
	}
	app.Sess, err = store.OpenSession(root, id)
	if err != nil {
		return nil, err
	}
	// Terminal.
	stdin, stdout, stderr := o.Stdin, o.Stdout, o.Stderr
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	app.Hist = store.LoadHistory(filepath.Join(o.Paths.StateDir, "history"), 1000)
	app.In = term.NewReader(stdin, stdout, histAdapter{app.Hist})
	app.In.Complete = app.Complete
	app.In.Paste = app.pasteClipboard
	out := term.NewOut(stdout)
	aux := out
	if o.NonInteractive {
		aux = term.NewOut(stderr)
	}
	if !o.NonInteractive && app.In.TTY && term.IsTerminal(int(stdout.Fd())) {
		scr := term.NewScreen(stdin, stdout)
		scr.Hist, scr.Complete, scr.Paste, scr.OnInterrupt = histAdapter{app.Hist}, app.Complete, app.pasteClipboard, app.Interrupt
		app.Screen, app.In.Screen = scr, scr
		_, noColor := os.LookupEnv("NO_COLOR")
		out = &term.Out{W: scr, TTY: true, Color: !noColor, Live: scr}
		aux = out
	}
	app.UI = &TermUI{Out: out, Aux: aux, In: app.In, Screen: app.Screen, NonInteractive: o.NonInteractive, Think: cfg.ThinkDisplay == "show", Editor: cfg.Editor}
	if app.Screen != nil {
		app.banner()
	}
	for _, w := range modeWarns {
		app.UI.Warn(w)
	}
	if !o.NonInteractive {
		app.UI.Ask = app.answerReader(o.Answers, stdout)
	}
	// Memory, rules, backups.
	app.Mem, err = content.LoadMemory(root)
	if err != nil {
		app.UI.Warn(err.Error())
	}
	app.Rules = store.LoadProjectRules(o.Paths.ConfigDir, root)
	app.Backups = safety.NewBackups(root, id, cfg.Backups)
	app.Docs = ctx.ProjectDocs(root)
	// Tools.
	self := o.SandboxSelf
	if self == "" {
		self, _ = os.Executable()
	}
	app.self = self
	app.Env = &tools.Env{
		Paths: pp, Backups: app.Backups, Files: tools.NewFileTable(), Approver: app.UI,
		Policy:         app.policy(),
		SandboxSelf:    self,
		AllowNet:       cfg.Approval.NetworkInCommands,
		NonInteractive: o.NonInteractive,
	}
	app.Env.OnStart = func(cmd string) {
		tail := term.NewTailBuffer(5)
		app.Env.OnOutput = func(p []byte) { tail.Write(p) }
		app.UI.Running(cmd, tail)
	}
	app.Env.OnWarn = func(msg string) { app.UI.Warn(msg) }
	app.Env.AddAllow = func(p string) {
		app.Rules.AddAllow(p)
		if err := app.Rules.Save(); err != nil {
			app.UI.Warn("could not save allowlist: " + err.Error())
		}
		app.Env.Policy = app.policy()
		app.UI.Info(fmt.Sprintf("allowed %q for this project", p))
	}
	if cfg.Approval.Sandbox == "landlock" {
		if abi := safety.LandlockABI(); abi > 0 {
			app.Env.Sandbox = true
			if abi < 4 && !cfg.Approval.NetworkInCommands {
				app.sandboxNote = fmt.Sprintf("Landlock ABI %d cannot block network access; commands can reach the network", abi)
			}
		} else {
			app.sandboxNote = "Landlock is not available; commands run without a sandbox (approval only)"
		}
	}
	// Engine and agent.
	eng := ctx.New("", cfg.BudgetTokens) // set from the code mode below
	eng.Tools = tools.Definitions()
	eng.TextTools = tools.TextModeInstructions
	eng.WrittenAfter = app.Env.Files.WrittenAfter
	eng.Memory = app.memoryText()
	pm := ctx.BuildMap(root)
	eng.Map = pm.Text
	app.Agent = &Agent{
		Eng: eng, Env: app.Env, UI: app.UI, Sess: app.Sess,
		MaxSteps: cfg.MaxSteps, MaxOutput: cfg.MaxOutputTokens, Temperature: 0.3,
		NonInteractive: o.NonInteractive, Map: pm, Root: root,
	}
	app.Content = content.NewSession(root, nil, content.Settings{
		MaxOutput: cfg.MaxOutputTokens, Budget: cfg.BudgetTokens, Modes: app.Modes,
	}, app.Mem, app.Backups, app.UI)
	app.Content.Docs = app.Docs
	app.Content.Log = func(typ string, v any) { _ = app.Sess.Log(typ, v) }
	app.Content.SessionID = id
	app.Content.OnResult = app.Agent.Count
	app.Content.Agent = app.agentStep
	app.effortFlag = o.Effort
	app.resetEfforts()
	app.applyMode()
	if resumeID != "" {
		app.resume(resumeID)
	}
	name := cfg.DefaultBackend
	if o.Backend != "" {
		name = o.Backend
	}
	if _, ok := cfg.Backends[name]; !ok {
		return nil, fmt.Errorf("unknown backend %q", name)
	}
	app.BackendName = name
	app.Backend = cfg.Backends[name]
	app.backendFlag = o.Backend != ""
	app.resumed = resumeID != ""
	app.Sess.Log("start", map[string]any{"root": root, "backend": name, "mode": app.Mode, "resumed": resumeID != ""})
	return app, nil
}

// ttyPath is the controlling terminal opened for answers (tests change it).
var ttyPath = "/dev/tty"

// answerReader returns the reader for approval answers. Piped stdin carries
// tasks, not answers: then answers come from /dev/tty, or from nowhere.
func (app *App) answerReader(answers, stdout *os.File) *term.Reader {
	if app.In.TTY {
		return app.In
	}
	if answers != nil {
		return term.NewReader(answers, stdout, nil)
	}
	tty, err := os.OpenFile(ttyPath, os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	if !term.IsTerminal(int(tty.Fd())) {
		tty.Close()
		return nil
	}
	app.tty = tty
	return term.NewReader(tty, tty, nil)
}

func (app *App) policy() *safety.Policy {
	allow := append(append([]string(nil), app.Cfg.Approval.Allow...), app.Rules.Allow...)
	return &safety.Policy{Root: app.Root, Allow: allow, AlwaysAsk: app.Cfg.Approval.AlwaysAsk, Deny: app.Rules.Deny}
}

func (app *App) memoryText() string {
	parts := []string{}
	if app.Docs != "" {
		parts = append(parts, app.Docs)
	}
	if app.Mem != nil {
		if m := app.Mem.Render(); m != "" {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (app *App) refreshMemory() {
	app.Agent.Eng.Memory = app.memoryText()
}

// resume restores a session from its transcript: the code-mode context, the
// chat history and the last mode used.
func (app *App) resume(id string) {
	recs, err := store.ReadSession(app.Root, id)
	if err != nil {
		app.UI.Warn("could not read session " + id + ": " + err.Error())
		return
	}
	var (
		codeDone, modeDone, titleDone bool
		effortSeen                    = map[string]bool{} // newest per mode
		parts                         []string
		chatSeen                      = map[string]bool{} // newest record per chat mode
	)
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		switch {
		case r.Type == "context" && !codeDone:
			var snap ctx.Snapshot
			if json.Unmarshal(r.Data, &snap) == nil {
				app.Agent.Eng.Restore(snap)
				app.Agent.Eng.Repair()
				codeDone = true
				parts = append(parts, fmt.Sprintf("code context %d messages", len(snap.Items)))
			}
		case r.Type == "effort":
			var er struct{ Mode, Effort string }
			if json.Unmarshal(r.Data, &er) != nil || effortSeen[er.Mode] || app.Modes.Get(er.Mode) == nil {
				continue
			}
			effortSeen[er.Mode] = true
			app.restoreEffort(er.Mode, er.Effort)
		case r.Type == "title" && !titleDone:
			var tr struct{ Title string }
			if json.Unmarshal(r.Data, &tr) == nil {
				titleDone = true
				app.title = tr.Title
				app.titleTried = tr.Title != ""
				if tr.Title != "" {
					parts = append(parts, "\""+tr.Title+"\"")
				}
			}
		case r.Type == "chat_context":
			var rec content.ChatRecord
			if json.Unmarshal(r.Data, &rec) != nil || chatSeen[rec.Mode] {
				continue
			}
			chatSeen[rec.Mode] = true
			// Transcripts of older versions kept the chat here; it moves
			// into the mode's session state.
			app.Content.ImportChat(rec)
		case (r.Type == "mode" || r.Type == "start") && !modeDone:
			var m struct {
				Mode string `json:"mode"`
			}
			if json.Unmarshal(r.Data, &m) == nil && m.Mode != "" {
				modeDone = true
				if !app.modeFromFlag && app.Modes.Get(m.Mode) != nil {
					app.Mode = m.Mode
					app.applyMode()
					parts = append(parts, "mode "+m.Mode)
				}
			}
		}
	}
	for _, n := range app.Modes.Names() {
		if m := app.Modes.Get(n); m.SessionState() {
			if h := app.Content.History(m); len(h) > 0 {
				parts = append(parts, fmt.Sprintf("%s %d messages", n, len(h)))
			}
		}
	}
	if len(parts) == 0 {
		app.UI.Info("session " + id + " has no saved context; starting fresh in the same transcript")
		return
	}
	app.UI.Info("resumed session " + id + ": " + strings.Join(parts, ", "))
}

// Connect contacts the backend, resolves the model and detects capabilities.
func (app *App) Connect(c context.Context, name string) error {
	b, ok := app.Cfg.Backends[name]
	if !ok {
		return fmt.Errorf("unknown backend %q", name)
	}
	var allowed []string
	for _, bb := range app.Cfg.Backends {
		if hp, err := llm.HostPort(bb.URL); err == nil {
			allowed = append(allowed, hp)
		}
	}
	client := llm.NewClient(name, b.URL, b.Model, b.StartHint, time.Duration(app.Cfg.StallTimeoutSec)*time.Second, allowed)
	model, maxLen, err := client.ResolveModel(c)
	if err != nil {
		return err
	}
	client.Model = model
	cacheKey := llm.CapsKey(b.URL, model)
	cache := llm.LoadCapsCache(filepath.Join(app.Paths.CacheDir, "caps.json"))
	cached, haveCache := cache.Entries[cacheKey]
	caps := llm.Caps{Model: model, MaxModelLen: maxLen}
	// Effort support.
	sendEffort := b.Effort.On()
	if !b.Effort.Known() {
		sendEffort = probeEffort(c, client)
	}
	client.SendEffort = sendEffort
	client.LoadImage = app.loadImage
	if app.Screen != nil {
		client.OnToken = app.Screen.Token
	}
	client.Vision = client.DetectVision(c)
	needProbe := false
	if b.Tools.Known() {
		caps.Tools = b.Tools.On()
	} else if haveCache {
		caps.Tools = cached.Tools
	} else {
		needProbe = true
	}
	if needProbe {
		app.UI.Info("probing " + name + " capabilities…")
		if !b.Tools.Known() {
			caps.Tools, err = client.ProbeTools(c)
			if err != nil {
				return err
			}
		}
		caps.Probed = time.Now().UTC().Format(time.RFC3339)
		cache.Entries[cacheKey] = caps
		if err := cache.Save(); err != nil {
			app.UI.Warn("could not save capability cache: " + err.Error())
		}
	}
	app.Client = client
	app.Env.NoImages = client.Vision == llm.VisionNo
	app.fitBudget(maxLen)
	app.caps = caps
	app.BackendName = name
	app.Backend = b
	app.Agent.Client = client
	app.Agent.BackendName = name
	app.Agent.SendEffort = sendEffort
	app.Agent.TextMode = !caps.Tools
	app.Agent.Eng.TextMode = !caps.Tools
	// History from a text-mode backend or an interrupted turn must not
	// reach a structured-tools backend with unpaired tool messages.
	if n := app.Agent.Eng.Repair(); n > 0 {
		app.Sess.Log("repair", map[string]any{"changed": n})
	}
	app.Content.Client = client
	app.Content.SendEffort = sendEffort
	app.Sess.Log("backend", map[string]any{"name": name, "url": b.URL, "model": model, "caps": caps, "effort": sendEffort})
	if app.used == nil {
		app.used = map[string]bool{}
	}
	app.used[name] = true
	app.pushStatus()
	return nil
}

func probeEffort(c context.Context, client *llm.Client) bool {
	cc, cancel := context.WithTimeout(c, 2*time.Minute)
	defer cancel()
	_, err := client.Complete(cc, llm.Request{Messages: []llm.Message{{Role: "user", Content: "Say ok."}}, MaxTokens: 1, ReasoningEffort: "off"})
	var he *llm.HTTPError
	return err == nil || !errors.As(err, &he)
}

// Caps returns the detected capabilities.
func (app *App) Caps() llm.Caps { return app.caps }

// StatusLine renders the status line shown before the prompt.
func (app *App) StatusLine() string {
	parts := []string{"reppu", app.BackendName, app.Mode}
	if app.title != "" {
		parts = append(parts, clipRunes(app.title, 32))
	}
	if app.Agent.SendEffort {
		parts = append(parts, "effort "+app.effortLabel())
	}
	if app.mode().Agent {
		parts = append(parts, fmt.Sprintf("ctx %s/%s", fmtK(app.Agent.Eng.Estimate()), fmtK(app.Agent.Eng.Budget)))
		if app.Agent.LastPrompt > 0 {
			parts = append(parts, fmt.Sprintf("cache %.0f%%", app.Agent.CacheRatio()*100))
		}
	}
	return strings.Join(parts, " · ")
}

func (app *App) effortLabel() string { return app.Content.Effort[app.Mode] }

func (app *App) setCancel(f context.CancelFunc) {
	app.mu.Lock()
	app.cancelTurn = f
	app.mu.Unlock()
}

// Interrupt cancels the running turn. It returns false when nothing runs.
func (app *App) Interrupt() bool {
	app.mu.Lock()
	f := app.cancelTurn
	app.mu.Unlock()
	if f != nil {
		f()
		return true
	}
	return false
}

// Shutdown prepares for exit on SIGTERM/SIGHUP: it cancels the running turn
// and stops a running command's process group (SIGTERM, then SIGKILL after
// grace), so no command outlives reppu.
func (app *App) Shutdown(grace time.Duration) {
	app.Interrupt()
	if app.Env != nil {
		app.Env.KillRunning(grace)
	}
}

// RunInput handles one user input (a task or a /command). It returns false
// when the session should end, and an error for failed tasks.
func (app *App) RunInput(base context.Context, line string) (bool, error) {
	line = strings.TrimRight(line, " \t\r\n")
	if strings.TrimSpace(line) == "" {
		return true, nil
	}
	c, cancel := context.WithCancel(base)
	app.setCancel(cancel)
	defer func() {
		app.setCancel(nil)
		cancel()
	}()
	defer app.UI.endTable() // the last line may be a table row
	app.reloadIfChanged()
	defer app.warnContext()
	if strings.HasPrefix(line, "/") {
		return app.command(c, strings.TrimSpace(line))
	}
	return true, app.task(c, line)
}

func (app *App) task(c context.Context, text string) error {
	if app.Client == nil {
		if err := app.Connect(c, app.BackendName); err != nil {
			return err
		}
	}
	m := app.mode()
	// @file mentions: attach the files' current contents to this request.
	files, notes := app.Env.AttachFiles(text)
	for _, n := range notes {
		app.UI.Info(n)
	}
	if att := joinAttach(app.Content.TakeAttachment(), files); att != "" {
		if m.Agent {
			app.Agent.Attach(att)
		} else {
			app.Content.Attach(att)
		}
	}
	app.Sess.Log("input", map[string]string{"mode": m.Name, "text": clipRunes(text, 300)})
	err := app.runAction(c, m, m.Input, text, true)
	if err == nil {
		app.maybeTitle(c, m, text)
	}
	return err
}

// mode returns the active mode.
func (app *App) mode() *modes.Mode {
	if m := app.Modes.Get(app.Mode); m != nil {
		return m
	}
	return modes.Default("vanilla")
}

// applyMode points the engines at the active mode: content modes read their
// prompts from it, and a code mode sets the agent's prompt and temperature.
func (app *App) applyMode() {
	m := app.mode()
	code := m
	if !m.Agent {
		code = app.Modes.FirstAgent()
	}
	defer app.pushStatus()
	app.Agent.Eng.Core = CorePrompt(code, app.Root)
	app.Agent.Temperature = 0.3
	if code != nil && code.Temperature != nil {
		app.Agent.Temperature = *code.Temperature
	}
	app.applyEffort()
}

// applyEffort gives the code agent the active code mode's effort ("auto"
// picks low or high per message; no effort set means high).
func (app *App) applyEffort() {
	if !app.mode().Agent {
		return
	}
	e := app.Content.Effort[app.Mode]
	app.Agent.EffortAuto = e == "auto"
	if e == "" || e == "auto" {
		e = "high"
	}
	app.Agent.Effort = e
}

// loadModes installs the built-in modes on first run and loads the folder.
func loadModes(cfg *config.Config, paths config.Paths) (*modes.Set, []string) {
	dir := cfg.ModesDir
	if dir == "" && paths.ConfigDir != "" {
		dir = filepath.Join(paths.ConfigDir, "modes")
	}
	if dir == "" {
		return modes.Defaults(), nil
	}
	var warns []string
	if _, err := modes.Install(dir); err != nil {
		warns = append(warns, "could not write the built-in modes to "+dir+": "+err.Error())
	}
	up, gone, err := modes.Upgrade(dir)
	if err != nil {
		warns = append(warns, "could not update the built-in modes in "+dir+": "+err.Error())
	}
	if len(up) > 0 {
		warns = append(warns, "updated unedited built-in modes to this version: "+strings.Join(up, ", "))
	}
	if len(gone) > 0 {
		warns = append(warns, "removed unedited built-in modes that no longer exist: "+strings.Join(gone, ", "))
	}
	set, w := modes.Load(dir)
	return set, append(warns, w...)
}

// runAction runs a command of mode m: its steps, from the mode file.
// input is true for plain (non-slash) input, whose text is never read for
// a count.
func (app *App) runAction(c context.Context, m *modes.Mode, cmd *modes.Command, arg string, input bool) error {
	cs := app.Content
	cs.NeedClient = func() error {
		if app.Client == nil {
			return app.Connect(c, app.BackendName)
		}
		return nil
	}
	before := cs.LastOutput(m.Name)
	err := cs.Run(c, m, cmd, arg, input)
	// Model replies are recorded for the code agent's echo check.
	if out := cs.LastOutput(m.Name); out != before && !m.Agent {
		app.Agent.RecordOutput(out)
	}
	return app.contentErr(err)
}

// agentStep runs an "agent:" step of an agent mode: the coding agent, its
// tools and its safety rules live in Go.
func (app *App) agentStep(c context.Context, action, arg string) error {
	needClient := func() error {
		if app.Client == nil {
			return app.Connect(c, app.BackendName)
		}
		return nil
	}
	switch action {
	case "task":
		if err := needClient(); err != nil {
			return err
		}
		out := app.Agent.RunTurn(c, arg)
		if out.Text != "" {
			app.Content.SetLastOutput(app.Mode, out.Text)
		}
		if out.Cancelled {
			app.UI.Info("[cancelled]")
			return context.Canceled
		}
		return out.Err
	case "context":
		app.showContext()
		return nil
	case "show":
		return app.showResult(arg)
	case "undo":
		return app.undoFile()
	case "diff":
		if d := app.Backups.Diff(); d == "" {
			app.UI.Info("no file changes in this session")
		} else {
			app.UI.Raw(d) // not Markdown: a diff may contain tables
		}
		return nil
	case "compact":
		if err := needClient(); err != nil {
			return err
		}
		return app.Agent.Compact(c)
	case "allow", "deny":
		return app.rulesCommand(action, arg)
	case "sandbox":
		return app.sandboxOff(arg)
	}
	return fmt.Errorf("no agent action %q", action)
}

// joinAttach combines two attachments, skipping empty ones.
func joinAttach(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

func (app *App) contentErr(err error) error {
	if err != nil && errors.Is(err, context.Canceled) {
		app.UI.Info("[cancelled]")
	}
	return err
}

// Run is the interactive loop. initial, if set, runs first.
func (app *App) Run(base context.Context, initial string) int {
	if app.sandboxNote != "" {
		app.UI.Warn(app.sandboxNote)
	}
	if app.Screen != nil {
		if err := app.Screen.Start(); err != nil {
			app.UI.Error(err.Error())
			return 1
		}
		defer app.Screen.Stop()
		if app.resumed {
			app.showHistory()
		}
	}
	app.adoptServers() // servers a previous reppu kept running
	app.autoConnect(base)
	if initial != "" {
		if app.Screen != nil {
			app.Screen.EchoUser(initial)
		} else {
			app.UI.Out.Println(app.UI.Aux.Dim(app.StatusLine()))
			app.UI.Out.Println("> " + initial)
		}
		if _, err := app.RunInput(base, initial); err != nil && !errors.Is(err, context.Canceled) {
			app.UI.Error(err.Error())
		}
	}
	for {
		if base.Err() != nil {
			return 0
		}
		if app.Screen != nil {
			app.pushStatus()
		} else if app.In.TTY {
			app.UI.Out.Println(app.UI.Aux.Dim(app.StatusLine()))
		}
		line, err := app.In.ReadLine("> ")
		var ka *term.KeyAction
		if errors.As(err, &ka) {
			app.keyAction(base, ka.Name)
			continue
		}
		if errors.Is(err, io.EOF) {
			if app.In.TTY && app.Screen == nil {
				app.UI.Out.Println("")
			}
			app.askKeepServers()
			return 0
		}
		if errors.Is(err, term.ErrInterrupt) {
			if time.Since(app.lastInterrupt) < 2*time.Second {
				return 0 // the quick way out: servers Reppu started stop
			}
			app.lastInterrupt = time.Now()
			if s := app.stoppable(); len(s) > 0 {
				app.UI.Info("press Ctrl+C again to exit and stop " + strings.Join(s, ", ") + " (Ctrl+D or /quit asks whether to keep it running)")
			} else {
				app.UI.Info("press Ctrl+C again to exit (or Ctrl+D, /quit)")
			}
			continue
		}
		if err != nil {
			app.UI.Error(err.Error())
			return 1
		}
		cont, err := app.RunInput(base, line)
		if err != nil && !errors.Is(err, context.Canceled) {
			app.UI.Error(err.Error())
		}
		if !cont {
			app.askKeepServers()
			return 0
		}
	}
}

// RunOnce runs one task non-interactively and returns the exit code.
func (app *App) RunOnce(base context.Context, task string) int {
	if app.sandboxNote != "" {
		app.UI.Warn(app.sandboxNote)
	}
	if err := app.Connect(base, app.BackendName); err != nil {
		app.UI.Error(err.Error())
		var ue *llm.UnreachableError
		if errors.As(err, &ue) {
			return 3
		}
		return 1
	}
	_, err := app.RunInput(base, task)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			app.UI.Error(err.Error())
		}
		var ue *llm.UnreachableError
		if errors.As(err, &ue) {
			return 3
		}
		return 1
	}
	return 0
}

// Close flushes and closes session files.
func (app *App) Close() {
	app.serverOnExit()
	app.endSession()
	if app.tty != nil {
		app.tty.Close()
	}
}

// ---- commands ----

const helpText = `Everywhere:
  /help, /quit                   this list; exit (also Ctrl+D)
  /mode [NAME]                   list modes, or switch
  /mode edit [NAME]              edit (or create) a mode file
  /mode add FILE|URL [NAME]      install a mode file (shows what it can do first)
  /new                           new blank session (memory and project files are kept)
  /resume [N]                    list recent sessions, or resume one
  /session [title TEXT | del N]  this session's title and totals; rename; delete a saved one
  /memory                        characters, facts and notes, in the editor
  /remember TEXT                 add one fact to memory
  /effort off|low|high|xhigh|auto  thinking effort (auto: code modes)
  /config                        settings, in the editor
  /backend [NAME|N]              list the running servers, or switch
  /backend start|stop [NAME]     start a configured server (its "start" command); stop one Reppu started
  /model [NAME|N|stop]           pick a model from all your servers (starts its server); stop frees the current one
  /log [NAME] [N] [follow]       the server's log: last N lines (40), or follow it live until Esc`

const helpTail = `Type / for a command menu, @path to attach a file or image (Tab completes, Esc closes),
Ctrl+V to paste an image or text.`

// help lists the built-in commands, then the active mode's own.
func (app *App) help() string {
	var sb strings.Builder
	sb.WriteString(helpText + "\n")
	m := app.mode()
	fmt.Fprintf(&sb, "\nIn %s mode: %s\n", m.Name, m.Description)
	for _, c := range m.Commands {
		left := "/" + c.Name
		if c.Args != "" {
			left += " " + c.Args
		}
		fmt.Fprintf(&sb, "  %-30s %s\n", left, c.Help)
	}
	if m.Input != nil && m.Input.Help != "" {
		sb.WriteString("  " + m.Input.Help + "\n")
	}
	fmt.Fprintf(&sb, "Modes: %s (files in %s)\n", strings.Join(app.Modes.Names(), ", "), app.modesDir())
	sb.WriteString(helpTail + "\n")
	return sb.String()
}

func (app *App) modesDir() string {
	if app.Modes.Dir == "" {
		return "built-in"
	}
	return app.Modes.Dir
}

func splitCmd(line string) (string, string) {
	name, rest, _ := strings.Cut(line, " ")
	return strings.ToLower(strings.TrimPrefix(name, "/")), strings.TrimSpace(rest)
}

func parseCount(arg string, def int) (int, string) {
	f := strings.Fields(arg)
	if len(f) > 0 {
		var n int
		if _, err := fmt.Sscanf(f[0], "%d", &n); err == nil && fmt.Sprint(n) == f[0] {
			return n, strings.TrimSpace(strings.TrimPrefix(arg, f[0]))
		}
	}
	return def, arg
}

func (app *App) command(c context.Context, line string) (bool, error) {
	name, arg := splitCmd(line)
	ui := app.UI
	// The mode's own commands first.
	if cmd, ok := app.mode().Command(name); ok {
		return true, app.runAction(c, app.mode(), &cmd, arg, false)
	}
	switch name {
	case "help", "?":
		ui.Raw(app.help())
	case "quit", "exit", "q":
		return false, nil
	case "mode", "modes":
		return true, app.modeCommand(arg)
	case "config":
		return true, app.editConfig()
	case "backend":
		return true, app.backendCommand(c, arg)
	case "model":
		return true, app.modelCommand(c, arg)
	case "log":
		return true, app.logCommand(c, arg)
	case "effort":
		e := config.NormalizeEffort(arg)
		if e == "auto" && !app.mode().Agent {
			return true, errors.New("auto effort applies to agent modes only")
		}
		if e != "auto" && !config.ValidEffort(e) {
			return true, errors.New("usage: /effort off|low|high|xhigh|auto")
		}
		app.Content.Effort[app.Mode] = e
		app.applyEffort()
		app.Sess.Log("effort", map[string]string{"mode": app.Mode, "effort": e})
		if !app.Agent.SendEffort {
			ui.Info("note: this backend does not accept an effort setting")
		}
		ui.Info("effort " + e)
	case "new":
		app.newSession()
	case "resume":
		return true, app.resumeCommand(arg)
	case "session":
		return true, app.sessionCommand(arg)
	case "remember":
		if err := app.Content.Remember(arg); err != nil {
			return true, err
		}
		app.refreshMemory()
	case "memory":
		if err := app.Content.EditMemory(); err != nil {
			return true, err
		}
		app.refreshMemory()
	default:
		if where := app.modesWith(name); len(where) > 0 {
			return true, fmt.Errorf("/%s works in %s mode (/mode %s)", name, strings.Join(where, " or "), where[0])
		}
		return true, fmt.Errorf("unknown command /%s (try /help)", name)
	}
	return true, nil
}

func (app *App) newSession() {
	if err := app.switchSession(store.UniqueSessionID(app.Root, time.Now()), false); err != nil {
		app.UI.Error(err.Error())
		return
	}
	app.UI.Info("new session " + app.Sess.ID + " (project memory and story files kept)")
}

func (app *App) showContext() {
	var sb strings.Builder
	total := 0
	for _, p := range app.Agent.Eng.Breakdown() {
		fmt.Fprintf(&sb, "  %6s  %s\n", fmtK(p.Tokens), p.Name)
		total += p.Tokens
	}
	fmt.Fprintf(&sb, "  %6s  total (estimate; budget %s; calibration ×%.2f)\n", fmtK(app.Agent.Eng.Estimate()), fmtK(app.Agent.Eng.Budget), app.Agent.Eng.Factor())
	app.UI.Raw(sb.String())
}

func (app *App) showResult(arg string) error {
	rs := app.Agent.Results
	if len(rs) == 0 {
		return errors.New("no tool calls yet")
	}
	idx := len(rs) - 1
	if arg != "" {
		var n int
		if _, err := fmt.Sscanf(arg, "%d", &n); err != nil || n < 1 || n > len(rs) {
			var sb strings.Builder
			for i, r := range rs {
				fmt.Fprintf(&sb, "  %d  %s\n", i+1, r.Summary)
			}
			app.UI.Raw(sb.String())
			return fmt.Errorf("pick N between 1 and %d", len(rs))
		}
		idx = n - 1
	}
	r := rs[idx]
	app.UI.Info(fmt.Sprintf("#%d %s", idx+1, r.Summary))
	app.UI.Raw(strings.TrimRight(r.Full, "\n") + "\n")
	return nil
}

func (app *App) showStats() {
	t := app.Agent.Totals
	tps := 0.0
	if t.GenTime > 0 {
		tps = float64(t.CompletionTokens) / t.GenTime.Seconds()
	}
	ratio := 0.0
	if t.PromptTokens > 0 {
		ratio = float64(t.CachedTokens) / float64(t.PromptTokens) * 100
	}
	app.UI.Raw(fmt.Sprintf("  requests %d · prompt %s tokens (%.0f%% cached) · completion %s tokens · %.1f tok/s · %s total\n",
		t.Requests, fmtK(t.PromptTokens), ratio, fmtK(t.CompletionTokens), tps, t.WallTime.Round(time.Second)))
}
