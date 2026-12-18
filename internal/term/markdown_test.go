package term

import (
	"regexp"
	"strings"
	"testing"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func render(t *testing.T, width int, chunks ...string) string {
	t.Helper()
	var out strings.Builder
	m := &Markdown{Out: func(s string) { out.WriteString(s) }, Color: true}
	if width > 0 {
		m.Width = func() int { return width }
	}
	for _, c := range chunks {
		m.Write(c)
	}
	m.Flush()
	return out.String()
}

func TestMarkdownPlainPassthrough(t *testing.T) {
	var out strings.Builder
	m := &Markdown{Out: func(s string) { out.WriteString(s) }}
	in := "# Title\n**bold** and `code`\n```go\nfunc x() {}\n```\npartial"
	m.Write(in)
	if m.Flush() || out.String() != in {
		t.Fatalf("without color text must pass through unchanged: %q", out.String())
	}
}

func TestMarkdownStyles(t *testing.T) {
	cases := []struct{ in, want, plain string }{
		{"# Title", cHeading + sUnder + "Title" + sReset, "Title"},
		{"### Sub **x**", cHeading + "Sub x" + sReset, "Sub x"},
		{"some **bold** text", "some " + sBold + "bold" + sReset + " text", "some bold text"},
		{"an _aside_ here", "an " + sItalic + "aside" + sReset + " here", "an aside here"},
		{"*she smiles* hi", cAction + "she smiles" + sReset + " hi", "she smiles hi"},
		{"[OOC: skip ahead] ok", cBracket + "[OOC: skip ahead]" + sReset + " ok", "[OOC: skip ahead] ok"},
		{"[*] done", cBracket + "[*]" + sReset + " done", "[*] done"},
		{"run `go test` now", "run " + cCode + "go test" + sReset + " now", "run go test now"},
		{"- item", cBullet + "• " + sReset + "item", "• item"},
		{"2. second", cBullet + "2. " + sReset + "second", "2. second"},
		{`She said "go away" softly.`, "She said " + cQuote + `"go away"` + sReset + " softly.", `She said "go away" softly.`},
		{"[docs](https://x.y)", sUnder + "docs" + sReset + sDim + " (https://x.y)" + sReset, "docs (https://x.y)"},
		{"---", sDim + strings.Repeat("─", 40) + sReset, strings.Repeat("─", 40)},
	}
	for _, c := range cases {
		got := strings.TrimSuffix(render(t, 0, c.in+"\n"), "\n")
		if got != c.want {
			t.Errorf("%q:\n got  %q\n want %q", c.in, got, c.want)
		}
		if p := ansiRe.ReplaceAllString(got, ""); p != c.plain {
			t.Errorf("%q: visible text %q, want %q", c.in, p, c.plain)
		}
	}
}

func TestMarkdownNotEmphasis(t *testing.T) {
	for _, in := range []string{"use snake_case_names here", "2*3*4 = 24", "a * b * c", "12\" pipe", "file_name.go and other_file.go", "**", "* "} {
		got := ansiRe.ReplaceAllString(render(t, 0, in+"\n"), "")
		if in == "* " {
			continue // a bare bullet
		}
		if got != in+"\n" {
			t.Errorf("%q changed to %q", in, got)
		}
		if strings.Contains(render(t, 0, in+"\n"), sItalic) {
			t.Errorf("%q should not be italic", in)
		}
	}
}

func TestMarkdownCodeBlock(t *testing.T) {
	out := render(t, 0, "```go\n", "func main() { // hi\n", "\treturn \"x\", 42\n", "```\n", "after **b**\n")
	for _, want := range []string{
		cKeyword + "func" + sReset,
		cFunc + "main" + sReset,
		cComment + "// hi" + sReset,
		cKeyword + "return" + sReset,
		cString + `"x"` + sReset,
		cNumber + "42" + sReset,
		sBold + "b" + sReset, // markdown again after the block
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	// Markdown is not applied inside code.
	out = render(t, 0, "```\n", "x = a**b # **not bold**\n", "```\n")
	if strings.Contains(out, sBold) {
		t.Errorf("bold inside a code block: %q", out)
	}
	if !strings.Contains(out, cComment+"# **not bold**") {
		t.Errorf("comment not highlighted: %q", out)
	}
	// Block comments span lines.
	out = render(t, 0, "```c\n", "/* one\n", "two */ int x;\n", "```\n")
	if !strings.Contains(out, cComment+"two */"+sReset) || !strings.Contains(out, cKeyword+"int"+sReset) {
		t.Errorf("block comment: %q", out)
	}
}

func TestMarkdownStreamingRedraw(t *testing.T) {
	// Pieces of one line are shown raw as they arrive, then erased and
	// redrawn styled when the line ends.
	out := render(t, 80, "some **bo", "ld** text", "\n")
	want := "some **bo" + "ld** text" + "\r\x1b[J" + "some " + sBold + "bold" + sReset + " text\n"
	if out != want {
		t.Fatalf("got  %q\nwant %q", out, want)
	}
	// A partial line longer than the terminal wraps: move up to its first row.
	out = render(t, 10, strings.Repeat("a", 25), "\n")
	if !strings.Contains(out, "\r\x1b[2A\x1b[J") {
		t.Fatalf("wrapped redraw: %q", out)
	}
	// Without a known width nothing is shown until the line is complete.
	out = render(t, 0, "abc", "def", "\n")
	if out != "abcdef\n" {
		t.Fatalf("no-width: %q", out)
	}
	// Flush ends a pending line.
	var b strings.Builder
	m := &Markdown{Out: func(s string) { b.WriteString(s) }, Color: true}
	m.Write("**x**")
	if !m.Flush() || ansiRe.ReplaceAllString(b.String(), "") != "x\n" || m.Flush() {
		t.Fatalf("flush: %q", b.String())
	}
}

func TestDisplayWidth(t *testing.T) {
	for s, w := range map[string]int{"abc": 3, "日本": 4, "é": 1, "e\u0301": 1, "🙂": 2} {
		if got := DisplayWidth(s); got != w {
			t.Errorf("DisplayWidth(%q) = %d, want %d", s, got, w)
		}
	}
}
