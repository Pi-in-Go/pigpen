# pig-tern

PiG drawn natively in [Tern](https://stencil.so/tern). Run directly in a Tern pane, PiG's interactive mode becomes a Tern Surface Protocol surface: messages render as Markdown, tool calls as tool cards, edits as diffs, selectors as pickers, settings as a prefs sheet, and the input editor as a Tern editor. Outside Tern, PiG draws as usual.

**Needs a PiG whose frontend SDK is newer than any release.** The Piglet fills the frontend slot (`slots.frontend`, PiG D91) and the member uses PiG's component kit and extension mouse delivery (D103), all in PiG's SDK since 0.5.0. The omp look and the library hooks also read frontend SDK additions that PiG 0.9.5, the newest release, does not carry (queued messages, the structured autocomplete, the hardware cursor session), so the member builds against a PiG source checkout that has them.

**Source only, not a published release.** No release Binary is published. A frontend member is fused into a Piglet Binary, so build one with the reviewed PiG (set `PIG_SOURCE_ROOT` to a git checkout of it):

```sh
npm run stage
pig piglet validate dist/staged/piglets/pig-tern/piglet.yaml
PIG_SOURCE_ROOT=/path/to/pig-git-checkout \
  pig piglet build dist/staged/piglets/pig-tern/piglet.yaml --format binary --targets darwin/arm64 --out ./pig-tern
```

Pass the `--targets` your machine needs (`darwin/arm64`, `linux/amd64`, ...). Then run `./pig-tern` in a Tern pane. Building needs a Go toolchain, not Node.js. The member links Stencil's Go SDK for Tern (`github.com/stencil-hq/tern/sdk/go/tern`), a module outside PiG, so the build needs network access to the Go module proxy or a Go module cache that already holds it at `v1.0.1` and its `golang.org/x` requirements. See the root [release blockers](../../RELEASE-BLOCKERS.md).

## When it draws natively

The member draws only when all of these hold. Otherwise it declines and PiG uses its own ANSI renderer, with no difference in behavior.

- PiG runs in a Tern pane (`TERM_PROGRAM=tern`).
- No multiplexer sits between them: `TMUX`, `STY`, `ZELLIJ` and `HERDR_ENV` are unset. A multiplexer swallows the protocol's APC strings.
- `PIG_TUI_NATIVE` is not `0`, and neither is the SDK's `TERN_TSP`. Set either to `0` to opt out.
- Tern answers the protocol hello within one second. If it does not, PiG falls back for the rest of the run.

## What is native

| PiG | Tern |
| --- | --- |
| User messages | a card around an `md` node |
| Assistant messages | one reply per message: a `col` holding its thinking and its `md` text in order, with its tool calls after it; streamed text arrives as appends. A message that was aborted or failed is marked `interrupted` and ends in PiG's error line |
| Thinking | a collapsible `section` inside its reply that follows PiG's thinking toggle, live while it streams |
| Tool calls | collapsible `tool` nodes with name, target, status (including cancelled), a toned status badge, elapsed time and output; JSON output renders as a foldable `json` node (or `tree` when `json` is absent) and the output of a successful `ls`, `find` or `tree` as a `tree` node. A collapsed card shows the last 5 lines of plain output and the first 10 of a JSON value or tree |
| Edit results | `diff` nodes inside the tool card, with the added and removed line counts |
| `/session` | a `stats` strip of headline figures and a `table` with `MeterCell` and `SparkCell` shares and splits |
| Input editor | an `editor` node with `edit`, `undo` and `send`, without PiG's border lines; it reports `sendable` when PiG can take a prompt |
| Working indicator | a row above the editor with a `spinner` that Tern animates, so spinner ticks send no frames, and PiG's message; a retry countdown has the warning tone. While PiG can abort what runs, the editor has the tone `pending`, which Tern reads as a running turn, and Tern's own Stop (the `interrupt` action on the composer) interrupts PiG, as Escape does |
| Working and idle state | OSC 9;4 terminal progress while PiG works, repeated every second, and cleared when it stops, so Tern's agent list and `cx.agents:wait` see a working PiG whatever PiG's `showTerminalProgress` setting says |
| Notices (PiG's status, warning and error lines, an extension's notify) | their styled lines, marked as Tern's `notice` chat part |
| Program status | PiG's OSC 7501 reports (working, blocked with the dialog's title, done, error, idle) go to Tern as PiG writes them. Tern's pane icon, inbox and banners follow PiG, and Tern asks before closing the pane only while PiG works or waits for you |
| Footer | a `status` strip: directory, branch, session name, token usage and cost, context with a `meter` (warning above 70%, error above 90%), model with an `effort` for the thinking level, and extension statuses. A click on the model opens PiG's `/model` picker and one on the effort glyph its `/thinking` picker, while PiG is idle |
| Selectors (for example `/model`, `/resume`, the session tree, fork, thinking level, and login) | a picker sheet over the transcript: title, description, search query, tabs, nested rows as a tree, and Cancel and Select actions. Clicks pick, choose, dismiss, clear the search and switch tabs |
| Questions and permission prompts (an extension's select or confirm, which is how its tools ask for approval) | an ask in the dock, where the editor was, while PiG reports it is blocked on the dialog: a question as a `questions` node with the options as its choices, a permission prompt as its text and a button for each option. Tern's needs-you cards, Lock Screen and notifications show it and can answer it; a click, or an answer given there, chooses the option |
| `/settings` | a prefs sheet: on/off settings as switches, settings with a submenu as buttons, the rest as a choice of values |
| Overlays | a card over the transcript around the overlay's lines |
| Session file | a hidden `text` node with id and role `pig.session` whose `href` is the session file PiG writes (none while the session is not persisted), so a Tern plugin can find a pane's session |
| Extension components drawn with PiG's component kit (D103), for example pig-music | Tern elements: text, Markdown, boxes as cards, stacks, lists, select and settings lists, progress bars, loaders, images in their cells, and a titled overlay's frame as its card. A view's theme overrides apply to its own element only. When Tern offers its blob cache (`TERN_BLOB_DIR` and the `blobs` feature), images are written there and only the ones Tern lacks cross the pty |
| Clicks on an extension's view | PiG's terminal click, with the view path, the clicked list item and the click count (so a double click counts), reaches the extension's component as a mouse click does in PiG's own renderer |
| Footer folder | a path span that opens in Tern's Files pane on click |
| Working directory | OSC 7 with the session's directory whenever it changes, so links, the Files pane and new splits start where PiG works |
| Resume after a Tern restart | nothing of the member's: PiG itself reports `pig-tern --session <id>` and the session's directory to Tern through the Program Resume Protocol (OSC 7577), and Tern's daemon runs that command again in the pane after a restart or a reboot. See [Resume after a Tern restart](#resume-after-a-tern-restart) |
| File paths on tool cards | the path of a Read, Edit or Write card links to the file, so ⌘-click opens it in Tern |
| PiG's theme | PiG picks a light or dark theme from Tern's appearance, so switching Tern's appearance switches PiG's theme |
| Contrast | an extension view's theme overrides are corrected as Tern corrects a palette: text reads at least 4.5:1 (3:1 for muted, dim and border tokens) on every Tern surface it can land on, in light and dark, so a theme made for a dark terminal stays readable on Tern's light surface |
| PiG's mark | the pig head of PiG's active sprite in the settings sheet's brand tile, as pixel art in place of Tern's π icon |
| Fullscreen easter eggs | a Tern screen surface that plays the animation as one `ansi` node, with the dock (editor and footer) kept under it |
| External editor | PiG lends the pane to the editor: the surface closes, keeping its transcript, and is adopted again when the editor exits |
| Everything else (widgets drawn as raw lines, an extension's own footer, other extension output) | plain lines inside the surface |

Keys still reach PiG directly, so a picker or prefs sheet behaves like PiG's own selector; Tern's pointer events on it become the same actions.

The surface opens as a chat session (`chat: true`) and marks its pieces with Tern's chat parts (`chatPart` on prompts, replies, thoughts and the working row; `composerPart` on the editor, model, thinking level and usage), so Tern draws the transcript in the user's Chat style (Reader, Spine or Console) and treats the pane as an agent: its tab wears the agent icon, and the Agents widget, `cx.agents` and Carly reach it. Because the editor takes `send`, they can prompt PiG. A prompt that arrives while PiG cannot take input, for example during first-time setup, waits until it can.

Frames respect Tern's credits. Tern acknowledges no frame while a pane is hidden, so PiG's startup fits in two frames and later frames wait until the pane shows: an agent started in a background tab still receives its prompt.

## Resume after a Tern restart

A pane that ran `pig-tern` comes back in the same PiG session after Tern's daemon restarts or the machine reboots. PiG does this, not the member: Tern sets `OSC7577_TOKEN` for the first process of a pane, PiG takes it out of the environment at startup (so the member and extensions never see it) and reports its resume command with OSC 7577 once the session has a file, and again when the session changes. Tern keeps the command while PiG runs, or when PiG ended less than two seconds before the daemon did, and drops it when the user quits.

- The reported program is the Piglet's name, `pig-tern`, not the path it was started from. Put the Binary on `PATH` under that name: one started as `./pig-tern`, or renamed, is not found when Tern runs the command again.
- Stock `pig --piglet pig-tern` reports `pig --session <id>` without `--piglet`, so it comes back in the same session drawn by PiG's ANSI renderer.
- A session that is not persisted (`--no-session`, or before the first message) reports nothing, and the pane comes back as a shell.
- The surface Tern saved stays in the scrollback, closed and read-only; the resumed PiG opens a new one below it.

## Trial: omp's role vocabulary

Tern's built-in styles and its chat styles (Reader, Spine and Console) target omp's roles and node shapes. Set `PIG_TERN_ROLES=omp` to try them: the user card, assistant text, thinking, the working row (with Stencil's Spindle) and the footer then use omp's roles. The surface role, the hello's `app` and the editor keep PiG's names, so Tern does not take the pane for omp. The trial is off by default.

## Using `pig-tern/frontend` as a library

Other harness Piglets can draw natively in Tern without forking `pig-tern` or turning on `Options.Omp` by importing `github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend` and passing `Options` to `FrontendWith`:

```go
import (
	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
)

func Frontend() fe.Frontend {
	native := ternfe.FrontendWith(ternfe.Options{
		Brand: &ternfe.Brand{
			Name:    "my-harness",
			Version: "1.0.0",
			Welcome: myWelcomeNode, // (WelcomeContext) (tern.WireNode, bool)
			Mark:    myMarkSheet,   // (fe.Mark) (string, bool)
		},
		ToolMapper:  myToolMapper, // (id string, tool fe.ToolCard) (ToolPresentation, bool)
		ViewMappers: map[string]ternfe.ViewMapper{"my.": myViewMapper},
		SideRegion: &ternfe.SideRegion{
			Role:  "my.sidebar",
			Nodes: mySidebarNodes, // (SideRegionContext) []tern.Element
		},
		DockHeader: &ternfe.DockHeader{
			Role:     "my.composer.tabs",
			Nodes:    myDockHeaderNodes, // (DockHeaderContext) []tern.Element
			OnAction: myDockHeaderClick, // (*tern.Action)
		},
		FormCardRenderer: &ternfe.FormCardRenderer{
			Build:    myFormCard,        // (FormCardContext) (tern.WireNode, bool)
			OnAction: myFormCardAction,  // (FormCardContext, *tern.Action)
		},
		ToastMapper:         myToastMapper,         // (id string, toast fe.Toast) (tern.WireNode, bool)
		AssistantTurnFooter: myAssistantTurnFooter, // (AssistantTurnContext) (tern.WireNode, bool)
		FooterFilter:        myFooterFilter,        // (fe.Footer) fe.Footer
		OnKey:               myKeyHandler,          // (KeyEvent) bool
		OverlayMapper:       myOverlayMapper,       // (OverlayContext) (tern.Element, bool)
		DockLinesMapper:     myDockLinesMapper,     // (DockLinesContext) ([]tern.Element, bool)
		StructuredTranscript: fe.StructuredTranscriptOptions{
			Toasts:         true,
			AssistantTurns: true,
			FormCards:      true,
		},
	})
	return ternfe.Or(native, myANSIFallbackFrontend())
}
```

- **Hooks (`Options`)**:
  - `Brand`: product name (used for surface title and welcome context), version text, optional `Welcome` node builder for PiG's startup header, and optional `Mark` CSS builder.
  - `ToolMapper`: maps any `fe.ToolCard` to a `ToolPresentation` (TSP kind such as `tool`, `shell`, `diff`, `checklist`, `agent`, plus title, target, target kind, badges, props, and body); returning `ok == false` falls back to `pig-tern`'s built-in mapping.
  - `ToolGrouper`: folds consecutive matching `fe.ToolCard` runs in `RegionMain` into one summary node hosted at the run's leader entry while hiding trailing members (keeping stable TSP IDs).
  - `ViewMappers`: maps D103 `fe.ViewNode` ID prefixes to custom `tern.Node` builders (longest matching prefix wins; `ok == false` falls back to the built-in D103 viewer).
  - `SideRegion`: docks a callback-driven overlay (`ui.SideRight` by default) in Tern's `layer` region; `SideRegionContext` carries `Cols`, `Rows`, `Footer`, `SessionID`, `SessionFile`, `Working`, `WorkingSince`, `TurnCount`, and `LastTurnDuration`, and `SetRefresh` registers a thread-safe refresh trigger. Returning no elements hides it.
  - `WorkingRenderer` and `TurnReceipt`: customise the `fe.Working` indicator (with `StartedAt` and `Interrupt`) and render an optional post-turn receipt in the dock once idle.
  - `DockHeader`: adds an optional container slot (`dock.header`) directly above the native editor in `RegionDock`; `DockHeaderContext` carries `Cols`, `Rows`, `Working`, `WorkingSince`, `Footer`, `HasFooter`, `QueuedMessages`, and `Refresh`, with `SetRefresh` mirroring `SideRegion` and `OnAction` receiving unhandled clicks in the slot. Returning no elements omits it. Independently, when `Frame.QueuedMessages` is non-empty, `pig-tern`'s default dock renders pending steering/follow-up messages natively (`col[pig.queued]`) above the editor (requires PiG SDK >= commit `50547432fc`).
  - `FormCardRenderer`: replaces inline `fe.FormCard` rendering with a custom `tern.WireNode` tree (`Build` returning `ok == false` falls back to the built-in form card); `FormCardContext.Submit` and `Refresh` keep submit/cancel wired to `Env.SubmitForm` and support multi-stage prompts, while `OnAction`/`OnChange`/`OnEdit` receive custom control events.
  - `ToastMapper` and `AssistantTurnFooter`: `ToastMapper` remaps selected `fe.Toast` entries (e.g. a compaction notice as `tern.KindRule`; `ok == false` keeps the default notice, the toast's lines in the transcript with `chatPart: "notice"`) and `AssistantTurnFooter` appends an optional custom child node to the reply drawn for an `fe.AssistantTurn`, after its parts (e.g. an agent-coloured model/duration footer; `ok == false` appends none).
  - `FooterFilter`: transforms each `fe.Footer` before `pig-tern` draws its bottom status strip (for example stripping machine-state entries from `Footer.ExtensionStatuses`). Hook contexts (`SideRegionContext`, `DockHeaderContext`, `TurnReceiptContext`, `AssistantTurnContext`) still receive the raw, unfiltered `fe.Footer`.
  - `OnKey`: handles raw non-TSP key presses passed through to `HandleInput` (keys Tern's native editor did not consume as text editing, decoded via `tern.KeyDecoder` — e.g. `ev.Key.Is("shift+tab")`, `ev.Key.Is("ctrl+p")`, `ev.Key.Is("f2")`) before `pig-tern`'s own bindings and PiG's key loop. Returning `true` consumes the key.
  - `OverlayMapper`: maps a non-View `fe.Overlay` in `RegionOverlay` to a custom `tern.Element` (e.g. a native pager or multi-step picker); `OverlayContext` carries `ID`, `Overlay`, `Cols`, `Rows`, `Refresh`, `Dismiss`, `Confirm`, `Click`, and `Wheel`. Capturing overlays (`!Overlay.NonCapturing`) release Tern editor focus (`OpFocus("")`) so terminal keys (Esc, Enter, arrows, letters) pass through to PiG's key loop and drive the real overlay; `Dismiss` and `Confirm` send `Env.Act` (`fe.Dismiss` / empty-item `fe.Choose`) to press Escape/Enter on the live capturing overlay (requires PiG core >= commit `50547432fc`; the SDK exposes no runtime capability probe, so older hosts silently ignore them; selection inside a non-View overlay remains keyboard-only). `Click`/`Wheel` reach the extension's overlay component only when PiG runs in fullscreen mode (`TuiMode == "fullscreen"`) and within bounds. Returning `ok == false` keeps the built-in ANSI overlay card.
  - `DockLinesMapper`: maps a non-View `fe.Lines` widget in `RegionDock` to custom `tern.Element` nodes, or hides/omits it by returning `ok == true` with an empty slice (e.g. machine-readable dock lines). Returning `ok == false` keeps the built-in ANSI lines rendering.
  - `StructuredTranscript`: opts into PiG's additive `fe.Toast`, `fe.AssistantTurn`, and inline `fe.FormCard` (resolved via `Env.SubmitForm`) nodes. Without `Omp`, the member always asks for `fe.AssistantTurn` and `fe.Toast`, which it draws as Tern's reply and notice parts; setting `AssistantTurns` here adds a finished turn's usage line (`pig.turn.usage`) to its reply, and `FormCards` stays opt-in. With `Omp` only what is set here is asked for. `Editor.Autocomplete` renders as a native caret-anchored overlay list, and while PiG can abort what runs, Tern's own Stop (the `interrupt` action on the composer) calls `Env.Interrupt`; the working row holds no button of its own.
- **Dual-mode combinator (`Or`)**: `ternfe.Or(native, fallback)` tries `native` first and switches to `fallback` both when `native.Open` declines (outside Tern or opted out) and when `native` triggers `Env.Fallback` mid-run (for example on hello timeout), replaying the retained tree state to `fallback`.
- **Testing your frontend (`terntest`)**: import `github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest` to drive your `FrontendWith(Options{...})` or `Or(native, fallback)` frontend against an in-process fake Tern host without a live Tern process. `terntest.NewHost(t)` builds Tern (`Env`) and non-Tern (`NonTernEnv`) `fe.Env` values, parses and reassembles `\x1b_tsp;...\x1b\\` wire messages (`Messages`, `Frames`, `Parse`), injects Tern replies/events/acks (`ReplyHello`, `Reply`, `Event`, `Ack`, `AckAll`, `Sync`), records every `fe.Env` callback (`Edits`, `Undos`, `Sends`, `Actions`, `Clicks`, `Wheels`, `Interrupts`, `FormSubmits`, `Fallbacks`), and inspects wire ops by id, kind, or role (`NodeByID`, `NodesByKind`, `NodesByRole`, `Props`, `StringProp`, `ShownBy`). See `terntest/example_test.go` for a complete end-to-end example.

## Credits

The composition and the frontend member are MIT, Michael Kinsy. The member is built on **Stencil's official Go SDK for Tern** (`github.com/stencil-hq/tern/sdk/go/tern` v1.0.1, in Tern's repository; MIT, © Stencil Labs, Inc., <https://github.com/stencil-hq/tern/tree/main/sdk>). A Binary that fuses the member redistributes it; see [CREDITS.md](CREDITS.md) and [licenses/tern-sdk-LICENSE](licenses/tern-sdk-LICENSE).
