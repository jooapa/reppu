package term

import (
	"regexp"
	"strings"
)

// A Markdown table (header row, |---|:--:| row, body rows) is drawn as a
// box once it is complete, because the column widths depend on every row.
//
// A line with a "|" may be a header, but that is only known when the next
// line is complete. It is therefore printed normally at once, and erased
// again if a separator row follows. The rows after that are collected
// behind a one-line counter, until a line that is not a row (or Flush, at
// the end of a reply) ends the table.

// minCol is the narrowest column (in display columns) that text is wrapped
// into; a table that would need narrower ones is shown as records.
const minCol = 6

// tableBuf is a table being collected.
type tableBuf struct {
	indent string
	pipe   bool // the header starts with "|", so every row must
	align  []byte
	header []string
	rows   [][]string
}

// isRow reports whether line continues the table.
func (t *tableBuf) isRow(line string) bool {
	trim := strings.TrimSpace(line)
	if t.pipe {
		return strings.HasPrefix(trim, "|")
	}
	return hasCells(trim)
}

// tableHeader reports whether line may be the header of a table.
func tableHeader(line string) bool { return hasCells(strings.TrimSpace(line)) }

// hasCells reports whether trim (a trimmed line) has cells and does not
// start another kind of block.
func hasCells(trim string) bool {
	if strings.HasPrefix(trim, "|") {
		return len(trim) > 1
	}
	if !strings.Contains(trim, "|") || fenceOf(trim) != "" || trim[0] == '#' || trim[0] == '>' || orderedMarker(trim) > 0 ||
		len(trim) > 1 && strings.IndexByte("-*+", trim[0]) >= 0 && trim[1] == ' ' {
		return false
	}
	return len(splitCells(trim)) > 1
}

// newTable returns the table started by header if sep is its separator row.
func newTable(header, sep string) *tableBuf {
	if !strings.Contains(sep, "|") || !maybeSeparator(sep) {
		return nil
	}
	trim := strings.TrimSpace(header)
	t := &tableBuf{
		indent: strings.ReplaceAll(header[:strings.Index(header, trim)], "\t", "    "),
		pipe:   strings.HasPrefix(trim, "|"),
		header: splitCells(trim),
	}
	for _, c := range splitCells(sep) {
		if strings.Trim(c, ":") == "" || strings.Trim(strings.TrimSuffix(strings.TrimPrefix(c, ":"), ":"), "-") != "" {
			return nil
		}
		a := byte('l')
		if strings.HasSuffix(c, ":") {
			a = 'r'
			if strings.HasPrefix(c, ":") {
				a = 'c'
			}
		}
		t.align = append(t.align, a)
	}
	// Models sometimes miscount the separator's cells; that is still clearly
	// a table when both lines start with "|".
	if len(t.align) != len(t.header) && !(t.pipe && strings.HasPrefix(strings.TrimSpace(sep), "|")) {
		return nil
	}
	return t
}

// maybeSeparator reports whether s has only characters of a separator row.
func maybeSeparator(s string) bool { return strings.Trim(s, "|:- \t") == "" }

// splitCells splits a table row into trimmed cells. A "|" that is escaped
// or inside `code` does not end a cell.
func splitCells(row string) []string {
	s := strings.TrimSpace(row)
	s = strings.TrimPrefix(s, "|")
	var cells []string
	var sb strings.Builder
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && s[i+1] == '|':
			sb.WriteByte('|')
			i += 2
			continue
		case c == '\\' && i+1 < len(s) && s[i+1] == '`':
			sb.WriteString("\\`")
			i += 2
			continue
		case c == '`':
			n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
			end := i + n
			if j := strings.Index(s[end:], s[i:i+n]); j >= 0 {
				end += j + n
			}
			sb.WriteString(strings.ReplaceAll(s[i:end], "\\|", "|"))
			i = end
			continue
		case c == '|':
			cells = append(cells, strings.TrimSpace(sb.String()))
			sb.Reset()
			i++
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	// What follows the last "|" is a cell only if there is something.
	if rest := strings.TrimSpace(sb.String()); rest != "" || len(cells) == 0 {
		cells = append(cells, rest)
	}
	return cells
}

// glyph is one character as shown, with its combining marks.
type glyph struct {
	text  string
	w     int
	style string // the escape sequences in effect
	fuzzy bool   // terminals disagree about its width
}

