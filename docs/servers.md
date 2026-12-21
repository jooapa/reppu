# Servers

How Reppu finds, starts, switches and stops AI servers, and how it reads their logs.

## Finding servers

Reppu connects at the start without asking: to `--backend`
if given, else to `default_backend` if it runs, else to the first
OpenAI-compatible server it finds on this machine (llama-server,
KoboldCpp, Ollama, LM Studio, …, on any port you listen on). Servers that
are not in the config need no setup; they are named after their kind and
port. Ctrl+B or `/backend` lists the running servers and switches. `-p` and
piped input use `--backend` or `default_backend`. If a server's context is
smaller than the configured budget, Reppu lowers the prompt budget to three
quarters of it.

## Starting servers

A backend's `start` is a shell command that starts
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

## Switching models

Ctrl+B is the menu of servers; `/model` is the menu
of models: every model of every running server, and the servers you can
start, by their model. When you switch, `on_switch` says what happens to
the model you leave: `stop` (the default) stops its server if Reppu started
it and otherwise asks it to sleep (`POST /sleep`; servers without it keep
running, as Reppu stops only what it started), `sleep` always asks it to
sleep, and `keep` leaves it alone. When the new model's server has to
start, the old one is released first, so the two do not fight over GPU
memory. `/model stop` (or "stop" in either menu) frees the current model
the same way.

## Server logs

`/log` shows the current server's log, and `/log follow`
keeps showing new lines until Esc. For a server Reppu started it is the
output file above. For one started elsewhere, Reppu looks at the process
that listens on the backend's port: the file its output goes to, or the
systemd journal of its service (like Ollama's). A server that writes to a
terminal has no log Reppu can read; then start it from Reppu, or point
`"log": "/path/to/file"` at its log file. Escape sequences in the log are
removed before it is shown.

## Capabilities

Backend capabilities (`effort`, `tools`) may be `true`, `false` or
`"probe"` (the default for new backends: detected once and cached in
`~/.cache/reppu/caps.json`). `"model": "auto"` uses the first model the
server lists. Without structured tool calls reppu switches to a text-mode
tool syntax.

[Back to the README](../README.md) · [All docs](README.md)
