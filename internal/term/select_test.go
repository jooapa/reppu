package term

import (
	"strings"
	"testing"
)

func TestSelectText(t *testing.T) {
	s := NewScreen(nil, nil)
	s.write("first \x1b[1mbold\x1b[0m line\n")
	s.write("a long line that wraps around the narrow screen https://example.com/a/very/long/url/that/splits\n")
	s.write("last")
	s.frame(30, 30)
	// Row 2 of the terminal is the first conversation row.
	s.handle(Key{Kind: KeyMouseDown, X: 7, Y: 2})
	s.handle(Key{Kind: KeyMouseDrag, X: 3, Y: 30}) // past the bottom: to the end
	got := s.selText()
	want := "bold line\na long line that wraps around the narrow screen https://example.com/a/very/long/url/that/splits\nlast"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	rows, _, _, _ := s.frame(30, 30)
	if !strings.Contains(rows[1], "\x1b[7m") || strings.Contains(rows[1], "\x1b[7mfirst") {
		t.Fatalf("highlight %q", rows[1])
	}
	s.sel.dragging = false // released
	s.handle(Key{Kind: KeyRune, R: 'x'})
	if s.sel.on {
		t.Fatal("a key should drop the selection")
	}
}

func TestHighlightCols(t *testing.T) {
	got := highlightCols("ab\x1b[1mcd\x1b[0mef", 1, 5)
	want := "a\x1b[7mb\x1b[1m\x1b[7mcd\x1b[0m\x1b[7me\x1b[27mf"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := sliceCols("a界b", 2, 3); got != "界" {
		t.Fatalf("wide: %q", got)
	}
}
