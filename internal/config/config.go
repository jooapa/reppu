// Package config loads, merges and validates reppu configuration.
//
// Sources, later overriding earlier: built-in defaults, the user config
// (~/.config/reppu/config.json), the project config
// (<project>/.reppu/config.json, which may only tighten safety) and
// command-line flags (applied by the caller).
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Cap is a backend capability: "true", "false" or "probe".
type Cap string

// Capability values.
const (
	CapTrue  Cap = "true"
	CapFalse Cap = "false"
	CapProbe Cap = "probe"
)

// UnmarshalJSON accepts true, false or "probe".
func (c *Cap) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch string(b) {
	case "true", `"true"`:
		*c = CapTrue
	case "false", `"false"`:
		*c = CapFalse
	case `"probe"`, "null", `""`:
		*c = CapProbe
	default:
		return fmt.Errorf("capability must be true, false or \"probe\", got %s", b)
	}
	return nil
}

// MarshalJSON writes true, false or "probe".
func (c Cap) MarshalJSON() ([]byte, error) {
	switch c {
	case CapTrue:
		return []byte("true"), nil
	case CapFalse:
		return []byte("false"), nil
	}
	return []byte(`"probe"`), nil
}

// Known reports whether the capability is decided (not "probe").
func (c Cap) Known() bool { return c == CapTrue || c == CapFalse }

// On reports whether the capability is enabled.
func (c Cap) On() bool { return c == CapTrue }

// Backend describes one OpenAI-compatible server.
type Backend struct {
	URL       string `json:"url"`
	Model     string `json:"model"`
	Effort    Cap    `json:"effort"`
	Tools     Cap    `json:"tools"`
	Context   int    `json:"context"`
	StartHint string `json:"start_hint"`
	// Start is a shell command that starts the server; Reppu offers to run
	// it when the server is not running. Only the user config may set it.
	Start string `json:"start"`
	// OnExit is what happens to the server when Reppu exits: stop (the
	// default: stop it if Reppu started it, else ask it to sleep), sleep
	// (POST /sleep, for servers that can free their memory) or keep.
	OnExit string `json:"on_exit"`
	// OnSwitch is what happens to the server when Reppu switches to another
	// one: stop (the default: stop it if Reppu started it, else ask it to
	// sleep), sleep (POST /sleep) or keep.
	OnSwitch string `json:"on_switch"`
	// Log is the server's log file, for /log when Reppu did not start the
	// server and cannot find its log by itself. Only the user config may
	// set it.
	Log string `json:"log"`
}

// Approval holds the command approval and sandbox policy.
type Approval struct {
	Allow             []string `json:"allow"`
	AlwaysAsk         []string `json:"always_ask"`
	Sandbox           string   `json:"sandbox"`
	NetworkInCommands bool     `json:"network_in_commands"`
}

// Config is the full reppu configuration.
type Config struct {
	DefaultBackend  string             `json:"default_backend"`
	Backends        map[string]Backend `json:"backends"`
	BudgetTokens    int                `json:"budget_tokens"`
	MaxOutputTokens int                `json:"max_output_tokens"`
	MaxSteps        int                `json:"max_steps"`
	StallTimeoutSec int                `json:"stall_timeout"`
	ThinkDisplay    string             `json:"think_display"`
	Approval        Approval           `json:"approval"`
	Backups         bool               `json:"backups"`
	// Editor opens /context, /memory, /config and /mode edit.
	// Only the user config may set it.
	Editor string `json:"editor"`
	// DefaultMode is the mode Reppu starts in.
	DefaultMode string `json:"default_mode"`
	// ModesDir holds the *.reppu.yaml mode files ("" = <config dir>/modes).
	// Only the user config may set it.
	ModesDir string `json:"modes_dir"`
	// SessionTitles names each session after its first exchange (one short
	// extra request).
	SessionTitles bool `json:"session_titles"`
}

// Default returns the built-in default configuration.
func Default() *Config {
	return &Config{
		DefaultBackend: "local",
		Backends: map[string]Backend{
			// llama-server's default address; any OpenAI-compatible server works.
			"local": {URL: "http://127.0.0.1:8080/v1", Model: "auto", Effort: CapProbe, Tools: CapProbe},
		},
		BudgetTokens:    16000,
		MaxOutputTokens: 16384,
		MaxSteps:        25,
		StallTimeoutSec: 600,
		ThinkDisplay:    "hide",
		Approval: Approval{
			Allow: []string{"ls", "cat", "head", "tail", "wc", "grep", "rg", "find", "pwd", "echo",
				"go build", "go vet", "go test", "gofmt", "git status", "git diff", "git log"},
			AlwaysAsk: []string{"rm", "git push", "git reset", "git checkout", "sudo", "curl", "wget", "ssh", "dd", "mkfs"},
			Sandbox:   "landlock",
		},
		Backups:       true,
		Editor:        "vim",
		DefaultMode:   "vanilla",
		SessionTitles: true,
	}
}

// Clone returns a deep copy.
func (c *Config) Clone() *Config {
	b, _ := json.Marshal(c)
	n := &Config{}
	_ = json.Unmarshal(b, n)
	return n
}

