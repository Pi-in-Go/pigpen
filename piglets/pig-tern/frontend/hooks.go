package frontend

import (
	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
	"slices"
	"strconv"
	"strings"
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
}

// SideRegionContext carries live session state for SideRegion.Nodes.
type SideRegionContext struct {
	// Cols and Rows are the pane's current cell dimensions.
	Cols, Rows int
	// Footer is the latest PiG footer snapshot, when HasFooter is true.
	Footer    fe.Footer
	HasFooter bool
	// Working reports whether a working indicator is currently active.
	Working bool
}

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
		Cols:      s.cols,
		Rows:      s.rows,
		Footer:    s.footer,
		HasFooter: s.hasFooter,
		Working:   s.progress,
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
