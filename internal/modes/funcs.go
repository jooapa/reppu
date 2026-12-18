package modes

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"unicode/utf8"
)

// RuntimeFuncs are template functions that need the running session; the
// content package binds them (see Mode.Bind). Until then they fail.
var RuntimeFuncs = []string{"withMemory", "tmpl", "hasTemplate", "rel", "hasCJK", "mostlyLatin", "overlap", "letterWords"}

func placeholderFuncs() template.FuncMap {
	fm := Funcs()
	for _, n := range RuntimeFuncs {
		name := n
		fm[name] = func(...any) (string, error) { return "", fmt.Errorf("%s is not available here", name) }
	}
	return fm
}

// Funcs are the plain template functions of mode files.
func Funcs() template.FuncMap {
	return template.FuncMap{
		"trim":        strings.TrimSpace,
		"trimLeft":    strings.TrimLeft,
		"trimRight":   strings.TrimRight,
		"trimPrefix":  strings.TrimPrefix,
		"trimSuffix":  strings.TrimSuffix,
		"lower":       strings.ToLower,
		"upper":       strings.ToUpper,
		"hasPrefix":   strings.HasPrefix,
		"hasSuffix":   strings.HasSuffix,
		"contains":    strings.Contains,
		"containsAny": strings.ContainsAny,
		"indexOf":     strings.Index,
		"lastIndexOf": strings.LastIndex,
		"replace":     strings.ReplaceAll,
		"split":       strings.Split,
		"fields":      strings.Fields,
		"wordCount":   func(s string) int { return len(strings.Fields(s)) },
		"repeat":      strings.Repeat,
		"join":        join,
		"after":       after,
		"before":      before,
		"beforeAny":   beforeAny,
		"firstWords":  FirstWords,
		"tail":        TailChars,
		"quote":       strconv.Quote,
		"match":       match,
		"hasAnyPrefix": func(s string, list any) bool {
			for _, p := range strs(list) {
				if strings.HasPrefix(s, p) {
					return true
				}
			}
			return false
		},
		"pick": pick,
		"first": func(list any) any {
			l := items(list)
			if len(l) == 0 {
				return nil
			}
			return l[0]
		},
		"last": func(list any) any {
			l := items(list)
			if len(l) == 0 {
				return nil
			}
			return l[len(l)-1]
		},
		"lastN": func(list any, n any) []any {
			l := items(list)
			k := Int(n)
			if k < len(l) && k >= 0 {
				l = l[len(l)-k:]
			}
			return l
		},
		"where":     where,
		"lastWhere": lastWhere,
		"has":       has,
		"list":      func(xs ...any) []any { return xs },
		"atoi":      Int,
		"add":       func(a, b any) int { return Int(a) + Int(b) },
		"sub":       func(a, b any) int { return Int(a) - Int(b) },
		"mul":       func(a, b any) int { return Int(a) * Int(b) },
		"div": func(a, b any) int {
			if Int(b) == 0 {
				return 0
			}
			return Int(a) / Int(b)
		},
		"str": func(v any) string { return fmt.Sprint(v) },
	}
}

// Int converts a number or numeric text to an int (0 when it is neither).
func Int(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(math.Round(x))
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func items(list any) []any {
	switch l := list.(type) {
	case []any:
		return l
	case nil:
		return nil
	}
	rv := reflect.ValueOf(list)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func strs(list any) []string {
	var out []string
	for _, x := range items(list) {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

func join(list any, sep string) string { return strings.Join(strs(list), sep) }

// after returns s after the first sep (s itself when sep is not there).
func after(s, sep string) string {
	if i := strings.Index(s, sep); i >= 0 {
		return s[i+len(sep):]
	}
	return s
}

// before returns s up to sep when sep is there and not at the start.
func before(s, sep string) string {
	if i := strings.Index(s, sep); i > 0 {
		return s[:i]
	}
	return s
}

// beforeAny returns s up to the first of chars when that is not at the start.
func beforeAny(s, chars string) string {
	if i := strings.IndexAny(s, chars); i > 0 {
		return s[:i]
	}
	return s
}

// FirstWords returns the first n words of s, with "…" when there are more.
func FirstWords(s string, n int) string {
	ws := strings.Fields(s)
	if len(ws) > n {
		return strings.Join(ws[:n], " ") + "…"
	}
	return strings.Join(ws, " ")
}

// TailChars returns about the last n bytes of s, starting at a line break
// when one is near, with "…" in front when it cut something.
func TailChars(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	if i := strings.Index(s[cut:], "\n"); i >= 0 && i < 400 {
		cut += i + 1
	}
	return "…" + s[cut:]
}

var reCache sync.Map

// match returns the first group of pattern in s (or the whole match when
// the pattern has no group); "" when it does not match.
func match(pattern, s string) (string, error) {
	var re *regexp.Regexp
	if v, ok := reCache.Load(pattern); ok {
		re = v.(*regexp.Regexp)
	} else {
		var err error
		if re, err = regexp.Compile(pattern); err != nil {
			return "", err
		}
		reCache.Store(pattern, re)
	}
	m := re.FindStringSubmatch(s)
	switch {
	case m == nil:
		return "", nil
	case len(m) > 1:
		return m[1], nil
	}
	return m[0], nil
}

// pick returns the item of list that word names: the same word, or (three
// letters or more) its start, case ignored. "" when none does.
func pick(word string, list any) string {
	w := strings.ToLower(strings.TrimSpace(word))
	if w == "" {
		return ""
	}
	for _, l := range strs(list) {
		if w == l || (len(w) >= 3 && strings.HasPrefix(l, w)) {
			return l
		}
	}
	return ""
}

func field(item any, key string) any {
	if m, ok := item.(map[string]any); ok {
		return m[key]
	}
	return nil
}

// where returns the items of list whose key equals value.
func where(list any, key string, value any) []any {
	var out []any
	for _, x := range items(list) {
		if fmt.Sprint(field(x, key)) == fmt.Sprint(value) {
			out = append(out, x)
		}
	}
	return out
}

// lastWhere returns the end of list that holds its last n items whose key
// equals value (the whole list when there are fewer).
func lastWhere(list any, key string, value any, n any) []any {
	l := items(list)
	k := Int(n)
	start := len(l)
	for found := 0; start > 0 && found < k; {
		start--
		if fmt.Sprint(field(l[start], key)) == fmt.Sprint(value) {
			found++
		}
	}
	return l[start:]
}

// has reports whether a map holds key.
func has(m any, key string) bool {
	mm, ok := m.(map[string]any)
	if !ok {
		return false
	}
	_, ok = mm[key]
	return ok
}
