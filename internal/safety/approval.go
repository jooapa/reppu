package safety

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Decision is the outcome of a command approval check.
type Decision int

// Decisions.
const (
	Allow Decision = iota // run without asking
	Ask                   // ask the user
	Deny                  // refuse without asking
)

func (d Decision) String() string {
	return [...]string{"allow", "ask", "deny"}[d]
}

// Policy decides whether a command may run.
type Policy struct {
	Root      string
	Allow     []string // user allowlist + project [a]lways entries
	AlwaysAsk []string
	Deny      []string // project /deny entries
}

// Verdict explains a decision.
type Verdict struct {
	Decision Decision
	Reason   string
	// Suggest is the pattern an [a]lways answer would add.
	Suggest string
}

// Check decides how to treat cmd.
//
// The parser is a model of bash, not bash itself. Wherever it cannot be sure
// what bash will do (here-documents, ANSI-C quoting, unbalanced quotes,
// arithmetic on names, variable assignments that change how later programs
// run) the answer is Ask, never Allow.
func (p *Policy) Check(cmd string) Verdict {
	stripped, heredoc := stripHeredocs(cmd)
	if heredoc != "" {
		stripped = cmd // deny rules still see the whole text
	}
	parts := SplitCommand(stripped)
	if len(parts) == 0 {
		return Verdict{Decision: Ask, Reason: "empty command"}
	}
	suggest := ""
	if ws := Words(parts[0]); len(ws) > 0 {
		suggest = SuggestPattern(ws)
	}
	for _, part := range parts {
		// Deny rules see the parsed command words and the raw words, so a
		// part the parser gives up on (a function definition) is still
		// matched.
		for _, ws := range append([][]string{Words(part)}, rawCommands(part)...) {
			if len(ws) == 0 {
				continue
			}
			for _, d := range p.Deny {
				if matchPattern(d, ws, false) {
					return Verdict{Decision: Deny, Reason: "denied by rule " + quote(d), Suggest: suggest}
				}
			}
		}
	}
	if heredoc != "" {
		return Verdict{Decision: Ask, Reason: heredoc, Suggest: suggest}
	}
	if r := syntaxHazard(stripped); r != "" {
		return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
	}
	for _, part := range parts {
		if _, _, r := parseCommand(part); r != "" {
			return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
		}
	}
	root := p.Root
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	for _, part := range parts {
		ws := Words(part)
		for _, a := range p.AlwaysAsk {
			if len(ws) > 0 && matchPattern(a, ws, false) {
				return Verdict{Decision: Ask, Reason: quote(a) + " always needs approval", Suggest: suggest}
			}
		}
		// Redirections are checked even when a part has no command word:
		// "> ~/.bashrc" alone truncates a file, "$(< .env)" reads one.
		if r := writeProblem(root, part); r != "" {
			return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
		}
		if r := readProblem(root, part); r != "" {
			return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
		}
		if r := assignmentProblem(part); r != "" {
			return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
		}
	}
	for _, part := range parts {
		ws := Words(part)
		if len(ws) == 0 {
			continue
		}
		ok := false
		for _, a := range p.Allow {
			if matchPattern(a, ws, true) {
				ok = true
				break
			}
		}
		if !ok {
			return Verdict{Decision: Ask, Reason: quote(strings.Join(ws[:min(2, len(ws))], " ")) + " is not allowlisted", Suggest: suggest}
		}
		if r := dangerousArgs(ws); r != "" {
			return Verdict{Decision: Ask, Reason: r, Suggest: suggest}
		}
	}
	return Verdict{Decision: Allow, Reason: "allowlisted"}
}

func quote(s string) string { return "\"" + s + "\"" }

// SuggestPattern is the pattern an [a]lways answer adds: the first word, or
// the first two words when the second is a subcommand (no leading dash).
func SuggestPattern(ws []string) string {
	if len(ws) >= 2 && !strings.HasPrefix(ws[1], "-") && !strings.ContainsAny(ws[1], "/.=$") {
		return ws[0] + " " + ws[1]
	}
	return ws[0]
}

// matchPattern matches a word-prefix pattern ("go build") against words.
// A trailing "*" word matches anything that follows.
func matchPattern(pattern string, ws []string, strict bool) bool {
	pw := strings.Fields(pattern)
	if len(pw) == 0 || len(pw) > len(ws) {
		return false
	}
	for i, w := range pw {
		if w == "*" {
			return true
		}
		cand := ws[i]
		if i == 0 && w != cand {
			// /bin/rm counts as rm for ask/deny rules. For allow rules only
			// system directories count, so ./ls is not "ls".
			base := filepath.Base(cand)
			dir := filepath.Dir(cand)
			if !strict || dir == "/bin" || dir == "/usr/bin" || dir == "/usr/local/bin" {
				cand = base
			}
		}
		if w != cand {
			return false
		}
	}
	return true
}

