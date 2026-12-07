// Package terntest provides an in-process fake Tern host for testing PiG
// frontends built on github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend.
//
// A Host records the terminal bytes written to [fe.Env.Out], parses
// `\x1b_tsp;…\x1b\\` messages (including chunk reassembly), records every
// [fe.Env] callback, and injects Tern replies and events through
// [fe.Session.HandleInput].
package terntest

import (
	"bytes"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern-sdk/go/tern"
)

// DefaultHelloFields is the default JSON tail sent in [Host.ReplyHello] by
// [Host.OpenReady]: ample credits, 137 columns, and an 8x16 cell.
const DefaultHelloFields = `,"credits":64,"cols":137,"cell":{"w":8,"h":16}`

// Terminal is a concurrency-safe buffer for PiG's terminal output as a fake
// Tern host reads it.
type Terminal struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the terminal buffer.
func (t *Terminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.Write(p)
}

// Take returns and clears everything written since the last Take.
func (t *Terminal) Take() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.buf.String()
	t.buf.Reset()
	return out
}

// Peek returns everything currently buffered without clearing it.
func (t *Terminal) Peek() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

// Message is one parsed Tern Surface Protocol (TSP) message.
type Message struct {
	Verb string
	// Body is the decoded JSON object for JSON messages, or {"data": base64}
	// for blob messages (Verb == tern.VerbBlob).
	Body map[string]any
	// Params holds non-chunking message parameters (all keys except "c" and "m").
	Params map[string]string
}

// MarshalJSON writes Body so tests can inspect or compare frames as JSON.
func (m Message) MarshalJSON() ([]byte, error) { return json.Marshal(m.Body) }

