package modes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// maxModeSize is the largest mode file Reppu reads or downloads.
const maxModeSize = 1 << 20

// fetchTimeout bounds a mode download.
var fetchTimeout = 20 * time.Second

// Fetch reads a mode file from a path or an http(s) URL. A github.com
// "blob" page URL is turned into its raw file. It returns the contents
// and the mode name the file suggests (its name without the suffix).
func Fetch(ctx context.Context, src string) ([]byte, string, error) {
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return fetchURL(ctx, src)
	}
	fi, err := os.Stat(src)
	if err != nil {
		return nil, "", err
	}
	if fi.IsDir() {
		return nil, "", fmt.Errorf("%s is a folder; give a %s file", src, Suffix)
	}
	if fi.Size() > maxModeSize {
		return nil, "", fmt.Errorf("%s is larger than 1 MB", src)
	}
	data, err := os.ReadFile(src)
	return data, NameFromFile(filepath.Base(src)), err
}

func fetchURL(ctx context.Context, src string) ([]byte, string, error) {
	u, err := url.Parse(src)
	if err != nil || u.Host == "" {
		return nil, "", fmt.Errorf("not a valid URL: %s", src)
	}
	u = githubRaw(u)
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "reppu")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s: %s", u, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxModeSize+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxModeSize {
		return nil, "", fmt.Errorf("%s is larger than 1 MB", u)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
		return nil, "", fmt.Errorf("%s is a web page, not a mode file (link to the raw file)", u)
	}
	return data, NameFromFile(path.Base(u.Path)), nil
}

// NameFromFile turns a file name into a mode name: the suffix (or .yaml,
// .yml) is dropped and the rest lowercased, with spaces as -.
func NameFromFile(file string) string {
	n := file
	for _, s := range []string{Suffix, ".yaml", ".yml"} {
		if strings.HasSuffix(n, s) {
			n = strings.TrimSuffix(n, s)
			break
		}
	}
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(n)), " ", "-")
}

// CheckName reports whether name can be a mode name.
func CheckName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("mode name %q: use lowercase letters, digits, - and _", name)
	}
	return nil
}

// Summary describes in a few lines what a mode can do, so the user knows
// before installing it.
func Summary(m *Mode) []string {
	var out []string
	desc := m.Description
	if desc == "" {
		desc = "(no description)"
	}
	out = append(out, m.Name+": "+desc)
	var cmds []string
	for _, c := range m.Commands {
		cmds = append(cmds, "/"+c.Name)
	}
	if len(cmds) > 0 {
		out = append(out, "commands: "+strings.Join(cmds, " "))
	} else {
		out = append(out, "commands: none (plain input only)")
	}
	var can []string
	if m.Agent {
		can = append(can, "runs as the coding agent: it can run commands and edit files in the project (each needs your approval unless allowed)")
	}
	writes, reads, edits := map[string]bool{}, map[string]bool{}, false
	m.walkSteps(func(s *Step) {
		if s.Write != nil {
			writes[s.Write.File] = true
		}
		if s.Read != nil {
			reads[s.Read.File] = true
		}
		if s.EditFile != "" {
			writes[s.EditFile] = true
			edits = true
		}
	})
	writes, reads = m.renderPaths(writes), m.renderPaths(reads)
	if len(writes) > 0 {
		can = append(can, "writes project files: "+strings.Join(sortedSet(writes), ", "))
	}
	if len(reads) > 0 {
		can = append(can, "reads project files: "+strings.Join(sortedSet(reads), ", "))
	}
	if edits {
		can = append(can, "opens files in your editor")
	}
	if m.State != nil {
		scope := "with the session"
		if m.State.Scope == "project" {
			scope = "for the project"
		}
		can = append(can, "saves its state in .reppu/ ("+scope+")")
	}
	if len(can) == 0 {
		can = append(can, "only talks to the model (no files, no commands)")
	}
	for _, c := range can {
		out = append(out, "  · "+c)
	}
	return out
}

// walkSteps calls fn for every step of the mode, nested ones included.
func (m *Mode) walkSteps(fn func(*Step)) {
	var walk func([]*Step)
	walk = func(steps []*Step) {
		for _, s := range steps {
			if s == nil {
				continue
			}
			fn(s)
			walk(s.Then)
			walk(s.Else)
		}
	}
	if m.Input != nil {
		walk(m.Input.Steps)
	}
	for _, c := range m.Commands {
		walk(c.Steps)
	}
	for _, k := range sortedKeys(m.Routines) {
		walk(m.Routines[k])
	}
}

func sortedSet(s map[string]bool) []string {
	var out []string
	for k := range s {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ErrExists is returned by Add when the mode file exists and replace is
// false.
var ErrExists = errors.New("a mode with this name exists")

// Add writes a mode file into dir as NAME.reppu.yaml, after checking that
// it loads. It returns the file's path.
func Add(dir, name string, data []byte, replace bool) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	if _, err := Parse(name, data); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name+Suffix)
	if _, err := os.Lstat(dst); err == nil && !replace {
		return dst, ErrExists
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return "", err
	}
	return dst, os.Rename(tmp.Name(), dst)
}

// Dir returns the modes folder for a config: modes_dir, else
// <config dir>/modes.
func Dir(modesDir, configDir string) string {
	if modesDir != "" {
		return modesDir
	}
	return filepath.Join(configDir, "modes")
}

// renderPaths fills in file names that are templates, using the mode's
// settings; a name that needs more than that is described.
func (m *Mode) renderPaths(set map[string]bool) map[string]bool {
	out := map[string]bool{}
	data := map[string]any{"settings": m.Settings, "mode": map[string]any{"name": m.Name, "description": m.Description},
		"state": map[string]any{}, "vars": map[string]any{}}
	for p := range set {
		if !strings.Contains(p, "{{") {
			out[p] = true
			continue
		}
		if r, err := m.Exec(p, data); err == nil && strings.TrimSpace(r) != "" && !strings.Contains(r, "{{") {
			out[strings.TrimSpace(r)] = true
		} else {
			out["(a file name the mode works out)"] = true
		}
	}
	return out
}

// githubRaw turns https://github.com/USER/REPO/blob/BRANCH/FILE into the
// raw file's URL; other URLs are returned as they are.
func githubRaw(u *url.URL) *url.URL {
	if u.Host != "github.com" {
		return u
	}
	parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 4)
	if len(parts) != 4 || parts[2] != "blob" {
		return u
	}
	return &url.URL{Scheme: "https", Host: "raw.githubusercontent.com", Path: "/" + parts[0] + "/" + parts[1] + "/" + parts[3]}
}