// dangerousArgs flags allowlisted programs used in a way that can modify or
// execute things beyond their usual read-only role.
func dangerousArgs(ws []string) string {
	prog := filepath.Base(ws[0])
	for _, w := range ws[1:] {
		switch prog {
		case "find":
			if w == "-exec" || w == "-execdir" || w == "-delete" || w == "-ok" || w == "-okdir" || strings.HasPrefix(w, "-fprint") || w == "-fls" {
				return "find " + w + " needs approval"
			}
		case "git":
			if strings.HasPrefix(w, "--output") || strings.HasPrefix(w, "--ext-diff") {
				return "git " + w + " needs approval"
			}
		case "go":
			// Flags are normalised: -exec, --exec, -exec=prog, --exec=prog.
			name, _, _ := strings.Cut(strings.TrimLeft(w, "-"), "=")
			if strings.HasPrefix(w, "-") && (name == "exec" || name == "toolexec" || name == "vettool" || name == "overlay") {
				return "go " + w + " needs approval"
			}
		case "rg":
			if strings.HasPrefix(w, "--pre") && !strings.HasPrefix(w, "--pretty") {
				return "rg --pre needs approval"
			}
		case "gofmt":
			if w == "-w" {
				return ""
			}
		}
	}
	return ""
}

// ---- shell syntax the splitter does not model ----

// syntaxHazard returns a reason when cmd uses shell syntax whose effect the
// splitter cannot model faithfully, or "". Quotes are tracked the way bash
// tracks them; the check runs on the whole command line.
func syntaxHazard(cmd string) string {
	rs := []rune(cmd)
	inS, inD := false, false
	ticks := 0
	wordStart := true
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		var next rune
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		if inS {
			if c == '\'' {
				inS = false
			}
			continue
		}
		if c == '\\' {
			i++
			wordStart = false
			continue
		}
		if c == '`' {
			ticks++
			wordStart = false
			continue
		}
		if c == '$' {
			switch {
			case next == '\'' && !inD:
				return "ANSI-C quoting ($'…') needs approval"
			case next == '[':
				return "$[…] arithmetic needs approval"
			case next == '(' && i+2 < len(rs) && rs[i+2] == '(':
				end := matchParen(rs, i+1)
				if end >= len(rs) {
					return "unbalanced $( needs approval"
				}
				if isArith(rs, i) {
					in := matchParen(rs, i+2)
					if !plainArith(string(rs[i+3 : in])) {
						return "arithmetic expansion with names or substitutions needs approval"
					}
					i = end
					wordStart = false
					continue
				}
				// "$((cmd) )" is a command substitution of a subshell;
				// SplitCommand extracts and checks it.
			case next == '(':
				if matchParen(rs, i+1) >= len(rs) {
					return "unbalanced $( needs approval"
				}
			}
		}
		if inD {
			if c == '"' {
				inD = false
			}
			continue
		}
		switch c {
		case '\'':
			inS = true
		case '"':
			inD = true
		case '(':
			if next == '(' {
				end := matchParen(rs, i)
				in := matchParen(rs, i+1)
				if end < len(rs) && in == end-1 && !plainArith(string(rs[i+2:in])) {
					return "arithmetic with names or substitutions needs approval"
				}
			}
		case '#':
			if wordStart {
				for i+1 < len(rs) && rs[i+1] != '\n' {
					i++
				}
				continue
			}
		}
		wordStart = strings.ContainsRune(" \t\n;&|()<>", c)
	}
	switch {
	case inS || inD:
		return "unbalanced quotes need approval"
	case ticks%2 != 0:
		return "unbalanced backquotes need approval"
	}
	return ""
}

