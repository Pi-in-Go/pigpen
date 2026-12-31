# acp: Agent Client Protocol for PiG

Lets an editor that speaks the [Agent Client Protocol](https://agentclientprotocol.com) (ACP), such as
[Zed](https://zed.dev), drive a PiG agent: sessions, streamed answers, tool calls with diffs and terminal output,
cancel, model and thinking-level selection, context usage, and permission requests for extension dialogs.

It is a Go port of [pi-acp](https://github.com/svkozak/pi-acp) by Sergii Kozak (MIT). See [CREDITS.md](CREDITS.md)
and the port record, [port/PORT.md](port/PORT.md). **Pinned protocol: ACP version 1, schema of
`@agentclientprotocol/sdk` 0.26.0.** Supports PiG 0.3.0 and later (every public PiG release since v0.2.0 implements `pig version`, which `pig-acp` probes first with stdin closed and `PIG_OFFLINE=1`/`PI_OFFLINE=1` under a 2 s deadline before falling back to `pig --version`). The numbers under Evidence were first recorded on PiG 0.3.0 and re-run on PiG 0.4.0; `pig-acp` 0.2.4 reads PiG's own version from `pig version` so it reports PiG 0.8.0+ accurately when `--version` prints the upstream Pi version.

The Package has two parts:

| Part | What it is |
|---|---|
| [`extensions/acp/cmd/pig-acp`](extensions/acp/cmd/pig-acp) | **The protocol entrypoint**, a separate executable with no dependency (not even the PiG SDK). The editor starts it and speaks ACP on its stdin and stdout; it starts `pig --mode rpc` for each session. It is not the TUI and shares nothing with it. |
| [`extensions/acp`](extensions/acp) | A small Go extension on the public SDK. `/acp` prints the editor configuration for the running agent and the limits below. |

An extension cannot speak ACP itself: a fused extension must not write protocol bytes to the host's stdout. So
**installing this Package, or building the `acp` Piglet, does not make the Piglet Binary an ACP server.** The editor
runs `pig-acp`, and `pig-acp --pig <your pig or Piglet Binary>` runs the agent. There is no one-command Binary yet
(see [RELEASE-BLOCKERS.md](../../RELEASE-BLOCKERS.md)).

## Use

Build the companion (Go 1.26 or later) and put it on your `PATH`:

```sh
cd components/acp/extensions/acp/cmd/pig-acp
go build -trimpath -o pig-acp .
pig-acp --version        # pig-acp 0.2.4 (ACP protocol version 1)
```

Zed, `settings.json` (`/acp` prints this with your paths filled in):

```json
{
  "agent_servers": {
    "PiG": { "type": "custom", "command": "pig-acp", "args": ["--pig", "/path/to/pig"], "env": {} }
  }
}
```

Prebuilt executables are attached to the GitHub Release `components/acp/v<version>` of this repository (`pig-acp-<version>-<os>-<arch>.tar.gz`,
`.zip` on Windows; linux, darwin and windows on amd64 and arm64, and android/arm64 for Termux), with `SHA256SUMS`, its Ed25519 signature
`SHA256SUMS.sig` by the Pigpen release key (`release-keys/pigpen-piglets.pub`) and a Sigstore provenance bundle per archive:

```sh
gh release download components/acp/v0.2.3 --repo MichaelKinsy/pigpen -p 'pig-acp-0.2.3-linux-amd64.tar.gz*' -p SHA256SUMS -p SHA256SUMS.sig
openssl pkeyutl -verify -rawin -pubin -inkey release-keys/pigpen-piglets.pub -in SHA256SUMS -sigfile SHA256SUMS.sig
sha256sum -c --ignore-missing SHA256SUMS
gh attestation verify pig-acp-0.2.3-linux-amd64.tar.gz --repo MichaelKinsy/pigpen --bundle pig-acp-0.2.3-linux-amd64.tar.gz.sigstore.json \
  --signer-workflow MichaelKinsy/pigpen/.github/workflows/release-pig-acp.yml
```

Other ACP clients run `pig-acp --pig <pig>` and speak newline-delimited JSON-RPC on stdio. `--pig` also takes a built Piglet
Binary (`--pig ./acp`). A relative `--pig` with a path separator resolves against the directory of the `pig-acp` executable, not
the project directory the agent runs in; an absolute path is used as is, and a bare name is looked up on `PATH`. `--piglet <name-or-file>` starts pig with `--piglet ...`, and `--pig-arg <arg>` (repeatable) passes any
other argument. Without `--pig`, `PIG_ACP_PIG_COMMAND` (or `PI_ACP_PI_COMMAND`) is used, then the `pig` (`pig.exe` on Windows) that sits beside the `pig-acp` executable, then `pig` on `PATH`, so a release archive that ships
both needs no `--pig`.

Signing in: if pig has no model or key, `session/new` fails with the ACP "authentication required" error (-32000) and one
terminal auth method, `pig-acp --terminal-login`, which starts pig interactively in the editor's terminal. The method is advertised
only to a client that can run it (`clientCapabilities.auth.terminal`, or Zed's older `_meta["terminal-auth"]`); a client that
advertised neither sees no auth method, and gets an ordinary error telling it to sign in with pig itself (`/login`).

| Flag or variable | Meaning |
|---|---|
| `--pig <command>` | the pig executable or Piglet Binary to drive (relative paths resolve against `pig-acp`'s own directory) |
| `--piglet <value>`, `--pig-arg <arg>` | extra pig arguments |
| `--terminal-login` | start pig interactively (sign in, configure keys) and exit with its status |
| `--version`, `--help` | print and exit |
| `PIG_ACP_PIG_COMMAND` | the pig executable when `--pig` is not given |
| `PIG_ACP_ENABLE_EMBEDDED_CONTEXT=true` | advertise embedded-context prompts (off by default) |
| `PIG_HOME`, `PIG_CODING_AGENT_DIR`, `PIG_CODING_AGENT_SESSION_DIR`, `PIG_USE_PI_DIRS=1` | pig's own directories are used as pig uses them (a leading `~` is expanded) |

The session map (ACP session id to pig session file) is `<PIG_HOME>/pig-acp/session-map.json`. Sessions are pig's own session
files, so they show up in `pig` too. `pig-acp` asks pig for its loaded commands, prompt templates and skills (`get_commands`) and
reads settings from `<agent dir>/settings.json` and `<cwd>/.pig/settings.json`; `PI_CODING_AGENT_DIR` and a `sessionDir` setting
expand a leading `~`. It never reads `auth.json` for itself; like pi-acp, it reads a file that pig's `edit` or `write` tool
changes, before and after, to send the diff to the editor.

## What is implemented

Advertised in `initialize`, and only these: `loadSession`, prompt `image` (embedded context only by the variable above; no
audio), `sessionCapabilities` `list`, `close` and `delete`, `_meta.steering.supported`, MCP `http` and `sse` **false**.

- `session/new`, `session/load` (history replayed, including tool results with their arguments, locations, kind and failure
  status, and displayed extension messages), `session/list` (paged by 50, scoped to the last cwd), `session/close`,
  `session/delete` (idempotent; stops a running session first), `session/prompt`, `session/cancel`, `session/set_mode`
  (thinking level), `session/set_config_option` (model, thinking level), `session/set_model`, `authenticate`, and the
  `_session/steering` extension (injects into a running turn with pig's `steer`, or runs a prompt when idle).
- Streaming: `agent_message_chunk`, `agent_thought_chunk`, `tool_call` and `tool_call_update` with locations (including
  `read` offsets), structured diffs for edit and write, `execute` calls with terminal output for bash, `usage_update` (with
  the session's cost in USD when positive), `available_commands_update`, `config_option_update`, `current_mode_update`,
  `session_info_update` (the session title is derived from the first prompt and follows pig's name changes). Streaming
  deltas coalesce adaptively; `PI_ACP_THINK_HOLD_MS` (default 200 ms, 0 off) holds answer text while trailing reasoning may
  arrive. Tool calls surface from pig's slim `toolcall_*` events, show as `pending` while an approval dialog is open and
  `in_progress` after approval, and unfinished calls close as `failed` when the run settles or pig exits.
- Adapter-side slash commands that never reach the model: `/compact`, `/autocompact`, `/session`, `/name`, `/steering`,
  `/follow-up`, `/changelog`, `/export`. All other slash commands and prompt templates are passed to pig unexpanded; pig's
  `get_commands` list (with a 5 s cap) feeds the advertised commands and startup skills/prompts, and leading whitespace before
  a slash command is stripped as pig's terminal does. `/changelog` shows a `CHANGELOG.md` that sits beside the pig binary (or one
  directory up); PiG embeds its changelog and has no command that prints it, so without such a file `/changelog` says it is not
  supported yet and names the original.
- **Update notice.** `session/new` runs `npm view @pi-in-go/pig version` (800 ms budget, as pi-acp does for Pi) and adds "New version
  available: v... Run: `pig update`" to the startup block, also under `quietStartup`. It starts no npm under `PI_SKIP_VERSION_CHECK`
  (any value), `PI_OFFLINE` or `PIG_OFFLINE` (1, true, yes), or `--pig-arg --offline`, and shows nothing when npm is not installed.
- **Permissions.** An extension `select` or `confirm` dialog becomes `session/request_permission`; the editor's answer is
  sent back to the extension. A client that fails or cancels means "cancelled"; decline labels are advertised as `reject_once`.
  Nothing is ever executed locally in place of an editor's answer. `input` and `editor` dialogs are cancelled with a visible
  notice; `notify` becomes a chunk with its level; `extension_error` becomes a visible error chunk.
- **Concurrent sessions.** Each ACP session has its own pig child; `session/new` and `session/load` keep a running neighbor
  alive. A session whose pig process exited restarts from its session file on the next request. `session/cancel` clears
  queued steering messages (`clear_queue`) before aborting, and closing stdin (or SIGINT/SIGTERM) stops every child
  (SIGTERM, then a kill if it lingers), waits for each to exit, and exits 0. Nothing but protocol messages is written to stdout.
- **Failures.** Prompt failures carry the provider's message (bounded, with JSON provider bodies normalized), terminal
  authentication failures become AUTH_REQUIRED (-32000), token limits end with `max_tokens`, and retry exhaustion reports its
  attempt count. Terminal errors stay provisional through a retry and are cleared when the model recovers.

## Not supported (by design, as upstream)

- File system and terminal delegation: `pig-acp` never calls `fs/*` or `terminal/*` on the editor; pig reads and writes files itself.
- MCP servers passed by the editor are accepted and stored, never started (PiG's own MCP support is configured in PiG).
- `session/fork`, `session/resume`, and other unknown methods are Method not found.
- Compaction notices: like pi-acp 0.0.36, `pig-acp` reports `compaction_start`/`compaction_end` (and the legacy
  `auto_compaction_*` names) for threshold/overflow compaction, leaves manual compaction to its `/compact` reply, and treats
  a cancelled or failed compaction as a turn error.

## Evidence

Everything below was first run on PiG 0.3.0 and re-run on 0.4.0 (the 11 end-to-end scenarios, the reference client's 30 checked messages, the Go tests) with a temporary `HOME`, `PIG_HOME` and agent directories.

- **Tests:** the Go tests were synced to the upstream v0.0.36 suite (including framing, tool approval hold, orphaned tool
  calls, session titles, steering/cancel ordering, failure classification, usage cost, slash-command delegation, delta
  coalescing and the update-check switches), plus the port's own update-notice, end-to-end and differential suites;
  see `port/PORT.md`.
- **Wire differential:** `port/differential/run.mjs` drives pi-acp 0.0.36 under Pi (pi-mono `1402973a`) and `pig-acp` under PiG with the same
  scripted ACP client and the same scripted model, and compares the normalized wire transcripts of 29 scenarios: 0 unrecorded differences;
  the 7 recorded groups (identity, the login arguments, error text placement, `/changelog`, `session/set_model`, `.pig` against `.pi`) are in
  `port/differential/findings.json` and `port/PORT.md`.
- **Unit and protocol tests:** `go test -race ./...` in both modules (a scripted ACP client over pipes against `Serve`).
- **End to end:** 11 scenarios (streaming, bash, diff, cancel, load/list/delete across two adapter runs, config options, a real
  permission round trip through a Go extension tool, no-model auth error, missing pig, MCP accepted, exit on stdin close) pass against
  a real `pig` **and against the built `acp` Piglet Binary** (`PIG_ACP_E2E_PIG=<binary> go test -run E2E`).
- **Reference client:** `components/acp/port/interop` runs the ACP SDK's `ClientSideConnection` 0.26.0 against `pig-acp` and the
  Piglet Binary and validates every message against the pinned schema: `npm ci --ignore-scripts` in `port/interop`, then
  `PIG_ACP=<pig-acp> PIG=<pig or Binary> PIGEQ=<pigeq> npm run test:acp-interop`. The run needs the `pigeq` built from
  this repository (`PIG_BIN=<pig> npm run build:pigeq` writes `dist/bin/pigeq`), which has the `llm` command; so does the twin
  ledger check (`pigeq twins check`).
- **Mutations:** 125 deliberate defects (`port/mutations.json`, `node components/acp/port/mutate.mjs`), 124 killed and 1 documented
  equivalent; results in `port/mutation-results.txt`.

**Not verified:** Zed and JetBrains themselves (no editor could be run here). The reference client is the interop evidence.

## Changes

- **0.2.3:** `initialize` advertises the terminal auth method only to a client that said it can use it, and `session/new` and `session/load` no longer return the non-spec `models` field. See D17 and D18 in `port/PORT.md`.
- **0.2.2:** without `--pig`, `pig-acp` starts the `pig` (`pig.exe` on Windows) that sits beside its own executable before looking on
  `PATH`, and a relative `--pig` (or `PIG_ACP_PIG_COMMAND`) such as `./pig` resolves against the directory of the `pig-acp` executable
  instead of the project directory the child runs in. Absolute paths are unchanged. The version check, the update notice and the
  `/changelog` lookup use the same resolution. See D16 in `port/PORT.md`.
