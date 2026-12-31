# ponytail (Go port)

The "lazy senior dev" mode for PiG: a ruleset added to the system prompt that makes the model reach for the simplest
thing that works (do not build it, reuse it, use the standard library, one line before fifty), a `/ponytail` command to
choose the level, and six more commands that run the review, audit, gain, debt, help and task-to-pr Skills. It is a port
of `@dietrichgebert/ponytail` 5.4.0 by Dietrich Gebert (see [CREDITS.md](CREDITS.md)), made with the
[extension porting Skill](../extension-port/README.md). It needs no Node runtime and starts no process or network call.

## Install

```sh
pig install ./components/ponytail
```

or take the [`pig-essentials`](../../piglets/pig-essentials/README.md) Piglet, which selects it.

## Use

The default level is `full`. `/ponytail lite|full|ultra|off` sets the level for the session (recorded in the session, so
a resumed session keeps it, including across session switches, branches and the session tree), `/ponytail` with no
argument switches ponytail on when it is off (at the default level, or `full` when the default is off) and reports the
current level when it is already on, `/ponytail status` shows the current and the default level, and
`/ponytail default <level>` saves a default (`review` is a session level only, never a default). `/ponytail` completes
its modes, `status` and `default <mode>` on Tab. Saying `stop ponytail` or `normal mode` as a whole message turns it
off; a sentence that merely mentions normal mode does not. `/ponytail-review`, `/ponytail-audit`, `/ponytail-gain`,
`/ponytail-debt`, `/ponytail-help` and `/ponytail-task-to-pr` run the Skills of the same name (`pigpen-ponytail-review`
and so on), forwarding their arguments and expanding the skill command.

The ruleset is added as a structured system-prompt section when the host supports one (keeping the cached prompt
prefix intact), and falls back to replacing the system prompt on older hosts.

The default level comes from `PONYTAIL_DEFAULT_MODE`, else `defaultMode` in `$XDG_CONFIG_HOME/ponytail/config.json`
(`~/.config/ponytail/config.json`, `%APPDATA%\ponytail\config.json` on Windows), else `full` (values are trimmed and
case-insensitive). `quietStartup` (or `PONYTAIL_QUIET_STARTUP`) silences the "Ponytail loaded" notice and `hideStatus`
(or `PONYTAIL_HIDE_STATUS`) hides the status-bar indicator; the ruleset stays active. Turning ponytail off removes the
status-bar entry.

## Differences from the original

- **The Skills are named `pigpen-ponytail*`** (Pigpen's Skill gate requires the prefix), so the six alias commands run
  `/skill:pigpen-ponytail-review` and so on, not `/skill:ponytail-review`.
- **The status indicator is plain text.** The original colours it with the host's theme; the Go SDK has no theme.
- **No fallback ruleset.** The original falls back to a built-in copy when it cannot read the Skill; the Skill is embedded
  here, so it cannot be missing.

The other platforms the project supports (Claude Code hooks, OpenCode, Cursor, Gemini and the rest) are not part of this
port. The proof that it matches the original is in [port/PORT.md](port/PORT.md).