// stripHeredocs removes here-document bodies from cmd, so the rest can be
// split like any command line, and returns a reason to ask when a body is
// not plain data: an unterminated document, or substitutions in the body of
// one with an unquoted delimiter (bash expands those; with a quoted
// delimiter the body is literal).
func stripHeredocs(cmd string) (string, string) {
	type doc struct {
		delim        string
		quoted, dash bool
	}
	rs := []rune(cmd)
	out := make([]rune, 0, len(rs))
	var pending []doc
	inS, inD := false, false
	wordStart := true
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if inS {
			out = append(out, c)
			if c == '\'' {
				inS = false
			}
			continue
		}
		if c == '\\' && i+1 < len(rs) {
			out = append(out, c, rs[i+1])
			i++
			wordStart = false
			continue
		}
		if c == '$' && isArith(rs, i) {
			end := matchParen(rs, i+1)
			out = append(out, rs[i:end+1]...)
			i = end
			wordStart = false
			continue
		}
		if inD {
			out = append(out, c)
			if c == '"' {
				inD = false
			}
			continue
		}
		switch {
		case c == '\'':
			inS = true
		case c == '"':
			inD = true
		case c == '#' && wordStart:
			for i < len(rs) && rs[i] != '\n' {
				out = append(out, rs[i])
				i++
			}
			i--
			continue
		case c == '<' && strings.HasPrefix(string(rs[i:min(i+3, len(rs))]), "<<<"):
			out = append(out, rs[i:i+3]...) // here-string, not a document
			i += 2
			wordStart = false
			continue
		case c == '<' && i+1 < len(rs) && rs[i+1] == '<':
			j := i + 2
			d := doc{}
			if j < len(rs) && rs[j] == '-' {
				d.dash = true
				j++
			}
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			var w strings.Builder
			for j < len(rs) && !strings.ContainsRune(" \t\n;|&<>()", rs[j]) {
				switch rs[j] {
				case '\'', '"':
					d.quoted = true
					q := rs[j]
					j++
					for j < len(rs) && rs[j] != q {
						w.WriteRune(rs[j])
						j++
					}
				case '\\':
					d.quoted = true
					if j+1 < len(rs) {
						j++
						w.WriteRune(rs[j])
					}
				default:
					w.WriteRune(rs[j])
				}
				j++
			}
			d.delim = w.String()
			if d.delim == "" {
				return cmd, "here-document without a delimiter needs approval"
			}
			pending = append(pending, d)
			out = append(out, rs[i:min(j, len(rs))]...)
			i = min(j, len(rs)) - 1
			wordStart = false
			continue
		case c == '\n' && len(pending) > 0:
			out = append(out, c)
			k := i + 1
			for _, d := range pending {
				found := false
				for k < len(rs) {
					e := k
					for e < len(rs) && rs[e] != '\n' {
						e++
					}
					line := string(rs[k:e])
					k = e + 1
					if d.dash {
						line = strings.TrimLeft(line, "\t")
					}
					if line == d.delim {
						found = true
						break
					}
					if !d.quoted && (strings.Contains(line, "$(") || strings.Contains(line, "$[") || strings.ContainsRune(line, '`')) {
						return cmd, "a here-document with substitutions needs approval"
					}
				}
				if !found {
					return cmd, "an unterminated here-document needs approval"
				}
			}
			pending = nil
			i = k - 1
			wordStart = true
			continue
		}
		out = append(out, c)
		wordStart = strings.ContainsRune(" \t\n;&|()<>", c)
	}
	if len(pending) > 0 {
		return cmd, "an unterminated here-document needs approval"
	}
	return string(out), ""
}

// plainArith reports whether s is arithmetic on literal numbers only. Names
// are evaluated recursively by bash and can run commands through array
// subscripts, so anything else needs approval.
func plainArith(s string) bool {
	for _, c := range s {
		if !strings.ContainsRune("0123456789 \t\n+-*/%<>=!&|^~?:,()", c) {
			return false
		}
	}
	return true
}

// safeEnv lists variables that may prefix an allowlisted command without
// approval. Others (PATH, LD_PRELOAD, BASH_ENV, GOFLAGS, …) can make an
// allowlisted program run arbitrary code.
var safeEnv = map[string]bool{
	"CGO_ENABLED": true, "GOOS": true, "GOARCH": true, "GOARM": true, "GOAMD64": true,
	"GO111MODULE": true, "GOMAXPROCS": true, "GOGC": true, "GOTRACEBACK": true,
	"NO_COLOR": true, "TERM": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
	"TZ": true, "COLUMNS": true, "CI": true,
}

// assignmentProblem flags variable assignments: standalone ones change later
// commands, and prefixes outside safeEnv can change what a program runs.
func assignmentProblem(part string) string {
	assigns, ws := parseSimple(part)
	if len(assigns) == 0 {
		return ""
	}
	if len(ws) == 0 {
		return "variable assignment needs approval"
	}
	for _, a := range assigns {
		if !safeEnv[a] {
			return "setting " + a + " needs approval"
		}
	}
	return ""
}

// ---- writes ----

// writeProblem returns why a redirection, tee or -o target of part needs
// approval (outside the project or a protected path), or "".
func writeProblem(root, part string) string {
	for _, t := range writeTargets(part) {
		if t == "/dev/null" || t == "/dev/stdout" || t == "/dev/stderr" {
			continue
		}
		if t == "" || strings.ContainsAny(t, "$`*?[{") || strings.HasPrefix(t, "~") || strings.Contains(t, "SUBST") {
			return "writes outside the project: " + t
		}
		abs := t
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(root, abs)
		}
		abs = filepath.Clean(abs)
		if !Within(root, abs) {
			return "writes outside the project: " + t
		}
		real, ok := resolveExisting(abs)
		if !ok || !Within(root, real) {
			return "writes outside the project: " + t
		}
		rel, _ := filepath.Rel(root, real)
		if why := ProtectedWrite(rel); why != "" {
			return "writes to " + why + ": " + t
		}
	}
	return ""
}

// resolveExisting resolves the symlinks of abs, or of its longest existing
// prefix for a new file. A dangling symlink is not resolvable (false).
func resolveExisting(abs string) (string, bool) {
	dir := abs
	var rest []string
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		}
		nd := filepath.Dir(dir)
		if nd == dir {
			return "", false
		}
		rest = append([]string{filepath.Base(dir)}, rest...)
		dir = nd
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	return filepath.Join(append([]string{real}, rest...)...), true
}

