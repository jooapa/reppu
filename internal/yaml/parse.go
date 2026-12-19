// Package yaml reads the subset of YAML that mode files use, into a node
// tree and then into Go values (see Decode). It needs nothing outside the
// standard library.
//
// Supported: block mappings and sequences (also "- key: value" items),
// flow collections ({a: b}, [a, b]) over one or more lines, plain,
// 'single' and "double" quoted scalars (quoted ones may span lines),
// literal (|) and folded (>) block scalars with chomping (-, +) and an
// indentation digit, comments, and a leading "---". Anchors, aliases, tags
// and multiple documents are reported as errors.
package yaml

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind is a node's kind.
type Kind int

// Node kinds.
const (
	ScalarNode Kind = iota + 1
	MappingNode
	SequenceNode
)

// Node is one value of a document. A mapping's Content holds keys and
// values in turn, in the file's order.
type Node struct {
	Kind    Kind
	Value   string // a scalar's text
	Plain   bool   // a scalar written without quotes (may be a number, bool or null)
	Line    int    // 1-based
	Content []*Node
}

// ErrEmpty is returned for a document with no content.
var ErrEmpty = errors.New("the document is empty")

// Error is a syntax or type error at a line.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

func errAt(line int, format string, a ...any) error {
	return &Error{Line: line, Msg: fmt.Sprintf(format, a...)}
}

type parser struct {
	lines []string
	pos   int // the next line to read
}

// Parse reads one document.
func Parse(data []byte) (*Node, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimPrefix(text, "\ufeff")
	if !utf8.ValidString(text) {
		return nil, errors.New("the file is not valid UTF-8")
	}
	p := &parser{lines: strings.Split(text, "\n")}
	if i, ok := p.next(); ok && strings.TrimRight(p.lines[i], " ") == "---" {
		p.pos = i + 1
	}
	i, ok := p.next()
	if !ok {
		return nil, ErrEmpty
	}
	ind, err := p.indent(i)
	if err != nil {
		return nil, err
	}
	if ind != 0 {
		return nil, errAt(i+1, "the document must start at the left edge")
	}
	n, err := p.block(0)
	if err != nil {
		return nil, err
	}
	if i, ok := p.next(); ok {
		if strings.HasPrefix(p.lines[i], "---") || strings.HasPrefix(p.lines[i], "...") {
			return nil, errAt(i+1, "only one document is supported")
		}
		return nil, errAt(i+1, "unexpected text (check the indentation)")
	}
	return n, nil
}

// next returns the next line with content, skipping blank and comment lines.
func (p *parser) next() (int, bool) {
	for i := p.pos; i < len(p.lines); i++ {
		t := strings.TrimLeft(p.lines[i], " \t")
		if t != "" && !strings.HasPrefix(t, "#") {
			return i, true
		}
	}
	return 0, false
}

func (p *parser) indent(i int) (int, error) {
	l := p.lines[i]
	n := 0
	for n < len(l) && l[n] == ' ' {
		n++
	}
	if n < len(l) && l[n] == '\t' {
		return 0, errAt(i+1, "tabs cannot indent YAML; use spaces")
	}
	return n, nil
}

func isSeqItem(s string) bool { return s == "-" || strings.HasPrefix(s, "- ") }

// block reads the node that starts at the next content line, which is
// indented by at least min.
func (p *parser) block(min int) (*Node, error) {
	i, ok := p.next()
	if !ok {
		return nil, nil
	}
	ind, err := p.indent(i)
	if err != nil {
		return nil, err
	}
	if ind < min {
		return nil, nil
	}
	content := p.lines[i][ind:]
	switch {
	case isSeqItem(content):
		return p.sequence(ind)
	case isKeyLine(content):
		return p.mapping(ind)
	}
	p.pos = i
	return p.inline(i, ind, content, min-1)
}

// isKeyLine reports whether s starts with "key:".
func isKeyLine(s string) bool {
	_, _, ok, _ := splitKey(s)
	return ok
}