// Parse splits terminal output into TSP messages, reassembling chunked
// messages (`c` / `m` parameters).
func Parse(tb testing.TB, out string) []Message {
	tb.Helper()
	var got []Message
	chunks := map[string][]byte{}
	for _, part := range strings.Split(out, "\x1b_tsp;")[1:] {
		before, _, ok := strings.Cut(part, "\x1b\\")
		if !ok {
			tb.Fatalf("terntest.Parse: unterminated TSP message %q", part)
		}
		m, ok := tern.SplitMessage([]byte(before))
		if !ok {
			tb.Fatalf("terntest.Parse: invalid TSP message %q", part)
		}
		body := m.Body
		var chunk, more string
		params := map[string]string{}
		for _, p := range m.Params {
			switch p.Key {
			case "c":
				chunk = p.Value
			case "m":
				more = p.Value
			default:
				params[p.Key] = p.Value
			}
		}
		if chunk != "" {
			chunks[chunk] = append(chunks[chunk], body...)
			if more == "1" {
				continue
			}
			body = chunks[chunk]
			delete(chunks, chunk)
		}
		if m.Verb == tern.VerbBlob {
			got = append(got, Message{Verb: m.Verb, Body: map[string]any{"data": string(body)}, Params: params})
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(body, &decoded); err != nil {
			tb.Fatalf("terntest.Parse: decode TSP body %q: %v", body, err)
		}
		got = append(got, Message{Verb: m.Verb, Body: decoded, Params: params})
	}
	return got
}

// Host drives an [fe.Session] as PiG does, playing Tern's side of the wire.
type Host struct {
	tb  testing.TB
	out *Terminal

	mu             sync.Mutex
	session        fe.Session
	fallbacks      []string
	edits          []fe.Edit
	undos          int
	sends          []string
	actions        []fe.Action
	ignoredActions []fe.Action
	clicks         []fe.Click
	wheels         []fe.Wheel
	interrupts     int
	formSubmits    []fe.FormSubmit

	nodes     map[string]fe.Node
	syncs     int
	lastFrame map[string]int64
}

// NewHost constructs a Host with an empty [Terminal] buffer.
func NewHost(tb testing.TB) *Host {
	tb.Helper()
	return &Host{
		tb:        tb,
		out:       &Terminal{},
		nodes:     map[string]fe.Node{},
		lastFrame: map[string]int64{},
	}
}

// Out returns the underlying [Terminal] wired to [fe.Env.Out].
func (h *Host) Out() *Terminal { return h.out }

// Env returns an [fe.Env] that looks like a Tern pane (TERM_PROGRAM=tern),
// wired to h's Terminal and callback recorders. Any keys in vars are returned
// by Getenv alongside TERM_PROGRAM=tern; vars["TERM_PROGRAM"] overrides it if
// present.
func (h *Host) Env(vars map[string]string) fe.Env {
	return h.buildEnv(true, vars)
}

// NonTernEnv returns an [fe.Env] that does not look like a Tern pane
// (TERM_PROGRAM unset unless supplied in vars), wired to h's Terminal and
// callback recorders.
func (h *Host) NonTernEnv(vars map[string]string) fe.Env {
	return h.buildEnv(false, vars)
}

func (h *Host) buildEnv(inTern bool, vars map[string]string) fe.Env {
	return fe.Env{
		Out: h.out,
		Getenv: func(key string) string {
			if vars != nil {
				if v, ok := vars[key]; ok {
					return v
				}
			}
			if inTern && key == "TERM_PROGRAM" {
				return "tern"
			}
			return ""
		},
		Version: "test",
		Fallback: func(reason string) {
			h.record(func() { h.fallbacks = append(h.fallbacks, reason) })
		},
		Edit:       func(edit fe.Edit) { h.record(func() { h.edits = append(h.edits, edit) }) },
		Undo:       func() { h.record(func() { h.undos++ }) },
		Send:       func(text string) { h.record(func() { h.sends = append(h.sends, text) }) },
		Act:        func(action fe.Action) { h.recordAction(action) },
		Click:      func(click fe.Click) { h.record(func() { h.clicks = append(h.clicks, click) }) },
		Wheel:      func(wheel fe.Wheel) { h.record(func() { h.wheels = append(h.wheels, wheel) }) },
		Interrupt:  func() { h.record(func() { h.interrupts++ }) },
		SubmitForm: func(sub fe.FormSubmit) { h.record(func() { h.formSubmits = append(h.formSubmits, sub) }) },
	}
}

func (h *Host) record(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

// Attach binds an already-opened [fe.Session] to h and registers Close with
// tb.Cleanup.
func (h *Host) Attach(s fe.Session) {
	h.tb.Helper()
	h.mu.Lock()
	h.session = s
	h.mu.Unlock()
	if s != nil {
		h.tb.Cleanup(func() { _ = s.Close() })
	}
}

// Session returns the attached [fe.Session].
func (h *Host) Session() fe.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

// Open opens f with h.Env(vars), waits for the initial TSP hello query, and
// registers session.Close with tb.Cleanup. It fails the test if Open returns
// an error or a nil session.
func (h *Host) Open(f fe.Frontend, vars map[string]string) fe.Session {
	h.tb.Helper()
	s, err := f.Open(h.Env(vars))
	if err != nil {
		h.tb.Fatalf("terntest.Host.Open: %v", err)
	}
	if s == nil {
		h.tb.Fatal("terntest.Host.Open: frontend declined (returned nil session)")
	}
	h.Attach(s)
	h.Eventually("the TSP hello query", func() bool { return strings.Contains(h.out.Peek(), "\x1b_tsp;q;") })
	return s
}

// OpenReady opens f with h.Env(vars), answers hello with [DefaultHelloFields],
// calls InputReady, applies an empty first frame, and drains the initial
// region-setup frame so the next Apply contains only its own ops.
func (h *Host) OpenReady(f fe.Frontend, vars map[string]string) fe.Session {
	h.tb.Helper()
	s := h.Open(f, vars)
	h.ReplyHello(DefaultHelloFields)
	s.InputReady()
	h.Apply()
	if got := h.Frames(); len(got) != 1 {
		h.tb.Fatalf("terntest.Host.OpenReady: expected 1 initial frame, got %d (%#v)", len(got), got)
	}
	return s
}

// Eventually polls cond until it returns true or 3 seconds elapse.
func (h *Host) Eventually(what string, cond func() bool) {
	h.tb.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.tb.Fatalf("terntest: timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// ReplyHello injects Tern's hello reply (with extra JSON fields such as
// [DefaultHelloFields]) and waits for the surface open message (`\x1b_tsp;o;`).
func (h *Host) ReplyHello(fields string) {
	h.tb.Helper()
	s := h.requireSession("ReplyHello")
	if !s.HandleInput("\x1b_tsp;r;{\"r\":\"hello\",\"v\":1" + fields + "}\x1b\\") {
		h.tb.Fatal("terntest.Host.ReplyHello: hello reply not accepted by session")
	}
	h.Eventually("the surface open message", func() bool { return strings.Contains(h.out.Peek(), "\x1b_tsp;o;") })
}

// Reply injects an arbitrary TSP reply payload (without the `\x1b_tsp;r;` / `\x1b\\` framing).
func (h *Host) Reply(body string) bool {
	h.tb.Helper()
	return h.requireSession("Reply").HandleInput("\x1b_tsp;r;" + body + "\x1b\\")
}

// Event injects a TSP event payload (without the `\x1b_tsp;e;` / `\x1b\\` framing).
func (h *Host) Event(body string) bool {
	h.tb.Helper()
	return h.requireSession("Event").HandleInput("\x1b_tsp;e;" + body + "\x1b\\")
}

// Ack injects an ack event for surface sf at sequence seq.
func (h *Host) Ack(sf string, seq int64) {
	h.tb.Helper()
	if !h.Event(`{"ev":"ack","sf":` + strconv.Quote(sf) + `,"s":` + strconv.FormatInt(seq, 10) + `}`) {
		h.tb.Fatalf("terntest.Host.Ack: ack event for %q seq %d not accepted", sf, seq)
	}
}

// AckAll acknowledges the highest frame sequence observed so far on surface sf
// (default "pig" when sf is empty). Frames are tracked whenever [Host.Messages]
// or [Host.Frames] is called, and AckAll also scans any unconsumed output in
// Out without draining it.
func (h *Host) AckAll(sf string) {
	h.tb.Helper()
	if sf == "" {
		sf = "pig"
	}
	h.scanFrames(h.out.Peek())
	h.mu.Lock()
	seq := h.lastFrame[sf]
	h.mu.Unlock()
	h.Ack(sf, seq)
}

// Sync injects a resize barrier event and waits until the session's event
// handler goroutine has processed it in order — ensuring all earlier injected
// events and their node handlers (such as Env.Edit, Env.Click, Env.Interrupt,
// Env.SubmitForm) have run before Sync returns. When a session does not expose
// LastHandledResizeCols(), Sync falls back to waiting on Columns() (or a brief
// yield), in which case callers should use [Host.Eventually] to assert async
// callback side effects.
func (h *Host) Sync() {
	h.tb.Helper()
	s := h.requireSession("Sync")
	h.mu.Lock()
	h.syncs++
	cols := 1000 + h.syncs
	h.mu.Unlock()

	type resizeDrain interface{ LastHandledResizeCols() int }
	drainer, hasDrain := s.(resizeDrain)

	if colSession, ok := s.(interface{ Columns() (int, int) }); ok {
		_, beforeDock := colSession.Columns()
		if !h.Event(`{"ev":"resize","cols":` + strconv.Itoa(cols) + `}`) {
			h.tb.Fatal("terntest.Host.Sync: resize barrier not accepted")
		}
		if hasDrain {
			h.Eventually("the session event handlers to drain (resize sync)", func() bool {
				return drainer.LastHandledResizeCols() == cols
			})
		} else {
			wantDock := max(1, cols-1)
			h.Eventually("the session input loop (resize sync)", func() bool {
				_, dock := colSession.Columns()
				return dock == wantDock
			})
		}
		if beforeDock > 0 {
			restore := beforeDock + 1
			_ = h.Event(`{"ev":"resize","cols":` + strconv.Itoa(restore) + `}`)
			if hasDrain {
				h.Eventually("the session event handlers to drain (resize restore)", func() bool {
					return drainer.LastHandledResizeCols() == restore
				})
			} else {
				h.Eventually("the session input loop (resize restore)", func() bool {
					_, dock := colSession.Columns()
					return dock == beforeDock
				})
			}
		}
		return
	}
	if !h.Event(`{"ev":"resize","cols":` + strconv.Itoa(cols) + `}`) {
		h.tb.Fatal("terntest.Host.Sync: resize barrier not accepted")
	}
	if hasDrain {
		h.Eventually("the session event handlers to drain", func() bool {
			return drainer.LastHandledResizeCols() == cols
		})
		return
	}
	time.Sleep(10 * time.Millisecond)
}
func (h *Host) requireSession(caller string) fe.Session {
	h.tb.Helper()
	s := h.Session()
	if s == nil {
		h.tb.Fatalf("terntest.Host.%s: no session attached", caller)
	}
	return s
}

func (h *Host) scanFrames(out string) {
	if !strings.Contains(out, "\x1b_tsp;") {
		return
	}
	for _, m := range Parse(h.tb, out) {
		h.trackMessage(m)
	}
}

func (h *Host) trackMessage(m Message) {
	if m.Verb != "f" {
		return
	}
	sf, _ := m.Body["sf"].(string)
	s, ok := m.Body["s"].(float64)
	if !ok || sf == "" {
		return
	}
	seq := int64(s)
	h.mu.Lock()
	if seq > h.lastFrame[sf] {
		h.lastFrame[sf] = seq
	}
	h.mu.Unlock()
}

// Messages drains Out and returns all parsed TSP messages written since the
// last call.
func (h *Host) Messages() []Message {
	h.tb.Helper()
	msgs := Parse(h.tb, h.out.Take())
	for _, m := range msgs {
		h.trackMessage(m)
	}
	return msgs
}

// Frames drains Out and returns only the frame (`f`) messages written since
// the last call.
func (h *Host) Frames() []Message {
	h.tb.Helper()
	var frames []Message
	for _, m := range h.Messages() {
		if m.Verb == "f" {
			frames = append(frames, m)
		}
	}
	return frames
}

// ApplyFrame applies a full [fe.Frame] to the attached session and updates
// Host's view of live nodes so [Host.Actions] / [Host.IgnoredActions] mirror
// PiG's NativeKeys target validation.
func (h *Host) ApplyFrame(frame fe.Frame) {
	h.tb.Helper()
	h.mu.Lock()
	for _, op := range frame.Ops {
		if op.Kind == fe.Remove {
			delete(h.nodes, op.ID)
		} else {
			h.nodes[op.ID] = op.Node
		}
	}
	h.mu.Unlock()
	if err := h.requireSession("ApplyFrame").Apply(frame); err != nil {
		h.tb.Fatalf("terntest.Host.ApplyFrame: %v", err)
	}
}

// Apply applies one [fe.Frame] carrying ops to the attached session.
func (h *Host) Apply(ops ...fe.Op) {
	h.tb.Helper()
	h.ApplyFrame(fe.Frame{Ops: ops})
}

// ApplyOps applies one frame carrying ops and returns all wire ops emitted in
// the resulting frame messages.
func (h *Host) ApplyOps(ops ...fe.Op) []any {
	h.tb.Helper()
	h.Apply(ops...)
	var all []any
	for _, f := range h.Frames() {
		if raw, ok := f.Body["ops"].([]any); ok {
			all = append(all, raw...)
		}
	}
	return all
}

// Recorded Env callback getters (snapshots safe for concurrent inspection).

// Fallbacks returns a copy of the reasons passed to Env.Fallback.
func (h *Host) Fallbacks() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.fallbacks...)
}

// Edits returns a copy of the edits passed to Env.Edit.
func (h *Host) Edits() []fe.Edit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.Edit(nil), h.edits...)
}

