package term

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var seqRe = regexp.MustCompile(`^\x1b\[([0-9;]*)([A-Za-z])`)

// screen plays terminal output and returns the visible lines, so tests see
// what is left after erasing and redrawing.
func screen(t *testing.T, width int, out string) string {
	t.Helper()
	var rows [][]string
	row, col := 0, 0
	line := func() {
		for len(rows) <= row {
			rows = append(rows, nil)
		}
	}
	line()
	for out != "" {
		if m := seqRe.FindStringSubmatch(out); m != nil {
			n, _ := strconv.Atoi(m[1])
			switch m[2] {
			case "A":
				if row -= n; row < 0 {
					t.Fatalf("cursor moved above the first row")
				}
			case "G":
				col = n - 1
			case "J":
				rows = rows[:row+1]
				rows[row] = rows[row][:min(col, len(rows[row]))]
			}
			out = out[len(m[0]):]
			continue
		}
		r := []rune(out)[0]
		out = out[len(string(r)):]
		switch r {
		case '\n':
			row, col = row+1, 0
			line()
			continue
		case '\r':
			col = 0
			continue
		}
		w := runeWidth(r)
		if w == 0 {
			if col > 0 {
				rows[row][col-1] += string(r)
			}
			continue
		}
		if col+w > width {
			row, col = row+1, 0
			line()
		}
		for len(rows[row]) < col+w {
			rows[row] = append(rows[row], " ")
		}
		rows[row][col] = string(r)
		if w == 2 {
			rows[row][col+1] = ""
		}
		col += w
	}
	var ls []string
	for _, r := range rows {
		ls = append(ls, strings.TrimRight(strings.Join(r, ""), " "))
	}
	return strings.TrimRight(strings.Join(ls, "\n"), "\n")
}

// checkTable streams in whole, by character and in odd pieces, and
// compares what stays on the screen.
func checkTable(t *testing.T, width int, in, want string) {
	t.Helper()
	want = strings.Trim(want, "\n")
	for _, size := range []int{len(in), 1, 2, 3, 7} {
		var chunks []string
		for rs := []rune(in); len(rs) > 0; {
			n := min(size, len(rs))
			chunks = append(chunks, string(rs[:n]))
			rs = rs[n:]
		}
		if got := screen(t, width, render(t, width, chunks...)); got != want {
			t.Errorf("pieces of %d, width %d:\n%s\nwant:\n%s", size, width, got, want)
			return
		}
	}
}

func TestTable(t *testing.T) {
	checkTable(t, 80, `Prices:

| Item | Qty | Note |
|:-----|----:|:----:|
| **Apple** | 3 | a \| b |
| `+"`x|y`"+` | 12 |
| 日本 | 1 | ok ✅ | extra |

After | text.
`, `
Prices:

┌───────┬─────┬───────┬───────┐
│ Item  │ Qty │ Note  │       │
├───────┼─────┼───────┼───────┤
│ Apple │   3 │ a | b │       │
│ x|y   │  12 │       │       │
│ 日本  │   1 │ ok ✅ │ extra │
└───────┴─────┴───────┴───────┘

After | text.`)
}

func TestTableEnds(t *testing.T) {
	box := `
┌───┬───┐
│ a │ b │
├───┼───┤
│ 1 │ 2 │
└───┴───┘`
	// At the end of a reply, with and without a newline, without outer
	// pipes, and directly followed by other text.
	checkTable(t, 80, "| a | b |\n|---|---|\n| 1 | 2 |", box)
	checkTable(t, 80, "| a | b |\n|---|---|\n| 1 | 2 |\n", box)
	checkTable(t, 80, "a | b\n--- | ---\n1 | 2\n", box)
	checkTable(t, 80, "| a | b |\n|---|---|\n| 1 | 2 |\nNext x | y\n", box+"\nNext x | y")
	checkTable(t, 80, "| a | b |\n|---|---|\n| 1 | 2 |\n```\n| c |\n|---|\n```\n", box+"\n```\n| c |\n|---|\n```")
	// Cut off in the separator or in a row.
	checkTable(t, 80, "| a | b |\n|---|--", `
┌───┬───┐
│ a │ b │
└───┴───┘`)
	checkTable(t, 80, "| a | b |\n|---|---|\n| 1", `
┌───┬───┐
│ a │ b │
├───┼───┤
│ 1 │   │
└───┴───┘`)
	// Indented (in a list).
	checkTable(t, 80, "- x:\n\n  | a |\n  |---|\n  | 1 |\n", "• x:\n\n  ┌───┐\n  │ a │\n  ├───┤\n  │ 1 │\n  └───┘")
}