var knownTop = map[string]bool{
	"default_backend": true, "backends": true,
	"budget_tokens": true, "max_output_tokens": true, "max_steps": true, "stall_timeout": true,
	"think_display": true, "approval": true, "backups": true,
	"editor": true, "default_mode": true, "modes_dir": true, "session_titles": true,
}
var knownApproval = map[string]bool{"allow": true, "always_ask": true, "sandbox": true, "network_in_commands": true}
var knownBackend = map[string]bool{"url": true, "model": true, "effort": true, "tools": true, "context": true, "start_hint": true,
	"start": true, "on_exit": true, "on_switch": true, "log": true}

// unknownKeys returns warnings for keys reppu does not know.
func unknownKeys(src string, data []byte) []string {
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return nil
	}
	var w []string
	for _, k := range sortedKeys(top) {
		if !knownTop[k] {
			w = append(w, fmt.Sprintf("%s: unknown key %q (ignored)", src, k))
		}
	}
	if raw, ok := top["approval"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			for _, k := range sortedKeys(m) {
				if !knownApproval[k] {
					w = append(w, fmt.Sprintf("%s: unknown key \"approval.%s\" (ignored)", src, k))
				}
			}
		}
	}
	if raw, ok := top["backends"]; ok {
		var m map[string]map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil {
			for _, name := range sortedKeys(m) {
				for _, k := range sortedKeys(m[name]) {
					if !knownBackend[k] {
						w = append(w, fmt.Sprintf("%s: unknown key \"backends.%s.%s\" (ignored)", src, name, k))
					}
				}
			}
		}
	}
	return w
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// overlay merges JSON data onto cfg. Backends merge per name; a new backend
// starts with every capability set to "probe".
func overlay(cfg *Config, data []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return err
	}
	if raw, ok := top["backends"]; ok {
		var bs map[string]json.RawMessage
		if err := json.Unmarshal(raw, &bs); err != nil {
			return fmt.Errorf("backends: %w", err)
		}
		for name, braw := range bs {
			b, exists := cfg.Backends[name]
			if !exists {
				b = Backend{Effort: CapProbe, Tools: CapProbe}
			}
			if err := json.Unmarshal(braw, &b); err != nil {
				return fmt.Errorf("backends.%s: %w", name, err)
			}
			if cfg.Backends == nil {
				cfg.Backends = map[string]Backend{}
			}
			cfg.Backends[name] = b
		}
		delete(top, "backends")
	}
	rest, _ := json.Marshal(top)
	if err := json.Unmarshal(rest, cfg); err != nil {
		return err
	}
	return nil
}

// Validate checks values and returns the first problem found.
func (c *Config) Validate() error {
	if len(c.Backends) == 0 {
		return errors.New("no backends configured")
	}
	if _, ok := c.Backends[c.DefaultBackend]; !ok {
		return fmt.Errorf("default_backend %q is not in backends", c.DefaultBackend)
	}
	for name, b := range c.Backends {
		if !strings.HasPrefix(b.URL, "http://") && !strings.HasPrefix(b.URL, "https://") {
			return fmt.Errorf("backends.%s.url must start with http:// or https://", name)
		}
		if b.Model == "" {
			return fmt.Errorf("backends.%s.model is empty (use \"auto\" to pick the first model)", name)
		}
		for key, v := range map[string]string{"on_exit": b.OnExit, "on_switch": b.OnSwitch} {
			switch v {
			case "", "keep", "stop", "sleep":
			default:
				return fmt.Errorf("backends.%s.%s must be keep, stop or sleep, got %q", name, key, v)
			}
		}
	}
	if c.BudgetTokens < 1000 {
		return fmt.Errorf("budget_tokens must be at least 1000, got %d", c.BudgetTokens)
	}
	if c.MaxOutputTokens < 64 {
		return fmt.Errorf("max_output_tokens must be at least 64, got %d", c.MaxOutputTokens)
	}
	if c.MaxSteps < 1 {
		return fmt.Errorf("max_steps must be at least 1")
	}
	if c.StallTimeoutSec < 1 {
		return fmt.Errorf("stall_timeout must be at least 1 second")
	}
	if c.ThinkDisplay != "hide" && c.ThinkDisplay != "show" {
		return fmt.Errorf("think_display must be hide or show")
	}
	if c.Approval.Sandbox != "landlock" && c.Approval.Sandbox != "off" {
		return fmt.Errorf("approval.sandbox must be landlock or off")
	}
	if strings.TrimSpace(c.DefaultMode) == "" {
		return fmt.Errorf("default_mode must not be empty")
	}
	return nil
}

// ValidEffort reports whether e is a known effort level.
func ValidEffort(e string) bool {
	switch e {
	case "off", "low", "high", "xhigh":
		return true
	}
	return false
}

// NormalizeEffort maps aliases (minimal, medium, max) to effort levels.
func NormalizeEffort(e string) string {
	switch strings.ToLower(e) {
	case "minimal":
		return "low"
	case "medium":
		return "high"
	case "max":
		return "xhigh"
	}
	return strings.ToLower(e)
}

