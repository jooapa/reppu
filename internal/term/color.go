package term

import (
	"fmt"
	"strconv"
	"strings"
)

var namedColors = map[string]int{
	"black": 0, "red": 1, "green": 2, "yellow": 3, "blue": 4, "magenta": 5, "cyan": 6, "white": 7,
	"gray": 8, "grey": 8, "bright-red": 9, "bright-green": 10, "bright-yellow": 11, "bright-blue": 12,
	"bright-magenta": 13, "bright-cyan": 14, "bright-white": 15,
	"orange": 208, "pink": 211, "purple": 135, "teal": 37,
}

// ColorNames lists the color names a mode may use.
func ColorNames() []string {
	return []string{"red", "green", "yellow", "blue", "magenta", "cyan", "white", "gray", "orange", "pink",
		"purple", "teal", "bright-red", "bright-green", "bright-yellow", "bright-blue", "bright-magenta",
		"bright-cyan", "bright-white", "black"}
}

// ParseColor reads a color: a name (see ColorNames), "#rrggbb", or a
// 256-color number. It returns the SGR parameters for the foreground and
// the background.
func ParseColor(spec string) (fg, bg string, err error) {
	s := strings.ToLower(strings.TrimSpace(spec))
	if n, ok := namedColors[s]; ok {
		return "38;5;" + strconv.Itoa(n), "48;5;" + strconv.Itoa(n), nil
	}
	if strings.HasPrefix(s, "#") && len(s) == 7 {
		v, perr := strconv.ParseUint(s[1:], 16, 32)
		if perr == nil {
			r, g, b := v>>16&255, v>>8&255, v&255
			return fmt.Sprintf("38;2;%d;%d;%d", r, g, b), fmt.Sprintf("48;2;%d;%d;%d", r, g, b), nil
		}
	}
	if n, perr := strconv.Atoi(s); perr == nil && n >= 0 && n <= 255 {
		return "38;5;" + s, "48;5;" + s, nil
	}
	return "", "", fmt.Errorf("unknown color %q (a name like cyan or orange, #rrggbb, or 0-255)", spec)
}

// defaultPalette colors modes that do not set one.
var defaultPalette = []string{"cyan", "magenta", "yellow", "green", "blue", "orange", "pink", "teal"}

// ModeColor returns the SGR foreground and background parameters for a
// mode: its own color, or one picked from its name.
func ModeColor(name, spec string) (fg, bg string) {
	if spec != "" {
		if f, b, err := ParseColor(spec); err == nil {
			return f, b
		}
	}
	h := 0
	for _, c := range name {
		h = h*31 + int(c)
	}
	if h < 0 {
		h = -h
	}
	f, b, _ := ParseColor(defaultPalette[h%len(defaultPalette)])
	return f, b
}
