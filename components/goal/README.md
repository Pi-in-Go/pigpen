# pi-goal-x (Go port)

A Go extension for PiG that ports `pi-goal-x` 0.39.4 (see [CREDITS.md](CREDITS.md)): durable goals kept as Markdown files with a
JSON header under `.pi/goals/`, the durable scheduler (claim, wait, wake, retry, stall, network recovery, idle pacing, quiet
hours), the model tools (`get_goal`, `create_goal`, `update_goal`, `set_goal_tasks`, `update_goal_task` and the drafting tools),
usage and time accounting (including the final turn, the completion auditor and the blocker Oracle), prompt injection and
compaction handling, the goal dashboard and widgets, the independent completion auditor and the blocker oracle, layered
settings (profiles, dashboard look, schedule, verify, hooks and sinks), and all 16 commands (`/goal`, `/sisyphus`,
`/goal-direct`, `/sisyphus-direct`, `/goal-list`, `/goal-pause`, `/goal-resume`, `/goal-cancel`, `/goal-clear`, `/goal-focus`,
`/goal-unfocus`, `/goal-status`, `/goal-refresh`, `/goal-recovery`, `/goal-settings`, `/goal-tweak`). It needs no Node runtime.
Made with the [extension porting Skill](../extension-port/README.md); it draws its own components through
[components/pitui](../pitui/README.md).

```sh
pig install ./components/goal
```

## Changes in the 0.39.4 sync

- Execution and continuation: immediate continuations by default, opt-in `idleContinuationBackoff` (30/60/120/240/300s),
  `maxAutonomousRuns` hard stop, the `maxIdleTurns` idle-turn breaker, the external `pi-goal:busy` hold, `showContextUsage`
  (off by default), `/goal-resume <text>` sending the text, and `goal_question` kept as an alias of `goal_questionnaire`.
- Verification and limits: the `Verify command:` contract with a per-user trust list (`~/.pi/agent/pi-goal-x-trusted-verify.json`)
  and Escape cancelling a running verify command; `auditorTimeoutMinutes`, `auditorMaxToolCalls`, `maxGoalMinutes`,
  `draftStyle: "propose"`; token budgets include the final turn, the auditor and the Oracle; prompt cache statistics,
  request-prefix tracing and the `goal_cache_warning` ledger event.
- Events, dashboard and extensibility: every goal event is emitted on `pi-goal:event:v1`; dashboard look settings (`mode`,
  `style` panel/box/plain, `borders`, `maxTaskRows` 0–100, `hideCompleted`, `pill`, `bar`, `times`, `spacing`, `colors`,
  `markers`, merged key by key across global, project and profile); `profiles`/`profile` with `/goal-settings profile <name>`;
  `schedule.quietHours` and `schedule.pauseAtBudgetPercent`; `sinks` (jsonl, webhook, markdown); task templates
  `/goal #name` from `.pi/goal-templates/`; shutdown waits up to five seconds for outgoing webhooks and events.
- Not ported in this sync: the JavaScript `module` setting (user dashboard and hook modules), the `texts` overrides and the
  locale catalogs; they are parsed and resolved so a settings file with them is valid, and `hooks`, `sinks`, `verify`,
  `schedule`, `profiles` and look settings apply.

## Differences from the original (stand-ins, each recorded in [port/PORT.md](port/PORT.md))

- The auditor and the oracle run in a child `pig` process (JSON-event mode, read-only tool allowlist): the Go SDK has no child
  session API. Three consequences are filed as SDK requests: a tool served by the parent cannot be registered in the child (the
  oracle's advice is a tagged reply block), `compactionEnabled=false` is not mapped, and providers registered only by the parent's
  extensions are unavailable in the child unless `auditorProjectResources` is on.
- Widgets are laid out at the terminal width and pushed again on a width change, instead of being re-rendered per frame.
- Two upstream end-to-end cases that need a live `pi` against a mock provider with 503/429 outages and one that runs Pi's own provider
  serializers are named skips in the twin ledger.

## Settings

All keys of the original (`<project>/.pi/pi-goal-x-settings.json`, `<agent dir>/pi-goal-x-settings.json`, `PI_GOAL_*` environment), with its
precedence, validation, diagnostics and `/goal-settings` menu.