// Undos returns the number of Env.Undo calls recorded.
func (h *Host) Undos() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.undos
}

// Sends returns a copy of the prompt strings passed to Env.Send.
func (h *Host) Sends() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sends...)
}

// recordAction validates action against live nodes as PiG's TuiSurface.NativeKeys
// does: Env.Act acts on a live fe.Selector, fe.Settings, a node carrying a
// structured View (when ViewNode != ""), or a live capturing non-View fe.Overlay
// (id "overlay.<entryID>") for fe.Dismiss and fe.Choose with empty Item.
// Actions targeting anything else are recorded in IgnoredActions instead of Actions.
func (h *Host) recordAction(action fe.Action) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.nodes) > 0 && !h.isActTargetLocked(action) {
		h.ignoredActions = append(h.ignoredActions, action)
		return
	}
	h.actions = append(h.actions, action)
}

func (h *Host) isActTargetLocked(action fe.Action) bool {
	node, ok := h.nodes[action.Node]
	if !ok {
		return false
	}
	if action.ViewNode != "" {
		switch n := node.(type) {
		case fe.Overlay:
			return n.View != nil
		case fe.Lines:
			return n.View != nil
		}
		return false
	}
	switch n := node.(type) {
	case fe.Selector, fe.Settings:
		return true
	case fe.Overlay:
		if !strings.HasPrefix(action.Node, "overlay.") || n.NonCapturing {
			return false
		}
		return action.Kind == fe.Dismiss || (action.Kind == fe.Choose && action.Item == "")
	default:
		return false
	}
}

