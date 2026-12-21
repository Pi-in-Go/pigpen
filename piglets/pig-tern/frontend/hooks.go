package frontend

import (
	"slices"
	"strconv"
	"strings"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// Brand customises a derived Piglet's product name, version text, welcome card,
// and pixel mark stylesheet without enabling the omp role layer.
type Brand struct {
	// Name is the product name (used as the surface title and passed to Welcome).
	// Empty falls back to Options.Name, then Env.AppName, then "pig".
	Name string
	// Version is the product version string (passed to Welcome).
	// Empty falls back to Options.Version, then Env.Version.
	Version string
	// Welcome, when non-nil, builds the transcript welcome node that replaces
	// PiG's clickable startup header. Return ok=false to fall back to the
	// default header rendering.
	Welcome func(ctx WelcomeContext) (tern.WireNode, bool)
	// Mark, when non-nil, builds the program stylesheet CSS for the brand tile
	// from PiG's active Mark. Return ok=false to fall back to pig-tern's
	// built-in pixel-art mark stylesheet.
	Mark func(mark fe.Mark) (css string, ok bool)
}

// WelcomeContext carries the inputs available when building a custom welcome node.
type WelcomeContext struct {
	// ID is the TSP node id assigned to the welcome entry (e.g. "n.header").
	ID string
	// Name is the resolved product name.
	Name string
	// Version is the resolved version text.
	Version string
	// Mark is PiG's active pixel mark, if any.
	Mark fe.Mark
	// Lines are the ANSI lines of PiG's startup header.
	Lines []string
}

// ToolPresentation is the TSP presentation returned by Options.ToolMapper for a
// fe.ToolCard. Returning ok=false from ToolMapper falls back to pig-tern's
// built-in tool mapping.
type ToolPresentation struct {
	// Kind is the TSP node kind (e.g. tern.KindTool, tern.KindShell,
	// tern.KindDiff, tern.KindChecklist, tern.KindAgent). Empty defaults to
	// tern.KindTool.
	Kind string
	// Role is the optional data-role attribute.
	Role string
	// Title is the head verb / title (e.g. "Read", "Bash"). When empty on a
	// KindTool node, defaults to capitalizeFirst(tool.Name).
	Title any
	// Target is the primary argument shown in the head.
	Target any
	// TargetKind is how Target is drawn ("path", "command", "pattern", "query", "text").
	TargetKind string
	// Badges are chips in the head. Each entry is a map[string]any (e.g.
	// {"text": "done", "tone": "success"}) or ui.Chip.
	Badges []any
	// Meta are short facts after the target.
	Meta []any
	// Tone is an optional semantic tone ("info", "warning", "error", "success", ...).
	Tone string
	// Props holds additional kind-specific props merged into the root node's P
	// (for example "presentation" for KindShell, "text"/"path" for KindDiff,
	// "phases"/"mode" for KindChecklist, "name"/"task" for KindAgent).
	Props map[string]any
	// Body holds the child nodes under the root node. When Kind is KindTool and
	// Body is nil, pig-tern's built-in body rendering is omitted only if
	// OmitDefaultBody is true; otherwise an empty Body leaves no children.
	Body []tern.WireNode
	// OmitDefaultStatusBadge omits the default status chip when Badges is empty
	// on a KindTool node.
	OmitDefaultStatusBadge bool
}

// ToolMapper maps a PiG ToolCard to a custom TSP presentation.
// id is the TSP node id assigned to the card (e.g. "n.tool.1").
// Return ok=false to use pig-tern's built-in tool mapping.
type ToolMapper func(id string, tool fe.ToolCard) (ToolPresentation, bool)

// ViewNodeContext carries the context passed to a ViewMapper registered in
// Options.ViewMappers.
type ViewNodeContext struct {
	// ID is the TSP node id assigned to this view node.
	ID string
	// Node is the PiG D103 ViewNode being mapped.
	Node *fe.ViewNode
	// Lines are the ANSI lines covered by this ViewNode.
	Lines []string
	// Path is the child-index path from the view root to Node.
	Path []int
	// Default renders Node with pig-tern's built-in D103 viewer.
	Default func() tern.Node
	// RenderChild renders child index i of Node with pig-tern's D103 viewer
	// (including any matching ViewMappers). Returns a zero tern.Node if i is
	// out of range.
	RenderChild func(i int) tern.Node
}

// ViewMapper maps a D103 fe.ViewNode whose ID starts with its registered prefix
// to a Tern node. Return ok=false to fall back to pig-tern's built-in viewer.
// Returning a zero tern.Node with ok=true omits the node.
type ViewMapper func(ctx ViewNodeContext) (tern.Node, bool)

// ToolGroupEntry is one ToolCard in a consecutive run offered to Options.ToolGrouper.
type ToolGroupEntry struct {
	// ID is the TSP node id of this transcript entry (e.g. "n.t1").
	ID   string
	Tool fe.ToolCard
}

// ToolGrouper folds consecutive fe.ToolCard runs in RegionMain into a single
// summary node hosted at the run's first entry while trailing entries stay as
// hidden placeholders (preserving stable TSP IDs).
//
// The omp layer's read grouping follows the same contract (Match filters
// compact filesystem reads, MinRun is 3, Build emits the grouped tool node).
type ToolGrouper struct {
	// Match reports whether tool can join a group and returns its group key.
	// Consecutive entries with ok == true and the same non-empty key form a run.
	// If Match is nil, all ToolCards match under the single key "tool".
	Match func(tool fe.ToolCard) (key string, ok bool)
	// MinRun is the minimum run length to fold (defaults to 2 when <= 1).
	MinRun int
	// Build builds the summary WireNode hosted at leaderID for the matched run.
	// Return ok == false to leave the run ungrouped.
	Build func(leaderID string, key string, entries []ToolGroupEntry) (tern.WireNode, bool)
}

// WorkingContext carries the inputs available when building a custom working
// indicator via Options.WorkingRenderer.
type WorkingContext struct {
	// ID is the dock key for the working node (e.g. "working").
	ID string
	// Working is PiG's fe.Working snapshot.
	Working fe.Working
	// StartedAt is when work started (Working.StartedAt if set, else when the
	// working node was first mounted).
	StartedAt time.Time
	// Interrupt aborts the active operation when non-nil (only when
	// Working.Interruptible && Env.Interrupt != nil).
	Interrupt func()
}

// WorkingRenderer builds a custom Tern element for fe.Working. Return ok == false
// to use pig-tern's built-in working indicator.
type WorkingRenderer func(ctx WorkingContext) (tern.Element, bool)

// TurnReceiptContext carries the SDK-provided facts for Options.TurnReceipt
// when a turn finishes (Working removed and Footer reports LastTurnEndedAt or
// a non-zero duration since Working started).
type TurnReceiptContext struct {
	// ID is the TSP node id assigned to the receipt in the dock.
	ID string
	// Footer is the latest fe.Footer snapshot (including LastTurnEndedAt,
	// LastTurnFirstOutput, LastTurnTokensPerSec, UsageTotals, Model).
	Footer    fe.Footer
	HasFooter bool
	// StartedAt is when the turn's Working indicator started (zero if unknown).
	StartedAt time.Time
	// EndedAt is Footer.LastTurnEndedAt if non-zero, else when Working ended.
	EndedAt time.Time
	// Duration is EndedAt.Sub(StartedAt) when both are non-zero and positive.
	Duration time.Duration
	// TurnCount is the number of completed turns observed in this session.
	TurnCount int
}

// TurnReceipt builds a custom Tern element shown in the dock after a turn ends
// while idle (hidden while working). Return ok == false to show no receipt.
type TurnReceipt func(ctx TurnReceiptContext) (tern.Element, bool)

// SideRegion configures an optional docked side region (e.g. a right-hand
// sidebar or status rail) drawn in Tern's layer using an overlay docked to an
// edge (ui.SideRight by default).
type SideRegion struct {
	// Side is the layer edge to dock to: ui.SideRight (default), ui.SideLeft,
	// or ui.SideBottom.
	Side ui.OverlaySide
	// Variant is ui.OverlayEdge (default) or ui.OverlayInset.
	Variant ui.OverlayVariant
	// Size is the docked overlay's width/height (e.g. ui.SizeSM, ui.SizeMD).
	Size ui.Size
	// SizeFrac, when > 0, sets the docked size as a fraction of the layer in (0, 1].
	SizeFrac float64
	// Role is the overlay's data-role (default "pig.side").
	Role string
	// Head is an optional title shown in the docked region's header.
	Head ui.Rich
	// Nodes returns the elements to draw inside the docked region on each render.
	// Returning an empty slice hides/omits the side region.
	Nodes func(ctx SideRegionContext) []tern.Element
	// SetRefresh, when non-nil, is called on Open with a thread-safe refresh
	// trigger that marks the side region dirty and flushes a render, and called
	// with nil on Close/fallback.
	SetRefresh func(refresh func())
}

// SideRegionContext carries live SDK-provided session state for SideRegion.Nodes.
type SideRegionContext struct {
	// Cols and Rows are the pane's current cell dimensions (Rows is 0 when unknown).
	Cols, Rows int
	// Footer is the latest PiG footer snapshot, when HasFooter is true.
	Footer    fe.Footer
	HasFooter bool
	// SessionID is Footer.SessionID (empty when none).
	SessionID string
	// SessionFile is the latest Frame.SessionFile (empty when not persisted).
	SessionFile string
	// Working reports whether a working indicator is currently active.
	Working bool
	// WorkingSince is when the current working indicator started (zero when idle).
	WorkingSince time.Time
	// TurnCount is the number of completed turns observed in this session.
	TurnCount int
	// LastTurnDuration is the wall-clock duration of the most recent completed
	// turn (zero before any turn has completed).
	LastTurnDuration time.Duration
}

// DockHeader configures an optional slot drawn directly above the native input
// editor in RegionDock (for example a harness's composer tab strip or a
// queued-message preview).
type DockHeader struct {
	// Role is the container's data-role (default "pig.dock.header").
	Role string
	// Nodes returns the elements to draw in the slot above the editor on each
	// render. Returning an empty slice hides/omits the slot.
	Nodes func(ctx DockHeaderContext) []tern.Element
	// OnAction, when non-nil, receives Tern action events (such as button or
	// tab clicks) targeting nodes inside the dock header slot that were not
	// already handled by an element's own tern.Handlers.
	OnAction func(ev *tern.Action)
	// SetRefresh, when non-nil, is called on Open with a thread-safe refresh
	// trigger that marks the dock dirty and flushes a render, and called with
	// nil on Close/fallback.
	SetRefresh func(refresh func())
}

// DockHeaderContext carries live dock state for DockHeader.Nodes.
type DockHeaderContext struct {
	// Cols and Rows are the pane's current cell dimensions (Rows is 0 when unknown).
	Cols, Rows int
	// Working reports whether a working indicator is currently active.
	Working bool
	// WorkingSince is when the current working indicator started (zero when idle).
	WorkingSince time.Time
	// Footer is the latest PiG footer snapshot, when HasFooter is true.
	Footer    fe.Footer
	HasFooter bool
	// QueuedMessages is the latest pending steering/follow-up queue snapshot
	// from Frame.QueuedMessages (empty slices when none are queued).
	QueuedMessages fe.QueuedMessages
	// Refresh marks the dock dirty and flushes a render. Safe to call from any
	// goroutine (for example inside an element's OnClick handler).
	Refresh func()
}

// FormCardContext carries the inputs available when building a custom inline
// fe.FormCard node via Options.FormCardRenderer.
type FormCardContext struct {
	// ID is the TSP node id assigned to the card in main (e.g. "n.form1").
	ID string
	// Card is PiG's fe.FormCard snapshot.
	Card fe.FormCard
	// Values is a shallow snapshot of the card's current field values (seeded
	// from field defaults and updated by Change/Edit events on default field IDs).
	Values map[string]any
	// Notes is a shallow snapshot of the card's current field notes.
	Notes map[string]string
	// Submit resolves the form through pig-tern's Env.SubmitForm path.
	// Pass submitted=true to submit or submitted=false to cancel; values and
	// notes are forwarded to fe.FormSubmit (nil values/notes are allowed).
	// Safe to call from any goroutine.
	Submit func(submitted bool, values map[string]any, notes map[string]string)
	// Refresh re-renders this form card in place in RegionMain (for example
	// after advancing a multi-stage prompt such as reject-with-feedback).
	// Safe to call from any goroutine.
	Refresh func()
}

// FormCardRenderer maps an inline fe.FormCard to a custom TSP node tree.
// Return ok == false to fall back to pig-tern's built-in form card.
//
// Elements inside the returned node may use standard "form.submit" /
// "form.cancel" actions (handled automatically by the library's existing form
// event path) or custom actions routed to FormCard.OnAction / node handlers
// that call ctx.Submit and/or ctx.Refresh.
type FormCardRenderer struct {
	// Build builds the custom WireNode hosted at ctx.ID. Return ok == false to
	// use pig-tern's built-in form card.
	Build func(ctx FormCardContext) (tern.WireNode, bool)
	// OnAction, when non-nil, receives Tern action events targeting ctx.ID or
	// any descendant id ("<ctx.ID>.*") when Build handled that card, unless
	// handled as a standard "form.submit" / "form.cancel" action.
	OnAction func(ctx FormCardContext, ev *tern.Action)
	// OnChange, when non-nil, receives Tern change events targeting ctx.ID or
	// any descendant id ("<ctx.ID>.*") when Build handled that card.
	OnChange func(ctx FormCardContext, ev *tern.Change)
	// OnEdit, when non-nil, receives Tern edit events targeting ctx.ID or any
	// descendant id ("<ctx.ID>.*") when Build handled that card.
	OnEdit func(ctx FormCardContext, ev *tern.Edit)
}

// ToastMapper maps a PiG fe.Toast to a custom TSP node (for example rendering a
// compaction notice as a tern.KindRule divider). Return ok == false to fall
// back to pig-tern's built-in notice: the toast's lines in the transcript,
// marked as Tern's notice part.
type ToastMapper func(id string, toast fe.Toast) (tern.WireNode, bool)

// AssistantTurnContext carries the inputs available when building an optional
// per-turn footer for an fe.AssistantTurn via Options.AssistantTurnFooter.
type AssistantTurnContext struct {
	// ID is the TSP node id assigned to the assistant turn in main (e.g. "n.turn1").
	ID string
	// Turn is PiG's fe.AssistantTurn snapshot.
	Turn fe.AssistantTurn
	// Footer is the latest PiG footer snapshot, when HasFooter is true (carrying
	// Model, SessionID, UsageTotals, etc.).
	Footer    fe.Footer
	HasFooter bool
}

// AssistantTurnFooter builds an optional custom TSP node appended as a child
// of an fe.AssistantTurn (for example an agent-coloured footer showing model
// and duration). Return ok == false to append no custom footer.
type AssistantTurnFooter func(ctx AssistantTurnContext) (tern.WireNode, bool)

// FooterFilter transforms a PiG fe.Footer before pig-tern draws its bottom
// status strip (for example stripping machine-readable entries from
// Footer.ExtensionStatuses). Hook contexts (SideRegionContext,
// DockHeaderContext, TurnReceiptContext, AssistantTurnContext) always receive
// the raw, unfiltered fe.Footer so they can still read machine-state entries.
type FooterFilter func(fe.Footer) fe.Footer

// KeyEvent describes a terminal key press delivered to HandleInput as raw
// pass-through key bytes (keys Tern's native editor did not consume as text
// editing, such as shift+tab, ctrl+p, or f2).
//
// Key is decoded by tern.KeyDecoder from Raw (legacy xterm, kitty CSI u, and
// bracketed paste); callers may match chords via ev.Key.Is("shift+tab"),
// ev.Key.Is("ctrl+p"), ev.Key.Is("f2"), or inspect ev.Raw directly.
type KeyEvent struct {
	// Key is the decoded key press (Name, Text, Ctrl, Alt, Shift, Meta).
	Key tern.Key
	// Raw is the raw byte sequence as received by HandleInput.
	Raw string
	// Working reports whether a working indicator is currently active.
	Working bool
	// HasEditor reports whether the native input editor is currently mounted.
	HasEditor bool
	// Send submits a prompt or slash command through PiG's Env.Send path
	// (no-op if Env.Send is nil or the session is closed).
	Send func(text string)
	// Interrupt aborts the active operation through PiG's Env.Interrupt path
	// (no-op if Env.Interrupt is nil or the session is closed).
	Interrupt func()
}

// KeyHandler handles a non-TSP key press delivered to HandleInput before
// pig-tern's own bindings and before PiG's terminal key handler. Return true
// to consume the key (HandleInput returns true); return false to let pig-tern
// and PiG process it normally.
type KeyHandler func(ev KeyEvent) bool

// OverlayContext carries the inputs available when mapping a non-View
// RegionOverlay fe.Overlay via Options.OverlayMapper.
//
// While a capturing overlay (!Overlay.NonCapturing) is shown, pig-tern releases
// Tern editor focus (OpFocus("")) so Tern passes terminal keys (Esc, Enter,
// arrows, letters) directly to PiG's key loop, which drives the real overlay.
type OverlayContext struct {
	// ID is PiG's overlay id (e.g. "overlay.1"); its layer TSP id is "layer." + ID.
	ID string
	// Overlay is PiG's fe.Overlay snapshot.
	Overlay fe.Overlay
	// Cols and Rows are the pane's current cell dimensions (Rows is 0 when unknown).
	Cols, Rows int
	// Refresh rebuilds this overlay in Tern's layer and flushes a render.
	// Safe to call from any goroutine.
	Refresh func()
	// Dismiss sends Env.Act(fe.Action{Node: ID, Kind: fe.Dismiss}) to press the
	// cancel key (Escape) on this live capturing overlay. Requires PiG core >=
	// commit 50547432fc (ignored on older hosts or when Overlay.NonCapturing).
	// Selection inside a non-View overlay remains keyboard-only (no Highlight
	// or item Choose).
	Dismiss func()
	// Confirm sends Env.Act(fe.Action{Node: ID, Kind: fe.Choose}) with an empty
	// Item to press the confirm key (Enter) on this live capturing overlay.
	// Requires PiG core >= commit 50547432fc (ignored on older hosts or when
	// Overlay.NonCapturing).
	Confirm func()
	// Click sends a terminal left click at (row, col) of this overlay through
	// Env.Click. In PiG's host (tui/tui_surface_mouse.go), this reaches the
	// extension's overlay component only when PiG runs in fullscreen mode
	// (TuiMode == "fullscreen") and (row, col) is within the overlay's bounds
	// (or on a fullscreen overlay with a Click area); otherwise PiG ignores it.
	Click func(row, col int)
	// Wheel sends a mouse wheel scroll (positive down, negative up) at (row, col)
	// of this overlay through Env.Wheel. In PiG's host (tui/tui_surface_mouse.go),
	// this reaches the extension's overlay component only when PiG runs in
	// fullscreen mode (TuiMode == "fullscreen"), delta != 0, and (row, col) is
	// within the overlay's bounds; otherwise PiG ignores it.
	Wheel func(delta, row, col int)
}

// OverlayMapper maps a non-View fe.Overlay in RegionOverlay to a custom Tern
// element (for example a native card, pager, or picker). Return ok == false to
// keep pig-tern's built-in ANSI overlay card.
type OverlayMapper func(ctx OverlayContext) (tern.Element, bool)

// DockLinesContext carries the inputs available when mapping a non-View
// RegionDock fe.Lines widget via Options.DockLinesMapper.
type DockLinesContext struct {
	// ID is PiG's dock widget id (e.g. "dock", "dock.below", or an extension widget id).
	ID string
	// Lines is PiG's fe.Lines snapshot.
	Lines fe.Lines
	// Cols and Rows are the pane's current cell dimensions (Rows is 0 when unknown).
	Cols, Rows int
}

// DockLinesMapper maps a non-View fe.Lines widget in RegionDock to custom Tern
// elements, or hides it. Return ok == false to keep pig-tern's built-in ANSI
// lines rendering. Return ok == true with an empty slice to omit/hide the widget.
type DockLinesMapper func(ctx DockLinesContext) ([]tern.Element, bool)

// resolvedBrandName returns the effective product name.
func (s *session) resolvedBrandName() string {
	if s.brand != nil {
		if name := strings.TrimSpace(s.brand.Name); name != "" {
			return name
		}
	}
	if name := strings.TrimSpace(s.pigletName); name != "" {
		return name
	}
	if name := strings.TrimSpace(s.env.AppName); name != "" {
		return name
	}
	return "pig"
}

// resolvedBrandVersion returns the effective product version string.
func (s *session) resolvedBrandVersion() string {
	if s.brand != nil {
		if v := strings.TrimSpace(s.brand.Version); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(s.pigletVersion); v != "" {
		return v
	}
	return strings.TrimSpace(s.env.Version)
}

// mapToolPresentation converts a ToolPresentation returned by Options.ToolMapper
// into a WireNode.
func (s *session) mapToolPresentation(id string, tool fe.ToolCard, p ToolPresentation) tern.WireNode {
	kind := p.Kind
	if kind == "" {
		kind = tern.KindTool
	}
	props := map[string]any{}
	if kind == tern.KindTool {
		title := p.Title
		if title == nil || title == "" {
			title = capitalizeFirst(tool.Name)
		}
		target := p.Target
		targetKind := p.TargetKind
		if target == nil && targetKind == "" {
			target, targetKind = toolTarget(tool)
		}
		props["name"] = tool.Name
		props["title"] = title
		if target != nil {
			props["target"] = target
		}
		if targetKind != "" {
			props["targetKind"] = targetKind
		}
		props["status"] = string(tool.Status)
		props["collapsible"] = true
		props["collapsed"] = !tool.Expanded
		if len(p.Badges) > 0 {
			props["badges"] = p.Badges
		} else if !p.OmitDefaultStatusBadge {
			if badge := toolStatusBadge(tool.Status); badge != nil {
				props["badges"] = []any{badge}
			}
		}
		if targetKind == "path" {
			if ts, ok := target.(string); ok && ts != "" {
				if href := s.pathHref(ts); href != "" {
					props["href"] = href
				}
			}
		}
		if tool.Elapsed > 0 {
			props["took"] = tool.Elapsed.Milliseconds()
		}
	} else {
		if p.Title != nil && p.Title != "" {
			props["title"] = p.Title
		}
		if p.Target != nil && p.Target != "" {
			props["target"] = p.Target
		}
		if p.TargetKind != "" {
			props["targetKind"] = p.TargetKind
		}
		if len(p.Badges) > 0 {
			props["badges"] = p.Badges
		}
	}
	if p.Role != "" {
		props["role"] = p.Role
	}
	if len(p.Meta) > 0 {
		props["meta"] = p.Meta
	}
	if p.Tone != "" {
		props["tone"] = p.Tone
	}
	for k, v := range p.Props {
		if v == nil {
			delete(props, k)
		} else {
			props[k] = v
		}
	}
	return tern.WireNode{ID: id, K: kind, P: props, C: p.Body}
}

// matchViewMapper finds the longest registered prefix matching id in s.viewMappers.
func (s *session) matchViewMapper(id string) ViewMapper {
	if id == "" || len(s.viewMappers) == 0 {
		return nil
	}
	var bestLen int
	var best ViewMapper
	for prefix, fn := range s.viewMappers {
		if fn == nil || prefix == "" {
			continue
		}
		if strings.HasPrefix(id, prefix) && len(prefix) > bestLen {
			bestLen = len(prefix)
			best = fn
		}
	}
	return best
}

// sideRegionNode builds the docked side region overlay when Options.SideRegion
// is configured and returns at least one element.
func (s *session) sideRegionNode() (tern.Node, bool) {
	if s.sideRegion == nil || s.sideRegion.Nodes == nil {
		return tern.Node{}, false
	}
	children := s.sideRegion.Nodes(SideRegionContext{
		Cols:             s.cols,
		Rows:             s.rows,
		Footer:           s.footer,
		HasFooter:        s.hasFooter,
		SessionID:        s.footer.SessionID,
		SessionFile:      s.sessionFile,
		Working:          s.progress,
		WorkingSince:     s.workingSince,
		TurnCount:        s.turnCount,
		LastTurnDuration: s.lastTurnDuration,
	})
	if len(children) == 0 {
		return tern.Node{}, false
	}
	side := s.sideRegion.Side
	if side == "" {
		side = ui.SideRight
	}
	role := s.sideRegion.Role
	if role == "" {
		role = "pig.side"
	}
	overlay := ui.Overlay{
		Common:   ui.Common{Key: "side", Role: role},
		Side:     side,
		Variant:  s.sideRegion.Variant,
		Size:     s.sideRegion.Size,
		SizeFrac: s.sideRegion.SizeFrac,
		Head:     s.sideRegion.Head,
		Children: children,
	}
	return buildNode(overlay), true
}

// customViewMap adapts s.viewMappers into a viewer map callback.
func (b *viewer) mapCustomView(n *fe.ViewNode, id string, r region, path []int) (tern.Node, bool) {
	if b.s == nil || n == nil {
		return tern.Node{}, false
	}
	mapper := b.s.matchViewMapper(n.ID)
	if mapper == nil {
		return tern.Node{}, false
	}
	ctx := ViewNodeContext{
		ID:    id,
		Node:  n,
		Lines: b.cut(r),
		Path:  slices.Clone(path),
		Default: func() tern.Node {
			return b.kind(n, id, r, path)
		},
		RenderChild: func(i int) tern.Node {
			if i < 0 || i >= len(n.Children) {
				return tern.Node{}
			}
			child := &n.Children[i]
			cr := childRegion(n, r, i)
			return b.node(child, id+"."+strconv.Itoa(i), cr, childPath(path, i))
		},
	}
	return mapper(ctx)
}

// childRegion computes the region of child i inside parent n at region r.
func childRegion(n *fe.ViewNode, r region, idx int) region {
	switch n.Kind {
	case fe.ViewKindHStack:
		col := r.col
		for i := 0; i < idx && i < len(n.Children); i++ {
			col += n.Children[i].Width + n.Gap
		}
		return region{r.row, col, r.rows, n.Children[idx].Width}
	case fe.ViewKindBox:
		inner := region{r.row + n.PaddingY, r.col + n.PaddingX, max(r.rows-2*n.PaddingY, 0), max(r.width-2*n.PaddingX, 0)}
		row := inner.row
		for i := 0; i < idx && i < len(n.Children); i++ {
			row += n.Children[i].Rows
		}
		return region{row, inner.col, n.Children[idx].Rows, inner.width}
	default:
		gap := 0
		if n.Kind == fe.ViewKindVStack {
			gap = n.Gap
		}
		row := r.row
		for i := 0; i < idx && i < len(n.Children); i++ {
			row += n.Children[i].Rows + gap
		}
		return region{row, r.col, n.Children[idx].Rows, r.width}
	}
}

// refreshSideRegion marks the view dirty and flushes a render if the session is
// live. Safe to call from any goroutine.
func (s *session) refreshSideRegion() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.fellBack || s.sideRegion == nil {
		return
	}
	s.dirty = true
	_ = s.flushLocked()
}

// syncToolGroups reconciles consecutive fe.ToolCard runs in s.order when
// Options.ToolGrouper is configured (non-omp mode). Mirrors syncOmpReadGroups:
// the leader entry hosts the grouped summary WireNode and trailing entries
// collapse to hidden spacers, keeping every PiG entry's TSP ID stable.
func (s *session) syncToolGroups() {
	if s.ompRoles || s.toolGrouper == nil || s.toolGrouper.Build == nil || len(s.order) == 0 {
		return
	}
	minRun := s.toolGrouper.MinRun
	if minRun <= 1 {
		minRun = 2
	}
	match := s.toolGrouper.Match
	if match == nil {
		match = func(fe.ToolCard) (string, bool) { return "tool", true }
	}

	type toolRun struct {
		leaderIdx int
		key       string
		indices   []int
		entries   []*mainEntry
		items     []ToolGroupEntry
	}
	var runs []toolRun
	for i := 0; i < len(s.order); {
		pigID := strings.TrimPrefix(s.order[i], "n.")
		e := s.sent[pigID]
		if e == nil || e.gone {
			i++
			continue
		}
		tool, isTool := e.node.(fe.ToolCard)
		if !isTool {
			i++
			continue
		}
		key, ok := match(tool)
		if !ok || key == "" {
			i++
			continue
		}
		run := toolRun{
			leaderIdx: i,
			key:       key,
			indices:   []int{i},
			entries:   []*mainEntry{e},
			items:     []ToolGroupEntry{{ID: e.id, Tool: tool}},
		}
		j := i + 1
		for j < len(s.order) {
			npig := strings.TrimPrefix(s.order[j], "n.")
			ne := s.sent[npig]
			if ne == nil || ne.gone {
				break
			}
			ntool, nisTool := ne.node.(fe.ToolCard)
			if !nisTool {
				break
			}
			nkey, nok := match(ntool)
			if !nok || nkey != key {
				break
			}
			run.indices = append(run.indices, j)
			run.entries = append(run.entries, ne)
			run.items = append(run.items, ToolGroupEntry{ID: ne.id, Tool: ntool})
			j++
		}
		if len(run.entries) >= minRun {
			runs = append(runs, run)
		}
		i = j
	}

	// Build each candidate run first so Build returning ok=false leaves it ungrouped.
	type builtRun struct {
		run  toolRun
		wire tern.WireNode
	}
	var active []builtRun
	desiredHost := make(map[string]string, len(runs)*2)
	for _, run := range runs {
		leader := run.entries[0]
		wire, ok := s.toolGrouper.Build(leader.id, run.key, run.items)
		if !ok {
			continue
		}
		if wire.ID == "" {
			wire.ID = leader.id
		}
		active = append(active, builtRun{run: run, wire: wire})
		for _, member := range run.entries {
			desiredHost[member.id] = leader.id
		}
	}

	// 1. Restore any entry that was previously grouped but is no longer in an active group.
	for idx, tspID := range s.order {
		e := s.sent[strings.TrimPrefix(tspID, "n.")]
		if e == nil || e.gone || e.readGroupHostID == "" {
			continue
		}
		if desiredHost[e.id] == "" {
			e.readGroupHostID = ""
			e.readGroupMembers = nil
			e.readGroupLastWire = nil
			e.settled = false
			before := s.liveFrom(idx + 1)
			s.queue(tern.OpDel(e.id), tern.OpAdd("main", before, s.mainNodeFor(e, e.node)))
			s.settle(e, idx)
		}
	}

	// 2. Apply each active group run.
	for _, br := range active {
		run := br.run
		leader := run.entries[0]
		wire := br.wire
		memberIDs := make([]string, len(run.entries))
		for k, m := range run.entries {
			memberIDs[k] = m.id
		}
		if leader.readGroupHostID == leader.id && leader.readGroupLastWire != nil {
			if ops, ok := patchNode(*leader.readGroupLastWire, wire); ok {
				if len(ops) > 0 {
					s.queue(ops...)
					leader.settled = false
				}
			} else {
				before := s.liveFrom(run.leaderIdx + 1)
				s.queue(tern.OpDel(leader.id), tern.OpAdd("main", before, wire))
				leader.settled = false
			}
		} else {
			before := s.liveFrom(run.leaderIdx + 1)
			s.queue(tern.OpDel(leader.id), tern.OpAdd("main", before, wire))
			leader.settled = false
		}
		wireCopy := wire
		leader.readGroupHostID = leader.id
		leader.readGroupMembers = memberIDs
		leader.readGroupLastWire = &wireCopy
		allFinal := true
		for _, m := range run.entries {
			if !final(m.node, false) {
				allFinal = false
				break
			}
		}
		if allFinal && !leader.settled {
			leader.settled = true
			s.queue(tern.OpSettle(leader.id))
		}

		for k := 1; k < len(run.entries); k++ {
			follower := run.entries[k]
			fIdx := run.indices[k]
			if follower.readGroupHostID == leader.id {
				continue
			}
			follower.readGroupHostID = leader.id
			follower.readGroupMembers = nil
			follower.readGroupLastWire = nil
			follower.settled = false
			before := s.liveFrom(fIdx + 1)
			hidden := tern.WireNode{ID: follower.id, K: tern.KindSpacer, P: map[string]any{"hidden": true}}
			s.queue(tern.OpDel(follower.id), tern.OpAdd("main", before, hidden), tern.OpSettle(follower.id))
			follower.settled = true
		}
	}
}

// turnReceiptNode builds the dock turn-receipt element when Options.TurnReceipt
// is configured, a turn has ended, and the session is currently idle.
func (s *session) turnReceiptNode() (tern.Node, bool) {
	if s.turnReceipt == nil || s.progress || s.turnCount == 0 {
		return tern.Node{}, false
	}
	el, ok := s.turnReceipt(TurnReceiptContext{
		ID:        "dock.receipt",
		Footer:    s.footer,
		HasFooter: s.hasFooter,
		StartedAt: s.lastTurnStartedAt,
		EndedAt:   s.lastTurnEndedAt,
		Duration:  s.lastTurnDuration,
		TurnCount: s.turnCount,
	})
	if !ok || el == nil {
		return tern.Node{}, false
	}
	n := buildNode(el)
	if n.Props == nil {
		n.Props = map[string]any{}
	}
	if _, hasKey := n.Props["key"]; !hasKey {
		n.Props["key"] = "receipt"
	}
	return n, true
}

// dockHeaderNode builds the optional composer-header slot shown directly above
// the native editor in RegionDock when Options.DockHeader is configured and
// returns at least one element.
func (s *session) dockHeaderNode() (tern.Node, bool) {
	if s.dockHeader == nil || s.dockHeader.Nodes == nil {
		return tern.Node{}, false
	}
	children := s.dockHeader.Nodes(DockHeaderContext{
		Cols:           s.cols,
		Rows:           s.rows,
		Working:        s.progress,
		WorkingSince:   s.workingSince,
		Footer:         s.footer,
		HasFooter:      s.hasFooter,
		QueuedMessages: cloneQueuedMessages(s.queuedMessages),
		Refresh:        s.refreshDockHeader,
	})
	if len(children) == 0 {
		return tern.Node{}, false
	}
	role := s.dockHeader.Role
	if role == "" {
		role = "pig.dock.header"
	}
	node := buildNode(ui.Col{
		Common:   ui.Common{Key: "header", Role: role},
		Children: children,
	})
	return node, true
}

// refreshDockHeader marks the view dirty and flushes a render if the session is
// live. Safe to call from any goroutine.
func (s *session) refreshDockHeader() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.fellBack || s.dockHeader == nil {
		return
	}
	s.dirty = true
	_ = s.flushLocked()
}

