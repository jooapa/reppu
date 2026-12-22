# Reppu

![Reppu in a terminal](.github/img/banner.png)

**Local AI in your terminal.** One small binary, zero dependencies.

Reppu is a full-screen chat for the AI server on your own machine
(llama-server, Ollama, KoboldCpp, LM Studio, vLLM, or anything
OpenAI-compatible). It finds the server by itself, and can start and stop
it for you.

Out of the box it is a plain chat. Anything more (a coding agent, a story
writer, a roleplay partner) is a **mode**: one YAML file you write or
install.

This README is the short version; [docs/](docs/README.md) explains
everything in full.

## Install

Needs Go 1.26. Runs on Linux and macOS (on Windows, use WSL).

```
./build.sh install      # puts reppu in ~/.local/bin
```

Then start an AI server, for example `llama-server -m model.gguf`, and run
`reppu` in any folder. Type a message, or `/` for the commands.

Other build targets: `./build.sh` (just build), `./build.sh test`,
`./build.sh release` (tarballs for Linux and macOS in `dist/`).

## Usage

```
reppu                      start in the current folder
reppu "task"               run a task, then stay open
reppu -p "task"            run a task and exit (answer on stdout)
reppu -r                   resume the last session
reppu -m NAME              start in mode NAME
reppu -b NAME              use this server
reppu -C DIR               use DIR as the project folder
reppu mode add FILE|URL    install a mode
```

### Keys

| Key | Does |
|---|---|
| Enter | send |
| Alt+Enter, Ctrl+J | new line |
| Tab | next mode |
| Ctrl+B | pick a server |
| Esc | stop the answer |
| Ctrl+V | paste an image or text |
| PgUp/PgDn, mouse wheel | scroll |
| mouse drag | select and copy text |
| Ctrl+D | quit (asks about servers Reppu started) |
| Ctrl+C twice | quit right away (stops them) |

- **Files:** `@file.go` attaches a file to your message.
- **Images:** `@photo.png` or Ctrl+V. This needs a model with vision.
- **Queueing:** you can type while the model answers; Enter queues the
  message.

## Commands

These work in every mode:

| Command | Does |
|---|---|
| `/help` | the commands of this mode |
| `/mode [NAME]` | list or switch modes |
| `/mode add FILE\|URL` | install a mode |
| `/mode edit [NAME]` | edit or create a mode |
| `/new`, `/resume` | a new session; go back to an old one |
| `/model` | pick a model from any of your servers |
| `/model stop` | stop the current model to free memory |
| `/backend` | pick a running server (like Ctrl+B) |
| `/log [follow]` | the server's log |
| `/effort off\|low\|high\|xhigh` | how hard the model thinks |
| `/memory`, `/remember TEXT` | notes shared by all modes |
| `/config` | open the settings |
| `/quit` | quit |

All commands and keys: [docs/usage.md](docs/usage.md).

Most modes also have `/context` (edit what the model sees), `/retry`,
`/undo` and `/show`. A mode's own commands appear in its color in the `/`
menu.

## Servers

Reppu connects to the first AI server it finds on your machine. To have it
**start** a server too, add a `start` command to your config:

```json
{
  "backends": {
    "local": {"url": "http://127.0.0.1:8080/v1",
              "start": "llama-server -m ~/models/model.gguf --port 8080"}
  }
}
```

When nothing is running, Reppu offers to start it.

- **Quitting:** Ctrl+D asks whether to stop the server or keep it running.
  A kept server is picked up by the next Reppu, logs and all.
- **Crashes:** if Reppu is killed or crashes, the server stops with it.
- **Switching:** picking another model in `/model` stops the old server
  first, so the two don't fight over GPU memory.
- **Logs:** `/log` shows the server's output, and `/log follow` keeps it
  updating. This also works for servers you started yourself.

To change what happens, set these on a backend:
- `on_exit`: what quitting does: `stop` (the default), `keep` or `sleep`.
- `on_switch`: what switching models does, with the same values.

A server Reppu didn't start is never killed; it is only asked to sleep
(`POST /sleep`), if it supports that. More in [docs/servers.md](docs/servers.md).

## Modes

A mode is a file: `~/.config/reppu/modes/NAME.reppu.yaml`. Only
**vanilla** is built in. It sends just your messages: no system prompt and
no tools.
- `/system` sets a system prompt.
- `/context` opens the conversation in your editor.

To install a mode:

```
reppu mode add story.reppu.yaml
reppu mode add https://github.com/USER/REPO/blob/main/story.reppu.yaml
```

Reppu shows what the mode can do and asks first. `reppu mode check FILE`
tests a file without installing it.

Ideas: a **code** agent that reads, edits and runs commands; a **story**
writer that appends to a file; a **roleplay** partner; a **chat** with a
system prompt.

### Writing a mode

A mode file holds its prompts and, as steps, what each command does. The
best start is a copy of `vanilla.reppu.yaml`; `/mode edit NAME` creates a
new mode from a template.

