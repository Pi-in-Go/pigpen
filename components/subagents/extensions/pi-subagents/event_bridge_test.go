// The event bridge's own mechanics (event_bridge.go): the strict envelope read the no-cycle argument rests on, and
// the two drops — a session with no bus bound to re-emit on, and a session with no link to send across. The rides
// themselves are tested end to end in event_bridge_host_test.go, over the fake host.

package pi_subagents

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestUnwrapEnvelopeIsStrict: an envelope is an object with a non-empty channel name, so every hop across the link
// unwaps exactly one layer and anything else is dropped where it lands. Forwarding a payload as-is is the only shape
// a round trip could take without one, which is what would make a bridged event cycle.
func TestUnwrapEnvelopeIsStrict(t *testing.T) {
	envelope, ok := unwrapEnvelope(map[string]any{"channel": "demo:x", "data": map[string]any{"n": float64(1)}})
	if !ok {
		t.Fatal("an envelope did not unwrap")
	}
	eq(t, envelope.Channel, "demo:x", "the contained event's channel")
	eq(t, envelope.Data, map[string]any{"n": float64(1)}, "the contained event's payload")

	// an envelope without a payload is still one layer, carrying nil
	if envelope, ok := unwrapEnvelope(map[string]any{"channel": "demo:x"}); !ok || envelope.Data != nil {
		t.Fatalf("an envelope without a payload did not unwrap: %#v, %v", envelope, ok)
	}

	for _, data := range []any{
		nil,
		"demo:x",
		[]any{"demo:x", map[string]any{}},
		map[string]any{"data": map[string]any{}}, // no channel
		map[string]any{"channel": "", "data": map[string]any{}},         // an empty channel
		map[string]any{"channel": float64(1), "data": map[string]any{}}, // not a name
	} {
		if _, ok := unwrapEnvelope(data); ok {
			t.Errorf("%#v read as an envelope: a payload that is not one must be dropped", data)
		}
	}
}

// TestBridgeEventWithoutAnEmitterIsDropped: a persistent-stream event that reaches a session with no bus bound — it
// is starting, or it has shut down — is dropped without breaking the stream or reporting back to the child.
func TestBridgeEventWithoutAnEmitterIsDropped(t *testing.T) {
	setBridgeEmitter(nil)
	if err := emitOnThisSession("demo:ping", map[string]any{"n": 1}); err == nil || !strings.Contains(err.Error(), "no event bus") {
		t.Fatalf("the event emitted into a session with no bus: %v", err)
	}
}

// TestBroadcastWithoutALinkIsSilent: a session with no link has no children to reach — it never started one, or it
// has ended — and says nothing about it.
func TestBroadcastWithoutALinkIsSilent(t *testing.T) {
	t.Cleanup(closeSessionLink)
	closeSessionLink()
	broadcastEventToChildren("demo:note", map[string]any{"text": "hi"})
}

// writeNotifyingConn lets the queue test wait until the writer is blocked in a net.Pipe write. At that point the
// writer owns one frame and exactly eventQueueCapacity more frames fit in its queue.
type writeNotifyingConn struct {
	net.Conn
	once    sync.Once
	started chan struct{}
}

func (c *writeNotifyingConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	return c.Conn.Write(p)
}

func TestEventLinkQueueIsBounded(t *testing.T) {
	client, server := net.Pipe()
	link := newEventLink(&writeNotifyingConn{Conn: client, started: make(chan struct{})})
	t.Cleanup(link.close)
	t.Cleanup(func() { server.Close() })

	if !link.offer([]byte("{}\n")) {
		t.Fatal("the first frame did not enter the writer")
	}
	started := link.conn.(*writeNotifyingConn).started
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the event writer never started")
	}
	for i := 0; i < eventQueueCapacity; i++ {
		if !link.offer([]byte("{}\n")) {
			t.Fatalf("queue rejected frame %d before its capacity %d", i+1, eventQueueCapacity)
		}
	}
	if link.offer([]byte("{}\n")) {
		t.Fatal("a full queue accepted another frame instead of dropping the new event")
	}
}

func TestMarshalBridgeEventSnapshotsThePayload(t *testing.T) {
	data := map[string]any{"n": 1}
	line, err := marshalBridgeEvent("demo:snapshot", data)
	if err != nil {
		t.Fatal(err)
	}
	data["n"] = 2
	if !strings.Contains(string(line), `"n":1`) || strings.Contains(string(line), `"n":2`) {
		t.Fatalf("the queued frame retained the caller's mutable payload: %s", line)
	}
}

