# Worked example: porting `moth` to `pig-moth`

This small, self-contained example uses an invented harness (`moth`) so you can
copy the files into a temporary directory and run `frontier.py`, `parity.py`,
and `verify.py` directly.

## Layout

```text
moth-demo/
  inventory/
    root.jsonl
    root.frontier.json
    COVERED.tsv
    port-MothUI.jsonl
    STATUS.jsonl
  spec.json
  checks.json
```

## 1. Inventory node (`inventory/root.jsonl`)

Three rows covering `ui`, `ux`, and `backend`:

```jsonl
{"id":"root:ui:status-bar","area":"ui","kind":"widget","title":"Bottom status bar shows active profile and token percent","upstream":"src/tui/status.ts:42","status":"missing","piglet":null,"differs":"Not implemented yet","observe":"Start moth and inspect the bottom line"}
{"id":"root:ux:slash-help","area":"ux","kind":"command","title":"/help opens command list popup sorted by frecency","upstream":"src/tui/commands/help.ts:18","status":"missing","piglet":null,"differs":"No /help popup","observe":"Type /help and press Enter"}
{"id":"root:backend:config-yaml","area":"backend","kind":"config","title":"Reads ~/.moth/config.yaml with project override","upstream":"src/config/load.ts:77","status":"partial","piglet":"piglets/pig-moth/config/load.go:25","differs":"Ignores project .moth.yaml override","observe":"Create .moth.yaml in cwd and run moth"}
```

## 2. Frontier (`inventory/root.frontier.json`) and `inventory/COVERED.tsv`

One frontier entry discovered under `src/tui/dialogs`:

`inventory/root.frontier.json`:

```json
[
  {
    "path": "src/tui/dialogs",
    "contains": "Model picker and theme selector modals",
    "size": "6 files / 42KB",
    "why": "Separate modal keymaps and empty states"
  }
]
```

Before assigning `src/tui/dialogs`, `frontier.py --validate moth-demo/inventory`
exits `1` and prints `UNASSIGNED [root] src/tui/dialogs (6 files / 42KB)`.

Once deferred or assigned to a child node, record it in `inventory/COVERED.tsv`
(tab-separated):

```tsv
src/tui/dialogs	deferred:phase 2 modal pass (owner approved)
```

## 3. Port agent claim (`inventory/port-MothUI.jsonl`)

The port agent claims `root:ui:status-bar` and `root:ux:slash-help` as `ported`:

```jsonl
{"id":"root:ui:status-bar","status":"ported","piglet":"piglets/pig-moth/tui/status.go:31","evidence":"cap/piglet/startup.txt:40","note":"Rendered bottom status bar with profile and percent"}
{"id":"root:ux:slash-help","status":"ported","piglet":"piglets/pig-moth/tui/help.go:14","evidence":"tui/help_test.go:TestHelpPopup","note":"Implemented /help popup"}
```

## 4. Integration-verified `inventory/STATUS.jsonl`

During integration, the integration agent drives the built `pig-moth` binary:
`root:ui:status-bar` renders in the live binary, but `root:ux:slash-help` was
never registered with the command dispatcher, so integration demotes it to
`partial`. `STATUS.jsonl` overrides `port-MothUI.jsonl`:

```jsonl
{"id":"root:ui:status-bar","status":"ported","piglet":"piglets/pig-moth/tui/status.go:31","evidence":"cap/piglet/startup.txt:40; verify.py pass","note":"Verified in built binary; matches upstream status row"}
{"id":"root:ux:slash-help","status":"partial","piglet":"piglets/pig-moth/tui/help.go:14","evidence":"tui/help_test.go:TestHelpPopup","note":"Popup helper exists and passes unit test, but /help command is not registered in main dispatcher"}
```

Run the counter and validator:

```sh
python3 scripts/frontier.py --validate moth-demo/inventory
```

Expected output (exit code `0`):

```text
== inventory: 3 rows in 1 nodes
   status: partial 2, ported 1
   area:   backend 1, ui 1, ux 1
   frontier: 0 unassigned, 0 in flight, 1 deferred
     deferred   src/tui/dialogs: phase 2 modal pass (owner approved)
```

## 5. Recording spec (`spec.json`) and assertions (`checks.json`)

`spec.json`:

```json
{
  "cols": 120,
  "rows": 40,
  "ready": "moth>|pig-moth>",
  "workfiles": {
    "notes.txt": "alpha\nbeta\n"
  },
  "apps": {
    "upstream": {
      "cmd": ["moth"],
      "home": "isolated"
    },
    "piglet": {
      "cmd": ["pig-moth"],
      "home": "isolated",
      "seed": {
        ".pig/agent/settings.json": "{\"onboardingCompleted\": true}"
      }
    }
  },
  "scenarios": {
    "startup": []
  }
}
```

Validate the spec without tmux:

```sh
python3 scripts/parity.py --validate-only moth-demo/spec.json
```

`checks.json` (used with `verify.py --upstream <cap/upstream> --piglet <cap/piglet> --checks moth-demo/checks.json`):

```json
{
  "checks": [
    {"label": "startup status bar", "type": "regex", "scenario": "startup", "pattern": "\\d+%"},
    {"label": "startup cursor column", "type": "cursor_col_eq", "scenario": "startup"},
    {"label": "startup hardware cursor", "type": "no_fake_cursor", "scenario": "startup"},
    {"label": "startup title matches", "type": "title_eq", "scenario": "startup", "normalize": [["pig-moth", "moth"]]}
  ]
}
```

## 6. Scrubbing and checking before commit (`scrub.py`)

Before committing captures alongside code, scrub machine-local values and run
the staged-tree check (all values come from the environment or a local file,
never from the repo):

```sh
python3 scripts/scrub.py scrub --private-names /path/to/local-private-names.txt moth-demo/cap
python3 scripts/scrub.py check --staged --private-names /path/to/local-private-names.txt
```