// writeTargets returns files a command part redirects output to or tees into.
func writeTargets(part string) []string {
	toks := tokenize(part)
	var out []string
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if !t.op {
			continue
		}
		switch t.s {
		case ">", ">>", "&>", "&>>", ">|", "<>", ">&":
			if i+1 < len(toks) && !toks[i+1].op {
				target := toks[i+1].s
				i++
				// >&2, 2>&1, >&-: duplicate or close a descriptor. Any
				// other word after >& is a file, like &>word.
				if t.s == ">&" && (isDigits(target) || target == "-") {
					continue
				}
				out = append(out, target)
			}
		}
	}
	ws := Words(part)
	if len(ws) > 0 && filepath.Base(ws[0]) == "tee" {
		for _, w := range ws[1:] {
			if !strings.HasPrefix(w, "-") {
				out = append(out, w)
			}
		}
	}
	isGo := len(ws) > 0 && filepath.Base(ws[0]) == "go"
	for i, w := range ws {
		if i == 0 {
			continue
		}
		if isGo && strings.HasPrefix(w, "-") {
			// go test writes profiles and traces where these point.
			name, v, ok := strings.Cut(strings.TrimLeft(w, "-"), "=")
			if goWriteFlags[name] {
				if !ok && i+1 < len(ws) {
					v = ws[i+1]
				}
				out = append(out, v)
				continue
			}
		}
		switch {
		case (w == "-o" || w == "--output") && i+1 < len(ws):
			out = append(out, ws[i+1])
		case strings.HasPrefix(w, "-o=") || strings.HasPrefix(w, "--output="):
			_, v, _ := strings.Cut(w, "=")
			out = append(out, v)
		}
	}
	return out
}

// goWriteFlags are go test flags whose value is a file go writes.
var goWriteFlags = map[string]bool{
	"coverprofile": true, "cpuprofile": true, "memprofile": true, "blockprofile": true,
	"mutexprofile": true, "trace": true, "outputdir": true, "test.coverprofile": true,
	"test.cpuprofile": true, "test.memprofile": true, "test.trace": true, "test.outputdir": true,
}

// ---- reads of secret files ----

// nonReaders are programs whose arguments are not files they print.
var nonReaders = map[string]bool{"echo": true, "printf": true, "pwd": true, "ls": true, "find": true, "true": true, "false": true}

// readers print (parts of) the files they are given. Their arguments must
// be literal so a secret file cannot hide behind an expansion.
var readers = map[string]bool{
	"cat": true, "head": true, "tail": true, "grep": true, "egrep": true, "fgrep": true, "rg": true,
	"less": true, "more": true, "sort": true, "uniq": true, "strings": true, "xxd": true, "od": true,
	"hexdump": true, "base64": true, "diff": true, "cmp": true, "cut": true, "awk": true, "sed": true,
	"nl": true, "tac": true, "wc": true, "jq": true, "tr": true, "paste": true, "column": true,
}

// readProblem returns why part may read a secret file (IsSecretFile), or "".
//
// Covered: direct arguments (also --opt=FILE), globs that match a secret
// file, symlinks to one, input redirections, expansions in a reader's
// arguments, and recursive grep/rg over a tree that contains one. Not
// covered: programs that find files themselves in other ways (git diff/log
// of a tracked secret file, go tooling).
func readProblem(root, part string) string {
	toks := tokenize(part)
	for i, t := range toks {
		if t.op && (t.s == "<" || t.s == "<>" || t.s == "<&") && i+1 < len(toks) && !toks[i+1].op {
			if t.s == "<&" && (isDigits(toks[i+1].s) || toks[i+1].s == "-") {
				continue
			}
			if r := secretArg(root, toks[i+1], true); r != "" {
				return r
			}
		}
	}
	_, ws := parseSimple(part)
	if len(ws) == 0 {
		return ""
	}
	prog := filepath.Base(ws[0].s)
	if nonReaders[prog] {
		return ""
	}
	reader := readers[prog]
	isGrep := prog == "grep" || prog == "egrep" || prog == "fgrep"
	recursive := prog == "rg"
	hidden := false
	var operands []string
	for i := 1; i < len(ws); i++ {
		t := ws[i]
		if strings.HasPrefix(t.s, "-") && len(t.s) > 1 {
			long := strings.HasPrefix(t.s, "--")
			name, val, hasVal := strings.Cut(t.s, "=")
			switch {
			case t.s == "--recursive" || t.s == "--dereference-recursive":
				recursive = true
			case isGrep && (name == "--directories" || name == "-d"):
				// --directories=recurse, --directories recurse, -d recurse
				if !hasVal && i+1 < len(ws) {
					i++
					val = ws[i].s
				}
				if val == "recurse" {
					recursive = true
				}
				continue
			case t.s == "--hidden" || t.s == "--no-ignore" || name == "--no-ignore-dot":
				hidden = true
			case prog == "rg" && !long && strings.ContainsAny(t.s[1:], ".u"):
				// -. (--hidden), -u/-uu/-uuu, also inside bundles like -.i
				hidden = true
			case isGrep && !long && strings.ContainsAny(t.s, "rR"):
				recursive = true
			}
			if isGrep && !long && strings.HasSuffix(t.s, "d") && i+1 < len(ws) {
				// a bundle ending in d takes the next word: -id recurse
				if ws[i+1].s == "recurse" {
					recursive = true
				}
				i++
				continue
			}
			if !hasVal {
				continue
			}
			t.s = val
		} else {
			operands = append(operands, t.s)
		}
		if r := secretArg(root, t, reader); r != "" {
			return r
		}
	}
	if recursive {
		var dirs []string
		for _, o := range operands {
			abs := o
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(root, abs)
			}
			if st, err := os.Stat(abs); err == nil && st.IsDir() {
				dirs = append(dirs, abs)
			}
		}
		if len(dirs) == 0 {
			dirs = []string{root}
		}
		for _, d := range dirs {
			if f := treeSecret(d, prog == "rg" && !hidden); f != "" {
				return prog + " searches " + f + ", which may contain secrets"
			}
		}
	}
	return ""
}

