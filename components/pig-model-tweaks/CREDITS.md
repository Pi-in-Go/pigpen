# Credits

`extensions/pig-model-tweaks` is a Go port of the three model extensions of
**pi-tweaks**, https://github.com/liyu1981/pi-tweaks, by **Yu Li**
(MIT, Copyright (c) 2026 Yu Li).

- Original: `@liyu1981/pi-tweaks` 0.1.1, commit `44f8885661b5f3aba3b32bca034df7356a5b7157`
- The unmodified original (the three extensions and the shared `src/` they use)
  is kept under [`port/oracle/`](port/oracle) as the equivalence oracle, with its
  license at [`port/oracle/LICENSE`](port/oracle/LICENSE). `pt-remember-model.ts`
  carries the subagent-child guard from that commit; `pt-subagent.ts`,
  `src/subagent.ts` and the subagent section of `src/store.ts` are not vendored.
- Ported: `pt-remember-model` → `pmt-remember-model`,
  `pt-openrouter-lock-provider` → `pmt-openrouter-lock-provider`,
  `pt-model-guard` → `pmt-model-guard-pref`. Names take the `pmt-` prefix and the
  settings file is `pmt-settings.json` where the original used `pt-` and
  `pi-tweaks-settings.json`.
- Not ported: `pt-subagent`, the original's fourth extension (added upstream in
  the pinned commit), which spawns isolated child `pi` processes; it is a
  separate concern from model selection and remains out of scope until explicitly
  ported. Its only effect on the ported extensions, the `PT_SUBAGENT_CHILD=1`
  early return in `pt-remember-model.ts`, is ported.

The Go code and its tests were written for this Package by Yu Li. Behavior,
wording and defaults follow the original; the deliberate differences are listed
in the Package README. No file of the original is modified; the port is a
separate implementation.