// Actions returns a copy of the valid selector/settings/view actions passed to Env.Act.
func (h *Host) Actions() []fe.Action {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.Action(nil), h.actions...)
}

// IgnoredActions returns a copy of Env.Act calls that PiG's host ignores
// (for example actions targeting a non-View fe.Overlay or a removed node).
func (h *Host) IgnoredActions() []fe.Action {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.Action(nil), h.ignoredActions...)
}

// Clicks returns a copy of the clicks passed to Env.Click.
func (h *Host) Clicks() []fe.Click {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.Click(nil), h.clicks...)
}

// Wheels returns a copy of the wheel events passed to Env.Wheel.
func (h *Host) Wheels() []fe.Wheel {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.Wheel(nil), h.wheels...)
}

// Interrupts returns the number of Env.Interrupt calls recorded.
func (h *Host) Interrupts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.interrupts
}

// FormSubmits returns a copy of the inline form submissions passed to Env.SubmitForm.
func (h *Host) FormSubmits() []fe.FormSubmit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fe.FormSubmit(nil), h.formSubmits...)
}

// Wire-op inspection helpers.

// JSONOps normalizes Go op slices to their JSON wire representation (e.g.
// numeric values become float64) so tests can compare with reflect.DeepEqual.
func JSONOps(tb testing.TB, ops ...any) []any {
	tb.Helper()
	data, err := json.Marshal(ops)
	if err != nil {
		tb.Fatalf("terntest.JSONOps: marshal: %v", err)
	}
	var out []any
	if err := json.Unmarshal(data, &out); err != nil {
		tb.Fatalf("terntest.JSONOps: unmarshal: %v", err)
	}
	return out
}

