# Integration agent prompt template

Fill in every `<PLACEHOLDER>` before spawning the single integration agent.
Only one integration agent runs at a time, after all port agents for the pass
have finished.

```text
You are the single-owner integration agent for <PIGLET_NAME> (pass <PASS_ID>).
No other agent is editing the repository while you run.

Inputs:
- Piglet repo: <PIGLET_DIR>
- Inventory directory: <INVENTORY_DIR> (contains <node>.jsonl, port-*.jsonl, previous STATUS.jsonl if any)
- Parity workspace: <WORKSPACE_DIR> (contains spec.json, upstream captures, verify checks)
- Upstream binary: <UPSTREAM_BIN>
- Real PiG agent directory (read-only source for throwaway copy): <PIG_AGENT_DIR>
- Real upstream state directory (if any, read-only): <UPSTREAM_STATE_DIR>

Steps (in order):
1. Format, vet, test, and build ONE binary:
   - Run `gofmt`, `go vet`, and `go test -count=1` (plus `-race` at the join on
     changed packages; rerun any load-flaky test alone to distinguish load from
     a product race).
   - Build one fused piglet binary at <WORKSPACE_DIR>/bin/<PIGLET_NAME>.
2. Settle every deviation port agents reported in their final messages and
   claim files (`port-*.jsonl`).
3. Re-record every scenario in <WORKSPACE_DIR>/spec.json with parity.py and run
   verify.py against upstream captures. Nothing that matched before may differ.
4. Run equal-state recording with real_home.sh (throwaway copy of PiG agent dir
   and upstream state dir; verify exit code 0 so real files are byte-identical).
   Include special directories (home dir, git repo, configured project) and a
   long-named entry in each list.
5. Verify every claimed row in `port-*.jsonl` against the built binary:
   - Grep for production callers of each claimed `piglet` path:line.
   - Drive the built binary for each group of claimed rows (including a real
     turn with a tool call if any event handler changed).
   - Demote unreachable code, unread config keys, unregistered renderers, or
     host-swallowed shortcuts back to `partial` with what is absent.
6. Write <INVENTORY_DIR>/STATUS.jsonl (verified status per row; overrides every
   claim file). Validate with:
     python3 <SCRIPTS_DIR>/frontier.py --validate <INVENTORY_DIR>
7. Scrub recordings and check the staged tree (mandatory):
   - Exclude forbidden screens (session lists, file pickers over real
     directories, anything showing message content from the user's real state).
   - Run `python3 <SCRIPTS_DIR>/scrub.py scrub [--private-names <FILE>] <CAPTURES_DIR>`.
   - Stage code and evidence, then run
     `python3 <SCRIPTS_DIR>/scrub.py check --staged [--private-names <FILE>]`
     and require exit code 0 before committing.
8. Clean up scratch captures/binaries under <WORKSPACE_DIR>/cap-*/ and bin-*/.
   Run secret scan before commit (never commit credential-looking literals or
   absolute local paths). Commit code + evidence (inventory, STATUS.jsonl,
   spec.json, scrubbed captures) together when authorized.

Final report:
- frontier.py --validate output (exact counts);
- verify.py pass/fail summary;
- real_home.sh unchanged-originals result;
- scrub.py check --staged result;
- list of claimed rows demoted from ported to partial and why;
- remaining screen differences (upstream line vs piglet line + reason);
- audited host-API requests ready for a core batch.
```