func (p *parser) mapping(ind int) (*Node, error) {
	i, _ := p.next()
	m := &Node{Kind: MappingNode, Line: i + 1}
	seen := map[string]bool{}
	for {
		i, ok := p.next()
		if !ok {
			return m, nil
		}
		li, err := p.indent(i)
		if err != nil {
			return nil, err
		}
		if li < ind {
			return m, nil
		}
		if li > ind {
			return nil, errAt(i+1, "unexpected indentation")
		}
		content := p.lines[i][ind:]
		if isSeqItem(content) {
			return m, nil // a sequence that ends this mapping's parent
		}
		if ind == 0 && (strings.HasPrefix(content, "---") || strings.HasPrefix(content, "...")) {
			return nil, errAt(i+1, "only one document is supported")
		}
		key, rest, ok, err := splitKey(content)
		if err != nil {
			return nil, errAt(i+1, "%v", err)
		}
		if !ok {
			return nil, errAt(i+1, "expected \"key: value\"")
		}
		if seen[key] {
			return nil, errAt(i+1, "the key %q appears twice", key)
		}
		seen[key] = true
		k := &Node{Kind: ScalarNode, Value: key, Line: i + 1}
		p.pos = i + 1
		val, err := p.value(i, ind, rest)
		if err != nil {
			return nil, err
		}
		m.Content = append(m.Content, k, val)
	}
}

// value reads what follows "key:" (rest) on line i of a mapping at ind.
func (p *parser) value(i, ind int, rest string) (*Node, error) {
	r := strings.TrimLeft(rest, " ")
	if r == "" || strings.HasPrefix(r, "#") {
		j, ok := p.next()
		if ok {
			lj, err := p.indent(j)
			if err != nil {
				return nil, err
			}
			if lj > ind {
				return p.block(lj)
			}
			if lj == ind && isSeqItem(p.lines[j][lj:]) {
				return p.sequence(ind)
			}
		}
		return &Node{Kind: ScalarNode, Plain: true, Line: i + 1}, nil
	}
	col := len(p.lines[i]) - len(r)
	p.pos = i
	return p.inline(i, col, r, ind)
}

func (p *parser) sequence(ind int) (*Node, error) {
	i, _ := p.next()
	s := &Node{Kind: SequenceNode, Line: i + 1}
	for {
		i, ok := p.next()
		if !ok {
			return s, nil
		}
		li, err := p.indent(i)
		if err != nil {
			return nil, err
		}
		if li < ind {
			return s, nil
		}
		if li > ind {
			return nil, errAt(i+1, "unexpected indentation")
		}
		content := p.lines[i][ind:]
		if !isSeqItem(content) {
			return s, nil
		}
		after := strings.TrimLeft(content[1:], " ")
		col := len(p.lines[i]) - len(after)
		var item *Node
		switch {
		case after == "" || strings.HasPrefix(after, "#"):
			p.pos = i + 1
			if j, ok := p.next(); ok {
				if lj, _ := p.indent(j); lj > ind {
					item, err = p.block(lj)
					break
				}
			}
			item = &Node{Kind: ScalarNode, Plain: true, Line: i + 1}
		case isSeqItem(after) || isKeyLine(after):
			// "- key: value" or "- - x": the item is a block that starts
			// at the column after the dash.
			p.lines[i] = strings.Repeat(" ", col) + after
			p.pos = i
			item, err = p.block(col)
		default:
			p.pos = i
			item, err = p.inline(i, col, after, ind)
		}
		if err != nil {
			return nil, err
		}
		s.Content = append(s.Content, item)
	}
}

// splitKey splits "key: rest". ok is false when s is not a key line.
func splitKey(s string) (key, rest string, ok bool, err error) {
	if s == "" {
		return "", "", false, nil
	}
	switch s[0] {
	case '"', '\'':
		v, n, closed, qerr := scanQuoted(s)
		if qerr != nil || !closed {
			return "", "", false, nil
		}
		after := strings.TrimLeft(s[n:], " ")
		if after == ":" || strings.HasPrefix(after, ": ") {
			return v, after[1:], true, nil
		}
		return "", "", false, nil
	case '[', '{', '#', '|', '>', '-', '&', '*', '!', '%', '@', '`':
		if s[0] == '-' && len(s) > 1 && s[1] != ' ' {
			break
		}
		return "", "", false, nil
	}
	for j := 0; j < len(s); j++ {
		if s[j] == '#' && j > 0 && s[j-1] == ' ' {
			return "", "", false, nil
		}
		if s[j] == ':' && (j+1 == len(s) || s[j+1] == ' ') {
			k := strings.TrimRight(s[:j], " ")
			if k == "" {
				return "", "", false, nil
			}
			return k, s[j+1:], true, nil
		}
	}
	return "", "", false, nil
}

