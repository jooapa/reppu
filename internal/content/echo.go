package content

import (
	"strings"
	"unicode"
)

// Words splits text into lower-cased words without punctuation.
func Words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\''
	})
}

// Shingles returns the set of 8-word shingles of s.
func Shingles(s string) map[string]bool {
	ws := Words(s)
	set := map[string]bool{}
	for i := 0; i+8 <= len(ws); i++ {
		set[strings.Join(ws[i:i+8], " ")] = true
	}
	return set
}

// Overlap returns the share of a's 8-word shingles that also occur in b.
func Overlap(a string, b map[string]bool) float64 {
	sa := Shingles(a)
	if len(sa) == 0 {
		return 0
	}
	n := 0
	for s := range sa {
		if b[s] {
			n++
		}
	}
	return float64(n) / float64(len(sa))
}

// HasCJK reports whether s contains CJK ideographs, kana or hangul.
func HasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

// MostlyLatin reports whether most letters in s are ASCII.
func MostlyLatin(s string) bool {
	ascii, other := 0, 0
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return ascii > 0 && ascii >= 4*other
}
