# Credits

`extensions/warden` is a Go port of **pi-warden**, https://github.com/DevMortimer/pi-warden, by **Ryan Gapac**
(GitHub: DevMortimer), MIT, Copyright (c) 2026 Ryan Gapac.

- Original: package `pi-warden` **v2.23.1**, commit `79f863a8f768ff01b5819cdd254b1c42042c9924` (the port's
  in-scope Go code is synced to this release).
- The unmodified 0.80.0 original (`src/`, `tests/`, `extensions/`, `package.json`, lockfile) is kept at
  [`port/oracle`](port/oracle) as the differential-equivalence oracle, with its license at
  [`port/oracle/LICENSE`](port/oracle/LICENSE). [`port/oracle/UPSTREAM.md`](port/oracle/UPSTREAM.md) records that
  pin. The port's in-scope changes since 0.80.0 follow v2.23.1; out-of-slice upstream features stay deferred
  (listed in [`port/PORT.md`](port/PORT.md)).
- The judge seam (`extensions/warden/judge.go`) follows **pi-typesafe** **v0.19.2** (`ask`, question builders, safe
  error messages), https://github.com/DevMortimer/pi-typesafe, by Ryan Gapac, MIT, commit
  `8c5c8e6aa81da366cf16a1cf07f74e4503aa02e4`.
- The question texts sent to the judge are the original's, copied verbatim into `extensions/warden/questions.json`
  by `port/`'s tooling from the pinned source, so a paraphrase cannot change the judge's answers.

The Go code, the tests, the scenarios and the consent and disclosure flow were written for this Package by Michael
Kinsy. The behavior, thresholds and the wording of the messages the agent reads follow the original (they still say
`pi-warden:`); [`port/PORT.md`](port/PORT.md) maps every file, lists what was not ported and what was changed on
purpose. Modified paths of the original: none; the port is a separate implementation.