// secretArg returns a reason when the word may name a secret file. strict
// also refuses words bash computes (expansions, brace lists).
func secretArg(root string, t token, strict bool) string {
	s := t.s
	if strict && (t.dyn || (t.brace && (strings.Contains(s, ",") || strings.Contains(s, "..")))) {
		return "a computed file argument (" + s + ") needs approval"
	}
	if s == "" {
		return ""
	}
	if IsSecretFile(s) {
		return s + " may contain secrets"
	}
	if strings.HasPrefix(s, "~") {
		return ""
	}
	abs := s
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, abs)
	}
	if t.glob {
		pat := filepath.Base(abs)
		matches, _ := filepath.Glob(abs)
		for _, m := range matches {
			b := filepath.Base(m)
			if strings.HasPrefix(b, ".") && !strings.HasPrefix(pat, ".") {
				continue // bash globs skip dot files
			}
			if IsSecretFile(b) {
				return s + " matches " + b + ", which may contain secrets"
			}
		}
		return ""
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil && IsSecretFile(real) {
		return s + " points to " + filepath.Base(real) + ", which may contain secrets"
	}
	return ""
}

// treeSecretLimit bounds the walk of treeSecret; larger trees count as
// containing a secret (ask rather than guess).
const treeSecretLimit = 20000

// treeSecret returns the first secret file below dir, or "".
func treeSecret(dir string, skipHidden bool) string {
	found := ""
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		n++
		if n > treeSecretLimit {
			found = dir + " (too many files to check)"
			return filepath.SkipAll
		}
		name := d.Name()
		if d.IsDir() {
			if p != dir && (name == ".git" || name == "node_modules" || (skipHidden && strings.HasPrefix(name, "."))) {
				return filepath.SkipDir
			}
			return nil
		}
		if skipHidden && strings.HasPrefix(name, ".") {
			return nil
		}
		if IsSecretFile(name) {
			found = p
			if r, err := filepath.Rel(dir, p); err == nil {
				found = r
			}
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// ---- tokenizer ----

type token struct {
	s     string
	op    bool // redirection operator
	dyn   bool // contains an expansion bash computes ($x, ${x}, $(…), `…`)
	glob  bool // contains unquoted glob characters (* ? [)
	brace bool // contains an unquoted {
	// bare holds the characters of the word that were neither quoted nor
	// escaped: "()" in bare is shell syntax, in a quoted word it is text.
	bare string
}

// startsExpansion reports whether the $ at rs[i] starts a parameter,
// command or arithmetic expansion.
func startsExpansion(rs []rune, i int) bool {
	if i+1 >= len(rs) {
		return false
	}
	n := rs[i+1]
	return n == '{' || n == '(' || n == '_' || (n >= 'a' && n <= 'z') || (n >= 'A' && n <= 'Z') ||
		(n >= '0' && n <= '9') || strings.ContainsRune("@*#?$!-", n)
}

// tokenize splits a simple command into words and redirection operators,
// honoring quotes and backslash escapes. ">&" and "<&" are operators; the
// word after them decides between a descriptor and a file.
func tokenize(s string) []token {
	var toks []token
	var cur, bare strings.Builder
	inWord := false
	var flags token
	flush := func() {
		if inWord {
			t := flags
			t.s = cur.String()
			t.bare = bare.String()
			bare.Reset()
			if strings.Contains(t.s, "SUBST") {
				t.dyn = true
			}
			toks = append(toks, t)
			cur.Reset()
			inWord = false
			flags = token{}
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs):
			cur.WriteRune(rs[i+1])
			inWord = true
			i++
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				cur.WriteRune(rs[j])
				j++
			}
			i = j
			inWord = true
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
				} else if rs[j] == '`' || (rs[j] == '$' && startsExpansion(rs, j)) {
					flags.dyn = true
				}
				cur.WriteRune(rs[j])
				j++
			}
			i = j
			inWord = true
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		case c == '>' || c == '<':
			// fd prefix like 2> or 2>&1
			fdPrefix := inWord && isDigits(cur.String())
			if fdPrefix {
				cur.Reset()
				bare.Reset()
				inWord = false
				flags = token{}
			} else {
				flush()
			}
			op := string(c)
			switch {
			case c == '<' && strings.HasPrefix(string(rs[i+1:min(i+3, len(rs))]), "<<"):
				op = "<<<" // here-string: the next word is data
				i += 2
			case c == '<' && i+1 < len(rs) && rs[i+1] == '<':
				op = "<<" // here-document: the next word is its delimiter
				i++
				if i+1 < len(rs) && rs[i+1] == '-' {
					op += "-"
					i++
				}
			case i+1 < len(rs) && (rs[i+1] == '>' || rs[i+1] == '|' || (c == '<' && rs[i+1] == '>')):
				op += string(rs[i+1])
				i++
			}
			if (op == ">" || op == "<") && i+1 < len(rs) && rs[i+1] == '&' {
				op += "&"
				i++
			}
			toks = append(toks, token{s: op, op: true})
		case c == '&' && i+1 < len(rs) && rs[i+1] == '>':
			flush()
			op := "&>"
			i++
			if i+1 < len(rs) && rs[i+1] == '>' {
				op += ">"
				i++
			}
			toks = append(toks, token{s: op, op: true})
		default:
			switch {
			case c == '`' || (c == '$' && startsExpansion(rs, i)):
				flags.dyn = true
			case c == '*' || c == '?' || c == '[':
				flags.glob = true
			case c == '{':
				flags.brace = true
			}
			cur.WriteRune(c)
			bare.WriteRune(c)
			inWord = true
		}
	}
	flush()
	return toks
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// parseSimple returns the names of the leading variable assignments of a
// simple command and its command words. Redirections, grouping characters,
// keywords that precede a command (if, then, while, do, !, …) and wrappers
// that run their arguments as a command (exec, command, env, nice, timeout,
// …) are skipped, so the words start with the program that really runs.
func parseSimple(part string) (assigns []string, words []token) {
	assigns, words, _ = parseCommand(part)
	return assigns, words
}

