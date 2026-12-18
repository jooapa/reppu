package ctx

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Ignore is a .gitignore matcher supporting *, **, ?, [..], trailing /,
// leading / and ! negation.
type Ignore struct {
	rules []ignoreRule
}

type ignoreRule struct {
	re      *regexp.Regexp
	neg     bool
	dirOnly bool
}

// ParseIgnore parses .gitignore text. base is the directory (slash path,
// relative to the root, "" for the root) the file lives in.
func (ig *Ignore) Parse(base, text string) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimRight(line, " ")
		r := ignoreRule{}
		if strings.HasPrefix(line, "!") {
			r.neg = true
			line = line[1:]
		} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		g := globToRegex(line)
		prefix := ""
		if base != "" {
			prefix = regexp.QuoteMeta(base) + "/"
		}
		var expr string
		if anchored {
			expr = "^" + prefix + g + "$"
		} else {
			expr = "^" + prefix + "(?:.*/)?" + g + "$"
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			continue
		}
		r.re = re
		ig.rules = append(ig.rules, r)
	}
}

func globToRegex(g string) string {
	var sb strings.Builder
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			sb.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "/**") && i+3 == len(g):
			sb.WriteString("(?:/.*)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			sb.WriteString(".*")
			i++
		case c == '*':
			sb.WriteString("[^/]*")
		case c == '?':
			sb.WriteString("[^/]")
		case c == '[':
			j := strings.IndexByte(g[i:], ']')
			if j > 0 {
				cls := g[i+1 : i+j]
				if strings.HasPrefix(cls, "!") {
					cls = "^" + cls[1:]
				}
				sb.WriteString("[" + cls + "]")
				i += j
			} else {
				sb.WriteString(`\[`)
			}
		case c == '\\' && i+1 < len(g):
			sb.WriteString(regexp.QuoteMeta(string(g[i+1])))
			i++
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return sb.String()
}

// Match reports whether rel (slash path) is ignored.
func (ig *Ignore) Match(rel string, isDir bool) bool {
	ignored := false
	for _, r := range ig.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(rel) {
			ignored = !r.neg
		}
	}
	return ignored
}

var skipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "build": true, "dist": true, "target": true, ".reppu": true}

type fileSig struct {
	size int64
	mod  time.Time
}

// ProjectMap is a compact listing of project files and top-level symbols.
type ProjectMap struct {
	Text  string
	Files int
	sig   map[string]fileSig
}

type fileInfo struct {
	rel   string
	lines int
	syms  []string
	mod   time.Time
}

var (
	goFunc   = regexp.MustCompile(`^func (?:\(\w+ \*?\w+(?:\[[^\]]*\])?\) )?(\w+)`)
	goType   = regexp.MustCompile(`^type (\w+)`)
	pyDef    = regexp.MustCompile(`^(?:async )?(?:def|class) (\w+)`)
	jsFunc   = regexp.MustCompile(`^(?:export )?(?:default )?(?:async )?(?:function\*?|class) (\w+)`)
	jsConst  = regexp.MustCompile(`^export (?:const|let|var) (\w+)`)
	cFunc    = regexp.MustCompile(`^[A-Za-z_][\w\s\*&:<>,]*?\b([A-Za-z_]\w*(?:::\w+)?)\s*\([^;]*$`)
	cKeyword = regexp.MustCompile(`^(?:if|for|while|switch|return|else|do|case|typedef|static_assert|#)`)
)

func symbolsFor(rel string, data []byte) []string {
	ext := strings.ToLower(path.Ext(rel))
	var syms []string
	addSym := func(s string) {
		if len(syms) < 15 {
			syms = append(syms, s)
		} else if len(syms) == 15 {
			syms = append(syms, "…")
		}
	}
	if ext == ".json" {
		if len(data) > 256<<10 {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		tok, err := dec.Token()
		if err != nil || tok != json.Delim('{') {
			return nil
		}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				break
			}
			if ks, ok := k.(string); ok {
				addSym(ks)
			}
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				break
			}
		}
		return syms
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch ext {
		case ".go":
			if m := goFunc.FindStringSubmatch(line); m != nil {
				addSym(m[1] + "()")
			} else if m := goType.FindStringSubmatch(line); m != nil {
				addSym("type " + m[1])
			}
		case ".py":
			if m := pyDef.FindStringSubmatch(line); m != nil {
				addSym(m[1])
			}
		case ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs":
			if m := jsFunc.FindStringSubmatch(line); m != nil {
				addSym(m[1])
			} else if m := jsConst.FindStringSubmatch(line); m != nil {
				addSym(m[1])
			}
		case ".c", ".h", ".cc", ".cpp", ".hpp", ".cxx", ".hh", ".cu":
			if line == "" || line[0] == ' ' || line[0] == '\t' || cKeyword.MatchString(line) {
				continue
			}
			if m := cFunc.FindStringSubmatch(line); m != nil {
				addSym(m[1] + "()")
			}
		}
	}
	return syms
}

