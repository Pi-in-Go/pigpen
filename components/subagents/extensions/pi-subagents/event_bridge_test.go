// The event bridge's own mechanics (event_bridge.go): the strict envelope read the no-cycle argument rests on, and
// the two drops — a session with no bus bound to re-emit on, and a session with no link to send across. The rides
// themselves are tested end to end in event_bridge_host_test.go, over the fake host.

package pi_subagents

import (
	"strings"
	"testing"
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

// TestBridgeEventWithoutAnEmitterIsRefused: a push that reaches a session with no bus bound to re-emit on — it is
// starting, or it has shut down — is answered a refusal instead of stalling the child, and the child drops it like
// any bridge event that cannot be delivered.
func TestBridgeEventWithoutAnEmitterIsRefused(t *testing.T) {
	setBridgeEmitter(nil)
	t.Cleanup(func() { setBridgeEmitter(nil) })
	link, err := listenParentLink("bridge-no-emitter")
	if err != nil {
		t.Fatalf("listenParentLink: %v", err)
	}
	t.Cleanup(link.close)
	if err := pushEventToParent("bridge-no-emitter", "demo:ping", map[string]any{"n": 1}); err == nil || !strings.Contains(err.Error(), "no event bus") {
		t.Fatalf("the push into a session with no emitter: %v", err)
	}
}

// TestBroadcastWithoutALinkIsSilent: a session with no link has no children to reach — it never started one, or it
// has ended — and says nothing about it.
func TestBroadcastWithoutALinkIsSilent(t *testing.T) {
	t.Cleanup(closeSessionLink)
	closeSessionLink()
	broadcastEventToChildren("demo:note", map[string]any{"text": "hi"})
}
