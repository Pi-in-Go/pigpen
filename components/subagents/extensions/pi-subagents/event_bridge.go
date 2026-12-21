package pi_subagents

// The event bridge: two channels of this session's bus that carry an event for the session on the other side of the
// parent link (link.go). An emit on `pi-subagents:event-to-parent:v1` carries a contained event — {channel, data} —
// that the parent session re-emits on its own bus; an emit on `pi-subagents:event-to-child:v1` carries one that every
// linked child re-emits on its own bus. Both listeners live in every session (extension.go binds them at session
// start, whether or not there is anything to bridge to), and each drops what it cannot deliver: a session with no
// parent, a session with no linked children, an event connection that has not started or has gone away, or a full
// queue. Delivery is a hint, never a guarantee, and failures are not reported to the emitting session.
//
// Each delegated child opens one persistent, full-duplex event connection after its control connection starts. One
// writer goroutine per direction drains a bounded queue; readers and writers are independent, as the stream permits.
// There is no per-event dial, acknowledgement, goroutine, or delivery retry. A full queue drops the new event, and a
// broken connection drops its queued and in-flight events without replay. Transport recovery reconnects with backoff
// and a fresh queue so later events can proceed. Events on one connection are written in queue order; different
// children are independent. The control link never waits behind event traffic.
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
	// eventQueueCapacity bounds pending events per connection and direction. Emitting never waits for socket or bus
	// backpressure: when this queue is full, the new event is dropped.
	eventQueueCapacity = 256
	// eventReconnectDelay paces transport recovery only. Reconnection starts with a fresh queue and never replays events.
	eventReconnectDelay = 250 * time.Millisecond
)

// bridgeEnvelope is a contained event: the channel to re-emit it on, and that event's payload.
type bridgeEnvelope struct {
	Channel string
	Data    any
}

