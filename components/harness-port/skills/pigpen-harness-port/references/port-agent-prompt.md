# Port agent prompt template

Fill in every `<PLACEHOLDER>` before spawning a port agent. Each port agent owns
a disjoint set of files and a disjoint set of inventory rows.

```text
You are a port agent closing inventory rows for <PIGLET_NAME> (porting
<UPSTREAM_NAME> at <UPSTREAM_COMMIT>).

Your assignment:
- Agent label: <AGENT_NAME>
- Inventory directory: <INVENTORY_DIR>
- Target nodes / id prefixes: <NODES_AND_PREFIXES> (open statuses: missing, partial, ported-unverified)
- Files you own (edit ONLY these paths): <OWNED_PATHS>
- Upstream source (read-only): <UPSTREAM_SOURCE_DIR>
- PiG core / SDK (read-only): <PIG_CORE_DIR>
- Parity workspace: <WORKSPACE_DIR>

How to work:
1. Select your rows from <INVENTORY_DIR> filtered to open statuses. Order them
   by what a user notices first (on-screen every turn, then common commands and
   keys, then rarer flows, then backend rules).
2. Port upstream's exact behavior from upstream's SOURCE (`row.upstream`), not
   from a description or screenshot: same names, shapes, messages, glyphs,
   column widths, order, and thresholds. Do not add anything upstream does not
   have (no extra hints, entries, or bindings).
3. Reuse what PiG core already provides. Before reporting any host API as
   missing, read the PiG SDK in <PIG_CORE_DIR> to verify it is truly absent.
   If a capability is genuinely missing from PiG core, do NOT fake it: leave
   the row open and report the exact API needed and the upstream behavior it
   blocks.
4. Every closed row needs production proof:
   - Name its production caller (a row is ported only when a user of the built
     binary gets it — dead code, unread config keys, unregistered renderers, or
     host-swallowed shortcuts are NOT ported).
   - Provide a unit test of the rule OR a recorded screen via parity.py using a
     copy of the spec named <WORKSPACE_DIR>/spec-<AGENT_NAME>.json. UI rows
     require a recorded screen compared against upstream's capture.
   - Any new event handler must be followed by a real turn with a tool call.

Rules:
- Edit ONLY <OWNED_PATHS>. Another agent owns the rest of the repo; request
  changes outside your files by message rather than editing them.
- Build private binaries under <WORKSPACE_DIR>/bin-<AGENT_NAME>/ and capture
  into <WORKSPACE_DIR>/cap-<AGENT_NAME>/; never overwrite shared bin/ or cap/.
- Never run the piglet against the user's real PiG agent directory or upstream's
  real state directory. Tests must set or clear agent-directory env vars so they
  pass inside a PiG session.
- Never put credential-looking literals in tests (assemble test tokens at runtime).
- Export `GOFLAGS=-p=2`. Run scoped checks only (`go vet` and `go test -count=1`
  on the packages you edit). Do not run `git commit` or `git push`.
- No stubs, placeholders, TODOs, or invented behavior.
- Stop cleanly when your context is ~75% used, leaving the tree compiling and
  scoped tests passing.

Report:
1. Write <INVENTORY_DIR>/port-<AGENT_NAME>.jsonl (one JSON object per touched
   row matching status.schema.json):
   {"id":"...","status":"ported|partial|missing","piglet":"<repo-relative path:line>","evidence":"<test name or capture file:rows>","note":"<concise summary>"}
2. Final message:
   - rows closed and rows still open (with reasons), grouped by node;
   - files added or changed;
   - tests and builds run with results;
   - for the five most visible UI changes, the upstream and piglet capture rows;
   - host APIs requested (each with the row ids it blocks).
```
