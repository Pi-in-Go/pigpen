# session-markdown-log

A Go extension for PiG that writes clean, append-only Markdown transcripts of a
session and exports snapshots on demand. It is a zero-cost no-op unless enabled
via `PIG_MD_LOG` or `/mdlog`.

## Usage

Enable live logging via environment variable before starting PiG:

```sh
PIG_MD_LOG=./session-log.md pig
# or enable with the default path (<cwd>/session-<id>.md):
PIG_MD_LOG=on pig
```

Or control logging interactively with `/mdlog`:

| Command | Action |
|---|---|
| `/mdlog <path>` | Set output path and enable incremental Markdown logging |
| `/mdlog on` | Enable incremental Markdown logging (uses `PIG_MD_LOG`, prior path, or `<cwd>/session-<id>.md`) |
| `/mdlog off` | Pause/disable live Markdown logging |
| `/mdlog status` (or `/mdlog`) | Show current state, log path, entries written, and any last write warning |
| `/mdlog export [path.md]` | Atomically render and write a full snapshot of the active session branch |

## Output format

Newly completed turns are appended incrementally (`O(turn)` I/O — earlier turns
are never rewritten):

- `## User` — user prompt text
- `<details><summary>Thinking</summary>...</details>` — reasoning blocks, emitted only when present
- `### Tool: <name>` — fenced tool call arguments and bounded result block
- `## Assistant` — assistant Markdown response

Files are created safely with `0600` permissions (symlinks are refused). If the
log path is unwritable, the extension surfaces a warning without interrupting or
crashing the session.

## Install

```sh
pig install ./components/session-markdown-log
```

The extension builds from source on first use (Go toolchain required) or fuses
into a Piglet Binary. No network, no Node runtime.
`pig package validate ./components/session-markdown-log` validates the Package.

## Test

The tests use PiG's public SDK through a fake host. From the Pigpen root:

```sh
PIG_BIN=/path/to/pig npm run test:go-ports -- -race
```

MIT. © Michael Kinsy. See [CREDITS.md](CREDITS.md).
