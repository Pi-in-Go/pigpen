package frontend

import (
	"reflect"
	"strconv"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// An assistant message draws as one reply: a col with chatPart "reply"
// whose children are the message's parts in order, each thinking run a
// section with chatPart "thought" and each text block an md, then the line
// PiG ends a failed message with. That is the shape Tern's chat parts read
// (docs/src/protocol/documents.md, "Chat capabilities"): cx.agents takes
// the reply's text without its finished thoughts as the assistant's
// message, consecutive thoughts chain into one disclosure, and a reply
// that holds only thoughts, or nothing (a message that only called tools),
// folds with the work around it.
//
// The message's tool calls stay PiG's own nodes of main, right after the
// reply: Tern's work fold groups consecutive children of main, a tool
// nested in another node never folds, and cx.agents attaches a tool that
// follows a reply to that reply's message.
//
// PiG sends a message this way, as one AssistantTurn, to a session that
// asks for it. One that does not ask, or a PiG older than the turn node,
// gets the flat MarkdownText and Thinking nodes, which markdownNode and
// thinkingNode still draw.
//
// After the parts a reply may hold a tail: the error line, the turn's usage
// for a frontend that set Options.StructuredTranscript.AssistantTurns, and
// the node of Options.AssistantTurnFooter.

var _ fe.StructuredTranscriptSession = (*session)(nil)

// StructuredTranscript asks PiG for one AssistantTurn per assistant
// message, and for its notices as Toast nodes rather than as the lines of
// their text, so a notice can say what it is to Tern (noticeNode), beside
// what Options.StructuredTranscript asks for. The omp look draws the flat
// nodes in omp's shapes, so it asks only for what the options name.
//
// It does not ask for inline form cards unless the options do. A FormCard
// hands the whole form to the frontend, which must then own every answer,
// the step and the text of each free-text field until it submits them;
// without the option PiG asks a form's fields one dialog at a time, and
// each of those is an ask (ask.go).
func (s *session) StructuredTranscript() fe.StructuredTranscriptOptions {
	opts := s.structuredTranscript
	if !s.ompRoles {
		opts.AssistantTurns, opts.Toasts = true, true
	}
	return opts
}

// stoppedShort reports a message that ended on PiG's terminal error line:
// the user aborted it, its request failed, or it ran out of output tokens.
// Tern's "interrupted" says so on the reply: it then answers nothing, and
// the work fold leaves the work before it open.
func stoppedShort(turn fe.AssistantTurn) bool { return len(turn.TerminalError) > 0 }

// turnNode draws an assistant message as a reply. Its parts keep PiG's
// ids, which the flat nodes have too, and the error line the id "<id>.e".
// The omp look's role says the part itself (Tern reads the dialect), so it
// takes no chatPart.
func (s *session) turnNode(e *mainEntry, turn fe.AssistantTurn) tern.WireNode {
	id := e.id
	props := map[string]any{"role": "pig.assistant", "chatPart": "reply"}
	if s.ompRoles {
		props = map[string]any{"role": "omp.assistant"}
	}
	if stoppedShort(turn) {
		props["interrupted"] = true
	}
	e.turnTail = s.turnTail(id, turn)
	children := make([]tern.WireNode, 0, len(turn.Parts)+len(e.turnTail))
	for i, part := range turn.Parts {
		children = append(children, partNode(partID(id, i, part), part, s.ompRoles))
	}
	children = append(children, e.turnTail...)
	return tern.WireNode{ID: id, K: tern.KindCol, P: props, C: children}
}

// partID is the TSP id of a reply's part: PiG's id for it, or its place in
// the reply for a part without one.
func partID(turnID string, at int, part fe.AssistantPart) string {
	if part.ID == "" {
		return turnID + "." + strconv.Itoa(at)
	}
	return nodeID(part.ID)
}

// turnTail is what a reply holds after its parts: the line PiG ends a
// failed message with, the usage of a finished turn when the frontend asked
// for turns itself (Options.StructuredTranscript), and the footer of
// Options.AssistantTurnFooter. It is nil for a reply without any, the usual
// one while it streams.
func (s *session) turnTail(id string, turn fe.AssistantTurn) []tern.WireNode {
	usage := s.structuredTranscript.AssistantTurns && turn.TurnUsage != nil && !turn.Streaming
	if !stoppedShort(turn) && !usage && s.assistantTurnFooter == nil {
		return nil
	}
	var tail []tern.WireNode
	if stoppedShort(turn) {
		tail = append(tail, turnErrorNode(id, turn))
	}
	if usage {
		if node, ok := turnUsageNode(id, *turn.TurnUsage); ok {
			tail = append(tail, node)
		}
	}
	if s.assistantTurnFooter != nil {
		if footer, ok := s.assistantTurnFooter(AssistantTurnContext{ID: id, Turn: turn, Footer: s.footer, HasFooter: s.hasFooter}); ok && footer.K != "" {
			if footer.ID == "" {
				footer.ID = id + ".footer"
			}
			tail = append(tail, footer)
		}
	}
	return tail
}

// turnUsageNode draws a finished turn's tokens, cost and time as a muted
// line with the id "<id>.usage", or reports false for a turn that used
// nothing.
func turnUsageNode(id string, u fe.TurnUsage) (tern.WireNode, bool) {
	if u.Input+u.CacheWrite+u.Output <= 0 && u.Cost <= 0 && u.Duration <= 0 {
		return tern.WireNode{}, false
	}
	text, title := ompFormatTurnUsage(TurnUsageRecord{
		Input:      u.Input,
		Output:     u.Output,
		CacheRead:  u.CacheRead,
		CacheWrite: u.CacheWrite,
		Cost:       u.Cost,
		ElapsedMs:  u.Duration.Milliseconds(),
	})
	return tern.WireNode{ID: id + ".usage", K: tern.KindText, P: map[string]any{
		"role":  "pig.turn.usage",
		"title": title,
		"spans": []any{map[string]any{"t": text, "s": "muted"}},
	}}, true
}

// partNode draws one part of a reply under id: a thinking run as a thought,
// or a text block as an md that shows Tern's caret while it streams.
func partNode(id string, part fe.AssistantPart, ompRoles bool) tern.WireNode {
	if part.Thinking != nil {
		return thoughtNode(id, *part.Thinking, ompRoles)
	}
	md := partMarkdown(part)
	return tern.WireNode{ID: id, K: tern.KindMd, P: map[string]any{"text": md.Text, "stream": md.Streaming}}
}

// partMarkdown is the text block of a part that is no thinking run.
func partMarkdown(part fe.AssistantPart) fe.MarkdownText {
	if part.Markdown == nil {
		return fe.MarkdownText{}
	}
	return *part.Markdown
}

// thoughtNode draws a thinking run as a thought: a collapsible section
// around its Markdown, live while it streams, so Tern chains it with the
// finished thoughts beside it only once it ends. PiG's thinking toggle sets
// the fold; with Tern's "Fold thinking" off, Tern keeps a finished thought
// open whatever the fold says.
func thoughtNode(id string, thinking fe.Thinking, ompRoles bool) tern.WireNode {
	props := map[string]any{
		"head": "Thinking", "role": "pig.thinking", "chatPart": "thought",
		"collapsible": true, "collapsed": thinking.Hidden, "live": thinking.Streaming,
	}
	if ompRoles {
		// omp's role says the part itself.
		props["role"] = "omp.thinking"
		delete(props, "chatPart")
	}
	return tern.WireNode{ID: id, K: tern.KindSection, P: props, C: []tern.WireNode{
		{ID: id + ".md", K: tern.KindMd, P: map[string]any{"text": thinking.Text, "stream": thinking.Streaming}},
	}}
}

// turnErrorNode draws the line PiG ends a failed message with, in the
// colors PiG gives it.
func turnErrorNode(id string, turn fe.AssistantTurn) tern.WireNode {
	return tern.WireNode{ID: id + ".e", K: tern.KindAnsi, P: map[string]any{"text": linesText(turn.TerminalError)}}
}

// turnRef is the boxed TSP id of the md that holds the text of a reply's
// last part, the one that streams: the part itself, or a thought's child.
// The reply's own id stands in for a reply without parts.
func turnRef(id string, turn fe.AssistantTurn) any {
	if len(turn.Parts) == 0 {
		return id
	}
	at := len(turn.Parts) - 1
	last := turn.Parts[at]
	if last.Thinking != nil {
		return partID(id, at, last) + ".md"
	}
	return partID(id, at, last)
}

// patchTurn queues the ops that turn the sent reply prev into next, and
// reports false when next must replace it: a part went or became another
// kind. A message grows at its end, so the parts sent stay, the last one's
// text travels as an append to the id e.ref holds (a token then costs one
// small op and no id), and new parts are added after them, before the
// tail. A tail that changed is sent again whole.
func (s *session) patchTurn(e *mainEntry, prev, next fe.AssistantTurn) bool {
	if len(next.Parts) < len(prev.Parts) {
		return false
	}
	for i, p := range prev.Parts {
		if n := next.Parts[i]; n.ID != p.ID || (n.Thinking != nil) != (p.Thinking != nil) {
			return false
		}
	}
	for i, p := range prev.Parts {
		var ref any
		if i == len(prev.Parts)-1 {
			ref = e.ref
		}
		s.patchPart(ref, e.id, i, p, next.Parts[i])
	}
	if stoppedShort(prev) != stoppedShort(next) {
		s.queue(tern.OpSet(e.id, map[string]any{"interrupted": stoppedShort(next)}))
	}
	tail := s.turnTail(e.id, next)
	tailChanged := (len(tail) > 0 || len(e.turnTail) > 0) && !reflect.DeepEqual(tail, e.turnTail)
	if tailChanged {
		for _, node := range e.turnTail {
			s.queue(tern.OpDel(node.ID))
		}
	}
	if len(next.Parts) > len(prev.Parts) {
		before := ""
		if !tailChanged && len(tail) > 0 {
			before = tail[0].ID
		}
		for i, part := range next.Parts[len(prev.Parts):] {
			s.queue(tern.OpAdd(e.id, before, partNode(partID(e.id, len(prev.Parts)+i, part), part, s.ompRoles)))
		}
		e.ref = turnRef(e.id, next)
	}
	if tailChanged {
		for _, node := range tail {
			s.queue(tern.OpAdd(e.id, "", node))
		}
		e.turnTail = tail
	}
	return true
}

// patchPart queues the ops that turn the sent part prev into next, of the
// same id and kind, the part at of the reply turnID. ref is the boxed id of
// the part's md when the caller holds it, or nil; the part's id is built
// only for a change that needs it.
func (s *session) patchPart(ref any, turnID string, at int, prev, next fe.AssistantPart) {
	if next.Thinking == nil {
		p, n := partMarkdown(prev), partMarkdown(next)
		if p.Text != n.Text {
			if ref == nil {
				ref = partID(turnID, at, next)
			}
			s.patchText(ref, p.Text, n.Text)
		}
		if p.Streaming != n.Streaming {
			s.queue(tern.OpSet(partID(turnID, at, next), map[string]any{"stream": n.Streaming}))
		}
		return
	}
	p, n := *prev.Thinking, *next.Thinking
	id := ""
	if p.Text != n.Text || p.Streaming != n.Streaming || p.Hidden != n.Hidden {
		id = partID(turnID, at, next)
	}
	if p.Text != n.Text {
		if ref == nil {
			ref = id + ".md"
		}
		s.patchText(ref, p.Text, n.Text)
	}
	if p.Streaming != n.Streaming {
		s.queue(tern.OpSet(id+".md", map[string]any{"stream": n.Streaming}))
	}
	if p.Hidden != n.Hidden || p.Streaming != n.Streaming {
		s.queue(tern.OpSet(id, map[string]any{"collapsed": n.Hidden, "live": n.Streaming}))
	}
}
