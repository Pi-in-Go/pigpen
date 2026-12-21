package frontend

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// terminal wraps terntest.Terminal with the unexported methods existing
// internal tests call.
type terminal struct {
	terntest.Terminal
}

func (t *terminal) take() string { return t.Take() }
func (t *terminal) peek() string { return t.Peek() }

type message struct {
	verb   string
	body   map[string]any
	params map[string]string
}

// MarshalJSON writes the body, so a test can search frames as JSON.
func (m message) MarshalJSON() ([]byte, error) { return json.Marshal(m.body) }

// parse splits terminal output into TSP messages, joining chunks, via terntest.Parse.
func parse(t *testing.T, out string) []message {
	t.Helper()
	raw := terntest.Parse(t, out)
	got := make([]message, len(raw))
	for i, m := range raw {
		got[i] = message{verb: m.Verb, body: m.Body, params: m.Params}
	}
	return got
}

// harness drives a session as PiG does, delegating wire parsing, output
// capture, and Env wiring to terntest.Host while keeping white-box access to
// *session internals for package-internal tests.
type harness struct {
	t       *testing.T
	host    *terntest.Host
	session *session
	out     *terminal

	mu        sync.Mutex
	fallbacks []string
	edits     []fe.Edit
	undos     int
	sends     []string
	actions   []fe.Action
	clicks    []fe.Click
	// interrupts counts PiG's Interrupt calls.
	interrupts int
	timeout    func()
	syncs      int
	resized    int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessEnv(t, nil)
}

// newHarnessEnv is newHarness with more environment variables for PiG's
// Getenv, beside TERM_PROGRAM=tern.
func newHarnessEnv(t *testing.T, vars map[string]string) *harness {
	t.Helper()
	host := terntest.NewHost(t)
	h := &harness{t: t, host: host, out: &terminal{}}
	env := host.Env(vars)
	env.Out = h.out
	origFallback := env.Fallback
	origEdit := env.Edit
	origUndo := env.Undo
	origSend := env.Send
	origAct := env.Act
	origClick := env.Click
	origInterrupt := env.Interrupt
	env.Interrupt = func() {
		origInterrupt()
		h.record(func() { h.interrupts++ })
	}
	env.Fallback = func(reason string) {
		origFallback(reason)
		h.record(func() { h.fallbacks = append(h.fallbacks, reason) })
	}
	env.Edit = func(edit fe.Edit) {
		origEdit(edit)
		h.record(func() { h.edits = append(h.edits, edit) })
	}
	env.Undo = func() {
		origUndo()
		h.record(func() { h.undos++ })
	}
	env.Send = func(text string) {
		origSend(text)
		h.record(func() { h.sends = append(h.sends, text) })
	}
	env.Act = func(action fe.Action) {
		origAct(action)
		h.record(func() { h.actions = append(h.actions, action) })
	}
	env.Click = func(click fe.Click) {
		origClick(click)
		h.record(func() { h.clicks = append(h.clicks, click) })
	}

	h.session = newSession(env)
	h.session.afterFunc = func(_ time.Duration, fn func()) *time.Timer {
		h.mu.Lock()
		h.timeout = fn
		h.mu.Unlock()
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		return timer
	}
	// No keepalive ticks unless a test asks for them, so the output holds
	// only what the test caused.
	h.session.keepalive = time.Hour
	h.session.unhandled = func(in tern.Input) {
		if r, ok := in.(*tern.Resize); ok {
			h.record(func() { h.resized = r.Cols })
		}
	}
	h.session.start()
	host.Attach(h.session)
	h.eventually("the hello", func() bool { return strings.Contains(h.out.peek(), "\x1b_tsp;q;") })
	return h
}

func (h *harness) record(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

// eventually waits for cond, which the SDK's goroutines make true.
func (h *harness) eventually(what string, cond func() bool) {
	h.t.Helper()
	h.host.Eventually(what, cond)
}

// reply answers the hello and waits for the surface to open.
func (h *harness) reply(fields string) {
	h.t.Helper()
	if !h.session.HandleInput("\x1b_tsp;r;{\"r\":\"hello\",\"v\":1" + fields + "}\x1b\\") {
		h.t.Fatal("hello reply not taken")
	}
	h.eventually("the surface", func() bool { return strings.Contains(h.out.peek(), "\x1b_tsp;o;") })
}

// ack acknowledges every frame written so far and waits until the SDK took
// the ack. Acks count the surface's frames, from its first.
func (h *harness) ack() {
	h.t.Helper()
	h.session.mu.Lock()
	base := h.session.frameBase
	h.session.mu.Unlock()
	h.host.Ack("pig", h.session.out.frames.Load()-base)
	h.synced()
}

// synced waits until the SDK handled everything HandleInput passed it: it
// reads input in order, so once the handlers' goroutine sees a resize sent
// last, the frames that acks released are written and the handlers of
// earlier events ran.
func (h *harness) synced() {
	h.t.Helper()
	h.syncs++
	cols := 1000 + h.syncs
	h.event(`{"ev":"resize","cols":` + itoa(int64(cols)) + `}`)
	h.eventually("the SDK's input loop", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.resized == cols
	})
}

func (h *harness) event(body string) bool {
	return h.host.Event(body)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// messages returns the TSP messages written since the last call.
func (h *harness) messages() []message {
	h.t.Helper()
	return parse(h.t, h.out.take())
}

// frames returns the frames written since the last call.
func (h *harness) frames() []message {
	h.t.Helper()
	var frames []message
	for _, m := range h.messages() {
		if m.verb == "f" {
			frames = append(frames, m)
		}
	}
	return frames
}

// ready returns a harness whose hello is answered (with ample credits),
// whose input loop runs, and whose regions went out with an empty first
// frame, so the next Apply goes out at once and holds only its own ops.
func ready(t *testing.T) *harness {
	t.Helper()
	return readyEnv(t, nil)
}

// readyEnv is ready with more environment variables (newHarnessEnv).
func readyEnv(t *testing.T, vars map[string]string) *harness {
	t.Helper()
	h := newHarnessEnv(t, vars)
	h.reply(terntest.DefaultHelloFields)
	h.session.InputReady()
	h.apply()
	if got := h.frames(); len(got) != 1 {
		t.Fatalf("first frame = %#v", got)
	}
	return h
}

func (h *harness) apply(ops ...fe.Op) {
	h.t.Helper()
	h.host.Apply(ops...)
}

// applyOps applies one frame and returns the ops of the frames it wrote.
func (h *harness) applyOps(ops ...fe.Op) []any {
	h.t.Helper()
	h.apply(ops...)
	var all []any
	for _, f := range h.frames() {
		all = append(all, f.body["ops"].([]any)...)
	}
	return all
}

// jsonOps normalizes expected ops to their wire form.
func jsonOps(t *testing.T, ops ...any) []any {
	t.Helper()
	return terntest.JSONOps(t, ops...)
}

// opsOn are the ops that name id (as the node they add or change).
func opsOn(ops []any, id string) []any {
	return terntest.OpsOn(ops, id)
}

// node finds the node with id in the subtrees ops add.
func node(ops []any, id string) map[string]any {
	return terntest.NodeByID(ops, id)
}

func props(n map[string]any) map[string]any {
	return terntest.Props(n)
}

// shown is the document Tern shows after ops: each node's props by id.
type shown = terntest.Shown

// shownBy applies ops, as Tern does, to an empty document.
func shownBy(ops []any) shown {
	return terntest.ShownBy(ops)
}
