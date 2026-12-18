package term

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Markdown renders streamed model text with basic Markdown styling and
// syntax highlighting for fenced code blocks.
//
// Text arrives in arbitrary pieces. A line is styled once it is complete;
// until then its text is shown as it arrives (unstyled), and when the line
// ends that raw text is erased and redrawn styled. Without color (pipes,
// NO_COLOR) text is passed through unchanged. Tables are drawn when they
// are complete (see table.go).
type Markdown struct {
	Out   func(string) // where rendered text goes
	Color bool
	Width func() int // terminal columns; nil or <= 0 disables redraws
	// Logical: Out keeps whole lines and wraps them itself (a Screen), so
	// erasing moves by lines, not terminal rows.
	Logical bool

	line      strings.Builder // current, incomplete line
	shown     int             // display columns of line already printed raw
	inCode    bool
	fence     string // the fence that opened the block (``` or ~~~)
	lang      string
	inComment bool // inside a /* */ comment in a code block

	header     string    // the last line, if a table may start with it
	headerRows int       // terminal rows it was printed on; 0: not printed yet
	table      *tableBuf // the table being collected
}

// Write renders s.
func (m *Markdown) Write(s string) {
	if !m.Color {
		m.Out(s)
		return
	}
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			m.line.WriteString(s)
			m.showPartial(s)
			return
		}
		m.line.WriteString(s[:i])
		m.finishLine()
		s = s[i+1:]
	}
}

// Flush ends a pending partial line, styled, with a newline, and draws a
// pending table. It reports whether there was one.
func (m *Markdown) Flush() bool {
	pending := m.held()
	if m.line.Len() > 0 || m.shown > 0 {
		m.finishLine()
		pending = true
	}
	m.endTable()
	return pending
}

// Break is called before other output: it draws a pending table, which
// would otherwise appear after that output. An ordinary partial line stays
// pending. It reports whether something was drawn.
func (m *Markdown) Break() bool {
	drawn := m.held() && m.Flush()
	m.header = ""
	return drawn
}

// held reports whether complete lines are waiting to be drawn.
func (m *Markdown) held() bool { return m.table != nil || m.header != "" && m.headerRows == 0 }

// Reset forgets code-block and table state (for the start of a new reply).
func (m *Markdown) Reset() {
	m.inCode, m.fence, m.lang, m.inComment = false, "", "", false
	m.header, m.table = "", nil
}

// showPartial shows s, just added to the current line.
func (m *Markdown) showPartial(s string) {
	if m.width() <= 0 {
		return // cannot redraw safely: wait for the whole line
	}
	if m.table != nil {
		trim := strings.TrimSpace(m.line.String())
		if trim == "" || !m.table.pipe || trim[0] == '|' {
			return // may be a row
		}
		m.endTable()
	}
	if m.shown == 0 {
		s = m.line.String() // with the start that was held back, if any
		if m.header != "" && maybeSeparator(s) {
			return // may make the last line a table header
		}
	}
	m.Out(s)
	m.shown += DisplayWidth(s)
}

func (m *Markdown) width() int {
	if m.Width == nil {
		return 0
	}
	return m.Width()
}

func (m *Markdown) finishLine() {
	text := m.line.String()
	m.line.Reset()
	if m.table != nil {
		if m.table.isRow(text) {
			m.table.rows = append(m.table.rows, splitCells(text))
			m.tableStatus()
			return
		}
		m.endTable()
	}
	if m.header != "" {
		if t := newTable(m.header, text); t != nil {
			m.Out(m.erase(m.headerRows))
			m.header, m.table = "", t
			m.tableStatus()
			return
		}
		m.endTable() // not a table: print a header that was held back
	}
	erase := m.erase(0)
	out := m.renderLine(text)
	if !m.inCode && tableHeader(text) {
		m.header, m.headerRows = text, 0
		w := m.width()
		if w <= 0 {
			return // cannot be erased later: wait for the next line
		}
		m.headerRows = textRows(out, w)
		if m.Logical {
			m.headerRows = strings.Count(out, "\n") + 1
		}
	}
	m.Out(erase + out + "\n")
}