// handleDockHeaderAction routes unhandled action events targeting the dock
// header slot ("dock.header" or "dock.header.*") to DockHeader.OnAction.
func (s *session) handleDockHeaderAction(ev *tern.Action) bool {
	if ev == nil || ev.SF != surfaceID {
		return false
	}
	if ev.ID != "dock.header" && !strings.HasPrefix(ev.ID, "dock.header.") {
		return false
	}
	s.mu.Lock()
	var fn func(*tern.Action)
	if s.dockHeader != nil {
		fn = s.dockHeader.OnAction
	}
	closed := s.closed || s.fellBack
	s.mu.Unlock()
	if closed || fn == nil {
		return false
	}
	fn(ev)
	return true
}

// filterFooter applies Options.FooterFilter when configured, returning the
// footer to draw in the bottom status strip. Hook contexts still receive the
// raw s.footer.
func (s *session) filterFooter(f fe.Footer) fe.Footer {
	if s.footerFilter != nil {
		return s.footerFilter(f)
	}
	return f
}

// handleCustomKey decodes raw key bytes from HandleInput and offers each key
// to Options.OnKey before pig-tern's own bindings and PiG's key loop.
// Called with s.mu held; unlocks s.mu before invoking the user callback.
// Returns (consumed, unlocked).
func (s *session) handleCustomKey(raw []byte) (consumed bool) {
	if s.onKey == nil || len(raw) == 0 || s.closed || s.fellBack {
		return false
	}
	var dec tern.KeyDecoder
	keys := append(dec.Feed(raw), dec.Flush()...)
	if len(keys) == 0 {
		return false
	}
	fn := s.onKey
	working := s.progress
	hasEditor := s.hasEditor
	rawStr := string(raw)
	s.mu.Unlock()
	for _, k := range keys {
		if fn(KeyEvent{
			Key:       k,
			Raw:       rawStr,
			Working:   working,
			HasEditor: hasEditor,
			Send:      s.sendText,
			Interrupt: s.interrupt,
		}) {
			consumed = true
		}
	}
	s.mu.Lock()
	return consumed
}

