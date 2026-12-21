package modes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tinyMode = `description: tiny test mode
state:
  scope: project
  init: {history: []}
settings:
  file: notes.md
templates:
  file: '{{.settings.file}}'
input:
  steps:
    - write: {file: '{{template "file" .}}', content: "{{.args}}"}
commands:
  - name: hello
    help: say hello
    steps:
      - info: hello
`

func TestFetchAndAdd(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "My Tiny.reppu.yaml")
	os.WriteFile(src, []byte(tinyMode), 0o600)
	data, name, err := Fetch(context.Background(), src)
	if err != nil || name != "my-tiny" {
		t.Fatalf("fetch: %v %q", err, name)
	}
	m, err := Parse(name, data)
	if err != nil {
		t.Fatal(err)
	}
	sum := strings.Join(Summary(m), "\n")
	for _, want := range []string{"tiny test mode", "/hello", "writes project files: notes.md", "for the project"} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary lacks %q:\n%s", want, sum)
		}
	}
	modes := filepath.Join(dir, "modes")
	p, err := Add(modes, name, data, false)
	if err != nil || filepath.Base(p) != "my-tiny.reppu.yaml" {
		t.Fatalf("add: %v %s", err, p)
	}
	if _, err := Add(modes, name, data, false); !errors.Is(err, ErrExists) {
		t.Fatalf("second add: %v", err)
	}
	if _, err := Add(modes, name, data, true); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if _, err := Add(modes, "broken", []byte("description: x\n"), false); err == nil {
		t.Fatal("a broken mode was installed")
	}
	if _, err := os.Stat(filepath.Join(modes, "broken.reppu.yaml")); err == nil {
		t.Fatal("broken file written")
	}
	if _, err := Add(modes, "Bad Name", data, false); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, err := Parse("add", data); err == nil {
		t.Fatal(`mode name "add" accepted`)
	}
}

func TestFetchURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m/story.reppu.yaml":
			w.Write([]byte(tinyMode))
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	data, name, err := Fetch(context.Background(), ts.URL+"/m/story.reppu.yaml")
	if err != nil || name != "story" || string(data) != tinyMode {
		t.Fatalf("fetch: %v %q", err, name)
	}
	if _, _, err := Fetch(context.Background(), ts.URL+"/page"); err == nil || !strings.Contains(err.Error(), "web page") {
		t.Fatalf("html: %v", err)
	}
	if _, _, err := Fetch(context.Background(), ts.URL+"/missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404: %v", err)
	}
}

func TestGithubRaw(t *testing.T) {
	u, _ := url.Parse("https://github.com/someone/modes/blob/main/sub/x.reppu.yaml")
	if got := githubRaw(u).String(); got != "https://raw.githubusercontent.com/someone/modes/main/sub/x.reppu.yaml" {
		t.Fatal(got)
	}
	u, _ = url.Parse("https://example.com/a/b/blob/c")
	if got := githubRaw(u).String(); got != "https://example.com/a/b/blob/c" {
		t.Fatal(got)
	}
}