// bridgeWireEvent is the newline-delimited frame carried in either direction after the event connection's opening.
type bridgeWireEvent struct {
	Event *struct {
		Channel string `json:"channel"`
		Data    any    `json:"data"`
	} `json:"event"`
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

// marshalBridgeEvent snapshots an event into an immutable wire frame. In particular, a queued event does not retain
// a caller's mutable payload, and a broadcast serializes its shared payload once rather than once per child.
func marshalBridgeEvent(channel string, data any) ([]byte, error) {
	line, err := json.Marshal(map[string]any{"event": map[string]any{"channel": channel, "data": data}})
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// eventLink is one direction of a persistent event connection. offer never blocks; write is the only socket writer.
// done is closed rather than the queue so a concurrent offer can never panic by sending on a closed channel.
type eventLink struct {
	conn      net.Conn
	queue     chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

func newEventLink(conn net.Conn) *eventLink {
	l := &eventLink{conn: conn, queue: make(chan []byte, eventQueueCapacity), done: make(chan struct{})}
	go l.write()
	return l
}

// offer queues an immutable frame without waiting. False means the link is closed or its queue is full; either way
// the bridge drops the event, as its best-effort contract permits.
func (l *eventLink) offer(line []byte) bool {
	select {
	case <-l.done:
		return false
	default:
	}
	select {
	case l.queue <- line:
		return true
	case <-l.done:
		return false
	default:
		return false
	}
}

func (l *eventLink) write() {
	defer l.close()
	for {
		select {
		case <-l.done:
			return
		case line := <-l.queue:
			_ = l.conn.SetWriteDeadline(time.Now().Add(linkAckTimeout))
			if _, err := l.conn.Write(line); err != nil {
				return
			}
		}
	}
}

func (l *eventLink) close() {
	l.closeOnce.Do(func() {
		close(l.done)
		_ = l.conn.Close()
	})
}

// childEventLink owns a delegated session's event connection and its transport recovery. parent prevents a stale
// client from an earlier session_start from accepting events for a different parent. The map is keyed by the child's
// own id; a real process has one entry, while host tests can drive several child links in one process.
type childEventLink struct {
	parent    string
	stop      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	link      *eventLink // nil while the transport is disconnected
}

var (
	childEventLinkMu sync.Mutex
	childEvents      = map[string]*childEventLink{}
)

func (c *childEventLink) getLink() *eventLink {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.link
}

func (c *childEventLink) stopped() bool {
	select {
	case <-c.stop:
		return true
	default:
		return false
	}
}

// waitReconnect waits before the next transport attempt, or reports that session shutdown cancelled recovery.
func (c *childEventLink) waitReconnect() bool {
	timer := time.NewTimer(eventReconnectDelay)
	defer timer.Stop()
	select {
	case <-c.stop:
		return false
	case <-timer.C:
		return true
	}
}

func (c *childEventLink) close() {
	c.closeOnce.Do(func() {
		close(c.stop)
		c.mu.Lock()
		link := c.link
		c.link = nil
		c.mu.Unlock()
		if link != nil {
			link.close()
		}
	})
}

// bridgeToParent unwraps and offers the contained event to this child's persistent parent connection. No parent, no
// established connection, or a full queue drops the event; the emit that brought it here never waits on the link.
func bridgeToParent(_ sdk.Context, data any) error {
	envelope, ok := unwrapEnvelope(data)
	if !ok {
		return nil
	}
	parent := os.Getenv("PIG_PARENT_SESSION")
	if parent == "" {
		return nil // this session is not a delegated child: there is no parent bus to reach
	}
	_ = pushEventToParent(parent, envelope.Channel, envelope.Data)
	return nil
}

// pushEventToParent queues one event on the already-established parent event connection. It deliberately does not
// dial or retry: transport setup belongs to serveParentEventLink, and delivery recovery belongs to consumer protocols.
func pushEventToParent(parentSession, channel string, data any) error {
	childEventLinkMu.Lock()
	var current *childEventLink
	for _, link := range childEvents {
		if link.parent == parentSession {
			current = link
			break
		}
	}
	childEventLinkMu.Unlock()
	if current == nil {
		return errors.New("no event client for the parent session")
	}
	link := current.getLink()
	if link == nil {
		return errors.New("no event link to the parent session")
	}
	line, err := marshalBridgeEvent(channel, data)
	if err != nil {
		return err
	}
	if !link.offer(line) {
		return errors.New("the parent event link is closed or its queue is full")
	}
	return nil
}

// dialParentEventLink makes one transport attempt and names the child for parent-side routing. Its caller owns any
// connection backoff; event sending never dials or retries delivery.
func dialParentEventLink(parentSession, ownSession string) (net.Conn, error) {
	path, err := parentLinkPath(parentSession)
	if err != nil {
		return nil, err
	}
	if err := ensureParentLinkDir(filepath.Dir(path), false); err != nil {
		return nil, err // refuse to dial a socket outside a verified per-user 0700 directory
	}
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("the parent link at %s is not accepting events: %w", path, err)
	}
	hello, _ := json.Marshal(map[string]any{"events": map[string]any{"session": ownSession}})
	_ = conn.SetWriteDeadline(time.Now().Add(linkAckTimeout))
	if _, err := conn.Write(append(hello, '\n')); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return conn, nil
}

// serveParentEventLink maintains the child end of the persistent event connection until session shutdown. The
// control link starts it after its own hello succeeds. Transport reconnect uses backoff and a fresh queue; no failed,
// queued, or in-flight event is replayed. Event failures never disable the independent control link.
func serveParentEventLink(parentSession, ownSession string, apply func(op string, request map[string]any) error) {
	current := &childEventLink{parent: parentSession, stop: make(chan struct{})}
	childEventLinkMu.Lock()
	old := childEvents[ownSession]
	childEvents[ownSession] = current
	childEventLinkMu.Unlock()
	if old != nil {
		old.close()
	}
	defer func() {
		childEventLinkMu.Lock()
		if childEvents[ownSession] == current {
			delete(childEvents, ownSession)
		}
		childEventLinkMu.Unlock()
		current.close()
	}()

	for !current.stopped() {
		conn, err := dialParentEventLink(parentSession, ownSession)
		if err != nil {
			if !current.waitReconnect() {
				return
			}
			continue
		}
		link := newEventLink(conn)
		current.mu.Lock()
		if current.stopped() {
			current.mu.Unlock()
			link.close()
			return
		}
		current.link = link
		current.mu.Unlock()

		rd := bufio.NewReader(conn)
		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				break
			}
			var frame bridgeWireEvent
			if json.Unmarshal(line, &frame) != nil {
				break // a malformed stream cannot safely be resynchronized
			}
			if frame.Event == nil || frame.Event.Channel == "" {
				continue
			}
			// Reuse the control callback's event operation, but without a reply or acknowledgement. A bus refusal drops
			// this event and leaves the stream in step for the next one.
			_ = apply("event", map[string]any{"channel": frame.Event.Channel, "data": frame.Event.Data})
		}
		link.close()
		current.mu.Lock()
		if current.link == link {
			current.link = nil
		}
		current.mu.Unlock()
		if !current.waitReconnect() {
			return
		}
	}
}

