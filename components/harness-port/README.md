# Harness porting Package

This Package supplies `pigpen-harness-port`, a reproducible, evidence-driven
procedure for porting a coding-agent harness (interactive CLI/TUI agent) to a
PiG Piglet so that a user sitting at both cannot tell them apart apart from name
and art. It contains no extension and needs no Node runtime to install; its
shipped tools require only Python 3 (standard library), `tmux`, and POSIX `sh`
(macOS and Linux).

The workflow, in order: pin upstream source and binary, recursively inventory
upstream from source until the frontier is empty, record upstream in `tmux`
(waiting for ready), record equal-state runs against throwaway copies of real
state, port from source in passes with strict file ownership, prove every
claimed row through the built binary, integrate with one owner and write
`STATUS.jsonl`, and audit/batch host-API requests against the SDK.

| File | Content |
|---|---|
| `skills/pigpen-harness-port/SKILL.md` | The ordered workflow, rules with their reasons, platform notes, and completion checklist. |
| `skills/pigpen-harness-port/scripts/frontier.py` | Inventory and frontier counter + row/`STATUS.jsonl` validator (`--validate`, `--strict`). |
| `skills/pigpen-harness-port/scripts/parity.py` | Scripted `tmux` recorder for multiple apps per scenario from a spec JSON file (isolated or real homes, seeds, ready-wait). |
| `skills/pigpen-harness-port/scripts/real_home.sh` | Equal-state `tmux` recorder using throwaway copies of the PiG agent directory and upstream state directory, with SHA-256 unchanged-originals verification. |
| `skills/pigpen-harness-port/scripts/verify.py` | Strict assertion runner over captured `.txt`, `.ansi`, `.cursor`, and `.meta` files from declarative check specs or custom check modules. |
| `skills/pigpen-harness-port/references/inventory-row.schema.json` | JSON Schema for inventory node rows (`<node>.jsonl`). |
| `skills/pigpen-harness-port/scripts/scrub.py` | In-place recording scrubber (`scrub`) and pre-commit staged-tree leak checker (`check --staged`). |
| `skills/pigpen-harness-port/references/status.schema.json` | JSON Schema for port claim rows (`port-*.jsonl`) and verified `STATUS.jsonl` rows. |
| `skills/pigpen-harness-port/references/inventory-agent-prompt.md` | Fill-in prompt template for a recursive inventory agent. |
| `skills/pigpen-harness-port/references/port-agent-prompt.md` | Fill-in prompt template for a port agent (row ownership, evidence, report format). |
| `skills/pigpen-harness-port/references/integration-agent-prompt.md` | Fill-in prompt template for the single-owner integration agent. |
| `skills/pigpen-harness-port/references/EXAMPLE.md` | Short worked example on an invented harness (`moth`) that you can run the shipped tools against. |

## Use independently

From the Pigpen checkout root:

```sh
pig package validate ./components/harness-port
pig install ./components/harness-port
```

Then invoke the Skill in a PiG session:

```text
/skill:pigpen-harness-port port <upstream-name> from <upstream-source-dir> to <target-piglet-dir>
```

The [`pig-porter`](../../piglets/pig-porter/README.md) Piglet selects this Skill
alongside `pigpen-pi-extension-port` (inherited from `pig-extension-porter`) and
`pigpen-porter-verify` from a generated local stage (`npm run stage`).

## Platform support

`frontier.py`, `verify.py`, and `scrub.py` run anywhere Python 3 is installed
(macOS, Linux, Windows). `parity.py` and `real_home.sh` require `tmux` and POSIX
`sh` (macOS and Linux; not supported on native Windows — use WSL2 or a
Linux/macOS host for live terminal recording).

## License and credits

[MIT](LICENSE). See [CREDITS.md](CREDITS.md).
