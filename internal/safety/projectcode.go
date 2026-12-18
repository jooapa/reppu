package safety

import (
	"path/filepath"
	"strings"
)

// projectRunners run code from the project directory (build scripts,
// test files, package scripts, the script given as an argument).
var projectRunners = map[string]bool{
	"make": true, "gmake": true, "ninja": true, "cmake": true, "meson": true, "bazel": true, "scons": true,
	"cargo": true, "npm": true, "npx": true, "yarn": true, "pnpm": true, "node": true, "deno": true, "bun": true,
	"python": true, "python3": true, "pip": true, "pip3": true, "pytest": true, "tox": true, "nox": true,
	"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "perl": true, "ruby": true, "rake": true,
	"php": true, "mvn": true, "gradle": true, "just": true, "task": true,
}

// RunsProjectCode returns a description when cmd executes code from the
// project (go test/run/generate, make, ./script, …), or "". Without the
// sandbox such commands need approval even when allowlisted: model-written
// code would run with the user's full rights.
func RunsProjectCode(cmd string) string {
	stripped, _ := stripHeredocs(cmd)
	for _, part := range SplitCommand(stripped) {
		ws := Words(part)
		if len(ws) == 0 {
			continue
		}
		prog := ws[0]
		if strings.Contains(prog, "/") {
			switch filepath.Dir(prog) {
			case "/bin", "/usr/bin", "/usr/local/bin", "/sbin", "/usr/sbin":
			default:
				return quote(prog) + " runs a program from the project"
			}
		}
		base := filepath.Base(prog)
		if projectRunners[base] {
			return quote(base) + " runs project code"
		}
		if base == "go" {
			for i := 1; i < len(ws); i++ {
				w := ws[i]
				if w == "-C" {
					i++ // go -C DIR
					continue
				}
				if strings.HasPrefix(w, "-") {
					continue
				}
				if w == "test" || w == "run" || w == "generate" {
					return quote("go "+w) + " runs project code"
				}
				break
			}
		}
	}
	return ""
}

// InvokesGit reports whether cmd runs git itself (git init, git config,
// git remote add change .git on purpose).
func InvokesGit(cmd string) bool {
	stripped, _ := stripHeredocs(cmd)
	for _, part := range SplitCommand(stripped) {
		if ws := Words(part); len(ws) > 0 && filepath.Base(ws[0]) == "git" {
			return true
		}
	}
	return false
}