const mapTokenCap = 1200

// BuildMap walks root and builds the project map.
func BuildMap(root string) *ProjectMap {
	pm := &ProjectMap{sig: map[string]fileSig{}}
	ig := &Ignore{}
	if data, err := os.ReadFile(filepath.Join(root, ".gitignore")); err == nil {
		ig.Parse("", string(data))
	}
	var files []fileInfo
	const maxFiles = 5000
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] || ig.Match(rel, true) {
				return fs.SkipDir
			}
			if data, err := os.ReadFile(filepath.Join(p, ".gitignore")); err == nil {
				ig.Parse(rel, string(data))
			}
			return nil
		}
		if !d.Type().IsRegular() || ig.Match(rel, false) || len(files) >= maxFiles {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		pm.sig[rel] = fileSig{info.Size(), info.ModTime()}
		if info.Size() > 2<<20 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
			return nil
		}
		lines := bytes.Count(data, []byte("\n"))
		if len(data) > 0 && data[len(data)-1] != '\n' {
			lines++
		}
		files = append(files, fileInfo{rel: rel, lines: lines, syms: symbolsFor(rel, data), mod: info.ModTime()})
		return nil
	})
	pm.Files = len(files)
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	full := renderFull(files)
	if rawTokens(len(full)) <= mapTokenCap {
		pm.Text = full
		return pm
	}
	pm.Text = renderCompact(files)
	return pm
}

func fileLine(f fileInfo) string {
	s := fmt.Sprintf("%s (%d lines)", f.rel, f.lines)
	if len(f.syms) > 0 {
		s += ": " + strings.Join(f.syms, ", ")
	}
	return s
}

func renderFull(files []fileInfo) string {
	if len(files) == 0 {
		return "(empty project)"
	}
	var sb strings.Builder
	for _, f := range files {
		sb.WriteString(fileLine(f))
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

func renderCompact(files []fileInfo) string {
	dirs := map[string]int{}
	for _, f := range files {
		d := path.Dir(f.rel)
		dirs[d]++
	}
	var sb strings.Builder
	sb.WriteString("Directories (file counts):\n")
	for _, d := range SortedKeys(dirs) {
		fmt.Fprintf(&sb, "%s/ %d\n", d, dirs[d])
	}
	recent := append([]fileInfo(nil), files...)
	sort.SliceStable(recent, func(i, j int) bool {
		if recent[i].mod.Equal(recent[j].mod) {
			return recent[i].rel < recent[j].rel
		}
		return recent[i].mod.After(recent[j].mod)
	})
	if len(recent) > 30 {
		recent = recent[:30]
	}
	sort.Slice(recent, func(i, j int) bool { return recent[i].rel < recent[j].rel })
	sb.WriteString("Recently modified files:\n")
	for _, f := range recent {
		sb.WriteString(fileLine(f))
		sb.WriteByte('\n')
	}
	out := strings.TrimRight(sb.String(), "\n")
	maxBytes := int(mapTokenCap * 3.6)
	if len(out) > maxBytes {
		cut := strings.LastIndexByte(out[:maxBytes], '\n')
		if cut < 0 {
			cut = maxBytes
		}
		out = out[:cut] + "\n…"
	}
	return out
}

// ChangedFraction returns the share of files added, removed or modified
// since the map was built.
func (pm *ProjectMap) ChangedFraction(root string) float64 {
	now := BuildSig(root)
	changed := 0
	for rel, s := range pm.sig {
		n, ok := now[rel]
		if !ok || n.size != s.size || !n.mod.Equal(s.mod) {
			changed++
		}
	}
	for rel := range now {
		if _, ok := pm.sig[rel]; !ok {
			changed++
		}
	}
	base := max(len(pm.sig), 1)
	return float64(changed) / float64(base)
}

// Fingerprint summarizes the size and mtime of every mapped file. It
// changes when a command adds, removes or modifies project files.
func Fingerprint(root string) string {
	sig := BuildSig(root)
	h := sha256.New()
	for _, rel := range SortedKeys(sig) {
		s := sig[rel]
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", rel, s.size, s.mod.UnixNano())
	}
	return string(h.Sum(nil))
}

// BuildSig returns size/mtime for every mapped file (cheap: no reads).
func BuildSig(root string) map[string]fileSig {
	sig := map[string]fileSig{}
	ig := &Ignore{}
	if data, err := os.ReadFile(filepath.Join(root, ".gitignore")); err == nil {
		ig.Parse("", string(data))
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] || ig.Match(rel, true) {
				return fs.SkipDir
			}
			if data, err := os.ReadFile(filepath.Join(p, ".gitignore")); err == nil {
				ig.Parse(rel, string(data))
			}
			return nil
		}
		if !d.Type().IsRegular() || ig.Match(rel, false) || len(sig) >= 5000 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			sig[rel] = fileSig{info.Size(), info.ModTime()}
		}
		return nil
	})
	return sig
}
