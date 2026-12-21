// The event bridge (event_bridge.go) end to end over the fake host: both channels subscribe at session start and
// release at shutdown, an emit on one rides the parent link to the session on the other side and lands as the
// contained event re-emitted on its bus, and a payload that is not an envelope never moves.

package pi_subagents_test

import (
	"encoding/json"
	"testing"
	"time"

	sub "github.com/MichaelKinsy/pigpen/pi-subagents"
)

// bridgeHost starts the extension against a fake host whose session id is id: session_start then opens this
// session's link (link.go) and binds the bridge the way a real session does.
func bridgeHost(t *testing.T, id string) *Host {
	t.Helper()
	return StartHost(t, sub.Extension(), HostOptions{Cwd: t.TempDir(), Mode: "rpc", OnCallValue: func(method string, args map[string]any) (any, string) {
		if method == "sessionRead" && args["method"] == "getSessionId" {
			return id, ""
		}
		return map[string]any{}, ""
	}})
}

// isolateBridgeSession saves what a session_start binds besides the bridge — the session directory and id the rest
// of the suite inherits (run_safety_test.go's TestMain pins the directory for every test, and a host test's id would
// land in another test's paths) — and puts both back after the test's own cleanups have run.
func isolateBridgeSession(t *testing.T) {
	t.Helper()
	dir, session := sub.ChildSessionDirFor(), sub.ParentSessionIDForTest()
	t.Cleanup(func() {
		sub.SetChildSessionDir(dir)
		sub.SetParentSessionIDForTest(session)
	})
}

// dispatchBus delivers data to the extension's listener on channel the way the host does — one events.dispatch per
// listener the bus recorded — and returns the first handler's failure ("" when every listener returned nil).
func dispatchBus(t *testing.T, h *Host, channel string, data any) string {
	t.Helper()
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal the payload for %s: %v", channel, err)
	}
	listened := 0
	for _, call := range h.CallsTo("events.on") {
		if call.Args["channel"] != channel {
			continue
		}
		listened++
		handlerID, _ := call.Args["handlerId"].(string)
		if _, failure := h.roundTrip(map[string]any{"method": "events.dispatch", "args": map[string]any{
			"handlerId": handlerID, "channel": channel, "json": json.RawMessage(payload),
		}}); failure != "" {
			return failure
		}
	}
	if listened == 0 {
		t.Fatalf("no listener subscribed to %q", channel)
	}
	return ""
}