// serveEvents runs the parent end of one child's persistent event connection. The same socket carries queued events
// down to the child while this loop reads events up; closing it forgets only the registration that is still current.
func (l *parentLink) serveEvents(conn net.Conn, rd *bufio.Reader, session string) {
	if session == "" {
		conn.Close()
		return
	}
	current := newEventLink(conn)
	l.mu.Lock()
	old := l.events[session]
	l.events[session] = current
	l.mu.Unlock()
	if old != nil {
		old.close()
	}
	defer func() {
		l.mu.Lock()
		if l.events[session] == current {
			delete(l.events, session)
		}
		l.mu.Unlock()
		current.close()
	}()

	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		var frame bridgeWireEvent
		if json.Unmarshal(line, &frame) != nil {
			return
		}
		if frame.Event == nil || frame.Event.Channel == "" {
			continue
		}
		_ = emitOnThisSession(frame.Event.Channel, frame.Event.Data)
	}
}

// bridgeToChildren unwraps and re-emits one contained event on every linked child's bus. Children attach and drop as
// runs come and go, so this decides by the event connections present now, independently of the control connections.
func bridgeToChildren(_ sdk.Context, data any) error {
	envelope, ok := unwrapEnvelope(data)
	if !ok {
		return nil
	}
	broadcastEventToChildren(envelope.Channel, envelope.Data)
	return nil
}

// broadcastEventToChildren serializes once, then offers the same immutable frame to each child's bounded queue. One
// slow or disconnected child cannot delay another, and broadcasting creates no per-child or per-event goroutines.
func broadcastEventToChildren(channel string, data any) {
	sessionLinkMu.Lock()
	l := sessionLink
	sessionLinkMu.Unlock()
	if l == nil {
		return
	}
	line, err := marshalBridgeEvent(channel, data)
	if err != nil {
		return
	}
	l.mu.Lock()
	links := make([]*eventLink, 0, len(l.events))
	for _, link := range l.events {
		links = append(links, link)
	}
	l.mu.Unlock()
	for _, link := range links {
		link.offer(line)
	}
}

var (
	bridgeEmitterMu sync.Mutex
	bridgeEmitter   func(channel string, data any) error
)

// setBridgeEmitter binds this session's bus as the target of the events children push up the link, or clears it when
// the session ends. An event arriving with no emitter is dropped, like every other bridge delivery failure.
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

// closeChildEventLink releases this session's upstream/downstream event connection. The control link's lifecycle
// calls it on both replacement and shutdown so a persistent connection cannot outlive its session.
func closeChildEventLink() {
	childEventLinkMu.Lock()
	current := childEvents
	childEvents = map[string]*childEventLink{}
	childEventLinkMu.Unlock()
	for _, link := range current {
		link.close()
	}
}
