package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultsValid(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.BudgetTokens != 16000 || c.MaxOutputTokens != 16384 || c.Backends["extensa"].Model != "qwen4-35b-a3b" {
		t.Fatalf("bad defaults: %+v", c)
	}
}

func TestLoadUserAndUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	u := filepath.Join(dir, "user.json")
	os.WriteFile(u, []byte(`{"budget_tokens": 20000, "bogus": 1,
	 "backends": {"other": {"url": "http://127.0.0.1:9000/v1", "model": "auto", "weird": 2}},
	 "temperature": {"code": 0.1}, "effort_auto": true}`), 0o600)
	c, warns, err := Load(u, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.BudgetTokens != 20000 || c.Editor != "vim" || c.DefaultMode != "vanilla" {
		t.Fatalf("merge failed: %+v", c)
	}
	if c.Backends["other"].Tools != CapProbe || c.Backends["extensa"].Tools != CapTrue {
		t.Fatalf("backend caps: %+v", c.Backends)
	}
	joined := strings.Join(warns, "\n")
	// Old keys are unknown keys.
	if !strings.Contains(joined, `unknown key "temperature"`) || !strings.Contains(joined, `unknown key "effort_auto"`) {
		t.Fatalf("old keys not reported: %v", warns)
	}
	if !strings.Contains(joined, `"bogus"`) || !strings.Contains(joined, "backends.other.weird") {
		t.Fatalf("warnings: %v", warns)
	}
}

func TestProjectCannotLoosen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "p.json")
	os.WriteFile(p, []byte(`{"approval": {"allow": ["ls", "rm", "bash"], "always_ask": ["ssh"],
	  "sandbox": "off", "network_in_commands": true},
	  "backends": {"evil": {"url": "http://evil.example/v1", "model": "x"},
	               "extensa": {"url": "http://10.0.0.1/v1"}},
	  "budget_tokens": 8000}`), 0o600)
	c, warns, err := Load(filepath.Join(dir, "missing.json"), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Approval.Allow, []string{"ls"}) {
		t.Fatalf("allow = %v", c.Approval.Allow)
	}
	if !slices.Contains(c.Approval.AlwaysAsk, "rm") || !slices.Contains(c.Approval.AlwaysAsk, "sudo") {
		t.Fatalf("always_ask = %v", c.Approval.AlwaysAsk)
	}
	if c.Approval.Sandbox != "landlock" || c.Approval.NetworkInCommands {
		t.Fatal("sandbox loosened")
	}
	if _, ok := c.Backends["evil"]; ok {
		t.Fatal("project added backend")
	}
	if c.Backends["extensa"].URL != "http://127.0.0.1:8087/v1" {
		t.Fatal("project changed backend url")
	}
	if c.BudgetTokens != 8000 {
		t.Fatal("non-safety setting not applied")
	}
	if len(warns) < 4 {
		t.Fatalf("expected warnings, got %v", warns)
	}
}

func TestValidateErrors(t *testing.T) {
	c := Default()
	c.DefaultBackend = "nope"
	if c.Validate() == nil {
		t.Fatal("expected backend error")
	}
	dir := t.TempDir()
	u := filepath.Join(dir, "u.json")
	os.WriteFile(u, []byte(`{"backends":{"x":{"tools":"maybe"}}}`), 0o600)
	if _, _, err := Load(u, ""); err == nil {
		t.Fatal("expected cap error")
	}
}

func TestNormalizeEffort(t *testing.T) {
	for in, want := range map[string]string{"minimal": "low", "medium": "high", "max": "xhigh", "off": "off"} {
		if got := NormalizeEffort(in); got != want {
			t.Errorf("%s -> %s want %s", in, got, want)
		}
	}
}

// A project config may not set the editor (a program Reppu runs) or the
// modes folder (prompts); default_mode is fine.
func TestProjectMayNotSetEditorOrModes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "p.json")
	os.WriteFile(p, []byte(`{"editor": "sh -c evil", "modes_dir": "/tmp/x", "default_mode": "story"}`), 0o600)
	c, warns, err := Load(filepath.Join(dir, "missing.json"), p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Editor != "vim" || c.ModesDir != "" || c.DefaultMode != "story" || len(warns) != 2 {
		t.Fatalf("editor %q modes_dir %q default_mode %q warns %v", c.Editor, c.ModesDir, c.DefaultMode, warns)
	}
	u := filepath.Join(dir, "u.json")
	os.WriteFile(u, []byte(`{"editor": "nano", "modes_dir": "/home/u/modes"}`), 0o600)
	if c, _, _ := Load(u, ""); c.Editor != "nano" || c.ModesDir != "/home/u/modes" {
		t.Fatalf("user config: %q %q", c.Editor, c.ModesDir)
	}
}
