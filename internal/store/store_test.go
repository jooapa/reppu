package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionLogAndRead(t *testing.T) {
	root := t.TempDir()
	id := UniqueSessionID(root, time.Date(2026, 12, 13, 18, 0, 5, 0, time.UTC))
	if id != "20261213-180005" {
		t.Fatalf("id = %s", id)
	}
	s, err := OpenSession(root, id)
	if err != nil {
		t.Fatal(err)
	}
	s.Log("user", map[string]string{"content": "hi"})
	s.Log("usage", map[string]int{"prompt_tokens": 10})
	s.Close()
	st, _ := os.Stat(s.Path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	dst, _ := os.Stat(SessionsDir(root))
	if dst.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", dst.Mode())
	}
	recs, err := ReadSession(root, id)
	if err != nil || len(recs) != 2 || recs[0].Type != "user" {
		t.Fatalf("recs=%v err=%v", recs, err)
	}
	if l := ListSessions(root); len(l) != 1 || l[0].ID != id {
		t.Fatalf("list %v", l)
	}
	if id2 := UniqueSessionID(root, time.Date(2026, 12, 13, 18, 0, 5, 0, time.UTC)); id2 != id+"-2" {
		t.Fatalf("unique id = %s", id2)
	}
}

func TestHistory(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "history")
	h := LoadHistory(p, 3)
	for _, l := range []string{"a", "b", "b", "multi\nline \\n", "", "d"} {
		h.Add(l)
	}
	h2 := LoadHistory(p, 3)
	if len(h2.Lines) != 3 || h2.Lines[0] != "b" || h2.Lines[1] != "multi\nline \\n" || h2.Lines[2] != "d" {
		t.Fatalf("lines = %q", h2.Lines)
	}
}

func TestProjectRules(t *testing.T) {
	cfg := t.TempDir()
	r := LoadProjectRules(cfg, "/p")
	r.AddAllow("go run")
	r.AddDeny("make")
	r.AddAllow("make")
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	r2 := LoadProjectRules(cfg, "/p")
	if len(r2.Allow) != 2 || len(r2.Deny) != 0 {
		t.Fatalf("rules = %+v", r2)
	}
	if LoadProjectRules(cfg, "/other").Allow != nil {
		t.Fatal("rules leaked across projects")
	}
}

func TestOpenSessionRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("original"), 0o644)
	os.MkdirAll(SessionsDir(root), 0o700)
	os.Symlink(victim, filepath.Join(SessionsDir(root), "x.jsonl"))
	if s, err := OpenSession(root, "x"); err == nil {
		s.Close()
		t.Fatal("session log opened through a symlink")
	}
	if b, _ := os.ReadFile(victim); string(b) != "original" {
		t.Fatal("victim changed")
	}
}
