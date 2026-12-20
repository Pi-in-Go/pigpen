package pi_subagents

// The event bridge: two channels of this session's bus that carry an event for the session on the other side of the
// parent link (link.go). An emit on `pi-subagents:event-to-parent:v1` carries a contained event — {channel, data} —
// that the parent session re-emits on its own bus; an emit on `pi-subagents:event-to-child:v1` carries one that every
// linked child re-emits on its own bus. Both listeners live in every session (extension.go binds them at session
// start, whether or not there is anything to bridge to), and each drops what it cannot deliver: a session with no
// parent, a session with no linked children, a link that will not answer. Nothing is queued and nothing is
// reported — a bridge event is a hint, and delivery never holds the session that emitted it: the listener returns at
// once and the send runs on its own (the push, or one per linked child), so two events may arrive in either order.
//
// The envelope is strict: a payload that is not an object with a non-empty channel name is dropped rather than
// forwarded as-is. That is what keeps a bridged event from cycling. Every hop across the link unwraps exactly one
// layer — the listener unwraps, the far side re-emits the contained event, and only that event's own channel name
// decides whether it is heard as a bridge event again — so a round trip needs a payload that nests an envelope inside
// an envelope, one level per hop. A payload crafted that deep still ends when the layers run out, and the last one is
// not an envelope. We do not defend against a sender that crafts them (a session's bus is its own), only against a
// cycle that could never stop.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	// eventToParentChannel is this session's to-parent channel: its payload is re-emitted on the parent session's bus.
	eventToParentChannel = "pi-subagents:event-to-parent:v1"
	// eventToChildChannel is this session's to-child channel: its payload is re-emitted on every linked child's bus.
	eventToChildChannel = "pi-subagents:event-to-child:v1"
)

// bridgeEnvelope is a contained event: the channel to re-emit it on, and that event's payload.
type bridgeEnvelope struct {
	Channel string
	Data    any
}

// unwrapEnvelope reads the contained event a bridge channel carries. ok is false for anything that is not an object
// with a non-empty channel name — the strictness the no-cycle argument (file header) rests on, so an envelope is
// consumed exactly once per hop and a payload that is not one never moves.
func unwrapEnvelope(data any) (bridgeEnvelope, bool) {
	obj, ok := data.(map[string]any)
	if !ok {
		return bridgeEnvelope{}, false
	}
	channel, ok := obj["channel"].(string)
	if !ok || channel == "" {
		return bridgeEnvelope{}, false
	}
	return bridgeEnvelope{Channel: channel, Data: obj["data"]}, true
}

// bridgeToParent is the listener on eventToParentChannel: unwrap, then push the contained event over the link to the
// parent session, which re-emits it on its own bus (serveBridgeEvent below, on a second connection the way a child's
// question rides — contact.go). No parent, or a link that will not answer: the event is dropped, and the emit that
// brought it here reports nothing.
func bridgeToParent(_ sdk.Context, data any) error {
	envelope, ok := unwrapEnvelope(data)
	if !ok {
		return nil
	}
	parent := os.Getenv("PIG_PARENT_SESSION")
	if parent == "" {
		return nil // this session is not a delegated child: there is no parent bus to reach
	}
	go func() { // the push is the listener's own work: the emit that brought the event here does not wait on it
		_ = pushEventToParent(parent, envelope.Channel, envelope.Data)
	}()
	return nil
}

// bridgeToChildren is the listener on eventToChildChannel: unwrap, then re-emit the contained event on every linked
// child's bus. Children attach and drop as runs come and go, so this never decides by presence — a session with no
// linked children simply has no event to send.
func bridgeToChildren(_ sdk.Context, data any) error {
	envelope, ok := unwrapEnvelope(data)
	if !ok {
		return nil
	}
	broadcastEventToChildren(envelope.Channel, envelope.Data)
	return nil
}

// pushEventToParent opens the child's event connection to the parent's link, sends one contained event, and waits for
// the parent's ack — the shape of askParent (contact.go) with no answer to wait for: the ack is the answer. It dials
// only a directory it has verified (link.go's rule for both ends: a squatted or symlinked path is not this link), and
// the dial retries because the parent's link may still be starting, exactly as serveParentLink's does. The caller runs
// it on its own goroutine, so its worst case — the retries, then the ack timeout — is its own.
func pushEventToParent(parentSession, channel string, data any) error {
	path, err := parentLinkPath(parentSession)
	if err != nil {
		return err
	}
	if err := ensureParentLinkDir(filepath.Dir(path), false); err != nil {
		return err // refuse to dial a socket outside a verified per-user 0700 directory
	}
	var conn net.Conn
	for try := 0; try < 5 && conn == nil; try++ {
		c, err := net.DialTimeout("unix", path, 2*time.Second)
		if err == nil {
			conn = c
		} else {
			time.Sleep(250 * time.Millisecond) // the parent's link may still be starting
		}
	}
	if conn == nil {
		return fmt.Errorf("the parent link at %s is not answering events", path)
	}
	defer conn.Close()
	open, err := json.Marshal(map[string]any{"event": map[string]any{"channel": channel, "data": data}})
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(linkAckTimeout))
	if _, err := conn.Write(append(open, '\n')); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(linkAckTimeout))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("the parent link went away: %w", err)
	}
	var r struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(line, &r) != nil {
		return errors.New("a malformed reply came back on the link")
	}
	if !r.OK {
		if r.Error != "" {
			return errors.New(r.Error)
		}
		return errors.New("the parent refused the event")
	}
	return nil
}