// inline reads a value that starts at column col of line i: a quoted or
// plain scalar, a flow collection or a block scalar. parent is the indent
// of the node that holds it; continuation lines must be indented more.
func (p *parser) inline(i, col int, s string, parent int) (*Node, error) {
	line := i + 1
	switch s[0] {
	case '"', '\'':
		return p.quoted(i, col)
	case '[', '{':
		f := &flow{p: p, line: i, col: col}
		n, err := f.value()
		if err != nil {
			return nil, err
		}
		if rest := strings.TrimLeft(p.lines[f.line][f.col:], " "); rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, errAt(f.line+1, "unexpected text after %q", string(s[0]))
		}
		p.pos = f.line + 1
		return n, nil
	case '|', '>':
		return p.blockScalar(i, s, parent)
	case '&', '*', '!':
		return nil, errAt(line, "anchors, aliases and tags (%c) are not supported; quote the text", s[0])
	case '%', '@', '`':
		return nil, errAt(line, "a plain value cannot start with %c; quote it", s[0])
	}
	v := stripComment(s)
	if strings.Contains(v, ": ") || strings.HasSuffix(v, ":") {
		return nil, errAt(line, "a value cannot contain \": \"; put it in quotes")
	}
	if strings.Contains(v, " #") {
		v = stripComment(v)
	}
	p.pos = i + 1
	// Continuation lines of a plain scalar.
	for {
		j, ok := p.next()
		if !ok || j != p.pos {
			break
		}
		lj, err := p.indent(j)
		if err != nil {
			return nil, err
		}
		if lj <= parent {
			break
		}
		c := strings.TrimSpace(stripComment(p.lines[j][lj:]))
		if isSeqItem(c) || isKeyLine(c) {
			return nil, errAt(j+1, "unexpected indentation")
		}
		v += " " + c
		p.pos = j + 1
	}
	return &Node{Kind: ScalarNode, Value: strings.TrimSpace(v), Plain: true, Line: line}, nil
}

// stripComment removes a " #" comment from a plain value.
func stripComment(s string) string {
	if strings.HasPrefix(s, "#") {
		return ""
	}
	if j := strings.Index(s, " #"); j >= 0 {
		s = s[:j]
	}
	return strings.TrimRight(s, " ")
}

// quoted reads a quoted scalar that starts at column col of line i and
// may continue on the next lines.
func (p *parser) quoted(i, col int) (*Node, error) {
	start := i
	text := p.lines[i][col:]
	for {
		v, n, closed, err := scanQuoted(text)
		if err != nil {
			return nil, errAt(i+1, "%v", err)
		}
		if closed {
			// n counts bytes of text; find where it ended on line i.
			endCol := len(p.lines[i]) - (len(text) - n)
			if rest := strings.TrimLeft(p.lines[i][endCol:], " "); rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, errAt(i+1, "unexpected text after the closing quote")
			}
			p.pos = i + 1
			return &Node{Kind: ScalarNode, Value: v, Line: start + 1}, nil
		}
		i++
		if i >= len(p.lines) {
			return nil, errAt(start+1, "the quoted text is not closed")
		}
		text += "\n" + p.lines[i]
	}
}