// Load reads the user config and the project config and merges them onto
// the defaults. Missing files are fine. It returns warnings for unknown keys
// and for project settings that tried to loosen safety.
func Load(userPath, projectPath string) (*Config, []string, error) {
	cfg := Default()
	var warns []string
	if data, err := os.ReadFile(userPath); err == nil {
		warns = append(warns, unknownKeys(userPath, data)...)
		if err := overlay(cfg, data); err != nil {
			return nil, warns, fmt.Errorf("config %s: %w", userPath, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, warns, fmt.Errorf("config %s: %w", userPath, err)
	}
	if projectPath != "" {
		if data, err := os.ReadFile(projectPath); err == nil {
			warns = append(warns, unknownKeys(projectPath, data)...)
			w, err := ApplyProject(cfg, data)
			warns = append(warns, w...)
			if err != nil {
				return nil, warns, fmt.Errorf("config %s: %w", projectPath, err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, warns, fmt.Errorf("config %s: %w", projectPath, err)
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, warns, err
	}
	return cfg, warns, nil
}

// ApplyProject merges a project config onto cfg. A project config may tighten
// safety but never loosen it: it cannot add to allow, remove from always_ask,
// disable the sandbox or enable network access for commands. Backends may not
// be added or redirected by a project, because reppu only talks to servers
// the user configured.
func ApplyProject(cfg *Config, data []byte) ([]string, error) {
	before := cfg.Clone()
	if err := overlay(cfg, data); err != nil {
		return nil, err
	}
	var w []string
	// allow: keep only entries that were already allowed.
	var allow []string
	for _, a := range cfg.Approval.Allow {
		if slices.Contains(before.Approval.Allow, a) {
			allow = append(allow, a)
		} else {
			w = append(w, fmt.Sprintf("project config may not add %q to approval.allow (ignored)", a))
		}
	}
	cfg.Approval.Allow = allow
	// always_ask: union.
	for _, a := range before.Approval.AlwaysAsk {
		if !slices.Contains(cfg.Approval.AlwaysAsk, a) {
			cfg.Approval.AlwaysAsk = append(cfg.Approval.AlwaysAsk, a)
			w = append(w, fmt.Sprintf("project config may not remove %q from approval.always_ask (kept)", a))
		}
	}
	if before.Approval.Sandbox == "landlock" && cfg.Approval.Sandbox != "landlock" {
		cfg.Approval.Sandbox = "landlock"
		w = append(w, "project config may not disable the sandbox (ignored)")
	}
	if !before.Approval.NetworkInCommands && cfg.Approval.NetworkInCommands {
		cfg.Approval.NetworkInCommands = false
		w = append(w, "project config may not enable network_in_commands (ignored)")
	}
	if !before.Backups && cfg.Backups {
		// enabling backups is tightening; fine.
	} else if before.Backups && !cfg.Backups {
		cfg.Backups = true
		w = append(w, "project config may not disable backups (ignored)")
	}
	// The editor runs a program and the modes folder holds prompts: both
	// belong to the user, never to a project someone else wrote.
	if cfg.Editor != before.Editor {
		cfg.Editor = before.Editor
		w = append(w, "project config may not set editor (ignored)")
	}
	if cfg.ModesDir != before.ModesDir {
		cfg.ModesDir = before.ModesDir
		w = append(w, "project config may not set modes_dir (ignored)")
	}
	// Backends: a project may not add or change backend URLs.
	for name, b := range cfg.Backends {
		ob, ok := before.Backends[name]
		if !ok {
			delete(cfg.Backends, name)
			w = append(w, fmt.Sprintf("project config may not add backend %q (ignored)", name))
			continue
		}
		if ob.URL != b.URL {
			b.URL = ob.URL
			cfg.Backends[name] = b
			w = append(w, fmt.Sprintf("project config may not change the url of backend %q (ignored)", name))
		}
		// start runs a program: only the user decides what that is.
		if ob.Start != b.Start || ob.OnExit != b.OnExit || ob.OnSwitch != b.OnSwitch || ob.Log != b.Log {
			b.Start, b.OnExit, b.OnSwitch, b.Log = ob.Start, ob.OnExit, ob.OnSwitch, ob.Log
			cfg.Backends[name] = b
			w = append(w, fmt.Sprintf("project config may not set start, on_exit, on_switch or log of backend %q (ignored)", name))
		}
	}
	return w, nil
}

// Paths holds reppu's per-user directories.
type Paths struct {
	ConfigDir string // ~/.config/reppu
	StateDir  string // ~/.local/state/reppu
	CacheDir  string // ~/.cache/reppu
}

// DefaultPaths returns the standard directories, honoring XDG variables.
func DefaultPaths() Paths {
	home, _ := os.UserHomeDir()
	get := func(env, def string) string {
		if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
			return v
		}
		return filepath.Join(home, def)
	}
	return Paths{
		ConfigDir: filepath.Join(get("XDG_CONFIG_HOME", ".config"), "reppu"),
		StateDir:  filepath.Join(get("XDG_STATE_HOME", ".local/state"), "reppu"),
		CacheDir:  filepath.Join(get("XDG_CACHE_HOME", ".cache"), "reppu"),
	}
}