// sendText forwards text to Env.Send if the session is active.
func (s *session) sendText(text string) {
	s.mu.Lock()
	ok := !s.closed && !s.fellBack
	fn := s.env.Send
	s.mu.Unlock()
	if ok && fn != nil {
		fn(text)
	}
}

// overlayContextLocked builds an OverlayContext for overlay id while s.mu is held.
func (s *session) overlayContextLocked(id string, ov fe.Overlay) OverlayContext {
	return OverlayContext{
		ID:      id,
		Overlay: ov,
		Cols:    s.cols,
		Rows:    s.rows,
		Refresh: func() { s.refreshOverlay(id) },
		Dismiss: func() { s.overlayAct(id, fe.Dismiss) },
		Confirm: func() { s.overlayAct(id, fe.Choose) },
		Click:   func(row, col int) { s.overlayClick(id, row, col) },
		Wheel:   func(delta, row, col int) { s.overlayWheel(id, delta, row, col) },
	}
}

// refreshOverlay rebuilds overlay id in Tern's layer and flushes a render.
// Safe to call from any goroutine.
func (s *session) refreshOverlay(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.fellBack {
		return
	}
	for _, e := range s.overlays {
		if e.id == id {
			s.rebuild(e, e.node, true)
			_ = s.flushLocked()
			return
		}
	}
}
func (s *session) overlayClick(id string, row, col int) {
	s.mu.Lock()
	ok := !s.closed && !s.fellBack
	fn := s.env.Click
	s.mu.Unlock()
	if ok && fn != nil {
		fn(fe.Click{Node: id, Row: row, Column: col})
	}
}

