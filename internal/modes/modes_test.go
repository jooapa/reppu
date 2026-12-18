package modes

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultsParse(t *testing.T) {
	set := Defaults()
	if got := strings.Join(set.Names(), ","); got != "vanilla" {
		t.Fatalf("built-in modes %s, want only vanilla", got)
	}
	if set.Get("vanilla").UsesMemory() {
		t.Fatal("memory flags")
	}
	if got := set.Get("vanilla").Render("system", nil); got != "" {
		t.Fatalf("vanilla system %q", got)
	}
}

const minimal = "input:\n  steps:\n    - print: hi\n"

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"engine: chat\n" + minimal:                                  "engine",
		"typo: 1\n" + minimal:                                       "typo",
		"description: x\n":                                          "input: is missing",
		"templates: {system: \"{{.x\"}\n" + minimal:                 "templates.system",
		"effort: max\n" + minimal:                                   "effort must be",
		"effort: auto\n" + minimal:                                  "agent modes only",
		minimal + "commands: [{name: mode, steps: [{print: x}]}]\n": "built-in",
		minimal + "commands: [{name: a, steps: [{print: x}]}, {name: a, steps: [{print: y}]}]\n": "twice",
		"state: {file: ../x}\n" + minimal:               "plain file name",
		"state: {scope: world}\n" + minimal:             "scope",
		minimal + "commands: [{name: a, bad: 1}]\n":     "bad",
		"input:\n  steps:\n    - {print: a, info: b}\n": "one action",
		"input:\n  steps:\n    - print: \"{{.x\"\n":     "input",
		"input:\n  steps:\n    - call: nope\n":          "nope",
		"input:\n  steps:\n    - agent: task\n":         "agent",
		"input:\n  steps:\n    - set: {Bad-Path: x}\n":  "Bad-Path",
		"input:\n  steps:\n    - nosuchstep: x\n":       "nosuchstep",
		"": "empty",
	}
	for in, want := range cases {
		_, err := Parse("m", []byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
	if _, err := Parse("Bad Name", []byte(minimal)); err == nil {
		t.Error("bad name accepted")
	}
	if _, err := Parse("m", []byte("agent: true\neffort: auto\ninput:\n  steps:\n    - agent: task\n")); err != nil {
		t.Errorf("agent mode: %v", err)
	}
}

func TestRenderMissingIsEmpty(t *testing.T) {
	m, err := Parse("m", []byte("templates:\n  system: \"a{{.nope}}b{{if .x}}X{{end}}\"\n"+minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Render("system", map[string]string{}); got != "ab" {
		t.Fatalf("got %q", got)
	}
}

func TestInstallAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "modes")
	wrote, err := Install(dir)
	if err != nil || !wrote {
		t.Fatalf("install %v %v", wrote, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "vanilla.reppu.yaml" {
		t.Fatalf("installed %v, want only vanilla", ents)
	}
	// A second install leaves the user's folder alone.
	if err := os.Remove(filepath.Join(dir, "vanilla.reppu.yaml")); err != nil {
		t.Fatal(err)
	}
	if wrote, err := Install(dir); err != nil || wrote {
		t.Fatalf("second install %v %v", wrote, err)
	}
	os.WriteFile(filepath.Join(dir, "broken.reppu.yaml"), []byte("input: [\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "pirate.reppu.yaml"), []byte("templates:\n  system: Talk like a pirate.\n"+minimal), 0o600)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	set, warns := Load(dir)
	if len(warns) != 1 || !strings.Contains(warns[0], "broken") {
		t.Fatalf("warns %v", warns)
	}
	if set.Get("pirate") == nil || set.Get("vanilla") == nil {
		t.Fatalf("modes %v", set.Names())
	}
	if set.Get("pirate").Path == "" || set.Get("vanilla").Path != "" {
		t.Fatal("paths")
	}
	// A missing folder gives the built-ins.
	set, warns = Load(filepath.Join(t.TempDir(), "none"))
	if len(warns) != 0 || strings.Join(set.Names(), ",") != "vanilla" {
		t.Fatalf("missing dir: %v %v", set.Names(), warns)
	}
}

func TestUpgradeReplacesOnlyUneditedFiles(t *testing.T) {
	// pretend adds an earlier version of file to previous for this test.
	pretend := func(file, data string) {
		sum := sha256.Sum256([]byte(data))
		saved := previous[file]
		previous[file] = append(slices.Clone(saved), hex.EncodeToString(sum[:]))
		t.Cleanup(func() { previous[file] = saved })
	}
	old := "# vanilla v0\n"
	pretend("vanilla.reppu.yaml", old)
	// A mode that moved out of the built-ins is the user's now, even unedited.
	movedOld := "# chat v0\n"
	pretend("chat.reppu.yaml", movedOld)
	// A retired built-in: removed when unedited, kept when edited.
	dialogueV2 := "796143927d25d8607e9588a11f2526f8eb89ed6fa97418a9729105a42abdd792"
	if !slices.Contains(previous["dialogue.reppu.yaml"], dialogueV2) {
		t.Fatal("the last dialogue version is not listed")
	}
	oldDialogue := "engine: dialogue\n"
	pretend("dialogue.reppu.yaml", oldDialogue)

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vanilla.reppu.yaml"), []byte(old), 0o600)
	os.WriteFile(filepath.Join(dir, "chat.reppu.yaml"), []byte(movedOld), 0o600)
	os.WriteFile(filepath.Join(dir, "dialogue.reppu.yaml"), []byte(oldDialogue), 0o600)
	up, gone, err := Upgrade(dir)
	if err != nil || len(up) != 1 || up[0] != "vanilla.reppu.yaml" || len(gone) != 1 || gone[0] != "dialogue.reppu.yaml" {
		t.Fatalf("upgraded %v removed %v %v", up, gone, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "vanilla.reppu.yaml")); string(got) != string(DefaultFiles()["vanilla.reppu.yaml"]) {
		t.Fatal("unedited file not replaced")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "chat.reppu.yaml")); string(got) != movedOld {
		t.Fatal("a mode that is no longer built in was changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "dialogue.reppu.yaml")); err == nil {
		t.Fatal("unedited retired mode kept")
	}
	os.WriteFile(filepath.Join(dir, "dialogue.reppu.yaml"), []byte("# mine\n"), 0o600)
	if _, gone, _ := Upgrade(dir); len(gone) != 0 {
		t.Fatal("edited retired mode removed")
	}

	// An edited built-in stays; a deleted one does not come back.
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, "vanilla.reppu.yaml"), []byte("# mine\n"), 0o600)
	if up, gone, _ := Upgrade(dir); len(up)+len(gone) != 0 {
		t.Fatalf("edited file changed: %v %v", up, gone)
	}
	dir = t.TempDir()
	Upgrade(dir)
	if _, err := os.Stat(filepath.Join(dir, "vanilla.reppu.yaml")); err == nil {
		t.Fatal("a deleted built-in came back")
	}
}

// Every earlier built-in is listed, so users who never edited a file get
// the new version; the current version must not be listed (no rewrite loop).
func TestPreviousHashesAreOld(t *testing.T) {
	for file, data := range DefaultFiles() {
		sum := sha256.Sum256(data)
		for _, h := range previous[file] {
			if h == hex.EncodeToString(sum[:]) {
				t.Errorf("%s: the current version is listed as previous", file)
			}
		}
		if len(previous[file]) == 0 && !slices.Contains(slices.Collect(maps.Values(renamed)), file) {
			t.Errorf("%s: no previous versions listed", file)
		}
	}
}

// A renamed built-in: an unedited old file becomes the new one, an edited
// one stays as the user's own mode.
func TestUpgradeRenamesUneditedFiles(t *testing.T) {
	oldRoleplay := "# roleplay v1\n"
	sum := sha256.Sum256([]byte(oldRoleplay))
	saved := previous["roleplay.reppu.yaml"]
	previous["roleplay.reppu.yaml"] = append(slices.Clone(saved), hex.EncodeToString(sum[:]))
	defer func() { previous["roleplay.reppu.yaml"] = saved }()
	if len(saved) < 3 {
		t.Fatal("the roleplay versions are not all listed")
	}

	// larp is no longer built in: roleplay is left alone, and no empty
	// larp file appears.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "roleplay.reppu.yaml"), []byte(oldRoleplay), 0o600)
	if up, gone, err := Upgrade(dir); err != nil || len(up)+len(gone) != 0 {
		t.Fatalf("upgraded %v removed %v %v", up, gone, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "larp.reppu.yaml")); err == nil {
		t.Fatal("larp written although it is not built in")
	}

	// The rename itself, with a built-in as the new name.
	savedRenamed := renamed["roleplay.reppu.yaml"]
	renamed["roleplay.reppu.yaml"] = "vanilla.reppu.yaml"
	defer func() { renamed["roleplay.reppu.yaml"] = savedRenamed }()
	up, _, err := Upgrade(dir)
	if err != nil || !slices.Contains(up, "roleplay.reppu.yaml -> vanilla.reppu.yaml") {
		t.Fatalf("upgraded %v %v", up, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "vanilla.reppu.yaml")); string(got) != string(DefaultFiles()["vanilla.reppu.yaml"]) {
		t.Fatal("new file not written")
	}
	if _, err := os.Stat(filepath.Join(dir, "roleplay.reppu.yaml")); err == nil {
		t.Fatal("the old file was kept")
	}

	// Edited: kept, and the new file is not added.
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, "roleplay.reppu.yaml"), []byte("# mine\n"), 0o600)
	if up, gone, _ := Upgrade(dir); len(up)+len(gone) != 0 {
		t.Fatalf("edited file changed: %v %v", up, gone)
	}
	if _, err := os.Stat(filepath.Join(dir, "vanilla.reppu.yaml")); err == nil {
		t.Fatal("new file added next to an edited roleplay")
	}

	// Unedited, but the new name is already there: the old copy goes.
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, "roleplay.reppu.yaml"), []byte(oldRoleplay), 0o600)
	os.WriteFile(filepath.Join(dir, "vanilla.reppu.yaml"), []byte("# mine\n"), 0o600)
	if _, gone, _ := Upgrade(dir); !slices.Contains(gone, "roleplay.reppu.yaml") {
		t.Fatalf("removed %v", gone)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "vanilla.reppu.yaml")); string(got) != "# mine\n" {
		t.Fatal("an existing file was overwritten")
	}
}