func TestTableWrap(t *testing.T) {
	in := "| Name | Description |\n|---|---|\n| one | some `longer code` text that wraps<br>new line |\n| two | short |\n"
	checkTable(t, 32, in, `
┌──────┬──────────────────────┐
│ Name │ Description          │
├──────┼──────────────────────┤
│ one  │ some longer code     │
│      │ text that wraps      │
│      │ new line             │
├──────┼──────────────────────┤
│ two  │ short                │
└──────┴──────────────────────┘`)
	checkTable(t, 16, in, `
───────────────
Name: one
Description: som
e longer code te
xt that wraps ne
w line
───────────────
Name: two
Description: sho
rt
───────────────`)
	// No table line is ever wider than the terminal, and no text is lost.
	long := "| k | " + strings.Repeat("x", 90) + " | 日本語日本語日本語 |\n|-|-|-|\n| 👨‍👩‍👧 | **bold words here** | ⚠️ " + strings.Repeat("w ", 40) + "|\n"
	for w := 1; w < 140; w++ {
		out := render(t, w, long)
		out = ansiRe.ReplaceAllString(out[strings.LastIndex(out, "\x1b[J"):], "")
		if strings.Contains(out, "┌") {
			for _, l := range strings.Split(out, "\n") {
				if DisplayWidth(l) >= w {
					t.Fatalf("width %d: line of %d: %q", w, DisplayWidth(l), l)
				}
			}
		}
		if strings.Count(out, "x") != 90 || strings.Count(out, "w") != 41 || strings.Count(out, "日") != 3 {
			t.Fatalf("width %d: text lost:\n%s", w, out)
		}
	}
}

func TestNotTable(t *testing.T) {
	for _, in := range []string{
		"a | b\nc | d\n",
		"run `a | b`\n---\n",
		"x | y\n- item\n",
		"x | y | z\n--- | ---\n",
		"a || b\n\ntext\n",
		"```\n| a | b |\n|---|---|\n| 1 | 2 |\n```\n",
	} {
		if out := render(t, 80, in); strings.Contains(out, "┌") || strings.Contains(out, "table…") {
			t.Errorf("%q drawn as a table: %q", in, out)
		}
	}
	// Text with a "|" is shown as it arrives, and lines at once when done.
	var out strings.Builder
	m := &Markdown{Out: func(s string) { out.WriteString(s) }, Color: true, Width: func() int { return 80 }}
	m.Write("either a ")
	m.Write("| b")
	if out.String() != "either a | b" {
		t.Fatalf("partial line delayed: %q", out.String())
	}
	m.Write("\nnext")
	if got := screen(t, 80, out.String()); got != "either a | b\nnext" {
		t.Fatalf("line delayed: %q", got)
	}
	// Other output in between: the line above it is no longer a header.
	out.Reset()
	m.Reset()
	m.Write("| a |\n")
	if m.Break() {
		t.Fatal("nothing was pending")
	}
	m.Write("|---|\n")
	if strings.Contains(out.String(), "A") {
		t.Fatalf("erased across other output: %q", out.String())
	}
}

func TestTableUnknownWidth(t *testing.T) {
	in := "x | y\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\nc | d"
	got := ansiRe.ReplaceAllString(render(t, 0, in), "")
	want := "x | y\n\n┌───┬───┐\n│ a │ b │\n├───┼───┤\n│ 1 │ 2 │\n└───┴───┘\n\nc | d\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestTableHeaderRows(t *testing.T) {
	// A header that wrapped over several rows is erased completely.
	in := "Text\n| " + strings.Repeat("日本 ", 12) + "| b |\n|---|---|\n| 1 | 2 |\n"
	for w := 20; w < 80; w++ {
		for _, chunks := range [][]string{{in}, strings.SplitAfter(in, "")} {
			got := screen(t, w, render(t, w, chunks...))
			if !strings.HasPrefix(got, "Text\n┌") {
				t.Fatalf("width %d:\n%s", w, got)
			}
		}
	}
}

func TestTableStyles(t *testing.T) {
	out := render(t, 80, "| **h** |\n|---|\n| `a<br>b` **c** |\n| 👍🏽 |\n")
	for _, want := range []string{
		sBold + sBold + "h" + sReset,
		cCode + "a<br>b" + sReset + " " + sBold + "c" + sReset,
		"👍🏽     \x1b[12G" + sDim + "│", // the border is placed by column
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}
