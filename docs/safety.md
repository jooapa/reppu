# Safety model

How the coding agent is kept in check: paths, commands, sandbox, git guard and more.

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

[Back to the README](../README.md) · [All docs](README.md)
