package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMentions(t *testing.T) {
	got := strings.Join(Mentions("fix @a.go and @dir/b.go, also @a.go; mail me@example.com"), "|")
	if got != "a.go|dir/b.go" {
		t.Fatalf("got %q", got)
	}
	if got := strings.Join(Mentions(`see @"my pic.png", and @b.png`), "|"); got != "my pic.png|b.png" {
		t.Fatalf("quoted: got %q", got)
	}
}

func TestAttachFiles(t *testing.T) {
	e, _ := newEnv(t)
	root := e.Paths.Root
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600)
	os.MkdirAll(filepath.Join(root, "pkg"), 0o700)
	os.WriteFile(filepath.Join(root, "pkg", "x.go"), []byte("package pkg\n"), 0o600)
	os.WriteFile(filepath.Join(root, "bin.dat"), []byte{0, 1, 2, 3}, 0o600)
	os.WriteFile(filepath.Join(root, ".env"), []byte("KEY=sk-abcdefghijklmnopqrstuvwxyz123456\n"), 0o600)

	att, notes := e.AttachFiles("look at @main.go, @pkg/ @bin.dat @missing.go @../etc/passwd @.env")
	if !strings.Contains(att, "### main.go (3 lines)") || !strings.Contains(att, "     3\tfunc main() {}") {
		t.Fatalf("main.go not attached with numbered lines:\n%s", att)
	}
	if !strings.Contains(att, "### pkg/ (directory, 1 entries)") {
		t.Fatalf("directory listing missing:\n%s", att)
	}
	if strings.Contains(att, "sk-abcdefghijklmnopqrstuvwxyz123456") {
		t.Fatal("secret token not redacted")
	}
	all := strings.Join(notes, "\n")
	for _, want := range []string{"attached main.go (3 lines)", "@bin.dat: binary", "@missing.go: no such file", "@../etc/passwd: path outside project", "may contain secrets"} {
		if !strings.Contains(all, want) {
			t.Errorf("notes missing %q:\n%s", want, all)
		}
	}
	if _, ok := e.Files.Files["main.go"]; !ok {
		t.Error("attached file not recorded in the file table")
	}
	if att2, notes2 := e.AttachFiles("no mentions here"); att2 != "" || len(notes2) != 0 {
		t.Fatalf("unexpected attach: %q %v", att2, notes2)
	}
}

func TestAttachLargeFileIsCut(t *testing.T) {
	e, _ := newEnv(t)
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString("line\n")
	}
	os.WriteFile(filepath.Join(e.Paths.Root, "big.txt"), []byte(sb.String()), 0o600)
	att, notes := e.AttachFiles("@big.txt")
	if !strings.Contains(att, "lines 1-600 of 1000") || !strings.Contains(notes[0], "first 600 of 1000") {
		t.Fatalf("big file not cut: %q / %v", att[:80], notes)
	}
}
