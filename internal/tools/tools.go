// Package tools implements the read, write, edit and bash tools, the
// file-state table and the text-mode tool block parser.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"reppu/internal/llm"
	"reppu/internal/safety"
)

// Definitions returns the tool definitions sent in requests. Kept short: the
// whole block stays under 400 tokens.
func Definitions() []llm.Tool {
	def := func(name, desc, params string) llm.Tool {
		return llm.Tool{Type: "function", Function: llm.ToolFuncDef{Name: name, Description: desc, Parameters: json.RawMessage(params)}}
	}
	return []llm.Tool{
		def("read", "Read a text file. Returns numbered lines. Use offset/limit for big files.",
			`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","description":"first line, 1-based"},"limit":{"type":"integer","description":"max lines, default 400"}},"required":["path"]}`),
		def("write", "Create or overwrite a file with the given content.",
			`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`),
		def("edit", "Replace an exact text snippet in a file. old must match exactly once.",
			`{"type":"object","properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"all":{"type":"boolean","description":"replace every occurrence"}},"required":["path","old","new"]}`),
		def("bash", "Run a shell command in the project directory. Non-interactive. Output is truncated.",
			`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"integer","description":"seconds, default 120"}},"required":["command"]}`),
	}
}

// Answer is the user's response to a command approval prompt.
type Answer struct {
	Run     bool
	Command string // possibly edited command
	Always  bool   // add the suggested pattern to the project allowlist
	Reason  string // reason given for a denial
}

// Approver asks the user for decisions.
type Approver interface {
	// ApproveCommand asks whether to run cmd.
	ApproveCommand(cmd string, v safety.Verdict) Answer
	// Confirm asks a yes/no question.
	Confirm(question string) bool
}

// FileState is one entry of the file-state table.
type FileState struct {
	Hash          [32]byte
	Size          int64
	LastReadStep  int
	LastWriteStep int
}

// FileTable tracks files reppu read or wrote.
type FileTable struct {
	mu    sync.Mutex
	Files map[string]*FileState
}

// NewFileTable returns an empty table.
func NewFileTable() *FileTable { return &FileTable{Files: map[string]*FileState{}} }

func (t *FileTable) get(rel string) *FileState {
	f := t.Files[rel]
	if f == nil {
		f = &FileState{}
		t.Files[rel] = f
	}
	return f
}

// RecordRead stores the hash of content read at step.
func (t *FileTable) RecordRead(rel string, data []byte, step int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.get(rel)
	f.Hash, f.Size, f.LastReadStep = sha256.Sum256(data), int64(len(data)), step
}

// RecordWrite stores the hash of content written at step.
func (t *FileTable) RecordWrite(rel string, data []byte, step int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.get(rel)
	f.Hash, f.Size, f.LastWriteStep = sha256.Sum256(data), int64(len(data)), step
}

// WrittenAfter reports whether rel was written at a step after step.
func (t *FileTable) WrittenAfter(rel string, step int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.Files[rel]
	return f != nil && f.LastWriteStep > step
}

// ChangedOnDisk returns tracked files whose content changed outside reppu,
// and updates their recorded hashes.
func (t *FileTable) ChangedOnDisk(root string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for rel, f := range t.Files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		var h [32]byte
		if err == nil {
			h = sha256.Sum256(data)
		}
		if h != f.Hash {
			out = append(out, rel)
			f.Hash, f.Size = h, int64(len(data))
		}
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Result is the outcome of one tool call.
type Result struct {
	Tool    string
	Path    string // relative path for file tools
	Output  string // text sent to the model
	Full    string // untruncated output for /show
	Summary string // one dim line for the screen
	IsError bool
	// For read: line range and total lines. For bash: exit code and lines.
	Start, End, Total int
	Exit              int
	Tail              string // bash: last 3 lines of output
	Command           string // bash: command that ran
}

// Env holds everything tools need.
type Env struct {
	Paths    *safety.PathPolicy
	Backups  *safety.Backups
	Files    *FileTable
	Approver Approver
	Policy   *safety.Policy
	// AddAllow persists an [a]lways answer.
	AddAllow func(pattern string)
	// Sandbox settings for bash.
	Sandbox        bool   // run commands under Landlock
	SandboxSelf    string // path of the reppu binary (helper)
	AllowNet       bool   // network_in_commands
	SandboxOffOnce bool   // set by /sandbox off after confirmation
	NonInteractive bool
	// NoImages refuses image attachments: the model cannot see them.
	NoImages bool
	Step     int
	// OnOutput receives bash output as it streams (may be nil).
	OnOutput func([]byte)
	// OnStart is called right before a command starts (may be nil).
	OnStart func(cmd string)
	// OnWarn shows a warning to the user (may be nil).
	OnWarn func(msg string)

	runMu   sync.Mutex
	runPgid int           // process group of the running command, 0 if none
	runDone chan struct{} // closed when that command has exited
}

// Run executes the named tool with JSON arguments. Errors become results.
func (e *Env) Run(ctx context.Context, name, args string) Result {
	var r Result
	switch name {
	case "read":
		r = e.read(args)
	case "write":
		r = e.write(args)
	case "edit":
		r = e.edit(args)
	case "bash":
		r = e.bash(ctx, args)
	default:
		r = errResult(name, "", fmt.Sprintf("unknown tool %q; available: read, write, edit, bash", name))
	}
	r.Tool = name
	// Everything that can reach the model, the screen or the session log is
	// redacted: eviction stubs reuse Tail and Command.
	r.Output = safety.Redact(r.Output)
	r.Tail = safety.Redact(r.Tail)
	r.Command = safety.Redact(r.Command)
	r.Summary = safety.Redact(r.Summary)
	if r.Full == "" {
		r.Full = r.Output
	} else {
		r.Full = safety.Redact(r.Full)
	}
	return r
}

func errResult(tool, path, msg string) Result {
	s := tool
	if path != "" {
		s += " " + path
	}
	return Result{Tool: tool, Path: path, Output: "error: " + msg, Summary: s + " → error: " + firstLine(msg), IsError: true}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// flexInt accepts 12 or "12".
type flexInt struct {
	V   int
	Set bool
}

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		fl, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return fmt.Errorf("not an integer: %s", b)
		}
		v = int(fl)
	}
	f.V, f.Set = v, true
	return nil
}

// flexBool accepts true or "true".
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = flexBool(s == "true" || s == "1" || s == "yes")
	return nil
}

func decodeArgs(args string, v any) error {
	args = strings.TrimSpace(args)
	if args == "" {
		args = "{}"
	}
	if err := json.Unmarshal([]byte(args), v); err != nil {
		return fmt.Errorf("invalid arguments (need JSON object): %v", err)
	}
	return nil
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func isBinary(data []byte) bool {
	n := min(len(data), 8192)
	for _, b := range data[:n] {
		if b == 0 {
			return true
		}
	}
	return false
}
