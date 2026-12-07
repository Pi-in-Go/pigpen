---
name: pigpen-harness-port
description: "Port a coding-agent harness (interactive CLI/TUI agent) to a PiG Piglet with a reproducible, evidence-driven workflow: recursive source inventory, tmux ready-wait recording, equal-state parity with unchanged-originals verification, file-owned port passes, single-owner integration, and STATUS.jsonl proof."
---

# Port a coding-agent harness to a PiG Piglet

Port another coding agent (a "harness") to a PiG Piglet so that a user sitting
at both cannot tell them apart apart from name and art, and prove every claimed
behavior against the built binary. Every rule below exists because skipping it
cost real time or shipped a visible defect.

This is a workflow, not a checklist to skim. Do the steps in order; a step is
done when its evidence exists. Use the reusable pieces this Skill ships:

| Piece | Where | Use |
|---|---|---|
| Inventory counter & validator | [`scripts/frontier.py`](scripts/frontier.py) | steps 1, 5, 6 |
| Scripted tmux recorder | [`scripts/parity.py`](scripts/parity.py) | steps 2, 4, 6 |
| Equal-state recorder | [`scripts/real_home.sh`](scripts/real_home.sh) | steps 3, 6 |
| Capture assertion runner | [`scripts/verify.py`](scripts/verify.py) | steps 2, 4, 6 |
| Row & status JSON Schemas | [`references/inventory-row.schema.json`](references/inventory-row.schema.json), [`references/status.schema.json`](references/status.schema.json) | steps 1, 4, 6 |
| Recording scrubber & leak check | [`scripts/scrub.py`](scripts/scrub.py) | steps 6, 11 |
| Agent prompt templates | [`references/inventory-agent-prompt.md`](references/inventory-agent-prompt.md), [`references/port-agent-prompt.md`](references/port-agent-prompt.md), [`references/integration-agent-prompt.md`](references/integration-agent-prompt.md) | steps 1, 4, 6 |
| Worked example | [`references/EXAMPLE.md`](references/EXAMPLE.md) | reference |

## Vocabulary

- **Upstream**: the program being ported, at a pinned version, with a source
  copy and a runnable binary.
- **Row**: one observable thing upstream does (a command, a key, a screen
  region, a tool schema, a config key, a file format). The unit of work and of
  proof.
- **Node**: one inventory file covering one area of upstream (`<node>.jsonl`).
- **Frontier**: areas a node's author saw but did not inventory; each becomes a
  new node.
- **Equal state**: both programs run with the same home, directory, terminal
  size, and credentials.

## Set up the session (once)

Requires Python 3 (standard library only), `tmux`, and POSIX `sh` on **macOS or
Linux**.

> **Windows note:** `frontier.py`, `verify.py`, and `scrub.py` work on Windows
> with Python 3, but `parity.py` and `real_home.sh` require `tmux` and POSIX
> `sh` and are **not supported on native Windows**. Run live terminal recording
> on macOS, Linux, or WSL2.

Point `SCRIPTS` at this Skill's `scripts/` directory and choose a parity
workspace outside the git working tree:

```sh
export HARNESS_PORT_SCRIPTS="/path/to/components/harness-port/skills/pigpen-harness-port/scripts"
export HARNESS_PORT_ROOT="/path/to/workspace"   # holds <port>/inventory/, spec.json, bin/, cap/
python3 "$HARNESS_PORT_SCRIPTS/frontier.py" --help
python3 "$HARNESS_PORT_SCRIPTS/parity.py" --help
sh "$HARNESS_PORT_SCRIPTS/real_home.sh" --help
python3 "$HARNESS_PORT_SCRIPTS/verify.py" --help
python3 "$HARNESS_PORT_SCRIPTS/scrub.py" --help
```

Check machine hygiene before spawning agents: set `export GOFLAGS=-p=2` so
concurrent Go builds do not starve the machine or fill disks.

## 0. Pin upstream and get a runnable copy

Freeze the upstream repository at a specific commit or release tag, keep a
read-only local source checkout, and obtain a runnable upstream binary outside
auto-updating caches.

- Record the upstream repository URL, full commit or tag, binary version, and
  license before writing any inventory rows.
- Never let an auto-updater replace the upstream binary mid-port; pin a copy so
  every recording compares against the same oracle.
- Keep PiG core / SDK read-only during port passes (host-API changes are
  batched separately in step 9).

