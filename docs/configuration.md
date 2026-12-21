# Configuration

All settings, and the files Reppu keeps. Servers have [their own page](servers.md).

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

## Files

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

[Back to the README](../README.md) · [All docs](README.md)