// OpsOn returns the subset of ops whose target node id (op[1]) equals id.
func OpsOn(ops []any, id string) []any {
	var out []any
	for _, op := range ops {
		if o, ok := op.([]any); ok && len(o) > 1 && o[1] == id {
			out = append(out, op)
		}
	}
	return out
}

// NodeByID finds the first wire node with the given id in any "add" op subtree.
func NodeByID(ops []any, id string) map[string]any {
	return findFirstNode(ops, func(n map[string]any) bool {
		return n["id"] == id
	})
}

// NodesByKind returns all wire nodes with kind k ("k" field) in any "add" op subtree.
func NodesByKind(ops []any, kind string) []map[string]any {
	return findAllNodes(ops, func(n map[string]any) bool {
		return n["k"] == kind
	})
}

// NodesByRole returns all wire nodes whose props["role"] equals role in any "add" op subtree.
func NodesByRole(ops []any, role string) []map[string]any {
	return findAllNodes(ops, func(n map[string]any) bool {
		return Props(n)["role"] == role
	})
}

// Props returns a wire node's props map ("p"), or nil if absent.
func Props(n map[string]any) map[string]any {
	if n == nil {
		return nil
	}
	p, _ := n["p"].(map[string]any)
	return p
}

// Prop returns a single property value from a wire node's "p" map.
func Prop(n map[string]any, key string) (any, bool) {
	p := Props(n)
	if p == nil {
		return nil, false
	}
	v, ok := p[key]
	return v, ok
}