**Done when:** upstream source checkout and runnable binary are pinned and
verified.

## 1. Inventory first, recursively, until the frontier is empty

What is not listed is silently dropped — expect thousands of rows.

1. Start with a few root nodes (`ui`, `ux`, `backend`, or upstream's top-level
   packages). Spawn one inventory agent per node using
   [`references/inventory-agent-prompt.md`](references/inventory-agent-prompt.md).
2. Each agent reads upstream's **source** (never docs alone) and writes:
   - `<inv>/<node>.jsonl` — one JSON object per row matching
     [`references/inventory-row.schema.json`](references/inventory-row.schema.json):
     `id` (stable, `area:kind:name`), `area` (`ui`|`ux`|`backend`), `kind`,
     `title`, `upstream` (repo-relative `path:line`), `status`, `piglet`
     (repo-relative `file:line` or `null`), `differs` (what the piglet does
     instead), `observe` (how to see it: keys, command, file).
   - `<inv>/<node>.frontier.json` — sub-areas it saw but did not cover, with
     repo-relative paths and a size/row estimate (`[]` when none remain).
3. Record each handled frontier entry in `<inv>/COVERED.tsv`
   (`<child path>\t<node slug | deferred:<reason>>`) and spawn a new agent per
   unassigned frontier entry. Repeat until no unassigned frontier remains.
4. Track progress with `frontier.py` — **counts must come from the machine,
   never from an agent's summary**:

```sh
python3 "$HARNESS_PORT_SCRIPTS/frontier.py" --validate "$HARNESS_PORT_ROOT/<port>/inventory"
```

Statuses: `missing`, `partial`, `ported`, `ported-unverified`, `host` (PiG core
already does it), `designed-out` (owner decided not to port; needs the owner's
word), `not-applicable`.

`frontier.py --validate` fails (exit `1`) on unknown statuses, missing
`upstream` paths, duplicate `id`s, absolute local paths, or any remaining
unassigned frontier entry.

**Done when:** `frontier.py --validate` exits `0` with `0 unassigned` and
`0 in flight`.

## 2. Record upstream before porting

Recordings are the acceptance target: row-for-row text, then SGR colour, then
cursor, then title.

- Drive upstream (and later the piglet) in a real fixed-size `tmux` terminal
  using `parity.py` and a declarative `spec.json`; save plain text (`.txt`),
  SGR ANSI (`.ansi`), cursor position (`.cursor`), and terminal title (`.meta`)
  per scenario.
- **Ready-wait rule:** always set `spec.ready` to a regex matching upstream's
  usable prompt and wait for it before sending keys. Skipping ready-wait caused
  first-run bootstrap screens to be recorded as if they were the real screen,
  and the piglet was "matched" against nothing.
- Validate specs before running live captures:

```sh
python3 "$HARNESS_PORT_SCRIPTS/parity.py" --validate-only spec.json
python3 "$HARNESS_PORT_SCRIPTS/parity.py" spec.json --app upstream
```

**Done when:** every scenario in `spec.json` has settled upstream `.txt`,
`.ansi`, `.cursor`, and `.meta` captures.

## 3. Equal-state recording, always

Never compare upstream on the user's real home against the piglet on an empty
one: it hides everything that depends on real state (skills, themes, user
extensions, plugins, sessions, command-usage ordering, account segments,
terminal title).

