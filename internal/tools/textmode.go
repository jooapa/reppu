package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"reppu/internal/llm"
)

// TextModeInstructions describes the tool block syntax for backends without
// structured tool calls. It is placed in the system prompt.
const TextModeInstructions = `## Tools
You act by writing tool blocks. Each marker starts at the beginning of a line.
Read a file (one line; offset and limit are optional):
<<read path="main.go" offset="1" limit="400">>
Create or overwrite a file:
<<write path="notes.md">>
file content
<<end>>
Replace an exact snippet that occurs once (add all="true" to replace every occurrence):
<<edit path="main.go">>
<<old>>
exact old text
<<new>>
replacement text
<<end>>
Run a shell command in the project directory (timeout in seconds is optional):
<<bash timeout="120">>
go build ./...
<<end>>
After your blocks, stop and wait. Results come back in a message that starts with [tool results]. Never write results yourself. When the task is done, answer without tool blocks.`

// ParseTextTools extracts tool blocks from assistant text. It returns the
// text outside blocks, the calls found (with JSON arguments) and parse
// errors, which are reported back to the model.
func ParseTextTools(s string) (text string, calls []llm.ToolCall, errs []string) {
	lines := strings.Split(s, "\n")
	var out []string
	n := 0
	add := func(name string, args map[string]any) {
		b, _ := json.Marshal(args)
		calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("text_%d", n), Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(b)}})
		n++
	}
	for i := 0; i < len(lines); i++ {
		raw := strings.TrimRight(lines[i], "\r")
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "<<") || !strings.HasSuffix(line, ">>") {
			out = append(out, raw)
			continue
		}
		name, attrs, err := parseHeader(line)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		switch name {
		case "read":
			args := map[string]any{"path": attrs["path"]}
			for _, k := range []string{"offset", "limit"} {
				if v, ok := attrs[k]; ok {
					args[k] = v
				}
			}
			if attrs["path"] == "" {
				errs = append(errs, "<<read>> needs path=\"…\"")
				continue
			}
			add("read", args)
		case "write", "bash", "edit":
			body, next, ok := collect(lines, i+1)
			if !ok {
				errs = append(errs, fmt.Sprintf("<<%s>> block has no <<end>> line; nothing was done", name))
				i = len(lines)
				continue
			}
			i = next
			switch name {
			case "write":
				if attrs["path"] == "" {
					errs = append(errs, "<<write>> needs path=\"…\"")
					continue
				}
				content := strings.Join(body, "\n")
				if len(body) > 0 {
					content += "\n"
				}
				add("write", map[string]any{"path": attrs["path"], "content": content})
			case "bash":
				args := map[string]any{"command": strings.Join(body, "\n")}
				if v, ok := attrs["timeout"]; ok {
					args["timeout"] = v
				}
				add("bash", args)
			case "edit":
				old, repl, err := splitEdit(body)
				if err != nil || attrs["path"] == "" {
					if err == nil {
						err = fmt.Errorf("<<edit>> needs path=\"…\"")
					}
					errs = append(errs, err.Error())
					continue
				}
				args := map[string]any{"path": attrs["path"], "old": old, "new": repl}
				if attrs["all"] == "true" {
					args["all"] = true
				}
				add("edit", args)
			}
		case "end", "old", "new":
			errs = append(errs, fmt.Sprintf("stray <<%s>> marker outside a block", name))
		default:
			out = append(out, raw)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n")), calls, errs
}

// collect returns body lines up to the next <<end>> line.
func collect(lines []string, from int) ([]string, int, bool) {
	var body []string
	for j := from; j < len(lines); j++ {
		l := strings.TrimRight(lines[j], "\r")
		if strings.TrimSpace(l) == "<<end>>" {
			return body, j, true
		}
		body = append(body, l)
	}
	return nil, 0, false
}

func splitEdit(body []string) (old, repl string, err error) {
	oi, ni := -1, -1
	for i, l := range body {
		t := strings.TrimSpace(l)
		if t == "<<old>>" && oi < 0 {
			oi = i
		} else if t == "<<new>>" && oi >= 0 && ni < 0 {
			ni = i
		}
	}
	if oi != 0 || ni < 0 {
		return "", "", fmt.Errorf("<<edit>> block must contain <<old>> then <<new>>")
	}
	return strings.Join(body[oi+1:ni], "\n"), strings.Join(body[ni+1:], "\n"), nil
}

// parseHeader parses `<<name key="value" …>>`.
func parseHeader(line string) (string, map[string]string, error) {
	inner := strings.TrimSpace(line[2 : len(line)-2])
	name := inner
	rest := ""
	if i := strings.IndexAny(inner, " \t"); i >= 0 {
		name, rest = inner[:i], strings.TrimSpace(inner[i+1:])
	}
	attrs := map[string]string{}
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 {
			return name, nil, fmt.Errorf("bad attribute in %s", line)
		}
		key := strings.TrimSpace(rest[:eq])
		rest = strings.TrimSpace(rest[eq+1:])
		if rest == "" {
			return name, nil, fmt.Errorf("bad attribute in %s", line)
		}
		var val string
		if rest[0] == '"' {
			var sb strings.Builder
			j := 1
			closed := false
			for ; j < len(rest); j++ {
				if rest[j] == '\\' && j+1 < len(rest) && (rest[j+1] == '"' || rest[j+1] == '\\') {
					sb.WriteByte(rest[j+1])
					j++
					continue
				}
				if rest[j] == '"' {
					closed = true
					break
				}
				sb.WriteByte(rest[j])
			}
			if !closed {
				return name, nil, fmt.Errorf("unclosed quote in %s", line)
			}
			val = sb.String()
			rest = strings.TrimSpace(rest[j+1:])
		} else {
			j := strings.IndexAny(rest, " \t")
			if j < 0 {
				j = len(rest)
			}
			val = rest[:j]
			rest = strings.TrimSpace(rest[j:])
		}
		attrs[key] = val
	}
	return name, attrs, nil
}

// FormatTextResults renders results for a "[tool results]" user message.
func FormatTextResults(results []string) string {
	return "[tool results]\n" + strings.Join(results, "\n\n")
}