// TestPersistentEventStreamBothDirections drives many ordered events over one real OS socket in each direction. No
// acknowledgement is sent: receiving the complete streams proves that neither side waits for or depends on one.
func TestPersistentEventStreamBothDirections(t *testing.T) {
	const parent, child = "bridge-stream", "child-stream"
	startSessionLink(parent)
	t.Cleanup(closeSessionLink)
	sessionLinkMu.Lock()
	link := sessionLink
	sessionLinkMu.Unlock()
	if link == nil {
		t.Fatal("the parent link did not start")
	}

	type received struct {
		channel string
		n       int
	}
	upstream := make(chan received, 128)
	setBridgeEmitter(func(channel string, data any) error {
		n, _ := data.(float64)
		upstream <- received{channel: channel, n: int(n)}
		return nil
	})
	t.Cleanup(func() { setBridgeEmitter(nil) })
	downstream := make(chan received, 128)
	go serveParentEventLink(parent, child, func(op string, request map[string]any) error {
		if op != "event" {
			return nil
		}
		channel, _ := request["channel"].(string)
		n, _ := request["data"].(float64)
		downstream <- received{channel: channel, n: int(n)}
		return nil
	})

	deadline := time.Now().Add(2 * time.Second)
	for {
		childEventLinkMu.Lock()
		client := childEvents[child]
		childEventLinkMu.Unlock()
		childReady := client != nil && client.getLink() != nil
		link.mu.Lock()
		parentReady := link.events[child] != nil
		link.mu.Unlock()
		if childReady && parentReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the persistent event stream never started")
		}
		time.Sleep(2 * time.Millisecond)
	}

	const count = 100
	for i := 0; i < count; i++ {
		if err := pushEventToParent(parent, "demo:up", i); err != nil {
			t.Fatalf("queue upstream event %d: %v", i, err)
		}
	}
	for i := 0; i < count; i++ {
		select {
		case got := <-upstream:
			eq(t, got, received{channel: "demo:up", n: i}, "upstream event order")
		case <-time.After(2 * time.Second):
			t.Fatalf("upstream event %d never arrived", i)
		}
	}

	for i := 0; i < count; i++ {
		broadcastEventToChildren("demo:down", i)
	}
	for i := 0; i < count; i++ {
		select {
		case got := <-downstream:
			eq(t, got, received{channel: "demo:down", n: i}, "downstream event order")
		case <-time.After(2 * time.Second):
			t.Fatalf("downstream event %d never arrived", i)
		}
	}

	// Break the transport. Events offered while it is down are lost, not replayed; recovery opens a fresh connection
	// and queue, after which both directions accept later events.
	childEventLinkMu.Lock()
	client := childEvents[child]
	childEventLinkMu.Unlock()
	link.mu.Lock()
	oldParentLink := link.events[child]
	link.mu.Unlock()
	oldChildLink := client.getLink()
	oldChildLink.close()
	if err := pushEventToParent(parent, "demo:up", 999); err == nil {
		t.Fatal("a closed transport accepted an upstream event")
	}
	broadcastEventToChildren("demo:down", 999)

	deadline = time.Now().Add(3 * time.Second)
	for {
		newChildLink := client.getLink()
		link.mu.Lock()
		newParentLink := link.events[child]
		link.mu.Unlock()
		if newChildLink != nil && newChildLink != oldChildLink && newParentLink != nil && newParentLink != oldParentLink {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the event transport did not reconnect")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := pushEventToParent(parent, "demo:up", count); err != nil {
		t.Fatalf("queue an upstream event after reconnect: %v", err)
	}
	broadcastEventToChildren("demo:down", count)
	select {
	case got := <-upstream:
		eq(t, got, received{channel: "demo:up", n: count}, "upstream delivery after reconnect without replay")
	case <-time.After(2 * time.Second):
		t.Fatal("upstream delivery did not resume after reconnect")
	}
	select {
	case got := <-downstream:
		eq(t, got, received{channel: "demo:down", n: count}, "downstream delivery after reconnect without replay")
	case <-time.After(2 * time.Second):
		t.Fatal("downstream delivery did not resume after reconnect")
	}
}