// glyphs splits styled text (the output of inline) into glyphs.
func glyphs(s string) []glyph {
	var out []glyph
	style := ""
	rs := []rune(s)
	for i := 0; i < len(rs); {
		r := rs[i]
		if r == 0x1b {
			j := i
			for j < len(rs) && rs[j] != 'm' {
				j++
			}
			j = min(j+1, len(rs))
			if code := string(rs[i:j]); code == sReset {
				style = ""
			} else {
				style += code
			}
			i = j
			continue
		}
		if r == '\t' {
			r = ' '
		}
		g := glyph{text: string(r), w: runeWidth(r), style: style}
		i++
		if isFlagLetter(r) && i < len(rs) && isFlagLetter(rs[i]) {
			g.text += string(rs[i])
			g.w, g.fuzzy = 2, true
			i++
		}
		// The wider guess is used for emoji sequences: too much room leaves
		// a gap, too little would overlap the next cell.
		for ; i < len(rs) && rs[i] != 0x1b; i++ {
			n := rs[i]
			switch {
			case n == 0x200d && i+1 < len(rs) && rs[i+1] != 0x1b:
				g.text += string(n)
				i++
				n = rs[i]
				g.w += runeWidth(n)
				g.fuzzy = true
			case n == 0xfe0f:
				g.w = max(g.w, 2)
				g.fuzzy = true
			case n >= 0x1f3fb && n <= 0x1f3ff && g.w >= 2: // skin tone
				g.w += 2
				g.fuzzy = true
			case n < 0x20 || runeWidth(n) > 0:
				goto done
			}
			g.text += string(n)
		}
	done:
		out = append(out, g)
	}
	return out
}

func isFlagLetter(r rune) bool { return r >= 0x1f1e6 && r <= 0x1f1ff }

func glyphsWidth(gs []glyph) (w int) {
	for _, g := range gs {
		w += g.w
	}
	return w
}

// textRows is the number of terminal rows that styled text s takes.
func textRows(s string, width int) int {
	rows, col := 1, 0
	for _, r := range ansiRE.ReplaceAllString(s, "") {
		w := runeWidth(r)
		if r == '\t' {
			w = min(8-col%8, max(width-1-col, 0)) // a tab never wraps
		}
		if col+w > width {
			rows++
			col = 0
		}
		col += w
	}
	return rows
}

var brRE = regexp.MustCompile(`(?i)^<br\s*/?>`)

// cellLines styles a cell and splits it at <br> (except in `code`).
func cellLines(cell, base string) [][]glyph {
	gs := glyphs(base + inline(cell, base))
	var lines [][]glyph
	start := 0
	for i := 0; i < len(gs); i++ {
		if gs[i].text != "<" || strings.HasSuffix(gs[i].style, cCode) {
			continue
		}
		var sb strings.Builder
		for _, g := range gs[i:min(i+8, len(gs))] {
			sb.WriteString(g.text)
		}
		if m := brRE.FindString(sb.String()); m != "" {
			lines = append(lines, trimGlyphs(gs[start:i]))
			start = i + len(m) // the match is ASCII: one glyph per byte
			i = start - 1
		}
	}
	return append(lines, trimGlyphs(gs[start:]))
}

func trimGlyphs(gs []glyph) []glyph {
	for len(gs) > 0 && gs[0].text == " " {
		gs = gs[1:]
	}
	for len(gs) > 0 && gs[len(gs)-1].text == " " {
		gs = gs[:len(gs)-1]
	}
	return gs
}

// canBreak reports whether a line may break between a and b: at spaces and
// around wide (CJK) characters.
func canBreak(a, b glyph) bool { return a.text == " " || b.text == " " || a.w > 1 || b.w > 1 }

// wrapGlyphs breaks one line into lines of at most width columns, at
// spaces where possible.
func wrapGlyphs(gs []glyph, width int) [][]glyph {
	var out [][]glyph
	for {
		gs = trimGlyphs(gs)
		n, w := 0, 0
		for n < len(gs) && w+gs[n].w <= width {
			w += gs[n].w
			n++
		}
		if n == len(gs) {
			return append(out, gs)
		}
		cut := n
		for cut > 0 && !canBreak(gs[cut-1], gs[cut]) {
			cut--
		}
		if cut == 0 {
			cut = max(n, 1) // a word longer than the column
		}
		out = append(out, trimGlyphs(gs[:cut]))
		gs = gs[cut:]
	}
}

// longestWord is the width of the widest unbreakable part of gs.
func longestWord(gs []glyph) int {
	best, w := 0, 0
	for i, g := range gs {
		if i > 0 && canBreak(gs[i-1], g) {
			w = 0
		}
		if g.text != " " {
			w += g.w
		}
		best = max(best, w)
	}
	return best
}

func writeGlyphs(sb *strings.Builder, gs []glyph) (fuzzy bool) {
	style := ""
	for _, g := range gs {
		if g.style != style {
			if style != "" {
				sb.WriteString(sReset)
			}
			sb.WriteString(g.style)
			style = g.style
		}
		sb.WriteString(g.text)
		fuzzy = fuzzy || g.fuzzy
	}
	if style != "" {
		sb.WriteString(sReset)
	}
	return fuzzy
}

