# Credits

`extensions/pi-subagents` is a Go port of **pi-subagents** 0.91.0, https://github.com/nicobailon/pi-subagents, by **Nico Bailon**.

- License: MIT, from the original's `LICENSE` file, kept unmodified at [`port/oracle/LICENSE`](port/oracle/LICENSE) and used as
  the upstream `licenseFile` in `provenance.json`.
- Commit: `ada4dc147625ea31552940842c69357b9e1c5483` of nicobailon/pi-subagents (v0.91.0). The `port/oracle/` tree is the earlier v0.73.1 oracle the original equivalence goldens were recorded against; the v0.91.0 in-scope deltas were ported from the upstream commit and are covered by the Go unit tests.
- The original is kept unmodified at [`port/oracle/`](port/oracle) as the equivalence oracle (one image is left out; see
  `port/oracle/UPSTREAM.md`). The agent definitions in `extensions/pi-subagents/builtin/` are the original's `agents/*.md`,
  byte for byte. `tooldefs.json` carries the v0.91.0 core-tool schemas and descriptions from the original's `core-tools.ts`/request.

The Go code, the scenarios and the tests were written for this Package by Michael Kinsy. Behavior, wording and file formats
follow the original; the original's code is not modified, and the port is a separate implementation. This is a **partial** port:
see [port/PORT.md](port/PORT.md).