// erase returns the sequence that clears the raw text of the current line
// and the given number of rows above it, and leaves the cursor there.
func (m *Markdown) erase(above int) string {
	if m.shown == 0 && above == 0 {
		return ""
	}
	// Back to the start of the first row of what was printed raw.
	rows := 1
	if w := m.width(); w > 0 && m.shown > 0 && !m.Logical {
		rows = (m.shown + w - 1) / w
	}
	m.shown = 0
	up := ""
	if n := rows - 1 + above; n > 0 {
		up = "\x1b[" + itoa(n) + "A"
	}
	return "\r" + up + "\x1b[J"
}

// tableStatus shows how many rows of the table have arrived.
func (m *Markdown) tableStatus() {
	if w := m.width(); w > 0 {
		m.Out("\r\x1b[J" + sDim + fitWidth("table… row "+itoa(len(m.table.rows)), w-1) + sReset)
	}
}

// endTable draws the collected table, if any, and prints a header line
// that was held back.
func (m *Markdown) endTable() {
	switch w := m.width(); {
	case m.table != nil:
		out := m.table.render(w)
		if w > 0 {
			out = "\r\x1b[J" + out
		}
		m.table = nil
		m.Out(out)
	case m.held():
		m.Out(m.renderLine(m.header) + "\n")
	}
	m.header = ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

const (
	sReset   = "\x1b[0m"
	sBold    = "\x1b[1m"
	sDim     = "\x1b[2m"
	sItalic  = "\x1b[3m"
	sUnder   = "\x1b[4m"
	sStrike  = "\x1b[9m"
	cHeading = "\x1b[1;36m" // bold cyan
	cCode    = "\x1b[36m"   // cyan
	cQuote   = "\x1b[33m"   // yellow: "spoken lines"
	cAction  = "\x1b[3;95m" // italic light magenta: *actions*
	cBracket = "\x1b[96m"   // light cyan: [notes and directions]
	cBullet  = "\x1b[36m"
	cKeyword = "\x1b[35m" // magenta
	cString  = "\x1b[32m" // green
	cComment = "\x1b[90m" // grey
	cNumber  = "\x1b[33m" // yellow
	cFunc    = "\x1b[34m" // blue
	cType    = "\x1b[36m"
)

func (m *Markdown) renderLine(line string) string {
	trim := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(trim)]
	// Code fences.
	if f := fenceOf(trim); f != "" {
		if !m.inCode {
			m.inCode, m.fence, m.inComment = true, f, false
			m.lang = strings.ToLower(strings.TrimSpace(strings.TrimLeft(trim, f[:1])))
			return sDim + line + sReset
		}
		if strings.HasPrefix(trim, m.fence) && strings.TrimSpace(strings.TrimLeft(trim, m.fence[:1])) == "" {
			m.inCode, m.fence, m.lang, m.inComment = false, "", "", false
			return sDim + line + sReset
		}
	}
	if m.inCode {
		return m.highlight(line)
	}
	switch {
	case trim == "":
		return line
	case isRule(trim):
		n := 40
		if w := m.width(); w > 0 && w-len(indent) < n {
			n = w - len(indent)
		}
		return indent + sDim + strings.Repeat("─", max(n, 3)) + sReset
	case strings.HasPrefix(trim, "#"):
		level := len(trim) - len(strings.TrimLeft(trim, "#"))
		rest := trim[level:]
		if level <= 6 && (rest == "" || rest[0] == ' ') {
			text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest), "#"))
			style := cHeading
			if level == 1 {
				style = cHeading + sUnder
			}
			return indent + style + stripInline(text) + sReset
		}
	case strings.HasPrefix(trim, ">"):
		text := strings.TrimPrefix(strings.TrimPrefix(trim, ">"), " ")
		return indent + sDim + "│ " + sReset + sItalic + inline(text, sItalic) + sReset
	case strings.HasPrefix(trim, "|") && strings.Count(trim, "|") >= 2:
		return indent + table(trim)
	}
	// List items.
	if len(trim) >= 2 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && trim[1] == ' ' {
		rest := trim[2:]
		if strings.HasPrefix(rest, "[ ] ") || strings.HasPrefix(rest, "[x] ") || strings.HasPrefix(rest, "[X] ") {
			box := "☐ "
			if rest[1] != ' ' {
				box = "☑ "
			}
			return indent + cBullet + box + sReset + inline(rest[4:], "")
		}
		return indent + cBullet + "• " + sReset + inline(rest, "")
	}
	if n := orderedMarker(trim); n > 0 {
		return indent + cBullet + trim[:n] + sReset + inline(trim[n:], "")
	}
	return indent + inline(trim, "")
}