// render draws the table for a terminal of width columns (0: unknown, no
// limit).
func (t *tableBuf) render(width int) string {
	cols := len(t.header)
	for _, r := range t.rows {
		cols = max(cols, len(r)) // extra cells are shown, not dropped
	}
	// cells[row][column] is a list of lines; row 0 is the header.
	cells := make([][][][]glyph, 0, len(t.rows)+1)
	for i, r := range append([][]string{t.header}, t.rows...) {
		base := ""
		if i == 0 {
			base = sBold
		}
		row := make([][][]glyph, cols)
		for c := range row {
			if c < len(r) {
				row[c] = cellLines(r[c], base)
			}
		}
		cells = append(cells, row)
	}
	widths := make([]int, cols)
	words := make([]int, cols)
	for _, row := range cells {
		for c, lines := range row {
			for _, l := range lines {
				widths[c] = max(widths[c], glyphsWidth(l))
				words[c] = max(words[c], longestWord(l))
			}
		}
	}
	if width > 0 {
		// Borders and padding take 3 columns per cell and 1 at the end; the
		// last terminal column stays free.
		if !fitColumns(widths, words, width-1-len(t.indent)-3*cols-1) {
			return t.records(cells, width)
		}
	}

	var sb strings.Builder
	rule := func(left, mid, right string) {
		sb.WriteString(t.indent + sDim + left)
		for c, w := range widths {
			if c > 0 {
				sb.WriteString(mid)
			}
			sb.WriteString(strings.Repeat("─", w+2))
		}
		sb.WriteString(right + sReset + "\n")
	}
	tall := false // some body row has several lines: separate the rows
	for i, row := range cells {
		for c, lines := range row {
			var wrapped [][]glyph
			for _, l := range lines {
				wrapped = append(wrapped, wrapGlyphs(l, widths[c])...)
			}
			row[c] = wrapped
			tall = tall || i > 0 && len(wrapped) > 1
		}
	}
	rule("┌", "┬", "┐")
	for i, row := range cells {
		if i == 1 || i > 1 && tall {
			rule("├", "┼", "┤")
		}
		height := 1
		for _, lines := range row {
			height = max(height, len(lines))
		}
		for n := 0; n < height; n++ {
			sb.WriteString(t.indent + sDim + "│" + sReset)
			col := len(t.indent) + 1 // columns written so far
			for c, lines := range row {
				var l []glyph
				if n < len(lines) {
					l = lines[n]
				}
				pad := widths[c] - glyphsWidth(l)
				left := 0
				if c < len(t.align) {
					switch t.align[c] {
					case 'r':
						left = pad
					case 'c':
						left = pad / 2
					}
				}
				sb.WriteString(strings.Repeat(" ", 1+left))
				fuzzy := writeGlyphs(&sb, l)
				sb.WriteString(strings.Repeat(" ", pad-left+1))
				col += widths[c] + 2
				if fuzzy && width > 0 {
					// Put the border in its column whatever width the
					// terminal gave the emoji.
					sb.WriteString("\x1b[" + itoa(col+1) + "G")
				}
				sb.WriteString(sDim + "│" + sReset)
				col++
			}
			sb.WriteString("\n")
		}
	}
	rule("└", "┴", "┘")
	return sb.String()
}

// fitColumns narrows widths until they add up to at most avail, the widest
// column first, keeping whole words where the space allows. It reports
// false if the columns would become too narrow to read.
func fitColumns(widths, words []int, avail int) bool {
	sum, low := 0, 0
	floor := make([]int, len(widths))
	for c := range widths {
		widths[c] = max(widths[c], 1)
		floor[c] = min(widths[c], max(words[c], 1), max(avail/len(widths), minCol))
		low += floor[c]
		sum += widths[c]
	}
	if sum <= avail {
		return true
	}
	if low > avail {
		return false
	}
	for ; sum > avail; sum-- {
		widest := -1
		for c, w := range widths {
			if w > floor[c] && (widest < 0 || w > widths[widest]) {
				widest = c
			}
		}
		widths[widest]--
	}
	return true
}

// records shows each row as "header: cell" lines, for terminals too narrow
// for the table.
func (t *tableBuf) records(cells [][][][]glyph, width int) string {
	var sb strings.Builder
	join := func(lines [][]glyph) {
		for i, l := range lines {
			if i > 0 {
				sb.WriteString(" ")
			}
			writeGlyphs(&sb, l)
		}
	}
	rule := t.indent + sDim + strings.Repeat("─", max(min(width-1-len(t.indent), 20), 1)) + sReset + "\n"
	body := cells[1:]
	if len(body) == 0 {
		body = [][][][]glyph{make([][][]glyph, len(cells[0]))}
	}
	sb.WriteString(rule)
	for _, row := range body {
		for c, lines := range row {
			if glyphsWidth(flat(cells[0][c]))+glyphsWidth(flat(lines)) == 0 {
				continue
			}
			sb.WriteString(t.indent)
			if h := cells[0][c]; glyphsWidth(flat(h)) > 0 {
				join(h)
				sb.WriteString(sDim + ":" + sReset + " ")
			}
			join(lines)
			sb.WriteString("\n")
		}
		sb.WriteString(rule)
	}
	return sb.String()
}

func flat(lines [][]glyph) (out []glyph) {
	for _, l := range lines {
		out = append(out, l...)
	}
	return out
}
