---
name: pigpen-rex
description: "Use the Rex terminal multiplexer CLI from PiG: manage sessions, tabs (windows), panes (blocks), remote hosts, and terminal I/O. Use when REX_BLOCK is set or when the user asks to work with Rex."
---

# Rex

Before acting with Rex, run:

```sh
rex __internal skill --feature-session-naming=false
```

and follow the guide it prints. The guide comes from the installed Rex CLI,
so it describes the commands available in that version.

If that command fails, the installed Rex version predates the guide. Start with
`rex whoami --json`, then use `rex --help` and `rex COMMAND --help`.

If `~/.agents/skills/rex` is already installed (via `rex skill setup`), it
describes the same `rex` CLI and guide.
