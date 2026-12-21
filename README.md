# Reppu Harness

**Pack it with your own modes.** Zero dependencies.

*Reppu* is Finnish for backpack: it starts empty, and you fill it with what
you need. A minimal terminal app for local AI that talks to any
OpenAI-compatible server on your machine (llama-server, KoboldCpp, Ollama,
LM Studio, vLLM, …).

Out of the box Reppu adds nothing: **vanilla** mode sends only your
messages. `/system` sets a system prompt, and `/context` opens the
conversation in your editor so you can change any message yourself. Anything more (a
coding agent, a chat assistant, a story writer, a roleplay partner) is a
**mode**: one YAML file you write or copy in, holding its prompts and what
each of its commands does. See [Modes](#modes).

One small binary (about 9.5 MB, about 10 MB RSS at idle) with zero
dependencies: only Go's standard library. Even the YAML reader for mode
files is Reppu's own (`internal/yaml`).

## Quick start

1. Start a local AI server. For example, with
   [llama.cpp](https://github.com/ggml-org/llama.cpp):
   `llama-server -m model.gguf` (it listens on `http://127.0.0.1:8080`).
   Reppu can also start it for you: see `start` under
   [Configuration](#configuration).
2. Build and install Reppu (needs Go 1.26):

   ```
   ./build.sh install
   ```

   This puts `reppu` in `~/.local/bin` (`PREFIX=/usr/local ./build.sh install`
   for `/usr/local/bin`); make sure that folder is on your `PATH`.
   `./build.sh` alone builds `./reppu`, and `GOOS`/`GOARCH` cross-compile.
   Without the script: `go build -trimpath -ldflags="-s -w" -o reppu .`

   Reppu runs on Linux and macOS. On Windows, use it inside
   [WSL](https://learn.microsoft.com/windows/wsl/): it runs commands with
   bash and needs a Unix terminal.
3. Run `reppu` in any folder. It connects to the server by itself; type a
   message, or `/` to see the commands.

Reppu finds servers on this machine by itself; to give one a name or add a
server elsewhere, see [Configuration](#configuration).

**Releases:** `./build.sh release` runs the tests and builds
`dist/reppu-VERSION-OS-ARCH.tar.gz` for Linux and macOS (x86-64 and arm64)
plus `dist/SHA256SUMS`, ready to attach to a GitHub release. On a version
tag (`v1.2.3`) the version comes from the tag.

**Tests:** `./build.sh test` (or `go test ./...`). Tests that need example chat, code, larp and
story mode files run when `REPPU_MODES_DIR` points to a folder with them,
and are skipped otherwise. Live tests against a running server:
`REPPU_LIVE=1 go test ./live/...` (`REPPU_LIVE_URL` sets the server).

## Usage

```
reppu                       interactive session; the current directory is the project root
reppu "add a save button"   run one task, then stay interactive
reppu -p "task"             run one task non-interactively and exit
reppu -C DIR                use DIR as the project root
reppu -b, --backend NAME    use this backend or running server, without asking
reppu -e, --effort low      off | low | high | xhigh for this run
reppu -m, --mode NAME       start in this mode (default: config default_mode, vanilla)
reppu -r, --resume          resume the last session of this project
reppu mode add FILE|URL     install a mode file (asks first; -n NAME, -y, --replace)
reppu mode check FILE...    check mode files without installing them
reppu mode list             list the installed modes
```

Exit codes: 0 ok, 1 task failed, 2 usage error, 3 backend unreachable.

In `-p` mode the answer goes to stdout and status lines to stderr. Commands
that are not on the allowlist are denied.

Type `/` to see all commands for the current mode, with descriptions. Keep typing
to narrow the list; Tab completes the selected entry, Up/Down select, and Enter
runs a complete command (or fills in one that still needs an argument, then lists
its values, e.g. `/effort ` shows off, low, high, xhigh, auto). Commands that
come from the current mode's file are shown in the mode's color, the
built-in ones in grey.

Mention files with `@path` (for example `fix the bug in @game.go`): the file's
current contents are attached to that message, so the model does not have to
read it first. Typing `@` lists project files; Tab or Enter completes, and a
directory continues into its contents. Mentions follow the same rules as the
read tool: only files inside the project, no binary files, at most 600 lines
attached (the model can read the rest). A file you mention explicitly is sent
even if it looks like a secrets file, but known token formats are redacted.
Quote a name with spaces: `@"my photo.png"`.

### Images

Mention an image the same way, in any mode: `what is in @photo.png?`. PNG,
JPEG, GIF, BMP and WebP files up to 20 MB inside the project are sent to the
model (whether a format works is up to the server). The conversation keeps a
copy in `.reppu/images/` and shows it as `[image: photo.png #…]`, so follow-up
questions, `/retry` and `/resume` still see it; delete that line in `/context`
to drop the image. The model needs vision support: for llama-server, start it
with `--mmproj FILE`. If the server says its model cannot see images, Reppu
tells you and leaves the image out.

**Ctrl+V** pastes an image straight from the clipboard (a screenshot, a
browser's "copy image", or one image file copied in a file manager, from any
folder). It appears in the line as `[image: pasted #…]`; Backspace removes it
in one go. With text in the clipboard it pastes the text. This needs
`wl-paste` (wl-clipboard) on Wayland or `xclip` on X11.

### Markdown

On a terminal, replies in every mode are shown styled: headings, lists,
emphasis, highlighted code blocks and tables. A table is drawn with aligned
columns when its last row has arrived (until then a counter shows the rows
received); long cells wrap to fit the window, and in a very narrow window
each row becomes a list of `header: value` lines. Piped output and
`NO_COLOR` print the Markdown as the model wrote it, and the conversation
always keeps the original text.

## The screen

Reppu fills the terminal window: the conversation on top, the input box at
the bottom (its border shows the mode in the mode's color) and a status bar
under it. When you quit, the terminal looks exactly as it did before.

The status bar shows the mode, then what is happening:

- idle: `ready` and the model in use;
- while the model works: what it does (thinking, writing), the time so far,
  the tokens received and the current tokens per second;
- after a reply: how long it took, how many tokens, tokens per second, the
  time it finished and the model.

A bar at the top shows the session: its title on the left, and the
effort, how full the context is (`ctx 9.1K/16K`) and the session's totals on
the right. Past 80% the meter adds the percentage and Reppu warns once:
agent modes can `/compact`, and modes that keep a conversation leave the
oldest messages out to make room.

The input box wraps long text at word boundaries and grows with it. While
the model works you can keep typing; Enter queues the message, which is
sent when the reply ends.

| Key | Action |
|---|---|
| Enter | send |
| Alt+Enter, Shift+Enter, Ctrl+J, or `\` at the end | new line |
| Tab / Shift+Tab | next / previous mode (Tab completes when a menu is open) |
| Ctrl+B | pick a running server from a menu (arrows, Enter, Esc) |
| PgUp / PgDn, mouse wheel | scroll the conversation |
| drag with the mouse | select conversation text; it is copied when you let go |
| Esc or Ctrl+C | stop the current answer or command |
| Ctrl+C | clear the input box; on an empty box press it twice to exit |
| Ctrl+V | paste an image (or text) from the clipboard |
| Ctrl+L | clear the screen |
| Ctrl+D | exit (on an empty box) |
| Up / Down | input history (kept in `~/.local/state/reppu/history`) |
| Ctrl+A/E/U/K/W, Home/End | line editing |

Reppu selects text itself, because the terminal can't while the mouse wheel
is in use. Dragging past the top or bottom scrolls, and any key clears the
highlight. Copying uses `wl-copy`, `xclip` or `xsel` if one is installed,
and also asks the terminal to copy (OSC 52). Shift+drag still gives you the
terminal's own selection, which also works over the input box. Shift+Enter needs a terminal that tells it apart from
Enter (kitty, ghostty, foot, WezTerm); Alt+Enter and Ctrl+J work everywhere.

Each mode keeps its own conversation: switching modes shows that mode's
conversation, and `--resume` or `/resume` brings the last one back on screen.

**Servers.** Reppu connects at the start without asking: to `--backend`
if given, else to `default_backend` if it runs, else to the first
OpenAI-compatible server it finds on this machine (llama-server,
KoboldCpp, Ollama, LM Studio, …, on any port you listen on). Servers that
are not in the config need no setup; they are named after their kind and
port. Ctrl+B or `/backend` lists the running servers and switches. `-p` and
piped input use `--backend` or `default_backend`. If a server's context is
smaller than the configured budget, Reppu lowers the prompt budget to three
quarters of it.

While a command runs, its last 5 output lines are shown live above the input
box and the status bar shows the elapsed time; the full output is kept for `/show`.

**Sessions.** A session is everything from one sitting: every mode's
saved state (like vanilla's history, with any `/context` edits), an agent
mode's context, each mode's `/effort` and the mode you were in. Switch
modes freely: each keeps its own context, and all of it is saved as you go.
A session counts once something was done in it (a message, a model
request, or a command that saved something); one left
empty is deleted when you leave it and never shows up in `/resume`.
`/new` starts a blank session; `/resume` lists recent sessions (newest
first, with their mode, message count and first message) and `/resume N`
switches to one, bringing every context back. After the first reply of a
session the model names it in a few words (shown in the status line and in
`/resume`); `/session title TEXT` renames it, and `"session_titles": false` in the
config turns naming off. The naming request repeats the one just answered
with the question added at the end, so a server with a prompt cache only
reads the new tokens and the conversation stays cached. Project files
and project memory are shared by all sessions.

`--resume` restores the newest session (with something done in it) at start: every mode's context and the last mode
(unless `--mode` is given). A turn that ends early (Ctrl+C, or a stop for a
repeated tool call) records "not run" results for the tool calls it skipped,
and restored or text-mode history is repaired before it goes to a backend
with structured tool calls (text-mode tool results become user messages), so
strict OpenAI-compatible servers accept the next request.

Esc closes the completion menu, and cancels a `[y]es [n]o` question.

When stdin or stdout is not a terminal, Reppu reads lines and prints plain
text instead of the screen.

## Commands

Commands come in three layers, and the same word means the same thing
everywhere.

**Everywhere.** These work in every mode, and no mode file can replace them:

| Command | Action |
|---|---|
| `/help`, `/quit` | the commands of this mode; exit (also Ctrl+D) |
| `/mode [NAME]` | list modes, or switch |
| `/mode edit [NAME]` | edit (or create) a mode file; files changed outside Reppu are read again by themselves |
| `/mode add FILE\|URL [NAME]` | install a mode file: shows what it can do, asks, then switches to it |
| `/new` | new blank session (memory and project files are kept) |
| `/resume [N]` | list recent sessions, or resume one with all its contexts |
| `/session` | this session's title and totals (every request: modes, code turns, titles) |
| `/session title TEXT`, `/session del N` | rename this session; delete a saved one (asks; transcript, saved mode state, undo backups) |
| `/memory` | characters, facts and notes in the editor; what you save replaces them |
| `/remember TEXT` | add one fact to memory |
| `/effort off\|low\|high\|xhigh\|auto` | thinking effort, per mode and saved with the session (auto: agent modes) |
| `/config` | settings in the editor; editor, budget, output limit and think_display apply at once |
| `/backend [NAME\|N]` | list the running servers, or switch and re-detect capabilities |
| `/backend start\|stop [NAME]` | start a configured server (its `start` command) and connect; stop one Reppu started |
| `/model [NAME\|N\|stop]` | a menu of every model on all your servers, running or not: picking one starts its server if needed and releases the current one (`on_switch`); `stop` stops the current one |
| `/log [NAME] [N] [follow]` | the server's log: the last N lines (40), or `follow` for new lines as they come, until Esc |

**The shared verbs.** When a mode has one of these, it means the same
thing everywhere:

| Verb | Meaning |
|---|---|
| `/context` | see or edit what the model works from (in vanilla: the messages) |
| `/show [N]` | print recent output |
| `/undo` | take back the last change (in vanilla: the last exchange) |
| `/retry [HINT]` | redo the last reply; the hint is sent once |
| `/rewrite [INSTRUCTION]` | rewrite the whole thing at once |

**Mode commands.** Every other command comes from the mode file, so each
mode can add its own.

`/help` lists the current mode's commands, and so does the `/` menu.

## Modes

Modes are files: `~/.config/reppu/modes/NAME.reppu.yaml` is mode `NAME`.
The first run writes the built-in mode (vanilla) there; after that the
folder is yours. To add a mode, install its file (see below), put it in
that folder yourself, or create one with `/mode edit NAME`; `/mode NAME`
or Tab switches to it.

### Installing and sharing modes

A mode is one file, so sharing one is sharing a file: send it, or put it
in a git repository. To install one:

```
reppu mode add story.reppu.yaml
reppu mode add https://github.com/USER/REPO/blob/main/story.reppu.yaml
```

(or `/mode add …` inside Reppu). A GitHub page link is fetched as the raw
file. Before anything is written, Reppu checks that the file loads and shows
what the mode can do: its commands, whether it is the coding agent (runs
commands and edits files, with approval), which project files its steps
write or read, and whether it keeps state in `.reppu/`. It asks before
installing and before replacing a mode with the same name. `-n NAME`
installs under another name, `-y` skips the question (it never replaces
without `--replace`).

`reppu mode check FILE...` loads mode files exactly as Reppu would and
reports the first problem in each, with its line, without installing them:
handy while writing a mode.

When Reppu updates vanilla, it replaces the file only if you never edited
it, and says so; edited and deleted files are left alone. Files you change outside Reppu
are read again before your next input. `/mode edit [NAME]` opens a mode file in
the editor (a new name creates a new mode from a template; a file that
does not load can be edited again or reverted). A broken file is skipped
with a warning; vanilla is always there.

A mode file is the whole mode: its prompts **and** what each command does,
written as steps. Reppu's Go code is only the step runner (plus the coding
agent and its safety rules), so `vanilla.reppu.yaml` is a complete,
working example: copy it and change anything. See [Writing a mode](#writing-a-mode).

**vanilla** (built in, the default): nothing added. No system prompt, no
tools, no memory.

- `/system TEXT` sets the system prompt; `/system` alone opens it in the
  editor; `/system show` prints it and `/system clear` removes it. It is
  sent as a real system message before the conversation, from the next
  message on, and saved with the session.
- `/context` opens the conversation (`=== user ===` and `=== assistant ===`
  parts) in the editor; what you save is sent from the next message on. The
  system prompt shows there as a one-line note at the top, but is changed
  only with `/system`.

Some ideas for modes of your own:

- **chat**: plain questions and answers with a short system prompt and
  project memory.
- **code**: a coding agent (`agent: true`) with four tools: `read`,
  `write`, `edit`, `bash`, plus the agent commands `/diff`, `/compact`,
  `/allow`, `/deny` and `/sandbox off`.
- **story**: each input says what happens next, and the model's passage is
  appended to a story file.
- **roleplay**: you play one character and the model plays another, with a
  command to set the scene.

Content modes never give the model tools; Reppu writes the files itself.
All modes share project memory (`.reppu/memory.json`): characters, notes
and facts, all written by you (modes with `memory: false` do not send it).

## Writing a mode

A mode file has these keys (unknown keys are errors, so typos show up):

```yaml
description: talks like a pirate   # shown in /mode and /help
color: orange                      # input box and status bar: a name, #rrggbb or 0-255
temperature: 0.9                   # default 0.7
effort: "off"                      # off | low | high | xhigh (agent modes: also auto)
memory: false                      # what withMemory adds: project notes and memory
agent: false                       # true: a coding agent; templates.system is its prompt ({{.root}}: project root)
state:                             # saved data, a JSON file
  file: pirate.json                # default NAME.json
  scope: session                   # session (next to the transcript) | project (.reppu/)
  init: {history: []}              # the state before anything was saved
  previous_file: old.json          # read when file does not exist yet (after a rename)
settings: {file: log.md}           # your own values, as {{.settings.file}}
templates:                         # named Go text/templates
  system: Talk like a pirate.
routines:                          # named step lists, run with "call: NAME"
  turn: [...]
input:                             # what plain (non-slash) input does
  help: shown in /help
  steps: [...]
commands:                          # this mode's slash commands
  - name: retry
    args: "[HINT]"                 # the hint in the menu
    help: replace the last reply
    count: 1                       # default of .n ("/show 3" sets it)
    options: [{name: long, help: ...}]   # values offered after the command
    more: true                     # text follows the option
    steps: [...]
```

The built-in commands (`/help`, `/mode`, `/new`, `/effort`, …) cannot be
replaced, so a broken mode can never lock you out.

**Steps.** Each step does one thing. Every text is a template.

| Step | Does |
|---|---|
| `if: COND` `then: [...]` `else: [...]` | COND is true unless it renders as "", `false`, `0` |
| `set: {name: TEXT, state.x: TEXT}` | set variables or state fields, in order |
| `append: {to: LIST, value: TEXT or {key: TEXT}}` | add to a list |
| `pop: LIST` | remove the last item |
| `truncate: {list: LIST, to: N}` / `{list: LIST, keep_last: N}` | shorten a list |
| `copy: {from: A, to: B}` / `merge: {from: MAP, to: MAP}` / `clear: PATH` | move, merge, delete values |
| `fail: TEXT` | stop with an error |
| `return: true` | stop here |
| `info: TEXT` / `warn: TEXT` / `print: TEXT` | show a note, a warning, or text |
| `ask: {...}` | ask the model (below); the reply is in `.reply` |
| `trim: {list: LIST, reserve: N, notice: TEXT}` | drop the oldest exchanges that do not fit the budget (`.dropped`) |
| `read: {file: F, into: NAME}` / `write: {file: F, content: TEXT}` | a project file (a missing file reads as "") |
| `edit_file: F` | open a project file in the editor |
| `edit_messages: {list: LIST, system: PATH, default_system: TEXT}` | open a conversation in the editor (`.edited`); with `show_system: TEXT` instead of `system`, the system prompt is a read-only note |
| `edit_text: {value: PATH, title: TEXT}` | open one text (like a system prompt) in the editor (`.edited`) |
| `parse_fields: {text, into, fields: {key: [aliases]}, unknown, empty}` | read `key: value \| key: value` |
| `output: TEXT` | the mode's latest output (session title, echo check) |
| `save: true` | write the state |
| `call: ROUTINE` | run a routine |
| `agent: ACTION` | agent modes: `task`, `context`, `show`, `undo`, `diff`, `compact`, `allow`, `deny`, `sandbox` |

`ask` takes `system` (not sent when empty), `history` (a list of
`{role, content}`), `messages` (a list of `{role, content}`),
`append_to_last` (added to the last message of this request only),
`temperature`, `effort`, and `filter: {drop: COND, hold: BYTES, max: N}`,
which drops up to N leading paragraphs (`.p`) for which COND is true before
they are shown. The reply: `.reply.text` (trimmed, without dropped
paragraphs), `.reply.raw`, `.reply.finish`, `.reply.cancelled`,
`.reply.dropped`. A failed request stops the command; a cancelled one keeps
its partial text and the remaining steps run.

**Data.** `.args` (the text after the command, or the input), `.n` and
`.rest` (a leading number and the text after it), `.attachment` (the
@file contents, once), `.state`, `.settings`, `.options` (the option names),
`.mode.name`, `.config.max_output`, `.config.budget`, and every variable
you `set`. Paths like `state.history` name values in steps.

**Functions**, besides Go's own (`eq`, `len`, `index`, `slice`, `printf`,
`and`, `or`, `not`, …): `trim`, `trimLeft`, `trimRight`, `trimPrefix`,
`trimSuffix`, `lower`, `upper`, `hasPrefix`, `hasSuffix`, `hasAnyPrefix`,
`contains`, `containsAny`, `indexOf`, `lastIndexOf`, `replace`, `split`,
`fields`, `join`, `repeat`, `before`, `after`, `beforeAny`, `firstWords`,
`wordCount`, `letterWords`, `tail` (the last N bytes, from a line start),
`quote`, `match` (a regular expression), `pick` (an option from a word or
its first 3+ letters), `first`, `last`, `lastN`, `where`, `lastWhere`, `has`,
`list`, `atoi`, `add`, `sub`, `mul`, `div`, `str`, `tmpl` (render a named
template, optionally with other data), `hasTemplate`, `withMemory` (a
system prompt plus the project notes and memory), `rel` (a path for
messages), `hasCJK`, `mostlyLatin`, `overlap`.

**What stays in Go.** Steps can only read and write files inside the
project, never `.git`, secret files, backups or `.reppu/`; the state is
written by Reppu. The coding agent's loop, tools, approvals and sandbox are
not steps, so no mode file can turn them off. Errors in a file (a broken
template, an unknown step, a call to a missing routine) are reported when
it loads.

## Configuration

Sources, later ones win: built-in defaults, `~/.config/reppu/config.json`,
`<project>/.reppu/config.json`, command-line flags. Unknown keys give a
warning. Example user config:

```json
{
  "default_backend": "local",
  "backends": {
    "local":  {"url": "http://127.0.0.1:8080/v1", "model": "auto",
               "start": "llama-server -m ~/models/model.gguf --port 8080",
               "on_exit": "stop", "on_switch": "stop"},
    "ollama": {"url": "http://127.0.0.1:11434/v1", "model": "llama3.2",
               "effort": false, "tools": true, "context": 131072}
  },
  "budget_tokens": 16000,
  "max_output_tokens": 16384,
  "max_steps": 25,
  "stall_timeout": 600,
  "think_display": "hide",
  "approval": {
    "allow": ["ls", "cat", "head", "tail", "wc", "grep", "rg", "find", "pwd", "echo",
              "go build", "go vet", "go test", "gofmt", "git status", "git diff", "git log"],
    "always_ask": ["rm", "git push", "git reset", "git checkout", "sudo", "curl", "wget", "ssh", "dd", "mkfs"],
    "sandbox": "landlock",
    "network_in_commands": false
  },
  "backups": true,
  "editor": "vim",
  "default_mode": "vanilla",
  "modes_dir": "",
  "session_titles": true
}
```

`editor` opens `/context`, `/memory`, `/config` and `/mode edit` (default `vim`; flags are fine, e.g. `"code --wait"`; empty
means `$VISUAL`, `$EDITOR`, then `vi`). `default_mode` is the mode Reppu
starts in. `modes_dir` moves the modes folder (empty: `~/.config/reppu/modes`).
Temperature and thinking effort belong to each mode file. `budget_tokens`
is the context size Reppu keeps the prompt under. A project config may not
set `editor` or `modes_dir`. `/config` opens this file and applies editor,
budget, output limit and `think_display` (`show` streams
thinking text, `hide` shows a spinner) at once.

**Starting servers.** A backend's `start` is a shell command that starts
its server. When no server is running, Reppu offers to run it (at the
start, with Ctrl+B, or when `/backend NAME` finds it down), waits until the
server lists its models (the spinner shows the time; Esc stops waiting
and leaves it starting) and connects. The output goes to
`~/.local/state/reppu/servers/NAME.log`, and the last lines are shown if the
command fails. `/backend start [NAME]` starts one by hand. The server runs
in its own session, watched by a small `reppu __keeper` process that stops
it when Reppu goes away, also when Reppu is killed, crashes or its terminal
is closed. When you quit with Ctrl+D or `/quit`, Reppu asks for each server
it started: **stop** (the default) or **keep** it running. Pressing Ctrl+C
twice quits without asking and stops it. A kept server is picked up by the
next Reppu as if it had started it: it connects at once, and `/log`,
`/model stop` and switching work as before; quitting that Reppu asks again.

`on_exit` sets what happens without asking: `stop` (the default: stop a
server Reppu started, and ask any other server to sleep), `sleep`
(`POST /sleep`, for servers that can free their memory that way) or `keep`
(leave it running, no question). Only your own
config can set `start` and `on_exit`, never a project's. `start_hint` is
just text: shown in the error when the server cannot be reached.

**Switching models.** Ctrl+B is the menu of servers; `/model` is the menu
of models: every model of every running server, and the servers you can
start, by their model. When you switch, `on_switch` says what happens to
the model you leave: `stop` (the default) stops its server if Reppu started
it and otherwise asks it to sleep (`POST /sleep`; servers without it keep
running, as Reppu stops only what it started), `sleep` always asks it to
sleep, and `keep` leaves it alone. When the new model's server has to
start, the old one is released first, so the two do not fight over GPU
memory. `/model stop` (or "stop" in either menu) frees the current model
the same way.

**Server logs.** `/log` shows the current server's log, and `/log follow`
keeps showing new lines until Esc. For a server Reppu started it is the
output file above. For one started elsewhere, Reppu looks at the process
that listens on the backend's port: the file its output goes to, or the
systemd journal of its service (like Ollama's). A server that writes to a
terminal has no log Reppu can read; then start it from Reppu, or point
`"log": "/path/to/file"` at its log file. Escape sequences in the log are
removed before it is shown.

Backend capabilities (`effort`, `tools`) may be `true`, `false` or
`"probe"` (the default for new backends: detected once and cached in
`~/.cache/reppu/caps.json`). `"model": "auto"` uses the first model the
server lists. Without structured tool calls reppu switches to a text-mode
tool syntax.

Files reppu keeps:

| Path | Content |
|---|---|
| `<project>/.reppu/sessions/<id>.jsonl` | full transcript (requests, responses, tool calls and results, usage) |
| `<project>/.reppu/sessions/<id>-<state file>` | a mode's saved state for that session (like vanilla's conversation) |
| `<project>/.reppu/images/` | copies of attached images |
| `<project>/.reppu/memory.json` | shared project memory |
| `<project>/.reppu/backups/<session>/` | file backups for `/undo` and `/diff` |
| `~/.config/reppu/modes/*.reppu.yaml` | the modes |
| `~/.config/reppu/projects/<sha256(root)>.json` | per-project allow/deny rules |
| `~/.local/state/reppu/history` | input history |
| `~/.local/state/reppu/servers/<backend>.log` | output of servers Reppu started |
| `~/.cache/reppu/caps.json` | backend capability cache |

`.reppu/` is added to `.git/info/exclude` automatically.

## Safety model

- **Paths:** every file path is resolved (symlinks included) and must stay
  inside the project root. Writes to `.git/` (at any depth, so nested repos
  and vendored clones too), `.reppu/backups/` and secret files (`*.pem`,
  `*.key`, `id_*`, `.env*`, `credentials*`) need your explicit approval, as do
  reads of secret files. `edit` and `write` of a secret file ask before the
  file is read (an edit result shows diff context and similar lines). Common token formats are redacted from everything that reaches the
  model, the screen or the session log (tool output, command lines, the
  output tail kept for evicted results). A file named in a mode's settings is
  resolved the same way each time they are used: outside the project, through
  a symlink out of it or onto a protected path they are refused, and a
  project `.reppu/config.json` may not point them outside the project.
  `REPPU.md`/`AGENTS.md` are only read when they resolve to a regular,
  non-secret file inside the project.
- **Commands:** each `bash` command is split on `;`, `&&`, `||`, `|`, `&`,
  newlines and `$( )`/backticks/`<( )` (also `$((cmd) )`, which bash runs as
  a command substitution); every part is checked. Anything in `always_ask`
  asks even if allowlisted. Redirections (including `>&file`, `&>file`,
  `&>>file`; only `>&N` and `>&-` count as descriptor duplication), `tee` and
  `-o` targets ask when they point outside the project or at a protected path
  inside it. Allowlisted commands ask before reading a secret file: direct
  arguments (also `--opt=FILE`), globs and symlinks that match one, input
  redirections, computed arguments of reading programs (`cat $F`,
  `cat $(…)`, brace lists) and recursive `grep -r`/`rg` over a tree that
  contains one. Not covered: programs that find files on their own in other
  ways (for example `git diff` of a tracked `.env`). Syntax the parser cannot
  model asks instead of guessing: unterminated here-documents and ones with
  an unquoted delimiter whose body has `$( )`/backticks (bodies are skipped
  otherwise, so `cat > f <<'EOF'` works; a quoted delimiter keeps the body
  literal), ANSI-C quoting (`$'…'`), unbalanced quotes, `$((…))`/`((…))` arithmetic on
  anything but literal numbers, and variable assignments (standalone, or as a
  prefix other than harmless ones like `CGO_ENABLED=0`, `GOOS`, `LANG`).
  `find -exec/-delete` asks, and so do `go` flags that run other programs
  or write elsewhere in any spelling (`-exec`, `--exec=prog`, `-toolexec`,
  `-vettool`, `-overlay`; `-coverprofile`/`-cpuprofile`/`-trace`/… targets are
  checked like `-o`). Recursive reads include `grep -d recurse`,
  `--directories recurse` and `rg -.`/`-u` (also in bundles like `-.i`).
  The command word is found the way bash finds it: keywords (`if`, `then`,
  `while`, `do`, `!`, …) and wrappers (`exec`, `command`, `builtin`, `nohup`,
  `time`, `nice`, `timeout`, `stdbuf`, `env`) are skipped, so the wrapped
  program is what is checked (`timeout 5 rm x` asks for `rm`; `env` with an
  unknown option such as `-S` asks). Always asking, even when allowlisted:
  function definitions (`ls() { …; }`, `function f`), `{ …; }` groups,
  `case`/`select`/`coproc`/`[[`, `eval`, `source`/`.`, `alias`, `xargs`,
  `export`/`declare`/`local`/`readonly`, `hash`, `enable`, `shopt`, `trap`
  with an action, a `for` loop over a variable that is not a lower-case name,
  and unquoted parentheses after the command word. Everything else not on
  the allowlist asks:
  `[y]es [n]o [a]lways [e]dit`. `-p` mode denies what is not allowlisted.
  Prompts are answered only from a terminal: when stdin is piped, reppu asks
  on `/dev/tty`, and when there is no terminal every prompt is answered "no"
  (piped lines are always tasks, never answers). Commands run with
  `/bin/bash -c`, stdin `/dev/null`, their own process group, a timeout, and
  an environment without variables that look like secrets. On SIGTERM or
  SIGHUP reppu stops a running command's process group (SIGTERM, then
  SIGKILL after 2 s) before it exits.
- **Sandbox:** on Linux every command runs under Landlock: read and execute
  for system directories and toolchains, write only to the project (with
  `TMPDIR=<project>/.reppu/tmp`), the Go build cache and a few devices, and
  no TCP connect or bind (Landlock ABI 4 or newer). If Landlock is missing
  reppu says so and relies on approvals only. `/sandbox off` applies to the
  very next `bash` call only, whatever its outcome (a denied call uses it
  up), and `/new` clears it. Without the sandbox (Landlock missing, not
  configured, or `/sandbox off`), commands that run project code ask even
  when allowlisted: `go test`, `go run`, `go generate`, `make`, `cargo`,
  `npm`, interpreters (`python`, `node`, `sh`, …) and any program run by path
  (`./script`).
- **Git guard:** the sandbox lets commands write the whole project, `.git`
  included (Landlock cannot make a subdirectory read-only below a writable
  one), so model-written test code run by an allowlisted `go test` could
  plant a hook or a config entry (`core.fsmonitor`, `core.hooksPath`,
  `diff.external`, a filter driver) that git later runs outside the sandbox.
  Before each `bash` command reppu records `.git/config`,
  `config.worktree`, `info/attributes`, every entry of `hooks/` (content and
  mode) and `.git` pointer files, for the project repository, its
  `modules/`/`worktrees/`, and nested repositories (a walk of at most 20000
  entries, skipping `.reppu` and `node_modules`). Afterwards any change is
  undone (added hooks deleted, content and mode restored, symlinks put back)
  and reported in the tool result and as a warning. A new nested repository
  keeps its objects but loses its config and hooks. Exception: when you
  approved a command that runs `git` itself (`git init`, `git config`,
  `git remote add`), changes are reported but kept. Files over 1 MiB are
  detected but cannot be restored.
- **State files:** reppu's own files in `.reppu/` (memory, mode
  state, backups and their index, session logs, the `/memory` and `/context`
  buffers, `tmp/`) are never written through a symlink: every directory
  from the project root down must be a real directory, files are replaced
  by temp file and rename or opened with a no-symlink check, and the editor
  buffers are new randomly named files. A `.reppu` that is a symlink is refused.
  `/undo` refuses an index entry that points outside the project.
- **Terminal output:** commands, file names and reasons shown in prompts and
  status lines render control characters visibly (`ESC` as `␛`, `CR` as `␍`,
  C1 controls and bidi overrides as `<U+XXXX>`), so an escape sequence or
  carriage return cannot hide what runs. Model text (answers, thinking) is
  printed with ESC and other control characters removed (newline and tab
  kept). Keys typed before an approval question appears are discarded
  (`TCIFLUSH`), so type-ahead cannot answer it.
- **Project config cannot loosen safety:** `.reppu/config.json` may not add
  to `allow`, remove from `always_ask`, disable the sandbox, enable network,
  disable backups, add/redirect backends, set a backend's `start` command,
  `on_exit`, `on_switch` or `log`, or set the editor or modes folder.
- **Network:** reppu itself only dials the host:port of configured backends
  and, to find running servers, ports on this machine that you (or a known AI
  server) listen on: one `GET /v1/models` each, at the start (unless `--backend` is given), for Ctrl+B,
  `/backend` and for an unknown `--backend` name (enforced in its HTTP dialer, no proxies). Beyond that it
  makes only the requests you ask for: `reppu mode add URL` (or `/mode add
  URL`) downloads that one file, `/model` asks each running server for its
  models, and `on_exit`/`on_switch` may post `/sleep` to a backend. No
  telemetry, no update checks.
- **Starting servers:** Reppu runs a backend's `start` command only from your
  own config and only after you choose it in the menu or answer yes.
- **Undo:** every write and edit is backed up first; `/undo` restores and
  `/diff` shows the session's changes.

## Context engine

The prompt is one stable system message (instructions, tool text in text
mode, project memory from `REPPU.md`/`AGENTS.md` and `memory.json`, a
generated project map, the conversation summary) followed by recent turns.
The system block only changes when its content truly changes, so the
server's prefix cache can reuse it. Old tool outputs become one-line stubs in
batches when the prompt passes 85% of the budget (or every 10 steps), and
older turns are summarized when that is not enough. Old thinking text is
never sent back. Token counts are estimated at bytes/3.6 and calibrated
against the server's reported `prompt_tokens`.
