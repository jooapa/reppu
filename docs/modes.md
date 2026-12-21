# Modes

What modes are, how to install and share them, and the full reference for writing one.

Modes are files: `~/.config/reppu/modes/NAME.reppu.yaml` is mode `NAME`.
The first run writes the built-in mode (vanilla) there; after that the
folder is yours. To add a mode, install its file (see below), put it in
that folder yourself, or create one with `/mode edit NAME`; `/mode NAME`
or Tab switches to it.

## Installing and sharing modes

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

[Back to the README](../README.md) · [All docs](README.md)
