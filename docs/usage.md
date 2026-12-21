# Using Reppu

Everything about running Reppu: options, the screen, keys, files and images, sessions and commands.

## Building

Needs Go 1.26.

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

Run `reppu` in any folder. It connects to the server by itself; type a
message, or `/` to see the commands.

Reppu finds servers on this machine by itself; to give one a name or add a
server elsewhere, see [Configuration](configuration.md).

**Releases:** `./build.sh release` runs the tests and builds
`dist/reppu-VERSION-OS-ARCH.tar.gz` for Linux and macOS (x86-64 and arm64)
plus `dist/SHA256SUMS`, ready to attach to a GitHub release. On a version
tag (`v1.2.3`) the version comes from the tag.

**Tests:** `./build.sh test` (or `go test ./...`). Tests that need example chat, code, larp and
story mode files run when `REPPU_MODES_DIR` points to a folder with them,
and are skipped otherwise. Live tests against a running server:
`REPPU_LIVE=1 go test ./live/...` (`REPPU_LIVE_URL` sets the server).

## Options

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

## Images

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

## Markdown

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

While a command runs, its last 5 output lines are shown live above the input
box and the status bar shows the elapsed time; the full output is kept for `/show`.

## Sessions

A session is everything from one sitting: every mode's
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

[Back to the README](../README.md) · [All docs](README.md)
