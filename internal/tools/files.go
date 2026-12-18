package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"reppu/internal/safety"
)

const (
	defaultReadLimit = 400
	maxLineChars     = 500
	maxReadBytes     = 8 << 20
)

func (e *Env) resolve(tool, p string) (abs, rel string, res *Result) {
	abs, rel, err := e.Paths.Resolve(p)
	if err != nil {
		r := errResult(tool, p, err.Error())
		if errors.Is(err, safety.ErrOutside) {
			r = errResult(tool, p, "path outside project")
		}
		return "", "", &r
	}
	return abs, rel, nil
}

func (e *Env) read(args string) Result {
	var a struct {
		Path   string  `json:"path"`
		Offset flexInt `json:"offset"`
		Limit  flexInt `json:"limit"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return errResult("read", "", err.Error())
	}
	abs, rel, bad := e.resolve("read", a.Path)
	if bad != nil {
		return *bad
	}
	if safety.IsSecretFile(rel) {
		if e.NonInteractive || e.Approver == nil || !e.Approver.Confirm(fmt.Sprintf("model wants to read %s, which may contain secrets. Allow?", rel)) {
			return errResult("read", rel, "user denied reading a secret file")
		}
	}
	st, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errResult("read", rel, "file not found")
		}
		return errResult("read", rel, err.Error())
	}
	if st.IsDir() {
		ents, _ := os.ReadDir(abs)
		var names []string
		for i, en := range ents {
			if i >= 200 {
				names = append(names, "…")
				break
			}
			n := en.Name()
			if en.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
		return Result{Path: rel, Output: fmt.Sprintf("%s is a directory:\n%s", rel, strings.Join(names, "\n")),
			Summary: fmt.Sprintf("read %s/ (%d entries)", rel, len(ents))}
	}
	if st.Size() > maxReadBytes {
		return errResult("read", rel, fmt.Sprintf("file is too large (%d bytes); use bash with head/grep", st.Size()))
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return errResult("read", rel, err.Error())
	}
	if isBinary(data) {
		return errResult("read", rel, "binary file; refusing to read")
	}
	e.Files.RecordRead(rel, data, e.Step)
	lines := safety.SplitLines(string(data))
	total := len(lines)
	start := 1
	if a.Offset.Set && a.Offset.V > 1 {
		start = a.Offset.V
	}
	limit := defaultReadLimit
	if a.Limit.Set && a.Limit.V > 0 {
		limit = a.Limit.V
	}
	if total == 0 {
		return Result{Path: rel, Output: fmt.Sprintf("%s (empty file)", rel), Summary: fmt.Sprintf("read %s (empty)", rel)}
	}
	if start > total {
		return errResult("read", rel, fmt.Sprintf("offset %d is past the end (%d lines)", start, total))
	}
	end := min(total, start+limit-1)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s (lines %d-%d of %d)\n", rel, start, end, total)
	for i := start; i <= end; i++ {
		l := strings.TrimSuffix(lines[i-1], "\r")
		if utf8.RuneCountInString(l) > maxLineChars {
			r := []rune(l)
			l = string(r[:maxLineChars]) + "… [line truncated]"
		}
		fmt.Fprintf(&sb, "%6d\t%s\n", i, l)
	}
	if end < total {
		fmt.Fprintf(&sb, "[%d more lines; use offset=%d]\n", total-end, end+1)
	}
	sum := fmt.Sprintf("read %s (%d lines)", rel, total)
	if start != 1 || end != total {
		sum = fmt.Sprintf("read %s (lines %d-%d of %d)", rel, start, end, total)
	}
	return Result{Path: rel, Output: strings.TrimRight(sb.String(), "\n"), Summary: sum, Start: start, End: end, Total: total}
}

// checkWrite enforces protected paths. It runs before the file is read:
// edit shows similar lines and diffs, so a secret file (IsSecretFile, which
// ProtectedWrite includes) needs the same confirmation as the read tool.
func (e *Env) checkWrite(tool, rel string) *Result {
	if why := safety.ProtectedWrite(rel); why != "" {
		q := fmt.Sprintf("model wants to %s %s (%s). Allow?", tool, rel, why)
		if safety.IsSecretFile(rel) {
			q = fmt.Sprintf("model wants to %s %s, which may contain secrets (the result can show its contents). Allow?", tool, rel)
		}
		if e.NonInteractive || e.Approver == nil || !e.Approver.Confirm(q) {
			r := errResult(tool, rel, fmt.Sprintf("refused: %s is protected (%s)", rel, why))
			return &r
		}
	}
	return nil
}

func (e *Env) write(args string) Result {
	var a struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return errResult("write", "", err.Error())
	}
	if a.Content == nil {
		return errResult("write", a.Path, "missing content")
	}
	abs, rel, bad := e.resolve("write", a.Path)
	if bad != nil {
		return *bad
	}
	if bad := e.checkWrite("write", rel); bad != nil {
		return *bad
	}
	if st, err := os.Stat(abs); err == nil && st.IsDir() {
		return errResult("write", rel, "is a directory")
	}
	old, _ := os.ReadFile(abs)
	if e.Backups != nil {
		if err := e.Backups.Save(rel); err != nil {
			return errResult("write", rel, err.Error())
		}
	}
	content := *a.Content
	if err := safety.AtomicWrite(abs, []byte(content), 0o644); err != nil {
		return errResult("write", rel, err.Error())
	}
	e.Files.RecordWrite(rel, []byte(content), e.Step)
	ops := safety.LineDiff(safety.SplitLines(string(old)), safety.SplitLines(content))
	add, del := safety.DiffStat(ops)
	n := countLines(content)
	out := fmt.Sprintf("wrote %s (%d lines, +%d −%d vs previous)", rel, n, add, del)
	return Result{Path: rel, Output: out, Summary: fmt.Sprintf("write %s (%d lines, +%d −%d)", rel, n, add, del)}
}

func (e *Env) edit(args string) Result {
	var a struct {
		Path string   `json:"path"`
		Old  *string  `json:"old"`
		New  *string  `json:"new"`
		All  flexBool `json:"all"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return errResult("edit", "", err.Error())
	}
	if a.Old == nil || a.New == nil {
		return errResult("edit", a.Path, "need path, old and new")
	}
	abs, rel, bad := e.resolve("edit", a.Path)
	if bad != nil {
		return *bad
	}
	if bad := e.checkWrite("edit", rel); bad != nil {
		return *bad
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errResult("edit", rel, "file not found; use write to create it")
		}
		return errResult("edit", rel, err.Error())
	}
	if isBinary(data) {
		return errResult("edit", rel, "binary file")
	}
	content := string(data)
	old, repl := *a.Old, *a.New
	if old == "" {
		return errResult("edit", rel, "old is empty")
	}
	if old == repl {
		return errResult("edit", rel, "old and new are identical")
	}
	note := ""
	var updated string
	n := strings.Count(content, old)
	switch {
	case n == 1 || (n > 1 && bool(a.All)):
		updated = strings.ReplaceAll(content, old, repl)
	case n > 1:
		return errResult("edit", rel, fmt.Sprintf("old found %d times (lines %s); add more context or set all=true", n, joinInts(occurrenceLines(content, old))))
	default:
		s, e2, cnt := fuzzyFind(content, old)
		if cnt == 1 {
			updated = content[:s] + repl + content[e2:]
			note = " (matched after normalizing whitespace/line endings)"
		} else if cnt > 1 {
			return errResult("edit", rel, fmt.Sprintf("old not found exactly; %d loose matches. Read the file and copy the exact text", cnt))
		} else {
			return errResult("edit", rel, "old not found. Most similar lines:\n"+similarLines(content, old))
		}
	}
	if e.Backups != nil {
		if err := e.Backups.Save(rel); err != nil {
			return errResult("edit", rel, err.Error())
		}
	}
	if err := safety.AtomicWrite(abs, []byte(updated), 0o644); err != nil {
		return errResult("edit", rel, err.Error())
	}
	e.Files.RecordWrite(rel, []byte(updated), e.Step)
	ops := safety.LineDiff(safety.SplitLines(content), safety.SplitLines(updated))
	add, del := safety.DiffStat(ops)
	diff := safety.Unified("", "", ops, 2, 20)
	out := fmt.Sprintf("edited %s (+%d −%d)%s\n%s", rel, add, del, note, strings.TrimRight(diff, "\n"))
	return Result{Path: rel, Output: out, Summary: fmt.Sprintf("edit %s  (+%d −%d)%s", rel, add, del, note)}
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = fmt.Sprint(x)
	}
	return strings.Join(s, ", ")
}