// shellKeywords precede a command; the next word is the command.
var shellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "while": true, "until": true,
	"do": true, "fi": true, "done": true, "!": true,
}

// askWords are command words whose effect the parser does not model: they
// define functions or aliases, run text as code, take commands from input,
// or change how later names resolve. They need approval even when a user
// allowlists them.
var askWords = map[string]string{
	"function": "a function definition", "case": "a case statement", "esac": "a case statement",
	"select": "a select loop", "coproc": "coproc", "eval": "eval", "source": "source", ".": "source (.)",
	"alias": "alias", "unalias": "unalias", "xargs": "xargs", "enable": "enable",
	"hash": "hash", "export": "export", "declare": "declare", "typeset": "typeset",
	"readonly": "readonly", "local": "local", "shopt": "shopt", "{": "a { … } group", "}": "a { … } group",
	"[[": "a [[ … ]] test", "]]": "a [[ … ]] test",
}

// parseCommand is parseSimple plus a reason to ask when the part uses shell
// syntax or a wrapper the parser does not model ("" otherwise).
func parseCommand(part string) (assigns []string, words []token, hazard string) {
	toks := tokenize(part)
	// Function definitions: "name()", "name ()", "name ( )". An unquoted
	// parenthesis after the command word is shell syntax in any case; inside
	// a word it is either a definition or a syntax error.
	arith := false
	for _, t := range toks {
		if strings.Contains(t.bare, "$((") {
			arith = true // parentheses inside $(( … )) are arithmetic
		}
	}
	seenWord := false
	for i, t := range toks {
		if t.op {
			continue
		}
		b := t.bare
		if strings.Contains(b, "$((") {
			b = ""
		}
		if strings.Contains(b, "()") || (b == "(" && i+1 < len(toks) && strings.HasPrefix(toks[i+1].bare, ")")) {
			return nil, nil, "a function definition needs approval"
		}
		if seenWord && !arith && strings.ContainsAny(strings.TrimRight(strings.TrimLeft(b, "("), ")"), "()") {
			return nil, nil, "parentheses in a command need approval"
		}
		if strings.Trim(t.s, "(!") != "" {
			seenWord = true
		}
	}
	type state int
	const (
		cmdPos  state = iota // looking for the command word
		forName              // after "for": the loop variable
		forList              // the words of "for x in …": data, no command
		args                 // after the command word
	)
	st := cmdPos
	skipNext := false
	var wrap *wrapper
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if skipNext {
			skipNext = false
			continue
		}
		if t.op {
			skipNext = true
			continue
		}
		w := t.s
		switch st {
		case forName:
			if !isLoopVar(w) {
				return nil, nil, "a for loop over " + quote(w) + " needs approval"
			}
			st = forList
			continue
		case forList:
			continue
		case args:
			w = strings.TrimRight(w, ")}")
			if w == "" {
				continue
			}
			t.s = w
			words = append(words, t)
			continue
		}
		// Command position. Builtins run even when quoted ('eval');
		// keywords and assignments only count unquoted.
		quoted := t.bare != t.s
		if !quoted {
			w = strings.TrimLeft(w, "(!")
			if w == "" {
				continue
			}
		}
		if why, ok := askWords[strings.TrimRight(w, ")")]; ok {
			return nil, nil, why + " needs approval"
		}
		if !quoted {
			if wrap == nil && isAssignment(w) {
				k, _, _ := strings.Cut(w, "=")
				assigns = append(assigns, k)
				continue
			}
			if shellKeywords[w] {
				continue
			}
			if w == "for" {
				st = forName
				continue
			}
		}
		if wr, ok := wrappers[wrapperName(w)]; ok {
			n, assign, why := wr.skip(toks, i)
			if why != "" {
				return nil, nil, why
			}
			assigns = append(assigns, assign...)
			wrap = &wr
			i = n - 1
			continue
		}
		w = strings.TrimRight(w, ")}")
		if w == "" {
			continue
		}
		t.s = w
		words = append(words, t)
		st = args
		if w == "trap" && i+1 < len(toks) && !toks[i+1].op {
			// trap ACTION runs ACTION as code later; "trap '' SIG",
			// "trap - SIG", -l and -p run nothing.
			if a := toks[i+1].s; a != "" && a != "-" && a != "-l" && a != "-p" {
				return nil, nil, "trap with an action needs approval"
			}
		}
	}
	if wrap != nil && len(words) == 0 && wrap.needsCmd {
		// "env" alone prints the environment, which may hold secrets.
		return nil, nil, wrap.name + " without a command needs approval"
	}
	return assigns, words, ""
}