func fenceOf(s string) string {
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(s, f) {
			n := len(s) - len(strings.TrimLeft(s, f[:1]))
			return s[:n]
		}
	}
	return ""
}

func isRule(s string) bool {
	c := strings.ReplaceAll(s, " ", "")
	if len(c) < 3 {
		return false
	}
	for _, ch := range []byte{'-', '*', '_'} {
		if strings.Trim(c, string(ch)) == "" {
			return true
		}
	}
	return false
}

// orderedMarker returns the length of "12. " or "3) " at the start of s.
func orderedMarker(s string) int {
	i := 0
	for i < len(s) && i < 4 && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(s) || (s[i] != '.' && s[i] != ')') || s[i+1] != ' ' {
		return 0
	}
	return i + 2
}

// table styles a row that is not part of a complete table.
func table(s string) string {
	cells := strings.Split(s, "|")
	sep := true
	for _, c := range cells {
		if strings.Trim(strings.TrimSpace(c), ":-") != "" {
			sep = false
		}
	}
	if sep {
		return sDim + s + sReset
	}
	var sb strings.Builder
	for i, c := range cells {
		if i > 0 {
			sb.WriteString(sDim + "│" + sReset)
		}
		sb.WriteString(inline(c, ""))
	}
	return sb.String()
}

// stripInline removes inline markers (for headings, which are styled whole).
func stripInline(s string) string {
	r := strings.NewReplacer("**", "", "__", "", "`", "")
	return r.Replace(s)
}

// inline styles **bold**, *italic*, _italic_, ~~strike~~, `code`,
// [links](url) and "quoted speech". base is the style to return to after
// a span ("" for none).
func inline(s, base string) string {
	var sb strings.Builder
	restore := sReset + base
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_~[]()#>-+.!|\"", s[i+1]) >= 0:
			sb.WriteByte(s[i+1])
			i += 2
			continue
		case c == '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			tick := s[i : i+n]
			if j := strings.Index(s[i+n:], tick); j >= 0 {
				code := s[i+n : i+n+j]
				if len(code) > 1 && code[0] == ' ' && code[len(code)-1] == ' ' {
					code = code[1 : len(code)-1]
				}
				sb.WriteString(cCode + code + restore)
				i += n + j + n
				continue
			}
		case c == '*' || c == '_' || c == '~':
			if end, inner, style, ok := emphasis(s, i); ok {
				if style == sItalic && c == '*' {
					style = cAction // *actions* in stories and larp
				}
				sb.WriteString(style + inline(inner, base+style) + restore)
				i = end
				continue
			}
		case c == '[':
			if j := strings.Index(s[i:], "]("); j > 0 {
				if k := strings.IndexByte(s[i+j+2:], ')'); k >= 0 {
					text := s[i+1 : i+j]
					url := s[i+j+2 : i+j+2+k]
					sb.WriteString(sUnder + inline(text, base+sUnder) + restore)
					if url != "" && url != text {
						sb.WriteString(sDim + " (" + url + ")" + restore)
					}
					i += j + 2 + k + 1
					continue
				}
			}
			// [notes], [OOC], [*]: highlighted with the brackets kept.
			if j := strings.IndexByte(s[i+1:], ']'); j >= 0 && !strings.Contains(s[i+1:i+1+j], "[") {
				sb.WriteString(cBracket + "[" + inline(s[i+1:i+1+j], base+cBracket) + "]" + restore)
				i += 1 + j + 1
				continue
			}
		case c == '"' || strings.HasPrefix(s[i:], "“"):
			if end, ok := quoteEnd(s, i); ok {
				// Style the inner text only: recursing on the whole span
				// would find the same quote again, forever.
				_, open := utf8.DecodeRuneInString(s[i:])
				_, closeLen := utf8.DecodeLastRuneInString(s[:end])
				sb.WriteString(cQuote + s[i:i+open] + inline(s[i+open:end-closeLen], base+cQuote) + s[end-closeLen:end] + restore)
				i = end
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		sb.WriteString(s[i : i+size])
		i += size
	}
	return sb.String()
}