// waitForEmit waits for the extension to emit on channel — delivery across the link is asynchronous (event_bridge.go
// never holds the session that emitted) — and returns the payload it carried.
func waitForEmit(t *testing.T, h *Host, channel string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, call := range h.CallsTo("events.emit") {
			if call.Args["channel"] == channel {
				payload, _ := call.Args["json"].(map[string]any)
				return payload
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("nothing was re-emitted on %q", channel)
	return nil
}

func waitForEventLink(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("the persistent event connection never started")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestBridgeListenersSubscribeAndRelease: every session carries the pair — bound at session start, released at
// shutdown — whether or not it has a parent or children to bridge to.
func TestBridgeListenersSubscribeAndRelease(t *testing.T) {
	isolateBridgeSession(t)
	t.Cleanup(sub.CloseSessionLinkForTest)
	h := bridgeHost(t, "bridge-bindings")
	h.Fire("session_start", map[string]any{"reason": "startup"})

	bound := map[string]string{}
	for _, call := range h.CallsTo("events.on") {
		channel, _ := call.Args["channel"].(string)
		if channel == sub.EventToParentChannel || channel == sub.EventToChildChannel {
			handlerID, _ := call.Args["handlerId"].(string)
			bound[channel] = handlerID
		}
	}
	sub.Eq(t, len(bound), 2, "the bridge listeners bound at session start")
	if bound[sub.EventToParentChannel] == "" || bound[sub.EventToChildChannel] == "" {
		t.Fatalf("which channels were bound: %#v", bound)
	}

	h.Fire("session_shutdown", map[string]any{"reason": "quit"})
	released := map[string]bool{}
	for _, call := range h.CallsTo("events.off") {
		handlerID, _ := call.Args["handlerId"].(string)
		released[handlerID] = true
	}
	for channel, handlerID := range bound {
		if !released[handlerID] {
			t.Errorf("the %s listener %s was not released at shutdown", channel, handlerID)
		}
	}
}

// TestBridgeEventReachesTheParentBus: an emit on the to-parent channel unwraps, rides the persistent event
// connection, and lands as the contained event re-emitted on the parent's bus — the session's own bus in this test,
// which is what makes the assertion direct. A payload that is not an envelope never leaves the session.
func TestBridgeEventReachesTheParentBus(t *testing.T) {
	isolateBridgeSession(t)
	t.Setenv("PIG_PARENT_SESSION", "bridge-up")
	closeLink := sub.ListenParentLinkForTest(t, "bridge-up")
	t.Cleanup(closeLink)
	t.Cleanup(sub.CloseSessionLinkForTest)
	h := bridgeHost(t, "bridge-child")
	h.Fire("session_start", map[string]any{"reason": "startup"})
	waitForEventLink(t, func() bool { return sub.ParentEventLinkReadyForTest("bridge-up") })

	if failure := dispatchBus(t, h, sub.EventToParentChannel, "not an envelope"); failure != "" {
		t.Fatalf("the to-parent listener failed: %s", failure)
	}
	if emitted := h.CallsTo("events.emit"); len(emitted) != 0 {
		t.Fatalf("a payload that is not an envelope was re-emitted: %#v", emitted)
	}

	if failure := dispatchBus(t, h, sub.EventToParentChannel, map[string]any{
		"channel": "demo:ping", "data": map[string]any{"n": 1},
	}); failure != "" {
		t.Fatalf("the to-parent listener failed: %s", failure)
	}
	got := waitForEmit(t, h, "demo:ping")
	sub.Eq(t, got, map[string]any{"n": float64(1)}, "the payload re-emitted on the parent bus")
}

// TestBridgeEventReachesEveryLinkedChild: an emit on the to-child channel unwraps and reaches every linked child on
// its persistent event connection, each of which re-emits the contained event on its own bus. Children attach as runs
// start, so the listener decides by what is linked now, and a payload that is not an envelope reaches no child at all.
func TestBridgeEventReachesEveryLinkedChild(t *testing.T) {
	isolateBridgeSession(t)
	t.Setenv("PIG_PARENT_SESSION", "") // this session is the parent: it has no parent bus to bridge up to
	h := bridgeHost(t, "bridge-parent")
	h.Fire("session_start", map[string]any{"reason": "startup"})
	t.Cleanup(sub.CloseSessionLinkForTest)

	type bridged struct {
		channel string
		data    any
	}
	got := make(chan bridged, 8)
	children := []string{"child-1", "child-2"}
	for _, child := range children {
		go sub.ServeParentLinkForTest("bridge-parent", child, func(op string, req map[string]any) error {
			if op == "event" {
				channel, _ := req["channel"].(string)
				got <- bridged{channel: channel, data: req["data"]}
			}
			return nil
		})
	}
	for _, child := range children {
		child := child
		waitForEventLink(t, func() bool { return sub.ChildEventLinkReadyForTest(child) })
	}

	if failure := dispatchBus(t, h, sub.EventToChildChannel, map[string]any{
		"channel": "demo:note", "data": map[string]any{"text": "hi"},
	}); failure != "" {
		t.Fatalf("the to-child listener failed: %s", failure)
	}
	for _, child := range children {
		select {
		case e := <-got:
			sub.Eq(t, e.channel, "demo:note", "the channel "+child+" re-emits on")
			sub.Eq(t, e.data, map[string]any{"text": "hi"}, "the contained event "+child+" received")
		case <-time.After(2 * time.Second):
			t.Fatalf("%s never received the event", child)
		}
	}

	if failure := dispatchBus(t, h, sub.EventToChildChannel, "not an envelope"); failure != "" {
		t.Fatalf("the to-child listener failed: %s", failure)
	}
	select {
	case e := <-got:
		t.Fatalf("a payload that is not an envelope reached a child: %#v", e)
	case <-time.After(100 * time.Millisecond):
	}
}