func occurrenceLines(content, sub string) []int {
	var out []int
	off := 0
	for {
		i := strings.Index(content[off:], sub)
		if i < 0 {
			return out
		}
		out = append(out, strings.Count(content[:off+i], "\n")+1)
		off += i + max(1, len(sub))
		if len(out) >= 50 {
			return out
		}
	}
}

// normalize removes \r before \n and trailing spaces/tabs on each line,
// returning the normalized text and, for each byte, its original offset.
func normalize(s string) (string, []int) {
	var b strings.Builder
	idx := make([]int, 0, len(s))
	lineStart := 0
	flushLine := func(end int, nl bool) {
		line := s[lineStart:end]
		trimmed := strings.TrimRight(line, " \t\r")
		for i := 0; i < len(trimmed); i++ {
			b.WriteByte(trimmed[i])
			idx = append(idx, lineStart+i)
		}
		if nl {
			b.WriteByte('\n')
			idx = append(idx, end)
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			flushLine(i, true)
			lineStart = i + 1
		}
	}
	flushLine(len(s), false)
	return b.String(), idx
}

// fuzzyFind finds old in content after normalization. It returns the original
// byte range of the single match and the number of matches.
func fuzzyFind(content, old string) (start, end, count int) {
	nc, idx := normalize(content)
	no, _ := normalize(old)
	no = strings.TrimRight(no, "\n")
	if strings.TrimSpace(no) == "" {
		return 0, 0, 0
	}
	count = strings.Count(nc, no)
	if count != 1 {
		return 0, 0, count
	}
	i := strings.Index(nc, no)
	start = idx[i]
	last := idx[i+len(no)-1]
	end = last + 1
	return start, end, 1
}

