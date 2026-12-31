# Port record: @dietrichgebert/ponytail (Pi extension and Skills)

| Input | Identity |
|---|---|
| Original | `@dietrichgebert/ponytail` 5.4.0 by Dietrich Gebert, https://github.com/DietrichGebert/ponytail, commit `4b36f09c2754e7663f93afe1ee8b79b684e59356`, MIT |
| Oracle | Pi 1.0.3, Node 24.19.0, with the unmodified `pi-extension/`, `hooks/` and `skills/` at `port/oracle` (the extension requires the two helper modules in `hooks/`) |
| Target | PiG extension SDK v0.9.6, go1.27.3 |
| Original's tests | `pi-extension/test`: 30 cases (18 extension, 12 helpers): **29 exact twins, 1 named skip** |
| Not ported | the project's other platform adapters (Claude Code hooks, OpenCode, Cursor, Gemini, Qoder, Copilot, Hermes and the MCP server) and their tests under `tests/`: they are not a Pi extension and are not in the oracle |
| Kind | 1: an extension and seven Skills, no CLI built-in, no provider |

## Mapping

| ID | Original | Go | Scenario / test |
|---|---|---|---|
| M1 | `hooks/ponytail-config.js`: modes, default level (env and config values trimmed and case-insensitive), quiet and hide flags, config file read and write | `config.go` | `config-default-ultra`, `config-quiet-hide`, `config-default-written`; `helpers_twin_test.go`, `extra_test.go` |
| M2 | `hooks/ponytail-instructions.js`: the ruleset text of a level from `skills/ponytail/SKILL.md` (Ponytail 5, with the neutral `shortcut: <the limit>, <when to upgrade>` marker) | `instructions.go`, `ponytail_skill.md` (the shipped Skill) | `ruleset-full`, `mode-lite`, `mode-ultra` (the system prompt of every request); twins |
| M3 | `pi-extension/index.js`: `/ponytail` and its subcommands, Tab argument completions, the unified bare command (#639), session mode records restored on `session_start`, `session_tree`, `session_switch` and `session_branch`, the input phrases, the status indicator (cleared through `ClearStatus` when off), structured `systemPromptOptions.sections` injection with the systemPrompt replacement fallback (#776, #953), the before-agent injection | `extension.go` | `mode-*`, `bare-command`, `command-*`, `normal-mode`, `stop-ponytail`; `extension_twin_test.go`, `extra_test.go` |
| M4 | the six alias commands (`review`, `audit`, `gain`, `debt`, `help`, `task-to-pr`), forwarding their arguments and expanding the skill command | `extension.go` | `extension_twin_test.go` (named after the renamed Skills), `extra_test.go` |
| M5 | `skills/*/SKILL.md` | `skills/pigpen-ponytail*`, built by `port/adapt.py` | `npm run check` (Skill gate); [ADAPTATIONS.md](ADAPTATIONS.md) |

## SDK gap check (`pigeq gaps --ts port/oracle/pi-extension/index.js`)

No `MISSING`. The original reads `ctx.ui.theme`, which the Go SDK has no counterpart for (G1).

## Results (this revision)

- `go test -race -count=1 ./...` passes: 29 twin cases and 1 named skip against the unmodified original's 30 Pi
  extension test cases, plus the port's extra edge-case tests.
- The scenario goldens under `port/golden` were recorded from 4.10.0 and are not re-recorded in this sync (the
  upstream ruleset, bare-command behavior and session/section behavior changed in 5.x); `port/adapt.py` regenerated
  the seven Skills and the embedded ruleset from the 5.4.0 oracle.
- `pig package validate components/ponytail`: valid (1 extension, 7 Skills).

## Differences and findings

1. **G1: no theme, so the indicator is plain text.** Pi draws it with `theme.fg(...)`, whose output depends on the
   terminal's colour mode (the recorded golden holds `\e[39m\e[2m○\e[22;39m ...`). An extension process cannot
   reproduce it, so the scenarios keep the indicator hidden (`hideStatus` in the config) and the indicator is a layer-1
   twin. The named skip is `status bar stays silent when ui lacks a theme`: with no theme object there is nothing to be
   absent.
2. **Clearing the status uses `ClearStatus`.** The original calls `setStatus("ponytail", undefined)`; the Go SDK's
   `SetStatus` takes a string, so `ClearStatus("ponytail")` sends the same call without the text member.
3. **The aliases name the renamed Skills** (`/skill:pigpen-ponytail-review`), so they are layer-1 twins, not scenarios.
   They forward trailing arguments and pass `expandPromptTemplates: true`, as the original does.
4. **No fallback ruleset** (the Skill is embedded and cannot be missing).
5. **A null event cannot reach a Go handler**, so the twin of `before_agent_start guards missing event` checks the
   missing and empty prompts (and the fallback replacement helper directly) instead of a null event.
6. **The config file is rewritten with the original's field order and indentation** (an ordered rewrite); a value
   with unusual escapes is kept as written, where JavaScript would re-serialize it.
7. The extension reads the session's records with `SessionManager().GetBranch`, as the original reads `getBranch`.
8. The Go SDK's `before_agent_start` always provides `systemPromptOptions.sections`, so live host requests use the
   structured section; the string and array `systemPrompt` fallbacks are covered by direct helper tests.