// scanQuoted reads a quoted scalar at the start of s. Line breaks inside
// fold as in YAML: one becomes a space, each blank line a newline.
func scanQuoted(s string) (v string, n int, closed bool, err error) {
	q := s[0]
	var sb strings.Builder
	i := 1
	for i < len(s) {
		c := s[i]
		switch {
		case q == '\'' && c == '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				sb.WriteByte('\'')
				i += 2
				continue
			}
			return sb.String(), i + 1, true, nil
		case q == '"' && c == '"':
			return sb.String(), i + 1, true, nil
		case q == '"' && c == '\\':
			if i+1 >= len(s) {
				return "", 0, false, errors.New("a backslash ends the text")
			}
			e := s[i+1]
			i += 2
			switch e {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			case '0':
				sb.WriteByte(0)
			case 'e':
				sb.WriteByte(0x1b)
			case 'a':
				sb.WriteByte(7)
			case 'b':
				sb.WriteByte(8)
			case 'f':
				sb.WriteByte(12)
			case 'v':
				sb.WriteByte(11)
			case ' ', '"', '\\', '/':
				sb.WriteByte(e)
			case 'N':
				sb.WriteString("\u0085")
			case '_':
				sb.WriteString("\u00a0")
			case 'x', 'u', 'U':
				size := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
				if i+size > len(s) {
					return "", 0, false, fmt.Errorf("a short \\%c escape", e)
				}
				r, perr := strconv.ParseUint(s[i:i+size], 16, 32)
				if perr != nil {
					return "", 0, false, fmt.Errorf("a bad \\%c escape", e)
				}
				sb.WriteRune(rune(r))
				i += size
			case '\n':
				// An escaped line break: the next line continues without a space.
				for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
					i++
				}
			default:
				return "", 0, false, fmt.Errorf("unknown escape \\%c", e)
			}
		case c == '\n':
			// Fold: trailing spaces go, blank lines become newlines.
			out := strings.TrimRight(sb.String(), " \t")
			sb.Reset()
			sb.WriteString(out)
			i++
			breaks := 0
			for {
				j := i
				for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if j < len(s) && s[j] == '\n' {
					breaks++
					i = j + 1
					continue
				}
				i = j
				break
			}
			if breaks == 0 {
				sb.WriteByte(' ')
			} else {
				sb.WriteString(strings.Repeat("\n", breaks))
			}
		default:
			sb.WriteByte(c)
			i++
		}
	}
	return "", 0, false, nil
}

// blockScalar reads a | or > scalar whose header is s, on line i.
func (p *parser) blockScalar(i int, s string, parent int) (*Node, error) {
	header := stripComment(s)
	style := header[0]
	chomp := byte(0)
	explicit := 0
	for _, c := range []byte(header[1:]) {
		switch {
		case (c == '-' || c == '+') && chomp == 0:
			chomp = c
		case c >= '1' && c <= '9' && explicit == 0:
			explicit = int(c - '0')
		default:
			return nil, errAt(i+1, "bad block scalar header %q", header)
		}
	}
	base := max(parent, 0)
	if parent < 0 {
		base = 0
	}
	contentInd := -1
	if explicit > 0 {
		contentInd = base + explicit
		if parent < 0 {
			contentInd = explicit
		}
	}
	var lines []string
	j := i + 1
	for ; j < len(p.lines); j++ {
		l := p.lines[j]
		if strings.TrimLeft(l, " ") == "" {
			lines = append(lines, "")
			continue
		}
		n := 0
		for n < len(l) && l[n] == ' ' {
			n++
		}
		if contentInd < 0 {
			if n <= parent {
				break
			}
			contentInd = n
		}
		if n < contentInd {
			break
		}
		lines = append(lines, l[contentInd:])
	}
	// Trailing blank lines belong to chomping, not to the next node.
	trail := 0
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
		trail++
	}
	p.pos = j
	var body string
	if style == '|' {
		body = strings.Join(lines, "\n")
	} else {
		body = fold(lines)
	}
	switch {
	case len(lines) == 0:
		body = ""
		if chomp == '+' {
			body = strings.Repeat("\n", trail)
		}
	case chomp == '-':
	case chomp == '+':
		body += strings.Repeat("\n", trail+1)
	default:
		body += "\n"
	}
	return &Node{Kind: ScalarNode, Value: body, Line: i + 1}, nil
}

// fold joins the lines of a > scalar: lines join with a space, blank
// lines become newlines, and more indented lines keep their breaks.
func fold(lines []string) string {
	var sb strings.Builder
	prevMore := false
	for k, l := range lines {
		more := strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")
		if k > 0 {
			switch {
			case l == "":
				sb.WriteByte('\n')
				continue
			case lines[k-1] == "":
				// the break before was written by the blank line
				if more || prevMore {
					sb.WriteByte('\n')
				}
			case more || prevMore:
				sb.WriteByte('\n')
			default:
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(l)
		if l != "" {
			prevMore = more
		}
	}
	return sb.String()
}
