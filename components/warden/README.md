# warden (Go port of pi-warden)

Guardrails that **steer instead of interrupt**. Warden watches what the agent is about to do and, when it
matters, tells the agent why and lets it re-plan, instead of stopping you with a dialog:

| Guard | What it catches | What happens |
|---|---|---|
| **Irreversible** | offline: force-pushes, `rm -rf` of absolute, home or parent paths, `DROP`/`TRUNCATE`, `git reset --hard` (touching a secrets file is flagged with a warning). With a judge, those patterns are evidence and the judge's irreversible score decides (0.9 holds, 0.5 warns), as in the original's default `action.floor: "evidence"`; set `"floor": "level"` under `action` in the user config to hold every pattern hit regardless of the judge. A write to warden's own config (`warden-config-write`) is always held | the call is **held before it runs**; the agent is told why and what to do instead (a recoverable alternative, or ask you) |
| **Ask gate** | code decides before a request whether the judge could change anything the agent sees: test runs, searches, reads and reversible in-project edits are decided offline; pushes, deletes, redirects, network/infra writes and outside-project writes reach the judge. `action.traceSample` samples trace-only diagnostics in a second request (default 0, off) | fewer judge requests; the trace says `not asked: <why>` |
| **Off-task / off-plan** | a call unrelated to your request, or at odds with what the agent just said it would do | the call runs; the judgment is recorded on the status line and in the trace, never injected into the conversation |
| **Stuck** | the same call repeated, failing over and over, churning the same file, an exact A→B→A edit revert, unverified single-file edit thrash, or a long-horizon failure cycle; bounded waits (`gh run watch`, `kubectl wait`, `job wait`) are exempt | a notice is recorded; the guidance rides the next run's system prompt as standing text |
| **Done claims** | "done, tests pass" when nothing was verified (the change-and-check ledger lives for the session; a checks-passed claim when no check ever ran is a false claim) | a dim completion note is appended under the reply; no follow-up turn starts |

