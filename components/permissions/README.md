# pi-permission-system (Go port, partial)

A Go extension for PiG: allow, ask and deny rules for tool calls. A rule names a surface (a tool such as `bash`, `read` or one of
your own) and a wildcard pattern; the last matching rule wins; a call that no rule names falls to the top-level `*` (default
`ask`). A denied call is refused with the reason the rule gives, and a tool that is denied outright is not offered to the model.

It is a port of `@gotgenes/pi-permission-system` 58.1.3 (see [CREDITS.md](CREDITS.md)), made with the
[extension porting Skill](../extension-port/README.md). It needs no Node runtime.

## Use

Put the rules in `<agent dir>/extensions/pi-permission-system/config.json`, in the original's format. A machine-local
`config.local.json` beside it is read after it and overrides its keys. The agent directory is the one the session runs with:
the port reads it from the host (`PIG_EXT_HOST_INFO`, the same fact the original read through the coding-agent's
`getAgentDir()`), and falls back outside a host to PiG's own rule (`PIG_CODING_AGENT_DIR`, then `PIG_HOME`,
`XDG_CONFIG_HOME`, else `~/.pig/agent`; with `PIG_USE_PI_DIRS=1` Pi's `PI_CODING_AGENT_DIR`, else `~/.pi/agent`):

```json
{
  "promptTimeoutMs": 60000,
  "permission": {
    "*": "ask",
    "path": "allow",
    "path_write": { "*.env": "deny" },
    "external_directory": "allow",
    "bash": {
      "*": "ask",
      "git status": "allow",
      "npm *": { "action": "deny", "reason": "Use pnpm instead" }
    },
    "write": "deny"
  }
}
```

```sh
pig install ./components/permissions
```

The removed `yoloMode` key is still accepted so an existing config is not rejected, and a warning says it is no longer read.
Legacy `pi-permissions.jsonc` files are not read; a notice names the file and where its settings belong.

## What is ported

The wildcard matcher (`*`, `?`, a trailing ` *` that also matches the bare command, `~` and `$HOME`), rule evaluation and
merging with **structured rule origins** (`{layer, scope, file}` for config and default rules, `{layer, grantedBy}` for
session rules), the config's `permission` map and runtime settings across the global `config.json` and `config.local.json`
(comments and a `$schema` key allowed; a file the schema rejects is not used, with the file named in the warning; config
arrays are bounded to 1,000 entries; a pattern map under the universal `*` key is rejected), the `tool_call` gate for `bash`
and the other tools, reading a listed skill's files under the `skill` rules, the original's denial text, withholding fully
denied tools, and the permissive-`*` warning.

**Bash.** Simple commands, alone or joined by `&&`, `||`, `;`, `|` or newlines, are matched unit by unit; the most
restrictive wins. Wrapper units (`sudo`, `env`, `xargs`, `nohup`, `eval`, `sh -c`, ...) have their allow floored to **ask**
unless the floor has no reason left to hold: an indirection around a proven pure reader (`sudo ls`), an **execution modifier**
(`time`, `timeout`, `nice`, `stdbuf`, `setsid` with admitted options) whose unit resolves by the command it runs, or a bare
`env`. A **deny on the command a wrapper runs denies the wrapper** (`sudo rm x` under `rm *: deny`), even past a session
grant. Command units are matched in their home-expanded and absolute argument **spellings** (`~/bin/tool`, `$HOME/x`,
`cd /tmp && rm builds/x`), and a literal `cd` folds the effective directory for later units. A command the port cannot read
while bash has value patterns is refused; with no patterns the value and the wrapper floors decide, exactly as the original.

**Path and skill gates.** Cross-cutting `path_read` / `path_write` and `external_directory_read` / `external_directory_write`
rules (bare `path` / `external_directory` expand to both) judge a call's `path` and a bash unit's word tokens. Lookup values
carry the absolute path, its cwd-relative alias, the `..`-resolved typed spelling and the symlink-resolved canonical alias:
an allow on a directory no longer covers a `..` escape, and a symlink inside the working directory that leads out is gated as
external. An **unquoted `$HOME`** (and `${HOME}`) is checked against the path rules. A skill rule resolves at the call over
every skill that owns the file (symlinks, hidden/denied skills and single-file skills included, most restrictive owner
wins): a **skill deny blocks reading the skill's files**, and a single-file skill owns only its file, not the folder around it.

**The ask** is the approval dialog, in PiG's select dialog: *Approve*, *Approve for this session*, *Deny* and *Deny with a
reason*. A dismissal, a missing UI or a dialog failure denies, fail-closed; an approval for the session records grants
(one pattern per asking bash unit of a chain, deny-aware suggestions that name any config deny they cover), cleared with the
session. A prompt nobody answers within the configured `promptTimeoutMs` is dismissed and denied as unanswered. The skill
gates ask without a session option, as in the original, and a denied `/skill:` input is handled with the original's notice.

**Auto-approve (session only).** `pi --auto-approve` or `/permission-system:auto-approve on|off [own|forwarded|agent <name>]`
turns auto-approve on for this session only: asks are allowed without a dialog and the status shows `auto-approve`; a deny
still denies. Nothing is written to a file. Auto-approve never answers a self-protected ask.

**Self-protection.** An agent's write to a permission policy file (`config.json` / `config.local.json`, the global or
project agents directory) and its bash launch of `pi` with `--auto-approve`, `--unrestricted`, `--no-extensions` or `-ne`
require a human: they ask with no session option, are never auto-approved, and a policy deny still stands.

**MCP.** A `mcp` proxy call and a built-in `mcp__<server>__<tool>` call are decided on the `mcp` surface by the
candidates their input and name derive; the last rule matching any candidate wins, the reported target is the first
candidate the rule matches, and the ask offers a session grant only when it grants one server. A deny withholds the tool.

**Refused, and never allowed** (`refusal.go`):

- a `bash` command the port cannot read (quotes, arbitrary `$` expansion, redirection, `&`, ...) while the config has bash
  *patterns*; home-prefix words (`~`, `$HOME`, `${HOME}`) and simple paths are readable;
- a path-bearing tool (`read`, `write`, `edit`, `find`, `grep`, `ls`) whose own rules have path patterns (the cross-cutting
  `path` / `external_directory` gates are ported);
- a tool that `shellTools` routes through the bash surface, and the `skill` *surface* (a `skill` tool call);
- the project scope (`<project>/.pi/extensions/pi-permission-system/config.json`, read by the original only for a trusted
  project) and the agent scope (`permission` in an agent definition's frontmatter): while one applies, every call the port
  would allow is refused, and a warning at session start says which file;
- the config options that nothing reads yet (`debugLog`, `permissionReviewLog`, `doublePressToConfirm`,
  `projectSaveSummary`, `permissionDialogKeys`, `promptNotifications`, `forwardingTimeoutMs`, the prompt and log width
  limits, `piInfrastructureReadPaths`, `authorizerChain`, `commandEffects`): a warning at session start names the ones set.

**Not ported at all, and diverging rather than refused:** the original's inline keybind dialog (PiG's picker instead), the
bash parser's full word grammar (the port parses simple commands and home-prefix words), forwarding of approvals between
sessions, unrestricted mode (`/permission-system:unrestricted`), the review and debug logs, the config modal and the
cross-extension service. PiG's `powershell` tool is not a bash alias here: deny it, or name it in `shellTools` so that it is
refused. See [port/PORT.md](port/PORT.md).