// StringProp returns a string property from a wire node's "p" map, or "" if
// absent or not a string.
func StringProp(n map[string]any, key string) string {
	v, _ := Prop(n, key)
	s, _ := v.(string)
	return s
}

func walkAddedNodes(ops []any, visit func(map[string]any) bool) {
	var walk func(n map[string]any) bool
	walk = func(n map[string]any) bool {
		if n == nil {
			return false
		}
		if visit(n) {
			return true
		}
		children, _ := n["c"].([]any)
		for _, c := range children {
			if cm, ok := c.(map[string]any); ok {
				if walk(cm) {
					return true
				}
			}
		}
		return false
	}
	for _, op := range ops {
		o, ok := op.([]any)
		if !ok || len(o) < 5 || o[0] != "add" {
			continue
		}
		if root, ok := o[4].(map[string]any); ok {
			if walk(root) {
				return
			}
		}
	}
}

func findFirstNode(ops []any, match func(map[string]any) bool) map[string]any {
	var found map[string]any
	walkAddedNodes(ops, func(n map[string]any) bool {
		if match(n) {
			found = n
			return true
		}
		return false
	})
	return found
}

func findAllNodes(ops []any, match func(map[string]any) bool) []map[string]any {
	var found []map[string]any
	walkAddedNodes(ops, func(n map[string]any) bool {
		if match(n) {
			found = append(found, n)
		}
		return false
	})
	return found
}

// Shown is the document state Tern displays after applying ops: each node's
// props keyed by node id.
type Shown map[string]map[string]any

// ShownBy applies ops, as Tern does, to an empty document and returns the
// resulting prop map by node id.
func ShownBy(ops []any) Shown {
	d := Shown{}
	d.Apply(ops)
	return d
}

// Apply updates d in place with the effect of ops ("add", "set", "text", "del").
func (d Shown) Apply(ops []any) {
	for _, op := range ops {
		o := op.([]any)
		switch o[0] {
		case "add":
			d.add(o[4].(map[string]any))
		case "set":
			p := d.node(o[1].(string))
			for k, v := range o[2].(map[string]any) {
				if v == nil {
					delete(p, k)
				} else {
					p[k] = v
				}
			}
		case "text":
			p := d.node(o[1].(string))
			if o[2] == "append" {
				old, _ := p["text"].(string)
				p["text"] = old + o[3].(string)
			} else {
				p["text"] = o[3]
			}
		case "del":
			id := o[1].(string)
			for k := range d {
				if k == id || strings.HasPrefix(k, id+".") {
					delete(d, k)
				}
			}
		}
	}
}

func (d Shown) add(n map[string]any) {
	p := map[string]any{}
	maps.Copy(p, Props(n))
	d[n["id"].(string)] = p
	children, _ := n["c"].([]any)
	for _, c := range children {
		d.add(c.(map[string]any))
	}
}

func (d Shown) node(id string) map[string]any {
	if d[id] == nil {
		d[id] = map[string]any{}
	}
	return d[id]
}