// similarLines returns the 3 lines most similar to the first line of old.
func similarLines(content, old string) string {
	var target string
	for _, l := range strings.Split(old, "\n") {
		if strings.TrimSpace(l) != "" {
			target = strings.TrimSpace(l)
			break
		}
	}
	lines := strings.Split(content, "\n")
	type cand struct {
		n    int
		dist float64
		text string
	}
	var cs []cand
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		cs = append(cs, cand{i + 1, similarity(target, t), l})
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].dist < cs[j].dist })
	var sb strings.Builder
	for i := 0; i < len(cs) && i < 3; i++ {
		l := cs[i].text
		if len(l) > 200 {
			l = l[:200] + "…"
		}
		fmt.Fprintf(&sb, "%6d\t%s\n", cs[i].n, l)
	}
	if sb.Len() == 0 {
		return "(file is empty)"
	}
	return strings.TrimRight(sb.String(), "\n")
}

// similarity is a normalized edit distance (0 = identical).
func similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) > 200 {
		ra = ra[:200]
	}
	if len(rb) > 200 {
		rb = rb[:200]
	}
	if len(ra) == 0 && len(rb) == 0 {
		return 0
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			c := 1
			if ra[i-1] == rb[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return float64(prev[len(rb)]) / float64(max(len(ra), len(rb)))
}