```yaml
description: talks like a pirate
color: orange
temperature: 0.9
state: {init: {history: []}}        # saved per session
templates:
  system: Talk like a pirate.
input:                              # what typing a message does
  steps:
    - append: {to: state.history, value: {role: user, content: "{{.args}}"}}
    - ask: {system: '{{tmpl "system"}}', history: state.history}
    - append: {to: state.history, value: {role: assistant, content: "{{.reply.text}}"}}
    - save: true
commands:
  - name: clear
    help: forget the conversation
    steps: [{truncate: {list: state.history, to: 0}}, {save: true}, {info: cleared}]
```

Every text is a Go template.
- **Data:** `.args`, `.n`, `.state`, `.reply` and `.settings`.
- **Other keys:** `effort`, `memory`, `agent: true` (the coding agent),
  `settings`, `routines`, and per command `args`, `count` and `options`.

| Step | Does |
|---|---|
| `if` / `then` / `else` | branch |
| `set`, `append`, `pop`, `truncate`, `copy`, `merge`, `clear` | change values |
| `ask` | ask the model: `system`, `history`, `messages`, `temperature`, `filter` |
| `trim` | drop old messages that don't fit the budget |
| `read`, `write`, `edit_file` | project files |
| `edit_messages`, `edit_text` | open something in the editor |
| `parse_fields` | read `key: value \| key: value` |
| `info`, `warn`, `print`, `fail`, `return` | output and control |
| `output`, `save`, `call` | latest output, save state, run a routine |
| `agent` | coding agent actions: `task`, `undo`, `diff`, `compact`, … |

Functions: `trim`, `lower`, `upper`, `contains`, `hasPrefix`, `replace`,
`split`, `join`, `fields`, `before`, `after`, `firstWords`, `wordCount`,
`tail`, `match`, `pick`, `first`, `last`, `lastN`, `where`, `has`, `list`,
`atoi`, `add`, `sub`, `mul`, `div`, `tmpl`, `withMemory`, `quote`, `str`,
plus Go's own (`eq`, `len`, `index`, `printf`, …).

Unknown keys and broken templates are reported when the file loads, with
the line. `reppu mode check` does the same. A mode can't replace the
built-in commands, and steps can't touch files outside the project. The
full reference is in [docs/modes.md](docs/modes.md#writing-a-mode).

## Configuration

`~/.config/reppu/config.json`, also opened by `/config`. A project can add
its own `.reppu/config.json`, but it can't loosen safety settings or run
commands.

```json
{
  "default_backend": "local",
  "backends": {
    "local":  {"url": "http://127.0.0.1:8080/v1", "model": "auto",
               "start": "llama-server -m ~/models/model.gguf --port 8080"},
    "ollama": {"url": "http://127.0.0.1:11434/v1", "model": "llama3.2"}
  },
  "budget_tokens": 16000,
  "max_output_tokens": 16384,
  "editor": "vim",
  "default_mode": "vanilla",
  "think_display": "hide",
  "approval": {
    "allow": ["ls", "cat", "grep", "git status", "git diff", "go test"],
    "always_ask": ["rm", "git push", "sudo", "curl"],
    "sandbox": "landlock"
  }
}
```

**Backend keys:**

| Key | Meaning |
|---|---|
| `url`, `model` | where the server is; `auto` uses its first model |
| `start` | command that starts the server |
| `on_exit`, `on_switch` | `stop`, `keep` or `sleep` |
| `log` | log file, for a server whose log Reppu can't find |
| `context` | the context size, if the server doesn't report it |
| `effort`, `tools` | `true`, `false` or `"probe"` (the default: detect) |

Every setting is explained in [docs/configuration.md](docs/configuration.md).

## Safety

The coding agent asks before anything risky:
- **Files:** they must stay inside the project. Writing `.git` or
  touching secret files (`.env`, keys) needs your OK, and every write is
  backed up (`/undo`, `/diff`).
- **Commands:** each command is parsed, and anything not on your allowlist
  asks: `[y]es [n]o [a]lways [e]dit`. `always_ask` commands always ask.
- **Sandbox:** on Linux, commands run under Landlock. They can write only to
  the project and have no network.
- **Git guard:** changes a command makes to git hooks or config are undone.
- **No secrets leak:** token formats are redacted from what reaches the
  model, and commands get an environment without secrets.
- **Network:** Reppu only talks to your AI servers, plus a mode URL you
  install. There's no telemetry and no update check.

All the details are in [docs/safety.md](docs/safety.md).

## Files

| Path | What |
|---|---|
| `.reppu/sessions/` | session transcripts and mode state (per project) |
| `.reppu/memory.json` | project memory |
| `.reppu/backups/` | backups for `/undo` |
| `~/.config/reppu/` | config and modes |
| `~/.local/state/reppu/servers/` | logs of servers Reppu started |

`.reppu/` is added to `.git/info/exclude` automatically.