- Run `real_home.sh` with the user's real `HOME`, the same working directory,
  and the same terminal dimensions:
  - Pass `--pig-agent-dir` so the piglet gets a **throwaway copy** of the PiG
    agent directory (`PIG_CODING_AGENT_DIR` / `PI_CODING_AGENT_DIR`);
    `real_home.sh` refuses to run a piglet against the real agent directory.
  - Pass `--upstream-state` (and `--upstream-state-env` when either program
    would write to upstream's state dir) so both get a throwaway copy and the
    original is SHA-256 verified before and after.
  - `real_home.sh` exits `3` if any file in the real PiG agent directory or the
    real upstream state directory changed during the run.
- Also record in directories with special meaning to upstream (the home
  directory, a git repo, a project with config) and with a long-named entry in
  each list.

```sh
sh "$HARNESS_PORT_SCRIPTS/real_home.sh" \
  --out "$HARNESS_PORT_ROOT/<port>/cap/equal-state" \
  --upstream "<upstream-bin>" \
  --piglet "<piglet-bin>" \
  --pig-agent-dir "$HOME/.pig/agent" \
  --upstream-state "$HOME/.<upstream>" \
  --cwd /path/to/git-repo
```

**Done when:** equal-state captures exist for normal and special directories
and `real_home.sh` exited `0` (originals byte-identical).

## 4. Port from source, in passes with file ownership

Spawn parallel port agents using
[`references/port-agent-prompt.md`](references/port-agent-prompt.md).

- **File ownership:** a port agent owns a disjoint set of files and a disjoint
  set of rows; another agent's files are changed by message, not by edit.
- **Port from source:** port upstream's exact names, shapes, messages, order,
  and thresholds from `row.upstream`. Do not approximate from a screenshot, and
  do not add anything upstream does not have (extra hints, entries, bindings).
- **Model-visible surface:** tool names, parameter schemas, and result shapes
  are part of the surface — the model sees them.
- **Verify SDK gaps before reporting them:** read the PiG SDK before reporting
  a host API as missing; about a third of "missing host API" reports were wrong.
- Each port agent writes `<inv>/port-<agent>.jsonl` (matching
  [`references/status.schema.json`](references/status.schema.json)) and keeps
  private binaries/captures under `bin-<agent>/` and `cap-<agent>/`.

**Done when:** every port agent in the pass has left its owned packages
compiling, scoped tests green, and `port-<agent>.jsonl` written.

## 5. A row is ported only when a user of the built binary gets it

In every pass, 15–25% of claimed rows were code nothing called, config keys
parsed and never read, renderers never registered, or shortcuts the host
swallowed.

- Every claimed row must name its **production caller** and a recording or test
  that goes through the registered command, key, event, or config load.
- Integration must grep for callers and drive the built binary; unit tests on
  unwired helpers do not close a row.
- **Event-handler rule:** any new event handler must be followed by a real turn
  with a tool call — one handler replaced every model request with a wrapper
  object and broke all turns while unit tests stayed green.
- **Reviewer reads upstream too:** for each claimed row the reviewer opens
  `row.upstream` in the **pinned** checkout and compares arguments, messages,
  and what happens at limits. In one pass a port agent stopped the run at a step
  limit and printed a warning where upstream appends a prompt and lets the model
  answer, and added a command argument upstream rejects; both had green tests
  written to the invented behaviour. A second, newer upstream checkout on the
  same machine had different file paths: keep one checkout per port.

**Done when:** every claimed row has a verified production caller and
real-binary evidence (or is demoted to `partial`).

## 6. Integrate with one owner, then verify, then commit

After each pass, run **one** integration agent alone in the repo using
[`references/integration-agent-prompt.md`](references/integration-agent-prompt.md):

1. Format, vet, test, and build **ONE** binary.
2. Settle the deviations the port agents themselves reported.
3. Re-record every scenario with `parity.py` and run `verify.py` — nothing that
   matched before may differ:

```sh
python3 "$HARNESS_PORT_SCRIPTS/parity.py" spec.json --app piglet
python3 "$HARNESS_PORT_SCRIPTS/verify.py" \
  --upstream "$HARNESS_PORT_ROOT/<port>/cap/upstream" \
  --piglet "$HARNESS_PORT_ROOT/<port>/cap/piglet" \
  --checks "$HARNESS_PORT_ROOT/<port>/checks.json"
```

4. Drive the built binary for each group of claimed rows; unreachable rows go
   back to `partial` with what is absent.
5. Write `<inv>/STATUS.jsonl` (verified status per row; it overrides every
   `port-*.jsonl` claim file) and validate with `frontier.py --validate`.
6. **Scrub recordings and check the staged tree (mandatory):** exclude forbidden
   screens, run `scrub.py scrub` on every recording to be committed, stage all
   files, and run `scrub.py check --staged` before committing (step 11).
7. Only then: secret scan, signed commit, push. Commit evidence (inventory,
   `STATUS.jsonl`, scrubbed recordings, `spec.json`, `checks.json`) with the code.

**Done when:** `frontier.py --validate`, `verify.py`, `real_home.sh`, and
`scrub.py check --staged` all exit `0` against the single integrated binary and
`STATUS.jsonl` is updated.

## 7. Never touch the user's real state

- Never run a piglet against the real PiG agent directory or upstream's real
  state directory; never write under the user's home; never write a shared host
  setting to get a look (a theme write overwrote the user's theme).
- The piglet reads upstream's state as a drop-in but writes only under its own
  directory.
- Tests must clear or set agent-directory environment variables
  (`PIG_CODING_AGENT_DIR`, `PI_CODING_AGENT_DIR`, `PIG_HOME`, `HOME`) so they
  pass inside a live PiG session.
- **No credential-looking literals in tests:** push protection rejects
  placeholders — assemble test tokens at run time.

## 8. Machine hygiene

- Build caches and test binaries fill disks: cap concurrent builders
  (`GOFLAGS=-p=2`), keep one private binary per agent, delete scratch after
  each recording, avoid `-race` runs of large packages except at the
  integration join, and run a watchdog on long runs.
- A test that fails only under load must be rerun alone before calling it a
  failure or a pass; if the product can misbehave under the same timing, it is
  a product bug.

## 9. What "done" means for a screen

With equal state:

- every row from the first status line down matches upstream apart from brand
  name, art, version, model name, and live figures;
- SGR colours of the selected row, borders, and accents match;
- cursor position and terminal title match;
- each remaining difference is listed with both lines (upstream and piglet) and
  a reason.

## 10. Host-API requests (core changes)

Requests for new host APIs are **collected** from port passes, **audited
against the SDK in one pass** (to filter out APIs that already exist), and
**built in batches in a separate worktree**, additive only, with tests through
the real path. Piglets then rebuild against the new core and re-record.

## 11. Recordings are evidence, and evidence is published

Equal-state recordings show the recording machine: its home path, host name
(status segments print it), private provider names, plugin file names,
directory listings, and session titles. Recordings with a host name and home
paths were pushed to public repositories before this rule existed.

- **Scrub before committing:** run `scrub.py scrub` on every recording directory
  to rewrite the home path to `~`, the host name to `HOSTNAME`, standalone user
  names in paths to `USER`, and every entry in your local `--private-names` file
  to its placeholder. Values to scrub are read from the environment and local
  file at run time — never written into the repository.
- **Check the entire staged tree:** run `scrub.py check --staged` (passing
  `--private-names` when configured) before every commit of evidence. It scans
  every staged file — recordings, code, and tests included — and exits non-zero
  naming each `file:line` if any value remains:

```sh
python3 "$HARNESS_PORT_SCRIPTS/scrub.py" scrub --private-names "$HARNESS_PORT_PRIVATE_NAMES" "$HARNESS_PORT_ROOT/<port>/cap"
git add ...
python3 "$HARNESS_PORT_SCRIPTS/scrub.py" check --staged --private-names "$HARNESS_PORT_PRIVATE_NAMES"
```

- **Screens that must never be committed as recordings:** prefer scenarios whose
  screens do not list private directories; **never** commit a recording of:
  - a session list (exposes real session titles and work topics);
  - a file picker over a real directory (exposes local directory listings and
    plugin/project file names);
  - anything showing message content from the user's real state.

## Completion checklist

Report exact commands and results. Keep unresolved work visible.

- [ ] Recordings scrubbed with `scrub.py scrub`, forbidden screens (session lists, real-directory file pickers, real message content) excluded, and `scrub.py check --staged` exits `0`.
- [ ] Upstream source commit/tag and runnable binary pinned outside auto-updating caches.
- [ ] Recursive inventory complete: `frontier.py --validate` exits `0` with `0 unassigned`, `0 in flight`, and zero schema/path errors.
- [ ] Upstream scenarios recorded with `parity.py` after waiting for `ready`.
- [ ] Equal-state recordings captured with `real_home.sh` (including special directories and long-named entries) and exit `0` confirming originals are byte-identical.
- [ ] Every claimed row verified through the single integrated binary (production caller + recording/test; real turn with tool call for any new event handler).
- [ ] `STATUS.jsonl` written by the single integration owner, overriding all `port-*.jsonl` claims.
- [ ] `verify.py` exits `0` across all scenarios; remaining screen differences listed with both lines and a reason.
- [ ] Tests pass inside a PiG session without touching user state and contain no credential-looking literals.
- [ ] Host-API requests audited against the SDK and batched separately.
- [ ] Evidence (`inventory/`, `STATUS.jsonl`, `spec.json`, `checks.json`, `captures/`) committed alongside the code.
