package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"reppu/internal/llm"
	"reppu/internal/tools"
)

// clipboard runs the desktop's clipboard tool: the offered types for
// typ == "", else the content of that type (tests replace it).
var clipboard = func(typ string) ([]byte, error) {
	var args []string
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "":
		args = []string{"wl-paste", "--no-newline", "--type", typ}
		if typ == "" {
			args = []string{"wl-paste", "--list-types"}
		}
	case os.Getenv("DISPLAY") != "":
		if typ == "" {
			typ = "TARGETS"
		}
		args = []string{"xclip", "-selection", "clipboard", "-o", "-t", typ}
	default:
		return nil, errors.New("no desktop clipboard here")
	}
	if _, err := exec.LookPath(args[0]); err != nil {
		return nil, errors.New("pasting needs " + args[0] + " (package wl-clipboard or xclip)")
	}
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, args[0], args[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(out, tools.MaxImageBytes+1))
	if len(data) > tools.MaxImageBytes {
		cancel() // too large: do not wait for the rest
	}
	if err := cmd.Wait(); err != nil && len(data) <= tools.MaxImageBytes {
		return nil, errors.New("the clipboard is empty")
	}
	return data, rerr
}

// pasteClipboard is Ctrl+V: it returns the text to insert, which for an
// image (or one copied image file) is its marker, or a message for the user.
func (app *App) pasteClipboard() (insert, msg string) {
	list, err := clipboard("")
	if err != nil {
		return "", err.Error()
	}
	has := map[string]bool{}
	for _, t := range strings.Fields(string(list)) {
		has[t] = true
	}
	image := func(name string, data []byte) (string, string) {
		marker, err := app.Env.StoreImage(name, data)
		if err != nil {
			return "", "image not pasted: " + err.Error()
		}
		return marker + " ", ""
	}
	if has["text/uri-list"] {
		if data, err := clipboard("text/uri-list"); err == nil {
			if path := imageFile(string(data)); path != "" {
				data, err := os.ReadFile(path)
				if err != nil {
					return "", err.Error()
				}
				return image(filepath.Base(path), data)
			}
		}
	}
	for _, t := range []string{"image/png", "image/jpeg", "image/webp", "image/bmp", "image/gif"} {
		if has[t] {
			data, err := clipboard(t)
			if err != nil {
				return "", err.Error()
			}
			return image("pasted", data)
		}
	}
	for _, t := range []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"} {
		if has[t] {
			data, err := clipboard(t)
			if err != nil {
				return "", err.Error()
			}
			return strings.ToValidUTF8(string(data), ""), ""
		}
	}
	return "", "there is no image or text in the clipboard"
}

// imageFile returns the path when a copied file list is exactly one local
// image file of a reasonable size.
func imageFile(list string) string {
	path := ""
	for _, l := range strings.Split(list, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		u, err := url.Parse(l)
		if err != nil || u.Scheme != "file" || path != "" {
			return ""
		}
		path = u.Path
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > tools.MaxImageBytes {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var head bytes.Buffer
	_, _ = io.CopyN(&head, f, 512)
	if llm.ImageTypes[http.DetectContentType(head.Bytes())] == "" {
		return ""
	}
	return path
}
