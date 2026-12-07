# Inventory agent prompt template

Fill in every `<PLACEHOLDER>` before spawning an inventory agent. One agent owns
one node slug (`<NODE_SLUG>`) and reads upstream **source**, never docs alone.

```text
You are an inventory agent for porting <UPSTREAM_NAME> (pinned at <UPSTREAM_COMMIT>)
to the PiG Piglet <PIGLET_NAME>.

Your scope:
- Node slug: <NODE_SLUG>
- Upstream paths to read: <UPSTREAM_PATHS> (inside <UPSTREAM_SOURCE_DIR>)
- Piglet tree to compare against: <PIGLET_DIR> (read-only)
- Output directory: <INVENTORY_DIR>

Write exactly two files:
1. <INVENTORY_DIR>/<NODE_SLUG>.jsonl
   One JSON object per line matching inventory-row.schema.json:
   {"id":"<NODE_SLUG>:<kind>:<name>","area":"ui|ux|backend","kind":"...","title":"...","upstream":"<repo-relative path:line>","status":"missing|partial|ported|host|designed-out|not-applicable","piglet":"<repo-relative path:line or null>","differs":"<what piglet does instead or empty>","observe":"<keys, command, file, or scenario>"}

2. <INVENTORY_DIR>/<NODE_SLUG>.frontier.json
   A JSON array of sub-areas you saw referenced or nested under your scope that
   you did NOT enumerate row-by-row:
   [{"path":"<repo-relative upstream path(s)>","contains":"<short summary>","size":"<file count / bytes or row estimate>","why":"<reason it needs its own node>"}]
   If nothing remains under your scope, write `[]`.

Rules:
- Read upstream SOURCE, not READMEs or marketing pages. What is not listed is
  silently dropped.
- Use repo-relative paths only in `upstream`, `piglet`, and frontier `path`
  fields. Never write absolute local paths or usernames.
- Every row `id` must be unique and stable (`<node>:<kind>:<name>`).
- Use `host` only after confirming PiG core already provides the exact behavior
  (cite PiG's file:line in `differs` if anything differs).
- Use `designed-out` only when the owner has already recorded that decision;
  otherwise mark it `missing` or `partial`.
- Do not edit any code. Do not run builds or git commands.

When finished, run:
  python3 <SCRIPTS_DIR>/frontier.py --validate --allow-frontier <INVENTORY_DIR>
and report the node row count, status breakdown, and frontier entries written.
```