// emphasis recognizes a span starting at s[i]: **x**, __x__, *x*, _x_ or
// ~~x~~. The opening marker must be followed by a non-space and the closing
// one preceded by a non-space; _ must not touch letters outside (snake_case).
func emphasis(s string, i int) (end int, inner, style string, ok bool) {
	c := s[i]
	marker := string(c)
	style = sItalic
	if i+1 < len(s) && s[i+1] == c {
		marker = string([]byte{c, c})
		style = sBold
		if c == '~' {
			style = sStrike
		}
	} else if c == '~' {
		return 0, "", "", false
	}
	start := i + len(marker)
	if start >= len(s) || s[start] == ' ' || s[start] == c {
		return 0, "", "", false
	}
	if c == '_' && i > 0 && isWordByte(s[i-1]) {
		return 0, "", "", false
	}
	if len(marker) == 1 && c == '*' && i > 0 && isWordByte(s[i-1]) && i+1 < len(s) && isWordByte(s[i+1]) {
		return 0, "", "", false // 2*3*4
	}
	for j := start + 1; j+len(marker) <= len(s); j++ {
		if s[j:j+len(marker)] != marker || s[j-1] == ' ' {
			continue
		}
		if len(marker) == 1 && j+1 < len(s) && s[j+1] == c {
			j++ // part of a longer run
			continue
		}
		after := j + len(marker)
		if c == '_' && after < len(s) && isWordByte(s[after]) {
			continue
		}
		return after, s[start:j], style, true
	}
	return 0, "", "", false
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

// quoteEnd finds the end (exclusive) of a quoted span starting at s[i]: a
// "straight" pair or “curly” pair on the same line.
func quoteEnd(s string, i int) (int, bool) {
	if s[i] == '"' {
		if i > 0 && isWordByte(s[i-1]) {
			return 0, false // 12" or a"b
		}
		if j := strings.IndexByte(s[i+1:], '"'); j > 0 {
			return i + 1 + j + 1, true
		}
		return 0, false
	}
	open := len("“")
	if j := strings.Index(s[i+open:], "”"); j > 0 {
		return i + open + j + len("”"), true
	}
	return 0, false
}

// ---- code highlighting ----

var keywords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
		break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota
		and as assert async await class def del elif except finally from global in is lambda None nonlocal not or pass raise try while with yield True False self
		function let new this typeof instanceof void delete throw catch extends super export of undefined null static public private protected implements enum readonly abstract
		fn impl mut pub use mod crate trait where loop match move ref unsafe dyn Self
		int char float double long short unsigned signed bool boolean byte string void sizeof struct union typedef extern volatile register auto include define
		then fi do done esac elif local echo exit
		select insert update delete from where join left right inner outer on group by order having limit values into create table drop alter primary key not null as distinct union all
		SELECT INSERT UPDATE DELETE FROM WHERE JOIN LEFT RIGHT INNER OUTER ON GROUP BY ORDER HAVING LIMIT VALUES INTO CREATE TABLE DROP ALTER PRIMARY KEY NOT NULL AS DISTINCT UNION ALL AND OR
	`) {
		m[w] = true
	}
	return m
}()

// commentStyle returns the line-comment markers for a language.
func commentStyle(lang string) (line []string, block bool) {
	switch lang {
	case "python", "py", "bash", "sh", "shell", "zsh", "console", "yaml", "yml", "toml", "ruby", "rb", "perl", "r", "make", "makefile", "dockerfile", "conf", "ini", "nix", "elixir", "powershell", "ps1":
		return []string{"#"}, false
	case "sql", "lua", "haskell", "hs":
		return []string{"--"}, lang == "sql"
	case "lisp", "clojure", "scheme", "asm", "nasm":
		return []string{";"}, false
	case "json", "text", "txt", "plain", "markdown", "md", "diff":
		return nil, false
	case "":
		return []string{"//", "#"}, true
	}
	return []string{"//"}, true
}

func (m *Markdown) highlight(line string) string {
	if m.lang == "diff" || m.lang == "patch" {
		switch {
		case strings.HasPrefix(line, "+"):
			return cString + line + sReset
		case strings.HasPrefix(line, "-"):
			return "\x1b[31m" + line + sReset
		case strings.HasPrefix(line, "@@"):
			return cType + line + sReset
		}
		return line
	}
	lineC, blockC := commentStyle(m.lang)
	var sb strings.Builder
	i := 0
	for i < len(line) {
		if m.inComment {
			j := strings.Index(line[i:], "*/")
			if j < 0 {
				sb.WriteString(cComment + line[i:] + sReset)
				return sb.String()
			}
			sb.WriteString(cComment + line[i:i+j+2] + sReset)
			i += j + 2
			m.inComment = false
			continue
		}
		rest := line[i:]
		if blockC && strings.HasPrefix(rest, "/*") {
			m.inComment = true
			continue
		}
		isComment := false
		for _, lc := range lineC {
			if strings.HasPrefix(rest, lc) {
				// '#' starts a comment only at the start or after a space
				// (not in "a#b" or "$#"); unknown languages: same rule.
				if lc == "#" && i > 0 && line[i-1] != ' ' && line[i-1] != '\t' {
					continue
				}
				isComment = true
			}
		}
		if isComment {
			sb.WriteString(cComment + rest + sReset)
			return sb.String()
		}
		c := line[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			j := i + 1
			for j < len(line) && line[j] != c {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			if j > len(line) {
				j = len(line) - 1
			}
			sb.WriteString(cString + line[i:min(j+1, len(line))] + sReset)
			i = j + 1
		case c >= '0' && c <= '9' && (i == 0 || !isWordByte(line[i-1])):
			j := i
			for j < len(line) && (isWordByte(line[j]) || line[j] == '.') {
				j++
			}
			sb.WriteString(cNumber + line[i:j] + sReset)
			i = j
		case isWordByte(c) && c < 0x80:
			j := i
			for j < len(line) && isWordByte(line[j]) && line[j] < 0x80 {
				j++
			}
			w := line[i:j]
			switch {
			case keywords[w]:
				sb.WriteString(cKeyword + w + sReset)
			case j < len(line) && line[j] == '(':
				sb.WriteString(cFunc + w + sReset)
			case len(w) > 1 && unicode.IsUpper(rune(w[0])) && strings.ToUpper(w) != w:
				sb.WriteString(cType + w + sReset)
			default:
				sb.WriteString(w)
			}
			i = j
		default:
			_, size := utf8.DecodeRuneInString(line[i:])
			sb.WriteString(line[i : i+size])
			i += size
		}
	}
	return sb.String()
}

// DisplayWidth estimates how many terminal columns s takes: wide East Asian
// characters and emoji count 2, combining marks 0, tabs 8 (roughly).
func DisplayWidth(s string) int {
	n := 0
	for _, r := range s {
		if r == '\t' {
			n += 8 - n%8
		} else {
			n += runeWidth(r)
		}
	}
	return n
}

// runeWidth is the number of terminal columns of r (0 for controls).
func runeWidth(r rune) int {
	switch {
	case r < 0x20 || r == 0x7f:
		return 0
	case r < 0x300:
		return 1
	case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || isBidi(r) || (r >= 0x200b && r <= 0x200f) || r == 0x2060 || r == 0xfeff:
		return 0
	case isWide(r):
		return 2
	}
	return 1
}

func isWide(r rune) bool {
	return r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1f64f) ||
		(r >= 0x1f900 && r <= 0x1f9ff) ||
		(r >= 0x20000 && r <= 0x3fffd) ||
		unicode.Is(wideEmoji, r))
}

// wideEmoji are the emoji outside the ranges above that terminals draw two
// columns wide (✅, ❌, ⭐, 🚀, …).
var wideEmoji = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x231a, Hi: 0x231b, Stride: 1}, {Lo: 0x23e9, Hi: 0x23ec, Stride: 1}, {Lo: 0x23f0, Hi: 0x23f3, Stride: 3},
		{Lo: 0x25fd, Hi: 0x25fe, Stride: 1}, {Lo: 0x2614, Hi: 0x2615, Stride: 1}, {Lo: 0x2648, Hi: 0x2653, Stride: 1},
		{Lo: 0x267f, Hi: 0x2693, Stride: 20}, {Lo: 0x26a1, Hi: 0x26a1, Stride: 1}, {Lo: 0x26aa, Hi: 0x26ab, Stride: 1},
		{Lo: 0x26bd, Hi: 0x26be, Stride: 1}, {Lo: 0x26c4, Hi: 0x26c5, Stride: 1}, {Lo: 0x26ce, Hi: 0x26d4, Stride: 6},
		{Lo: 0x26ea, Hi: 0x26ea, Stride: 1}, {Lo: 0x26f2, Hi: 0x26f3, Stride: 1}, {Lo: 0x26f5, Hi: 0x26fa, Stride: 5},
		{Lo: 0x26fd, Hi: 0x2705, Stride: 8}, {Lo: 0x270a, Hi: 0x270b, Stride: 1}, {Lo: 0x2728, Hi: 0x2728, Stride: 1},
		{Lo: 0x274c, Hi: 0x274e, Stride: 2}, {Lo: 0x2753, Hi: 0x2755, Stride: 1}, {Lo: 0x2757, Hi: 0x2757, Stride: 1},
		{Lo: 0x2795, Hi: 0x2797, Stride: 1}, {Lo: 0x27b0, Hi: 0x27bf, Stride: 15}, {Lo: 0x2b1b, Hi: 0x2b1c, Stride: 1},
		{Lo: 0x2b50, Hi: 0x2b55, Stride: 5},
	},
	R32: []unicode.Range32{
		{Lo: 0x1f004, Hi: 0x1f004, Stride: 1}, {Lo: 0x1f0cf, Hi: 0x1f0cf, Stride: 1}, {Lo: 0x1f18e, Hi: 0x1f18e, Stride: 1},
		{Lo: 0x1f191, Hi: 0x1f19a, Stride: 1}, {Lo: 0x1f200, Hi: 0x1f265, Stride: 1}, {Lo: 0x1f680, Hi: 0x1f6c5, Stride: 1},
		{Lo: 0x1f6cc, Hi: 0x1f6cc, Stride: 1}, {Lo: 0x1f6d0, Hi: 0x1f6d2, Stride: 1}, {Lo: 0x1f6d5, Hi: 0x1f6df, Stride: 1},
		{Lo: 0x1f6eb, Hi: 0x1f6ec, Stride: 1}, {Lo: 0x1f6f4, Hi: 0x1f6fc, Stride: 1}, {Lo: 0x1f7e0, Hi: 0x1f7f0, Stride: 1},
		{Lo: 0x1fa70, Hi: 0x1faff, Stride: 1},
	},
}
