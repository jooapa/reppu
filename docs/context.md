# Context engine

How the coding agent builds its prompt.

The prompt is one stable system message (instructions, tool text in text
mode, project memory from `REPPU.md`/`AGENTS.md` and `memory.json`, a
generated project map, the conversation summary) followed by recent turns.
The system block only changes when its content truly changes, so the
server's prefix cache can reuse it. Old tool outputs become one-line stubs in
batches when the prompt passes 85% of the budget (or every 10 steps), and
older turns are summarized when that is not enough. Old thinking text is
never sent back. Token counts are estimated at bytes/3.6 and calibrated
against the server's reported `prompt_tokens`.

[Back to the README](../README.md) · [All docs](README.md)
