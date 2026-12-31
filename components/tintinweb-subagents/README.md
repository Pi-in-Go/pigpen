# tintinweb-subagents (Go port, partial)

A Go extension for PiG that lets the model hand work to **subagents**, as Claude Code does: the `Agent` tool starts a
specialist (`general-purpose`, `Explore` or `Plan`, or one you define in a Markdown file), by default in the
background; you are notified when it finishes, `get_subagent_result` fetches the full answer, `steer_subagent`
redirects a running one, and `/agents` lists the types and the agents of the session. It is a port of
`@tintinweb/pi-subagents` 0.27.0 by tintinweb (see [CREDITS.md](CREDITS.md)), made with the
[extension porting Skill](../extension-port/README.md). It needs no Node runtime, and **starts no process until an
agent is started**.

**This is not [`components/subagents`](../subagents/README.md)**, the port of `nicobailon/pi-subagents`: a different
project with a different tool. The two can be installed side by side.

## Install

```sh
pig install ./components/tintinweb-subagents
```

or take the [`pig-essentials`](../../piglets/pig-essentials/README.md) Piglet, which selects it together with
`tintinweb-tasks`: `TaskExecute` of that port starts its agents through this one, over the same event-bus protocol
(version 2: `subagents:rpc:ping` with `features`, `spawn`, `stop` with `settleTimeoutMs`/`{settled}`, `consume`,
`steer`, `get` and `list`, and the `subagents:ready`, `created`, `completed`, `failed`, `steered`, `usage` and
`disposed` events). `get`/`list` snapshots carry `notificationPending: true` while a finished agent's completion is
still held for the parent. `get_subagent_result` and `get` fall back to the session's saved `subagents:record` once
the live record is gone, and the result reports a `Finished:` time and age for old entries.

## How an agent runs

Each agent is a child `pig --mode rpc --no-session` process, started in your workspace with the agent's tools and
system prompt, the parent's model and thinking level (unless the call or the agent file sets its own), and the task as
its prompt. The original runs the agent inside Pi's process through Pi's SDK; a Go extension cannot, so an agent here
costs one process (and one start-up of pig). A child registers no agent tools, so there is no nesting. The pig that
is started is, in order: `TINTINWEB_SUBAGENTS_PIG_BINARY`, the pig that started this extension (`PIG_HARNESS_BINARY`,
which PiG sets for its extension processes), the parent process (Linux and Android), this executable (in a Piglet
Binary, the Binary itself, so agents have the same built-in members), `pig` on `PATH`; the first that answers
`--version` is used. The child inherits your environment, so it reads the same credentials and settings.

An agent with a turn limit (`max_turns`, the agent file's `max_turns` or `defaultMaxTurns`) is told to wrap up when it
reaches the limit, and aborted if it is still working `graceTurns` turns later (default 5); it then reports as
`steered` or `aborted`, and a run whose last turn failed (a provider error, the output limit with no text, or an
abort a child's own extension caused) reports as an error, as in the original. A resumed agent starts a fresh run with
a fresh turn counter; without a thinking level of its own it inherits the parent session's current level.
Stopping an agent (or ending the session) stops its process group: SIGTERM, then SIGKILL five seconds later. Ending
the session disposes held-notification timers, emits `subagents:disposed`, and marks the stops it causes
`session_end` (not a user's).

## Agent files

Custom agents are Markdown files with YAML frontmatter, read from `<agent dir>/agents/`, `<workspace>/.agents/agents/`
and `<workspace>/.pi/agents/` (later ones win), exactly as in the original: `name`, `description`, `tools`
(`all`, `none`, a list, `ext:` selectors, bare `mcp__<server>__<tool>` or `mcp__<server>` selectors), `model`,
`thinking`, `max_turns`, `prompt_mode`, `run_in_background`, `enabled`, `disallowed_tools`/`disallowedTools`,
`cache_retention`, `extensions`, `skills`, `isolated`, `isolation`, `session_dir`, `persist_session` and the rest are
parsed the same way (the 76 cases of the original's `custom-agents` tests are twinned). Claude Code tool names match
case-insensitively (`Glob` → `find`, `MultiEdit` → `edit`); an agent whose tool list resolves to nothing (unknown names
with no extension tools) is refused instead of started. An agent file's `isolated:` and `isolation:` are authoritative
over a call or RPC caller's values.

Settings come from `<agent dir>/subagents.json` and `<workspace>/.pi/subagents.json`: `maxConcurrent` (default 10),
`defaultMaxTurns`, `graceTurns`, `fallbackSubagent` (an unknown type goes to `general-purpose`, to a named agent, or
with `"none"` is refused), `disableDefaultAgents`, `sessionLayout` (`per-parent`, the default, nests a persisted
child session in a folder named after the spawning session beside its file; `flat` keeps pi's default location) and
`cacheRetention` (`inherit` by default, or `none`/`short`/`long`; an agent's `cache_retention:` frontmatter overrides
it and is passed to the child as `PI_CACHE_RETENTION`).

## What is not ported

This port ships the slice above. The original's other features are named in [port/slices.json](port/slices.json) and
[port/PORT.md](port/PORT.md): the `SubagentWorkflow` JS workflow runtime, scheduled runs, worktree isolation, `@name`
mentions, the widget, fleet and conversation-viewer UI, persistent agent memory, nested delegation, `inherit_context`
(the call is refused with a message), the settings menu, and output transcripts. `resume` starts a new agent with the
earlier agent's final answer in its prompt (a child's session is not kept by default; an agent file may set
`persist_session: true` to keep it under `sessionLayout`). `isolated: true` starts the child with no extensions.
`isolation: "worktree"` is accepted in the schema as a plain string enum and refused with a message, since worktree
isolation is deferred. `cache_retention` is passed as `PI_CACHE_RETENTION`; PiG's provider layer reads `long`, so
`none`/`short` remain recorded for children that honor them. The `Agent` tool is advertised with the original's text
and schema, with workflows and scheduling switched off.

The proof that the shipped slice matches the original is in [port/PORT.md](port/PORT.md).
