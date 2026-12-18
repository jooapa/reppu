// Package modestest gives tests the modes that are kept outside Reppu
// (chat, code, larp, story). They are not part of Reppu: tests find them in
// $REPPU_MODES_DIR, or else ~/reppu-modes, and skip when they are missing.
// Only tests import this package, so it never ends up in the binary.
package modestest

import (
	"os"
	"path/filepath"
	"testing"

	"reppu/internal/modes"
)

// Dir returns the folder with the extra modes, or skips the test.
func Dir(t testing.TB) string {
	t.Helper()
	dir := os.Getenv("REPPU_MODES_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "reppu-modes")
	}
	if _, err := os.Stat(filepath.Join(dir, "code"+modes.Suffix)); err != nil {
		t.Skipf("needs the extra modes in %s (or set REPPU_MODES_DIR)", dir)
	}
	return dir
}

// File returns one mode file from the folder.
func File(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(Dir(t), name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Install copies every mode in the folder into dir, as a user would.
func Install(t testing.TB, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if filepath.Ext(e.Name()) != ".yaml" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), File(t, e.Name()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Set returns the folder's modes plus the built-in vanilla, loaded from a
// private copy so a test may change the files.
func Set(t testing.TB) *modes.Set {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "modes")
	Install(t, dir)
	set, warns := modes.Load(dir)
	if len(warns) > 0 {
		t.Fatalf("modes: %v", warns)
	}
	return set
}