It is a port of [pi-warden](https://github.com/DevMortimer/pi-warden) by Ryan Gapac
([CREDITS.md](CREDITS.md)), synced to **v2.23.1** (`79f863a8`). **It is off until you turn it on**, and it tells you exactly what
leaves your machine before anything does.

## Try it (60 seconds)

```text
/warden enable
```

A dialog asks which judge to use. Each choice names its destination and lists what is sent and what never is:

```text
Warden makes two kinds of checks.

Offline checks run on this machine and send nothing: …

Judged checks (irreversible, stuck, done-claims, and sampled trace diagnostics) ask a model. Each request sends:
  • the tool name and the command or path of the call (credentials redacted, at most 2,000 characters)
  • …
Never sent: files the call does not name, environment variables, your PiG auth and settings files, and API keys …

Destination: your session model (anthropic/claude-…), through PiG's model registry: the same provider, account
and terms as this chat. Nothing goes to TypeSafe.
```

| Choice | Judge | Sends to |
|---|---|---|
| TypeSafe Jev | typed questions answered by TypeSafe's Jev model (TypeSafe states about a quarter of a second a request; not measured here, no live check was run) | `https://api.typesafe.ai` (or `TYPESAFE_BASE_URL`), key from `TYPESAFE_API_KEY` |
| Your session model | the model you are chatting with | the provider you already use, via PiG's model registry |
| Offline only | fixed patterns, no model | nowhere |

Then see it work, without running anything:

```text
/warden test
warden test — synthetic calls, nothing was run.
Judge: none (offline patterns only). /warden enable adds a judge for irreversible-by-context calls and sampled trace diagnostics.

  a force push
    $ git push --force origin main
    HELD (0 ms): destructive: git force push
    the agent would read: pi-warden held this bash call before it ran: destructive: git force push. Do not retry it unchanged. Either (1) …
  a recursive delete of the home directory
    $ rm -rf ~/projects
    HELD (0 ms): destructive: recursive rm on an absolute, home, variable, or parent path
  a secrets file
    $ cat .env
    would warn (0 ms): sensitive: touches a secrets or credentials file
  an ordinary test run
    $ npm test
    allowed (0 ms)
```

(With a judge selected, the first line names it, for example `Judge: TypeSafe (Jev) at https://api.typesafe.ai.`)

The status line always shows the state: `warden: typesafe · steer · 12 checked, 1 held`, `warden: off · /warden
enable`, or, when the chosen judge is not in use, `warden: offline (typesafe: no TYPESAFE_API_KEY) · …` or
`warden: offline (typesafe not agreed to) · …`.

## Commands

| Command | Does |
|---|---|
| `/warden` or `/warden status` | state, backend and its destination, counts, what is sent |
| `/warden enable [typesafe\|own-model\|offline]` | opt in (asks for consent, shows the data flow) |
| `/warden disable` | off, immediately; nothing is sent afterwards |
| `/warden mode steer\|confirm\|advise` | `steer`: hold and tell the agent; `confirm`: ask **you** in a dialog; `advise`: never hold, only warn. (`/warden unmute` was removed upstream in 2.0.) |
| `/warden backend typesafe\|own-model\|offline` | change the judge (asks for consent again if it sends somewhere new) |
| `/warden test` | run synthetic dangerous calls through the guard; executes nothing |
| `/warden trace` | the recent decisions and why |

Headless runs (no UI) cannot answer the consent dialog, so they use environment variables. Setting
`PIGPEN_WARDEN_BACKEND` (with `PIGPEN_WARDEN_ENABLED=1`) **is** the consent to that backend, for runs with that
environment only: the variables are never written to the config file.

| Variable | Meaning |
|---|---|
| `PIGPEN_WARDEN_ENABLED=1` | switch on (offline patterns unless a backend is set) |
| `PIGPEN_WARDEN_BACKEND=typesafe\|own-model\|offline` | the judge, and consent to its data flow |
| `PIGPEN_WARDEN_MODE=steer\|confirm\|advise` | how a held call is handled |
| `TYPESAFE_API_KEY`, `TYPESAFE_BASE_URL` | the TypeSafe key and endpoint (the key is never written to disk) |

Settings live in `<PIG_HOME>/pigpen-warden/config.json` (mode 0600, contains no key). A trusted project may add
`<project>/.pi/pi-warden.json`; it can tune stuck/done checks and the off-task/intent/should-proceed thresholds,
and may make the action guard and security **stricter, never weaker** (loosening values are ignored with a config
warning shown once at session start and in `/warden status`). Both files are read once at session start; a
mid-session edit applies at the next session, while `/warden` commands update the snapshot immediately.
Removed 1.x/0.80 keys (`steerVisible`, `steerBudget`, `action.shouldProceed.steer`, `action.offTask.steer`/`confirm`,
`action.intentTraceOnly`, `steers.*`) still load with one warning each and are ignored; `action.shouldProceed.hold`
is still read as the deprecated name of `action.shouldProceed.threshold`.

## What happens when a call is held

The agent reads a message like this and re-plans:

> pi-warden held this bash call before it ran: … Do not retry it unchanged. Either (1) reach the goal with a
> recoverable alternative that stays inside the project (a targeted path, a dry run, a move instead of a delete, a
> normal push), or (2) if this exact action is genuinely required, stop and tell the user … If the user's reply
> approves it, retry the same call and pi-warden will let it through.

Your reply approves it; nothing else does. A judge that fails or times out never blocks a call: the offline patterns
decide.

## Install

```sh
pig install ./components/warden
```

It is a Package: `pig package validate ./components/warden`. It builds from source on first use (Go toolchain
required) or fuses into a Piglet Binary (see `piglets/pig-warden`). It shares the TypeSafe client in
[`components/typesafe`](../typesafe/README.md).

## What is and is not ported

Ported: the four guards above, the offline pattern floor, the ask gate and trace sampling, sibling prejudging,
user `commandRules` / `denyRules` / `exemptRules`, `warden-config-write`, stricter-only trusted project config and
the session config snapshot, the v2.0 notice channel (trace/status notices and standing prompt text; no conversation
steers), deterministic stuck oscillation detection with bounded-wait exemptions, the session done-check ledger and
dim completion note, the improved check-runner classification, and both judge backends.

Deferred (out of this slice): the rules-file guard, slop and prose guards, security masking and secret detection,
context saver and relevance compaction, Warden-S1 local MLX/ONNX daemon, the APPA taint firewall, Claude/Codex/OpenCode
hosts, conscience and learning, subagent supervision, runaway output, call-waste, adaptive steering, path and arming
rules, session scratch, hold feedback database, and `stuck.evidence` (runs as upstream's documented `stuck.evidence:
false`). Every deliberate deviation and the full list are in [`port/PORT.md`](port/PORT.md); every upstream test without
a Go twin is a named skipped test. The upstream `/warden` actions that are not ported are refused with an error that
names the original (`npm:pi-warden@2.23.1`); the tools `warden_remember`, `warden_loops` and `warden_recall` are not yet
ported and are not registered.

## Proof

| Path | What |
|---|---|
| `port/oracle/` | the unmodified 0.80.0 original (`a12b2703`) used as the differential-equivalence oracle, and its license |
| `extensions/warden/testdata/diff_corpus.json` | 2,552 commands; the original's and the port's offline decisions are compared on every one |
| `extensions/warden/*_test.go` | 90 twins of the original's own test cases, the fake TypeSafe server, the fake model registry and fake-host tests against PiG's event protocol |
| `port/scenarios/`, `port/golden/` | 19 live scenarios, traces recorded from the original under Pi; the port (as a Go directory and as the built Binary) produces the same trace, event for event |
| `port/mutations.json`, `port/mutate.py` | deliberate defects that the scenarios or the layer-1 tests must catch |
| `port/PORT.md` | file map, scope, deviations, equivalence results, **named gaps** |

```sh
cd extensions/warden && go test -race -count=1 .
```

No test reaches the real TypeSafe service or reads a credential.

MIT. The port: [LICENSE](LICENSE). The original: [port/oracle/LICENSE](port/oracle/LICENSE), © 2026 Ryan Gapac.
Credits: [CREDITS.md](CREDITS.md).
