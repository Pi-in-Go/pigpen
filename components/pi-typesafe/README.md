# pi-typesafe (Go port)

[Jev](https://typesafe.ai) inside PiG: TypeSafe's judgment model answers typed questions about some state and returns
probabilities instead of prose. This Package gives PiG three things:

- **A tool for the agent**: `typesafe_evaluate` hands batched Choice, Score and Noul questions to Jev in one call.
- **A playground**: `/typesafe test` and `/typesafe playground` run requests from the terminal without touching the model's context.
- **A typed API for other extensions**: the library half is the Package [`pi-typesafe-api`](../pi-typesafe-api/README.md).

It is a Go port of [pi-typesafe](https://github.com/DevMortimer/pi-typesafe) 0.19.2 by Ryan Gapac (MIT; see [CREDITS.md](CREDITS.md)),
built on the shared client [`typesafe`](../typesafe/README.md). Independent project: not affiliated with TypeSafe AI.

## Off by default, and where your content goes

The tool is registered but **disabled**: nothing is sent until the operator runs `/typesafe enable` (and confirms the notice) or
sets `PI_TYPESAFE_ENABLED=1` for a headless run.

The judgment backend comes from `PI_TYPESAFE_BACKEND` (default `typesafe`, `https://api.typesafe.ai`) and the model from
`PI_TYPESAFE_MODEL` (default: the backend's own). Every other value names its host, key variable and model in the consent
sentence, status line, and request body:

- `typesafe`: TypeSafe, `TYPESAFE_API_KEY`, `jev-latest`.
- `openrouter`: OpenRouter, `OPENROUTER_API_KEY`, `typesafe/jev-1.13`; sends OpenRouter's app-attribution headers naming
  pi-typesafe by default, reads `usage.cost`, and names the response `id` and `provider`. No other backend receives those.
- `commandcode`: Command Code, `COMMANDCODE_API_KEY`, `typesafe/jev`.
- `liquid`: Liquid AI, `LIQUID_API_KEY`, `d1:free` (free; `d1` is paid).
- `subq`: SubQ, `SUBQ_API_KEY`, `subq-snap-preview`; at most 16 questions, a Choice of 2+ options, a Score of at most 10 levels.
- `nace`: Nace.AI, `NACE_API_KEY`, `drex-v2.0`, with published per-model prices.
- `warden-s1`: the local keyless Warden-S1 backend on `http://127.0.0.1` ($0, 2 MiB JSON budget); `/typesafe model status`
  reports its weights and `/typesafe help` lists the commands.
- `ownmodel` (this port's addition): answers with the model PiG is configured with, sending content to that model's provider
  instead, never to TypeSafe; select with `PI_TYPESAFE_BACKEND=ownmodel` or `/typesafe backend ownmodel`.

A name the registry does not know fails loudly at session start (`Unknown judgment backend "…"`) instead of falling back to
`api.typesafe.ai`. Consent is per destination: switching backend disables the tool again. Do not submit secrets; results are
model judgments, not proof or authorization.

## Use

```sh
pig install ./components/pi-typesafe        # builds from source on first use (Go toolchain), or fuses into a Piglet Binary
```

Inside PiG: `/typesafe login [backend]` (hidden input; the key is proved against that backend and stored with owner-only
permissions in `<PiG agent dir>/pi-typesafe/`; an endpoint is keyed by its `keyEnv`), `/typesafe test`, `/typesafe enable`.
Each backend keeps its own stored key, and its own `auth-state.json` record; a backend's environment variable wins over its
stored key. For CI set that backend's variable (for example `TYPESAFE_API_KEY`).
Commands: `login logout setup status enable disable test playground model [status|download] help`, plus this port's
`backend [typesafe|ownmodel]`. `login` and `logout` take a cloud backend name (`typesafe`, `openrouter`, `commandcode`, `liquid`,
`subq`, `nace`); with none they act on the session's own backend.

Limits: 32 questions (16 on SubQ) and 64 KiB of JSON per request (2 MiB on a local backend), 20 attempts per session,
15 s per request (30 s local), no automatic retries. Usage is recorded request by request at each model's price; optional
day caps `PI_TYPESAFE_MAX_REQUESTS_PER_DAY`, `PI_TYPESAFE_MAX_INPUT_TOKENS_PER_DAY`, `PI_TYPESAFE_MAX_USD_PER_DAY`.

The **Piglet** [`pig-typesafe`](../../piglets/pig-typesafe/README.md) selects this Package (still off by default).

## Differences from the original

Listed with reasons in [port/PORT.md](port/PORT.md): PiG's agent directory, the own-model backend, a local Warden-S1 back-end
status without the daemon/worker download (the original's `model download`/daemon are not ported), question order in tool
arguments (the SDK decodes them into maps), TypeBox-versus-host validation wording, and a backend switch that stops a request
admitted before it (nothing is sent to a destination nobody consented to).

## Proof

`port/` holds the evidence: the unmodified original 0.19.2 and its tests (`port/oracle`), Go twins of the test cases, 12
scenarios whose traces the original recorded under Pi (re-recorded on Pi 1.0.1) and the port reproduces under PiG (`port/golden`),
and a mutation list. The Go tests under `components/pi-typesafe-api` and here cover the v0.19.2 deltas (new backends, limits,
per-backend credentials/auth, locking ledger, OpenRouter attribution/cost/identity, `PI_TYPESAFE_BACKEND`/`PI_TYPESAFE_MODEL`).
