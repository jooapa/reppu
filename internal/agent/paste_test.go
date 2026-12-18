package agent

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reppu/internal/llm"
	"reppu/internal/llm/fakeserver"
)

func TestPasteClipboard(t *testing.T) {
	old := clipboard
	t.Cleanup(func() { clipboard = old })
	var clip map[string]string
	clipboard = func(typ string) ([]byte, error) {
		if typ == "" {
			l := ""
			for k := range clip {
				l += k + "\n"
			}
			return []byte(l), nil
		}
		if v, ok := clip[typ]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("no such type")
	}
	png := "\x89PNG\r\n\x1a\n0000"
	h := newHarness(t, hopt{tools: true}, fakeserver.Response{Content: "A cat."})

	clip = map[string]string{"image/png": png, "text/html": "<img>"}
	ins, msg := h.app.pasteClipboard()
	if msg != "" || llm.CountImages(ins) != 1 || !strings.HasPrefix(ins, "[image: pasted #") {
		t.Fatalf("%q %q", ins, msg)
	}
	if err := h.run(ins + "what is it?"); err != nil {
		t.Fatal(err)
	}
	if body, _ := json.Marshal(h.srv.Last()); !strings.Contains(string(body), "data:image/png;base64,") {
		t.Fatalf("not sent: %s", body)
	}

	// An image file copied in a file manager; other files stay text.
	dir := t.TempDir()
	f := filepath.Join(dir, "my cat.png")
	os.WriteFile(f, []byte(png), 0o600)
	clip = map[string]string{"text/uri-list": (&url.URL{Scheme: "file", Path: f}).String() + "\r\n", "text/plain": f}
	if ins, _ = h.app.pasteClipboard(); !strings.HasPrefix(ins, "[image: my cat.png #") {
		t.Fatalf("copied file: %q", ins)
	}
	txt := filepath.Join(dir, "a.txt")
	os.WriteFile(txt, []byte("private"), 0o600)
	clip = map[string]string{"text/uri-list": "file://" + txt, "text/plain": txt}
	if ins, _ = h.app.pasteClipboard(); ins != txt {
		t.Fatalf("a text file must paste as its name: %q", ins)
	}

	clip = map[string]string{"image/png": "junk"}
	if ins, msg = h.app.pasteClipboard(); ins != "" || !strings.Contains(msg, "not a PNG") {
		t.Fatalf("%q %q", ins, msg)
	}
	h.app.Env.NoImages = true
	clip = map[string]string{"image/png": png}
	if ins, msg = h.app.pasteClipboard(); ins != "" || !strings.Contains(msg, "cannot see images") {
		t.Fatalf("%q %q", ins, msg)
	}
}