// isLoopVar reports whether a for loop may assign name without approval:
// lower-case identifiers only (PATH, IFS, BASH_ENV, … are upper case).
func isLoopVar(name string) bool {
	if name == "" || name == "auto_resume" || name == "histchars" {
		return false
	}
	for i, c := range name {
		if !(c == '_' || (c >= 'a' && c <= 'z') || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// wrapper describes a program that runs its arguments as a command.
type wrapper struct {
	name string
	// flags take no value; valued take one (as the next word or after =).
	flags, valued map[string]bool
	// positional counts leading non-option words before the command
	// (timeout's DURATION).
	positional int
	// assigns: NAME=VALUE words before the command are assignments (env).
	assigns  bool
	needsCmd bool
}

func strSet(ws ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range ws {
		m[w] = true
	}
	return m
}

var wrappers = map[string]wrapper{
	"exec":    {name: "exec", flags: strSet("-c", "-l", "-cl", "-lc"), valued: strSet("-a")},
	"command": {name: "command", flags: strSet("-p")},
	"builtin": {name: "builtin"},
	"nohup":   {name: "nohup"},
	"time":    {name: "time", flags: strSet("-p")},
	"nice":    {name: "nice", valued: strSet("-n", "--adjustment")},
	"timeout": {name: "timeout", flags: strSet("--foreground", "--preserve-status", "-v", "--verbose"),
		valued: strSet("-s", "--signal", "-k", "--kill-after"), positional: 1},
	"stdbuf": {name: "stdbuf", valued: strSet("-i", "-o", "-e", "--input", "--output", "--error")},
	"env": {name: "env", flags: strSet("-i", "-", "--ignore-environment", "-0", "--null"),
		valued: strSet("-u", "--unset"), assigns: true, needsCmd: true},
}

// wrapperName returns the wrapper a command word names: the bare name or
// the name in a system directory.
func wrapperName(w string) string {
	dir, base := filepath.Split(w)
	switch dir {
	case "", "/bin/", "/usr/bin/", "/usr/local/bin/":
		return base
	}
	return ""
}

// skip returns the index of the first token after the wrapper and its
// options, the variables it sets, or a reason to ask.
func (wr wrapper) skip(toks []token, i int) (int, []string, string) {
	var assigns []string
	i++
	pos := 0
	for ; i < len(toks); i++ {
		t := toks[i]
		if t.op {
			i++ // redirection target
			continue
		}
		w := t.s
		if strings.HasPrefix(w, "-") && len(w) > 1 || w == "-" && wr.flags["-"] {
			if w == "--" {
				i++
				break
			}
			name, _, hasVal := strings.Cut(w, "=")
			switch {
			case wr.flags[w]:
				continue
			case wr.valued[name] && hasVal:
				continue
			case wr.valued[w]:
				i++
				continue
			case len(name) > 2 && name[1] != '-' && wr.valued[name[:2]]:
				continue // -oL, -n10
			case wr.name == "nice" && isDigits(strings.TrimPrefix(w, "-")):
				continue // nice -10
			}
			return 0, nil, wr.name + " " + w + " needs approval"
		}
		if wr.assigns && isAssignment(w) {
			k, _, _ := strings.Cut(w, "=")
			assigns = append(assigns, k)
			continue
		}
		if pos < wr.positional {
			pos++
			continue
		}
		break
	}
	return i, assigns, ""
}

// rawCommands returns the word lists that may start a command in part as
// written: the whole part and what follows each "{", "(", "()" or keyword.
// Deny rules use them to see commands inside a function body the parser
// refuses to model.
func rawCommands(part string) [][]string {
	var ws []string
	var starts []int
	skip := false
	start := true
	for _, t := range tokenize(part) {
		switch {
		case skip:
			skip = false
			continue
		case t.op:
			skip = true
			continue
		}
		w := strings.Trim(t.s, "(){}!")
		if w != "" && !shellKeywords[w] {
			if start {
				starts = append(starts, len(ws))
			}
			ws = append(ws, w)
		}
		start = w == "" || shellKeywords[w] || strings.HasSuffix(t.bare, "{") || strings.HasSuffix(t.bare, "(") || strings.HasSuffix(t.bare, ")")
	}
	var out [][]string
	for _, i := range starts {
		out = append(out, ws[i:])
	}
	return out
}

// Words returns the command words of a part: leading variable assignments,
// redirections and grouping characters are skipped.
func Words(part string) []string {
	_, toks := parseSimple(part)
	ws := make([]string, 0, len(toks))
	for _, t := range toks {
		ws = append(ws, t.s)
	}
	return ws
}

func isAssignment(w string) bool {
	k, _, ok := strings.Cut(w, "=")
	if !ok || k == "" {
		return false
	}
	for i, c := range k {
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// SplitCommand splits a shell command into simple commands on ;, &&, ||, |,
// &, newlines, and pulls out $( … ), backtick and <( … ) substitutions as
// separate parts. Quotes are respected (substitutions inside double quotes
// are still extracted, because the shell runs them). "$((…))" arithmetic
// stays in place; "$((cmd) …)", which bash runs as a command substitution of
// a subshell, is extracted like "$(…)".
func SplitCommand(cmd string) []string {
	var parts []string
	var cur strings.Builder
	push := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			parts = append(parts, s)
		}
		cur.Reset()
	}
	rs := []rune(cmd)
	inSingle, inDouble := false, false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if inSingle {
			cur.WriteRune(c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if c == '\\' && i+1 < len(rs) {
			if rs[i+1] == '\n' {
				i++
				cur.WriteRune(' ')
				continue
			}
			cur.WriteRune(c)
			cur.WriteRune(rs[i+1])
			i++
			continue
		}
		if c == '$' && i+1 < len(rs) && rs[i+1] == '(' && !isArith(rs, i) ||
			(c == '<' || c == '>') && i+1 < len(rs) && rs[i+1] == '(' && !inDouble {
			end := matchParen(rs, i+1)
			inner := string(rs[i+2 : min(end, len(rs))])
			parts = append(parts, SplitCommand(inner)...)
			cur.WriteString("SUBST")
			i = end
			continue
		}
		if c == '`' {
			j := i + 1
			for j < len(rs) && rs[j] != '`' {
				if rs[j] == '\\' {
					j++
				}
				j++
			}
			if j > len(rs) {
				j = len(rs)
			}
			parts = append(parts, SplitCommand(string(rs[i+1:min(j, len(rs))]))...)
			cur.WriteString("SUBST")
			i = j
			continue
		}
		if inDouble {
			cur.WriteRune(c)
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			cur.WriteRune(c)
		case '"':
			inDouble = true
			cur.WriteRune(c)
		case ';', '\n':
			push()
		case '|':
			push()
			if i+1 < len(rs) && (rs[i+1] == '|' || rs[i+1] == '&') {
				i++
			}
		case '&':
			if i+1 < len(rs) && rs[i+1] == '&' {
				push()
				i++
			} else if i+1 < len(rs) && rs[i+1] == '>' {
				cur.WriteRune(c) // &> redirection
			} else if i > 0 && (rs[i-1] == '>' || rs[i-1] == '<') {
				cur.WriteRune(c) // 2>&1
			} else {
				push()
			}
		case '#':
			if s := cur.String(); s == "" || strings.HasSuffix(s, " ") || strings.HasSuffix(s, "\t") {
				// comment to end of line
				for i+1 < len(rs) && rs[i+1] != '\n' {
					i++
				}
			} else {
				cur.WriteRune(c)
			}
		default:
			cur.WriteRune(c)
		}
	}
	push()
	return parts
}

// isArith reports whether rs[i:] starts a "$(( … ))" arithmetic expansion:
// "$((" whose inner parenthesis closes right before the outer one.
func isArith(rs []rune, i int) bool {
	if i+2 >= len(rs) || rs[i+1] != '(' || rs[i+2] != '(' {
		return false
	}
	end := matchParen(rs, i+1)
	in := matchParen(rs, i+2)
	return end < len(rs) && in == end-1
}

func matchParen(rs []rune, open int) int {
	depth := 0
	inS, inD := false, false
	for j := open; j < len(rs); j++ {
		c := rs[j]
		switch {
		case inS:
			if c == '\'' {
				inS = false
			}
		case c == '\\':
			j++
		case inD:
			if c == '"' {
				inD = false
			}
		case c == '\'':
			inS = true
		case c == '"':
			inD = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(rs)
}