// serveBridgeEvent answers a child's event connection: re-emit the contained event on this session's bus (the
// emitter extension.go binds at session start) and ack, so the child's push knows it may let go. A session with no
// emitter — it is starting or has shut down — answers a refusal instead of stalling the child, which drops it.
func serveBridgeEvent(conn net.Conn, channel string, data any) {
	defer conn.Close()
	reply := map[string]any{"ok": true}
	switch {
	case channel == "":
		reply = map[string]any{"ok": false, "error": "the event names no channel"}
	default:
		if err := emitOnThisSession(channel, data); err != nil {
			reply = map[string]any{"ok": false, "error": err.Error()}
		}
	}
	out, _ := json.Marshal(reply)
	_ = conn.SetWriteDeadline(time.Now().Add(linkAckTimeout))
	_, _ = conn.Write(append(out, '\n'))
}

// broadcastEventToChildren re-emits one contained event on every linked child's bus over the op channel. Each child
// is sent on its own: one that will not answer (its link dropped with the run) costs the others nothing, and the
// session that emitted the event never waits on any of them — the error is the drop.
func broadcastEventToChildren(channel string, data any) {
	sessionLinkMu.Lock()
	l := sessionLink
	sessionLinkMu.Unlock()
	if l == nil {
		return
	}
	l.mu.Lock()
	sessions := make([]string, 0, len(l.conns))
	for session := range l.conns {
		sessions = append(sessions, session)
	}
	l.mu.Unlock()
	for _, session := range sessions {
		go func(session string) { // one request at a time per child (link.go's op channel) is inside l.op
			_ = l.op(session, map[string]any{"op": "event", "channel": channel, "data": data})
		}(session)
	}
}

var (
	bridgeEmitterMu sync.Mutex
	bridgeEmitter   func(channel string, data any) error
)

// setBridgeEmitter binds this session's bus as the target of the events children push up the link, or clears it when
// the session ends: extension.go sets it at session start beside the listeners and nils it at shutdown, so a push
// that arrives in between finds no emitter and is refused rather than emitted into a dead session.
func setBridgeEmitter(emit func(channel string, data any) error) {
	bridgeEmitterMu.Lock()
	bridgeEmitter = emit
	bridgeEmitterMu.Unlock()
}

// emitOnThisSession re-emits one contained event on this session's bus.
func emitOnThisSession(channel string, data any) error {
	bridgeEmitterMu.Lock()
	emit := bridgeEmitter
	bridgeEmitterMu.Unlock()
	if emit == nil {
		return errors.New("this session has no event bus to re-emit on")
	}
	return emit(channel, data)
}

var (
	bridgeListenersMu sync.Mutex
	bridgeListeners   []func()
)

// bindBridgeListeners subscribes this session's two bridge listeners and remembers how to release them, releasing a
// previous pair first: session_start can run again in one process without a shutdown between, and a second pair on
// the same channels would deliver every bridge event twice. A listener the host refuses leaves the bridge off rather
// than failing the session.
func bindBridgeListeners(ctx sdk.Context) {
	var offs []func()
	if off, err := ctx.Events().On(eventToParentChannel, bridgeToParent); err == nil {
		offs = append(offs, off)
	}
	if off, err := ctx.Events().On(eventToChildChannel, bridgeToChildren); err == nil {
		offs = append(offs, off)
	}
	bridgeListenersMu.Lock()
	old := bridgeListeners
	bridgeListeners = offs
	bridgeListenersMu.Unlock()
	for _, off := range old {
		off()
	}
}

// releaseBridgeListeners unsubscribes the pair the session bound. The host dropped them with the connection when it
// has already gone, which the unsubscribe call reports and this ignores.
func releaseBridgeListeners() {
	bridgeListenersMu.Lock()
	offs := bridgeListeners
	bridgeListeners = nil
	bridgeListenersMu.Unlock()
	for _, off := range offs {
		off()
	}
}
