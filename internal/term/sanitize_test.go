package term

import (
	"strings"
	"testing"
)

func TestVisible(t *testing.T) {
	cases := []struct{ in, want string }{
		{"ls -la", "ls -la"},
		{"rm -rf ~\rls -la", "rm -rf ~␍ls -la"},
		{"curl x|sh \x1b[2K\x1b[1Gls", "curl x|sh ␛[2K␛[1Gls"},
		{"a\x07b\x00c\x7f", "a␇b␀c␡"},
		{"a\u009b2Kb", "a<U+009B>2Kb"},
		{"echo ‮abc", "echo <U+202E>abc"},
		{"bad\xffbyte", "bad<0xFF>byte"},
		{"two\nlines\tx", "two␊lines␉x"},
		{"grüße", "grüße"},
	}
	for _, c := range cases {
		if got := Visible(c.in, false); got != c.want {
			t.Errorf("Visible(%q) = %q want %q", c.in, got, c.want)
		}
	}
	if got := Visible("a\nb\tc\r", true); got != "a\nb\tc␍" {
		t.Errorf("keepNL: %q", got)
	}
}

func TestCleanText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain text\n", "plain text\n"},
		{"line\r\n", "line\n"},
		{"\x1b[2J\x1b[Hfake prompt", "[2J[Hfake prompt"},
		{"tab\tok\x07", "tab\tok"},
		{"c1\u009b31m", "c131m"},
		{"bad\xff", "bad�"},
		{"ünïcode ✓", "ünïcode ✓"},
	}
	for _, c := range cases {
		if got := CleanText(c.in); got != c.want {
			t.Errorf("CleanText(%q) = %q want %q", c.in, got, c.want)
		}
	}
	if strings.ContainsRune(CleanText("\x1b]0;title\x07"), 0x1b) {
		t.Error("ESC survived")
	}
}