func (s *session) overlayWheel(id string, delta, row, col int) {
	s.mu.Lock()
	ok := !s.closed && !s.fellBack
	fn := s.env.Wheel
	s.mu.Unlock()
	if ok && fn != nil {
		fn(fe.Wheel{Node: id, Row: row, Column: col, Delta: delta})
	}
}

func (s *session) overlayAct(id string, kind fe.ActionKind) {
	s.mu.Lock()
	ok := !s.closed && !s.fellBack
	fn := s.env.Act
	s.mu.Unlock()
	if ok && fn != nil {
		fn(fe.Action{Node: id, Kind: kind})
	}
}

func cloneQueuedMessages(q fe.QueuedMessages) fe.QueuedMessages {
	return fe.QueuedMessages{
		Steering:  slices.Clone(q.Steering),
		FollowUps: slices.Clone(q.FollowUps),
	}
}

func sameQueuedMessages(a, b fe.QueuedMessages) bool {
	return slices.Equal(a.Steering, b.Steering) && slices.Equal(a.FollowUps, b.FollowUps)
}

// queuedMessagesNode builds pig-tern's native pending-messages strip in the
// dock when Frame.QueuedMessages is non-empty, matching PiG's stock TUI
// wording and order (Steering rows first, then Follow-up rows, then the
// Alt+Up dequeue hint).
func (s *session) queuedMessagesNode() (tern.Node, bool) {
	if len(s.queuedMessages.Steering) == 0 && len(s.queuedMessages.FollowUps) == 0 {
		return tern.Node{}, false
	}
	rows := make([]tern.Element, 0, len(s.queuedMessages.Steering)+len(s.queuedMessages.FollowUps)+1)
	for i, text := range s.queuedMessages.Steering {
		rows = append(rows, ui.Text{
			Common: ui.Common{Key: "s." + strconv.Itoa(i), Role: "pig.queued.steering"},
			Spans:  []ui.Span{{T: "Steering: " + text, S: "dim"}},
		})
	}
	for i, text := range s.queuedMessages.FollowUps {
		rows = append(rows, ui.Text{
			Common: ui.Common{Key: "f." + strconv.Itoa(i), Role: "pig.queued.followup"},
			Spans:  []ui.Span{{T: "Follow-up: " + text, S: "dim"}},
		})
	}
	rows = append(rows, ui.Text{
		Common: ui.Common{Key: "hint", Role: "pig.queued.hint"},
		Spans:  []ui.Span{{T: "↳ Alt+Up to edit all queued messages", S: "dim"}},
	})
	return buildNode(ui.Col{
		Common:   ui.Common{Key: "queued", Role: "pig.queued"},
		Children: rows,
	}), true
}
