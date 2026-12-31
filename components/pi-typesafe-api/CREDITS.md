# Credits

This Package is a Go port of **pi-typesafe** 0.19.2, https://github.com/DevMortimer/pi-typesafe, by
**Ryan Gapac** (MIT, Copyright (c) 2026 Ryan Gapac). It is an independent project, not affiliated with TypeSafe AI or
the Pi authors, and so is this port.

- Pinned commit: `8c5c8e6aa81da366cf16a1cf07f74e4503aa02e4` (release 0.19.2, "Run Warden-S1 ONNX worker with Node under compiled Pi (#61)")
- The unmodified original, with its tests, is vendored in `components/pi-typesafe/port/oracle/`; its license is in `LICENSE`
  of this Package and in `components/pi-typesafe/port/oracle/LICENSE`.
- What is modified: everything. The behavior, wording and structure follow the original; the code is a Go
  implementation over the shared TypeSafe client (`components/typesafe`, a port of the official `@typesafe-ai/sdk`).
  The mapping from each original file to its Go file is in `components/pi-typesafe/port/PORT.md`, with every deliberate difference.

The Go code, scenarios and tests were written for Pigpen by Michael Kinsy.
