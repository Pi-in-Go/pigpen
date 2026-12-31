# Credits

`extensions/pi-goal-x` is a Go port of **pi-goal-x** 0.39.4, https://github.com/tmonk/pi-goal-x, by **Lucas (tmonk)** (its LICENSE reads
"Copyright (c) 2026 Lucas").

- License: MIT, from the original's `LICENSE` file, kept unmodified at [`port/oracle/LICENSE`](port/oracle/LICENSE) and used as
  the upstream `licenseFile` in `provenance.json`.
- Commit: `7af53e400bd8a2386c66fec7e4199bd2fd6ecaea` (v0.39.4); the port began from 0.32.3 (`64c5ace87f3400c0b55ef87f2d2912167f53dbaa`).
- The unmodified original (its tests included, the two screenshots omitted) is kept at [`port/oracle/`](port/oracle) as the
  equivalence oracle.

The Go code, the scenarios, the recorded sessions and the tests were written for this Package by Michael Kinsy. File formats,
key order, texts and behavior follow the original; none of the original is modified, and the port is a separate implementation.
This is a **partial** port: see [port/PORT.md](port/PORT.md) for what is and is not ported.
