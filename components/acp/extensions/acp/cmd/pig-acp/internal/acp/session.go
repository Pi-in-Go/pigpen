package acp

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/pigpen/acp/cmd/pig-acp/internal/pirpc"
)

// This file ports src/acp/session.ts of pi-acp: one ACP session bound to one pig RPC child, the
// translation of pig events into `session/update` notifications, the turn queue, and the mapping
// of extension dialogs onto `session/request_permission`.

// SessionOptions create a Session (PiAcpSession's constructor arguments).
type SessionOptions struct {
	SessionID  string
	Cwd        string
	McpServers []any
	Proc       Proc
	Conn       Conn
	// AutoTitle names a new session from its first prompt.
	AutoTitle bool
	// Unannounced holds session/update notifications until Announce is called. The agent's
	// SessionManager creates sessions unannounced, because clients ignore updates for a session
	// id they have not seen yet; direct construction (tests) is announced by default.
	Unannounced bool
}

const (
	choiceOptionPrefix = "choice-"
)

var extensionUIRawInputKeys = []string{"title", "message", "options", "placeholder", "prefill"}

var declineOptionName = regexp.MustCompile(`(?i)^\s*(?:no|deny|denied|reject|decline|cancel|abort|refuse|disallow|block|not now)\b`)
var negatedApprovalOptionName = regexp.MustCompile(`(?i)^\s*(?:do not|don't|don’t|never)\s+(?:allow|approve|accept|run|proceed|continue)\b`)

func toPermissionOptionKind(name string) string {
	if declineOptionName.MatchString(name) || negatedApprovalOptionName.MatchString(name) {
		return "reject_once"
	}
	return "allow_once"
}

// serial runs functions one at a time, in the order they were submitted, without ever blocking
// the submitter. It is the Go form of a promise chain (lastEmit in the original).
type serial struct {
	mu   sync.Mutex
	cond *sync.Cond
	q    []func()
	busy bool
}

func newSerial() *serial {
	s := &serial{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *serial) do(fn func()) {
	s.mu.Lock()
	s.q = append(s.q, fn)
	if !s.busy {
		s.busy = true
		go s.run()
	}
	s.mu.Unlock()
}

func (s *serial) run() {
	for {
		s.mu.Lock()
		if len(s.q) == 0 {
			s.busy = false
			s.cond.Broadcast()
			s.mu.Unlock()
			return
		}
		fn := s.q[0]
		s.q = s.q[1:]
		s.mu.Unlock()
		fn()
	}
}

// wait blocks until everything submitted so far has run.
func (s *serial) wait() {
	s.mu.Lock()
	for s.busy || len(s.q) > 0 {
		s.cond.Wait()
	}
	s.mu.Unlock()
}

type queuedTurn struct {
	message string
	images  []Image
	title   *string
	result  chan TurnResult
}

type pendingTurn struct {
	modelStarted     bool
	title            *string
	piSettled        bool
	err              error
	completionReason StopReason
	result           chan TurnResult
}

type heldUpdate struct {
	update        Update
	customMessage any
	hasCustom     bool
}

type deltaBuf struct {
	kind string
	text string
}

type usageReq struct {
	version int
	done    chan struct{}
}

type fileSnapshot struct {
	path    string
	oldText *string
}

// Session is one ACP session bound to one pig child.
type Session struct {
	id         string
	cwd        string
	mcpServers []any
	proc       Proc
	conn       Conn

	emitQ  *serial // session/update notifications, in order
	titleQ *serial // title updates (set_session_name/get_state), in order

	mu                  sync.Mutex
	unsubEvents         func()
	unsubExit           func()
	startupInfo         *string
	startupSent         bool
	announced           bool
	announcedCh         chan struct{}
	announcedClosed     bool
	heldUpdates         []heldUpdate
	cancelRequested     bool
	cancelCount         int
	pending             *pendingTurn
	queue               []*queuedTurn
	untrackedRun        bool
	steers              map[chan struct{}]struct{}
	disposed            bool
	terminalError       error
	initialTitlePending bool
	lastTitleSet        bool
	lastTitle           *string

	currentToolCalls        map[string]string // pending | in_progress
	toolCallsAwaitingOutput map[string]bool
	toolCallsHeldByDialog   map[string]bool
	openExtensionDialogs    int
	fileSnapshots           map[string]fileSnapshot
	fileMutation            map[string]bool
	bashToolCalls           map[string]bool
	bashOutputSnapshots     map[string]string
	emitQueueDepth          int
	deliveryLatencyMs       float64
	hasDeliveryLatency      bool
	deltaBuffer             *deltaBuf
	deltaTimerActive        bool
	deltaTimerGen           int
	answerHoldMs            int
	messageHasThinking      bool
	answerShown             bool
	heldAnswer              string
	heldAnswerIndex         *int
	heldAnswerSince         time.Time
	answerTimerActive       bool
	answerTimerGen          int
	lastUsageKey            string
	hasLastUsage            bool
	usageRequestsRunning    bool
	usageWaiters            []chan struct{}
	usageVersion            int
	currentUsageRequest     *usageReq
}

// NewSession subscribes to the child's events and returns the session.
func NewSession(opts SessionOptions) *Session {
	s := &Session{
		id: opts.SessionID, cwd: opts.Cwd, mcpServers: opts.McpServers, proc: opts.Proc, conn: opts.Conn,
		emitQ: newSerial(), titleQ: newSerial(),
		announced: !opts.Unannounced, announcedCh: make(chan struct{}),
		initialTitlePending:     opts.AutoTitle,
		currentToolCalls:        map[string]string{},
		toolCallsAwaitingOutput: map[string]bool{},
		toolCallsHeldByDialog:   map[string]bool{},
		fileSnapshots:           map[string]fileSnapshot{},
		fileMutation:            map[string]bool{},
		bashToolCalls:           map[string]bool{},
		bashOutputSnapshots:     map[string]string{},
		steers:                  map[chan struct{}]struct{}{},
		answerHoldMs:            answerHoldMsFromEnv(),
	}
	if s.announced {
		s.announcedClosed = true
		close(s.announcedCh)
	}
	s.unsubEvents = s.proc.OnEvent(s.handlePiEvent)
	s.unsubExit = s.proc.OnExit(func(err error) { s.fail(err) })
	return s
}

// ID is the ACP session id.
func (s *Session) ID() string { return s.id }

// Cwd is the session working directory.
func (s *Session) Cwd() string { return s.cwd }

// Proc is the pig child.
func (s *Session) Proc() Proc { return s.proc }

// IsClosed reports whether the session was closed or its pig process exited.
func (s *Session) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disposed || s.terminalError != nil
}

// IsRunning reports whether pig is running a turn (ours or one it started on its own) that has not
// settled, and cancellation has not been requested.
func (s *Session) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelRequested {
		return false
	}
	return s.untrackedRun || (s.pending != nil && !s.pending.piSettled)
}

// SetStartupInfo records the startup text to send once.
func (s *Session) SetStartupInfo(text string) {
	s.mu.Lock()
	s.startupInfo = &text
	s.startupSent = false
	s.mu.Unlock()
}

// SendStartupInfoIfPending sends the startup text if it was not sent yet. Some clients render
// agent messages only once their UI is ready, so the agent calls this shortly after session/new.
func (s *Session) SendStartupInfoIfPending() {
	s.mu.Lock()
	if s.startupSent || s.startupInfo == nil || *s.startupInfo == "" {
		s.mu.Unlock()
		return
	}
	s.startupSent = true
	text := *s.startupInfo
	s.mu.Unlock()
	s.emit(textChunk("agent_message_chunk", text))
}

func textChunk(kind, text string) Update {
	return Update{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": text}}
}

func queueInfo(depth int, running bool) Update {
	return Update{"sessionUpdate": "session_info_update", "_meta": map[string]any{"piAcp": map[string]any{"queueDepth": depth, "running": running}}}
}

func (s *Session) resolveAnnouncedLocked() {
	if !s.announcedClosed {
		s.announcedClosed = true
		close(s.announcedCh)
	}
}

// Announce sends the startup info and any updates held since the session started. Clients ignore
// updates for a session they don't know yet, so pig's early output waits for the session/new or
// session/load response. Extension messages the replayed history already showed are not sent again.
func (s *Session) Announce(replayedHistory []any) {
	s.mu.Lock()
	if s.announced {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.flushDeltaBuffer()
	s.mu.Lock()
	if s.announced {
		s.mu.Unlock()
		return
	}
	s.announced = true
	s.resolveAnnouncedLocked()
	s.mu.Unlock()
	s.SendStartupInfoIfPending()

	replayed := append([]any(nil), replayedHistory...)
	s.mu.Lock()
	held := s.heldUpdates
	s.heldUpdates = nil
	s.mu.Unlock()
	for _, h := range held {
		saved := -1
		if h.hasCustom {
			for i, m := range replayed {
				if IsSavedCustomMessage(m, h.customMessage) {
					saved = i
					break
				}
			}
		}
		if saved == -1 {
			s.emitImmediate(h.update, h.customMessage)
		} else {
			replayed = append(replayed[:saved], replayed[saved+1:]...)
		}
	}
}

// Prompt starts a turn now, or queues it behind the running one. The channel yields once.
func (s *Session) Prompt(message string, images []Image, title *string) <-chan TurnResult {
	out := make(chan TurnResult, 1)
	s.mu.Lock()
	term := s.terminalError
	disposed := s.disposed
	announced := s.announced
	if term != nil {
		s.mu.Unlock()
		out <- TurnResult{Err: term}
		return out
	}
	if disposed {
		s.mu.Unlock()
		out <- TurnResult{Err: ErrInvalidParams(nil, "Session is closed: "+s.id)}
		return out
	}
	if !announced {
		cc := s.cancelCount
		ch := s.announcedCh
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
		term = s.terminalError
		disposed = s.disposed
		if term != nil {
			s.mu.Unlock()
			out <- TurnResult{Err: term}
			return out
		}
		if disposed {
			s.mu.Unlock()
			out <- TurnResult{Err: ErrInvalidParams(nil, "Session is closed: "+s.id)}
			return out
		}
		if s.cancelCount != cc {
			s.mu.Unlock()
			out <- TurnResult{Reason: StopCancelled}
			return out
		}
		s.mu.Unlock()
	} else {
		s.mu.Unlock()
	}
	t := &queuedTurn{message: message, images: images, title: title, result: out}
	s.mu.Lock()
	if s.pending != nil || s.untrackedRun {
		s.queue = append(s.queue, t)
		depth := len(s.queue)
		s.mu.Unlock()
		s.emit(textChunk("agent_message_chunk", fmt.Sprintf("Queued message (position %d).", depth)))
		s.emit(queueInfo(depth, true))
		return out
	}
	s.mu.Unlock()
	s.startTurn(t)
	return out
}

// Steer injects a message into the running turn. Callers must check IsRunning first.
func (s *Session) Steer(message string, images []Image) error {
	ch := make(chan struct{})
	s.mu.Lock()
	if s.steers == nil {
		s.steers = map[chan struct{}]struct{}{}
	}
	s.steers[ch] = struct{}{}
	s.mu.Unlock()
	err := s.proc.Steer(message, images)
	s.mu.Lock()
	delete(s.steers, ch)
	s.mu.Unlock()
	close(ch)
	return err
}

// Cancel aborts the running turn and clears the queue.
func (s *Session) Cancel() error {
	s.mu.Lock()
	s.cancelRequested = true
	s.cancelCount++
	var queued []*queuedTurn
	if len(s.queue) > 0 {
		queued = s.queue
		s.queue = nil
	}
	running := s.pending != nil || s.untrackedRun
	steers := make([]chan struct{}, 0, len(s.steers))
	for ch := range s.steers {
		steers = append(steers, ch)
	}
	s.mu.Unlock()
	for _, t := range queued {
		t.result <- TurnResult{Reason: StopCancelled}
	}
	if len(queued) > 0 {
		s.emit(textChunk("agent_message_chunk", "Cleared queued prompts."))
		s.emit(queueInfo(0, running))
	}
	// pig keeps queued steering messages across an abort and delivers them with the next prompt.
	// Not awaited before abort, so a new prompt can't slip in between and be aborted. pig handles
	// commands concurrently, so steers it hasn't queued yet must finish first or clear_queue misses them.
	var clearDone chan struct{}
	if len(steers) > 0 {
		clearDone = make(chan struct{})
		go func() {
			for _, ch := range steers {
				<-ch
			}
			_ = s.proc.ClearQueue()
			close(clearDone)
		}()
	} else if running {
		if starter, ok := s.proc.(interface{ StartClearQueue() <-chan error }); ok {
			// Send clear_queue before abort, without waiting for its response first.
			cleared := starter.StartClearQueue()
			clearDone = make(chan struct{})
			go func() {
				<-cleared
				close(clearDone)
			}()
		} else {
			clearDone = make(chan struct{})
			go func() {
				_ = s.proc.ClearQueue()
				close(clearDone)
			}()
		}
	}
	abortErr := s.proc.Abort()
	if clearDone != nil {
		<-clearDone
	}
	return abortErr
}

// WasCancelRequested reports whether the running turn was cancelled.
func (s *Session) WasCancelRequested() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelRequested
}

func (s *Session) emit(update Update) { s.emitWithMessage(update, nil) }

func (s *Session) emitWithMessage(update Update, customMessage any) {
	s.emitWithMessageFlag(update, customMessage, true)
}

func (s *Session) emitWithMessageFlag(update Update, customMessage any, hasCustom bool) {
	// Structured events are ordering boundaries: flush model text before them.
	s.flushDeltaBuffer()
	s.emitImmediateWithFlag(update, customMessage, hasCustom)
}

func (s *Session) emitImmediate(update Update, customMessage any) {
	s.emitImmediateWithFlag(update, customMessage, customMessage != nil)
}

func (s *Session) emitImmediateWithFlag(update Update, customMessage any, hasCustom bool) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	if !s.announced {
		s.heldUpdates = append(s.heldUpdates, heldUpdate{update: update, customMessage: customMessage, hasCustom: hasCustom})
		s.mu.Unlock()
		return
	}
	s.emitQueueDepth++
	s.mu.Unlock()
	s.emitQ.do(func() {
		defer func() {
			s.mu.Lock()
			if s.emitQueueDepth > 0 {
				s.emitQueueDepth--
			}
			s.mu.Unlock()
		}()
		s.mu.Lock()
		disposed := s.disposed
		s.mu.Unlock()
		if disposed {
			return
		}
		start := time.Now()
		_ = s.conn.SessionUpdate(s.id, update)
		elapsed := float64(time.Since(start).Milliseconds())
		s.mu.Lock()
		if !s.hasDeliveryLatency {
			s.deliveryLatencyMs = elapsed
			s.hasDeliveryLatency = true
		} else {
			s.deliveryLatencyMs = s.deliveryLatencyMs*0.75 + elapsed*0.25
		}
		s.mu.Unlock()
	})
}

func (s *Session) flushEmits() {
	s.flushDeltaBuffer()
	s.emitQ.wait()
}

func (s *Session) deltaFlushDelayMs() time.Duration {
	s.mu.Lock()
	depth := s.emitQueueDepth
	latency := s.deliveryLatencyMs
	s.mu.Unlock()
	pressure := depth
	if p := int(math.Ceil(latency / 20)); p > pressure {
		pressure = p
	}
	if pressure < 1 {
		pressure = 1
	}
	ms := 100 * pressure
	if ms > 250 {
		ms = 250
	}
	return time.Duration(ms) * time.Millisecond
}

func (s *Session) flushDeltaBuffer() {
	s.mu.Lock()
	s.deltaTimerGen++
	s.deltaTimerActive = false
	buf := s.deltaBuffer
	s.deltaBuffer = nil
	s.mu.Unlock()
	if buf == nil {
		return
	}
	s.emitImmediate(Update{"sessionUpdate": buf.kind, "content": map[string]any{"type": "text", "text": buf.text}}, nil)
}

func (s *Session) scheduleDeltaFlush() {
	s.mu.Lock()
	if s.deltaTimerActive {
		s.mu.Unlock()
		return
	}
	s.deltaTimerActive = true
	s.deltaTimerGen++
	gen := s.deltaTimerGen
	s.mu.Unlock()
	time.AfterFunc(s.deltaFlushDelayMs(), func() {
		s.mu.Lock()
		if s.deltaTimerGen != gen {
			s.mu.Unlock()
			return
		}
		s.deltaTimerActive = false
		buf := s.deltaBuffer
		s.deltaBuffer = nil
		s.mu.Unlock()
		if buf != nil {
			s.emitImmediate(Update{"sessionUpdate": buf.kind, "content": map[string]any{"type": "text", "text": buf.text}}, nil)
		}
	})
}

func (s *Session) emitDelta(kind, text string) {
	if text == "" {
		return
	}
	s.mu.Lock()
	if s.deltaBuffer != nil && s.deltaBuffer.kind != kind {
		s.mu.Unlock()
		s.flushDeltaBuffer()
		s.mu.Lock()
	}
	if s.deltaBuffer == nil && !s.deltaTimerActive && s.emitQueueDepth == 0 {
		s.mu.Unlock()
		s.emitImmediate(textChunk(kind, text), nil)
		s.scheduleDeltaFlush()
		return
	}
	if s.deltaBuffer == nil {
		s.deltaBuffer = &deltaBuf{kind: kind}
	}
	s.deltaBuffer.text += text
	if len(s.deltaBuffer.text) >= 16*1024 {
		s.mu.Unlock()
		s.flushDeltaBuffer()
		return
	}
	active := s.deltaTimerActive
	s.mu.Unlock()
	if !active {
		s.scheduleDeltaFlush()
	}
}

// ---- thinking hold ----

// answerHoldMsFromEnv reads PI_ACP_THINK_HOLD_MS: how long to hold answer text for late
// reasoning; 0 disables the hold. Invalid or negative values use 200 ms.
func answerHoldMsFromEnv() int {
	raw := jsTrim(os.Getenv("PI_ACP_THINK_HOLD_MS"))
	if raw == "" {
		return 200
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 200
	}
	const max = 1<<31 - 1
	if f > float64(max) {
		f = float64(max)
	}
	return int(f)
}

func (s *Session) releaseAnswer() {
	s.mu.Lock()
	s.answerTimerGen++
	s.answerTimerActive = false
	s.heldAnswerIndex = nil
	text := s.heldAnswer
	s.heldAnswer = ""
	if text != "" {
		s.answerShown = true
	}
	s.mu.Unlock()
	if text != "" {
		s.emit(textChunk("agent_message_chunk", text))
	}
}

func (s *Session) holdAnswer() {
	s.mu.Lock()
	hold := s.answerHoldMs
	left := s.heldAnswerSince.Add(time.Duration(5*hold) * time.Millisecond).Sub(time.Now())
	if left < 0 {
		left = 0
	}
	d := time.Duration(hold) * time.Millisecond
	if left < d {
		d = left
	}
	s.answerTimerActive = true
	s.answerTimerGen++
	gen := s.answerTimerGen
	s.mu.Unlock()
	time.AfterFunc(d, func() {
		s.mu.Lock()
		if s.answerTimerGen != gen {
			s.mu.Unlock()
			return
		}
		s.answerTimerActive = false
		s.mu.Unlock()
		s.releaseAnswer()
	})
}

func contentIndexOf(ame map[string]any) (int, bool) {
	if n, ok := asNumber(ame["contentIndex"]); ok {
		return int(n), true
	}
	return 0, false
}

// ---- usage ----

// toUsageUpdate maps stats.contextUsage to a usage_update, or nil when pig reports no trustworthy
// token count (tokens null right after compaction) or unusable numbers. The session's cumulative
// cost (USD) is included when it is a positive finite number; zero (e.g. unpriced local models) is omitted.
func toUsageUpdate(stats SessionStats) Update {
	cu := asObject(stats["contextUsage"])
	used, ok1 := safeInteger(cu["tokens"])
	size, ok2 := safeInteger(cu["contextWindow"])
	if !ok1 || used < 0 || !ok2 || size <= 0 {
		return nil
	}
	u := Update{"sessionUpdate": "usage_update", "used": used, "size": size}
	if cost, ok := asNumber(stats["cost"]); ok && !math.IsNaN(cost) && !math.IsInf(cost, 0) && cost > 0 {
		u["cost"] = map[string]any{"amount": cost, "currency": "USD"}
	}
	return u
}

func safeInteger(v any) (int64, bool) {
	f, ok := asNumber(v)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 9007199254740991 {
		return 0, false
	}
	return int64(f), true
}

func waitAtMost(ch <-chan struct{}, d time.Duration) {
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(d):
	}
}

// PublishContextUsage sends a usage_update from get_session_stats and flushes updates. It never
// fails or delays the turn beyond the stats timeout: context usage is auxiliary.
func (s *Session) PublishContextUsage() {
	s.mu.Lock()
	s.usageVersion++
	s.hasLastUsage = false
	s.mu.Unlock()
	waitAtMost(s.refreshContextUsage(), SessionStatsTimeoutMs*time.Millisecond)
	s.flushEmits()
}

// refreshContextUsage fetches fresh stats and publishes them if they changed. Callers share the
// request in flight if no message ended since it started, and otherwise the next one.
func (s *Session) refreshContextUsage() <-chan struct{} {
	s.mu.Lock()
	if cur := s.currentUsageRequest; cur != nil && cur.version == s.usageVersion {
		s.mu.Unlock()
		return cur.done
	}
	done := make(chan struct{})
	s.usageWaiters = append(s.usageWaiters, done)
	if !s.usageRequestsRunning {
		s.usageRequestsRunning = true
		go s.runUsageRequests()
	}
	s.mu.Unlock()
	return done
}

func (s *Session) runUsageRequests() {
	for {
		s.mu.Lock()
		if len(s.usageWaiters) == 0 {
			s.usageRequestsRunning = false
			s.mu.Unlock()
			return
		}
		waiters := s.usageWaiters
		s.usageWaiters = nil
		skip := s.disposed || s.terminalError != nil
		if !skip {
			ver := s.usageVersion
			done := make(chan struct{})
			s.currentUsageRequest = &usageReq{version: ver, done: done}
			s.mu.Unlock()
			s.publishUsageIfChanged()
			close(done)
			s.mu.Lock()
			s.currentUsageRequest = nil
			s.mu.Unlock()
		} else {
			s.mu.Unlock()
		}
		for _, w := range waiters {
			close(w)
		}
	}
}

func (s *Session) publishUsageIfChanged() {
	stats, err := s.proc.GetSessionStats(SessionStatsTimeoutMs)
	if err != nil {
		return
	}
	update := toUsageUpdate(stats)
	if update == nil {
		return
	}
	b, _ := json.Marshal(update)
	key := string(b)
	s.mu.Lock()
	if s.hasLastUsage && s.lastUsageKey == key {
		s.mu.Unlock()
		return
	}
	s.lastUsageKey = key
	s.hasLastUsage = true
	s.mu.Unlock()
	s.emit(update)
}

// ---- lifecycle ----

// Dispose closes the session: pending and queued turns end as cancelled and the child is stopped.
func (s *Session) Dispose() {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.disposed = true
	s.cancelRequested = true
	unsubE, unsubX := s.unsubEvents, s.unsubExit
	s.mu.Unlock()
	if unsubE != nil {
		unsubE()
	}
	if unsubX != nil {
		unsubX()
	}
	s.settleTurns(nil)
	s.proc.Dispose()
}

func (s *Session) settleTurns(err error) {
	s.mu.Lock()
	s.resolveAnnouncedLocked()
	s.mu.Unlock()
	s.releaseAnswer()
	s.mu.Lock()
	var chans []chan TurnResult
	if s.pending != nil {
		chans = append(chans, s.pending.result)
	}
	s.pending = nil
	queued := s.queue
	s.queue = nil
	for _, t := range queued {
		chans = append(chans, t.result)
	}
	s.untrackedRun = false
	s.mu.Unlock()
	s.emit(queueInfo(0, false))
	s.flushEmits()
	for _, ch := range chans {
		if err != nil {
			ch <- TurnResult{Err: err}
		} else {
			ch <- TurnResult{Reason: StopCancelled}
		}
	}
}

func (s *Session) setPendingError(err error) {
	s.mu.Lock()
	if s.pending != nil && !s.pending.piSettled {
		s.pending.err = err
	}
	s.mu.Unlock()
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.disposed || s.terminalError != nil {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.failUnfinishedToolCalls()
	re := ToPromptError(err)
	s.mu.Lock()
	if s.disposed || s.terminalError != nil {
		s.mu.Unlock()
		return
	}
	s.terminalError = re
	cancelled := s.cancelRequested
	s.mu.Unlock()
	if cancelled {
		s.settleTurns(nil)
	} else {
		s.settleTurns(re)
	}
}

func (s *Session) settleTurnGuarded(turn *pendingTurn, handled bool) {
	go func() {
		if err := s.settleTurn(turn, handled); err != nil {
			s.fail(err)
		}
	}()
}

func (s *Session) settleTurn(turn *pendingTurn, handled bool) error {
	s.mu.Lock()
	if s.pending != turn || (handled && turn.modelStarted) {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	// Deliver pig events and context usage before settling the ACP request. A refresh may already
	// be in flight, so bound the whole wait rather than each request.
	s.releaseAnswer()
	waitAtMost(s.refreshContextUsage(), SessionStatsTimeoutMs*time.Millisecond)
	s.flushEmits()
	s.mu.Lock()
	if s.disposed || s.terminalError != nil || s.pending != turn || (handled && turn.modelStarted) {
		s.mu.Unlock()
		return nil
	}
	if !s.cancelRequested && turn.err != nil {
		err := turn.err
		s.mu.Unlock()
		s.settleTurns(err)
		return nil
	}
	reason := turn.completionReason
	if s.cancelRequested {
		reason = StopCancelled
	}
	s.pending = nil
	untracked := s.untrackedRun
	var next *queuedTurn
	if !untracked && len(s.queue) > 0 {
		next, s.queue = s.queue[0], s.queue[1:]
	}
	s.mu.Unlock()
	if next == nil && !untracked {
		// The idle notice goes out before the response, so a client that stops listening at the
		// response has seen the whole turn.
		s.emit(queueInfo(0, false))
		s.flushEmits()
	} else if untracked {
		// A run pig started while this turn settled (e.g. from an agent_settled hook) goes first.
	}
	turn.result <- TurnResult{Reason: reason}
	if next != nil {
		s.emit(textChunk("agent_message_chunk", fmt.Sprintf("Starting queued message. (%d remaining)", len(s.queue))))
		s.startTurn(next)
	}
	return nil
}

func (s *Session) startNextQueuedTurn() {
	s.mu.Lock()
	var next *queuedTurn
	if len(s.queue) > 0 {
		next, s.queue = s.queue[0], s.queue[1:]
	}
	remaining := len(s.queue)
	s.mu.Unlock()
	if next != nil {
		s.emit(textChunk("agent_message_chunk", fmt.Sprintf("Starting queued message. (%d remaining)", remaining)))
		s.startTurn(next)
	} else {
		s.emit(queueInfo(0, false))
	}
}

func (s *Session) startTurn(t *queuedTurn) {
	s.mu.Lock()
	s.cancelRequested = false
	turn := &pendingTurn{title: t.title, completionReason: StopEndTurn, result: t.result}
	s.pending = turn
	depth := len(s.queue)
	s.mu.Unlock()
	go s.maybeAutoTitle(t.title)

	// Publish queue depth (0 because we're starting the turn now).
	s.emit(queueInfo(depth, true))

	// Completion is normally determined by pig events, not the RPC response: retry, compaction or
	// queued continuations may emit several agent_end events before agent_settled. Input handled
	// without model work emits no agent_settled.
	go func() {
		disp, err := s.proc.Prompt(t.message, t.images)
		if err == nil {
			if disp == "handled" {
				s.settleTurnGuarded(turn, true)
			}
			return
		}
		s.mu.Lock()
		if s.disposed || s.terminalError != nil || s.pending != turn {
			s.mu.Unlock()
			return
		}
		cancelled := s.cancelRequested
		s.mu.Unlock()
		if cancelled {
			s.settleTurns(nil)
		} else {
			s.settleTurns(ToPromptError(err))
		}
	}()
}

// ---- titles ----

func sameTitle(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func copyPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func (s *Session) enqueueTitleUpdate(fn func() error) error {
	ch := make(chan error, 1)
	s.titleQ.do(func() { ch <- fn() })
	return <-ch
}

// SetSessionName renames the session in pig and publishes the new title.
func (s *Session) SetSessionName(name string) error {
	return s.enqueueTitleUpdate(func() error {
		if err := s.proc.SetSessionName(name); err != nil {
			return err
		}
		now := nowISO()
		s.PublishTitle(&name, &now)
		return nil
	})
}

// PublishTitle sends a session_info_update carrying the title (nil clears it). Duplicate titles
// are not sent again.
func (s *Session) PublishTitle(title *string, updatedAt *string) {
	s.mu.Lock()
	if s.lastTitleSet && sameTitle(s.lastTitle, title) {
		s.mu.Unlock()
		return
	}
	s.lastTitle = copyPtr(title)
	s.lastTitleSet = true
	s.mu.Unlock()
	u := Update{"sessionUpdate": "session_info_update", "title": nil}
	if title != nil {
		u["title"] = *title
	}
	if updatedAt != nil && *updatedAt != "" {
		u["updatedAt"] = *updatedAt
	}
	s.emit(u)
}

func (s *Session) maybeAutoTitle(title *string) {
	s.mu.Lock()
	if !s.initialTitlePending || title == nil {
		s.mu.Unlock()
		return
	}
	s.initialTitlePending = false
	s.mu.Unlock()
	go func() {
		_ = s.enqueueTitleUpdate(func() error {
			state, err := s.proc.GetState()
			if err != nil {
				return err
			}
			current := ""
			if v, ok := state["sessionName"].(string); ok {
				current = jsTrim(v)
			}
			if current != "" {
				now := nowISO()
				s.PublishTitle(&current, &now)
				return nil
			}
			s.mu.Lock()
			published := s.lastTitleSet && s.lastTitle != nil
			s.mu.Unlock()
			if published {
				return nil
			}
			if err := s.proc.SetSessionName(*title); err != nil {
				return err
			}
			now := nowISO()
			s.PublishTitle(title, &now)
			return nil
		})
	}()
}

// ---- tool helpers (module-level functions of the original) ----

func findUniqueLineNumber(text, needle string) (int, bool) {
	if needle == "" {
		return 0, false
	}
	first := strings.Index(text, needle)
	if first < 0 {
		return 0, false
	}
	if strings.Contains(text[first+len(needle):], needle) {
		return 0, false
	}
	return strings.Count(text[:first], "\n") + 1, true
}

func getToolPath(args any) (string, bool) {
	rec := asObject(args)
	if p, ok := rec["path"].(string); ok {
		return p, true
	}
	if p, ok := rec["file_path"].(string); ok {
		return p, true
	}
	return "", false
}

type parsedEdit struct{ oldText, newText string }

func editsOf(args any) []any {
	rec := asObject(args)
	edits := rec["edits"]
	if s, ok := edits.(string); ok {
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) != nil {
			return nil
		}
		edits = parsed
	}
	arr, _ := edits.([]any)
	return arr
}

func getEditOldTexts(args any) []string {
	rec := asObject(args)
	var olds []string
	add := func(s string) {
		for _, o := range olds {
			if o == s {
				return
			}
		}
		olds = append(olds, s)
	}
	if o, ok := rec["oldText"].(string); ok {
		if _, ok := rec["newText"].(string); ok {
			olds = append(olds, o)
		}
	}
	for _, e := range editsOf(args) {
		m := asObject(e)
		if o, ok := m["oldText"].(string); ok {
			if _, ok := m["newText"].(string); ok {
				olds = append(olds, o)
			}
		}
	}
	if o, ok := rec["oldText"].(string); ok {
		add(o)
	}
	for _, e := range editsOf(args) {
		if o, ok := asObject(e)["oldText"].(string); ok {
			add(o)
		}
	}
	return olds
}

func resolvePath(cwd, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(cwd, p)
}

// toToolCallLocations maps a tool's path argument to an ACP location. read's offset is 1-based,
// as is ACP's line.
func toToolCallLocations(toolName string, args any, cwd string, line int) []map[string]any {
	path, ok := getToolPath(args)
	if !ok || path == "" {
		return nil
	}
	if toolName == "read" {
		if offset, ok := asNumber(asObject(args)["offset"]); ok && offset == math.Trunc(offset) && offset > 0 && offset <= 9007199254740991 {
			line = int(offset)
		}
	}
	loc := map[string]any{"path": resolvePath(cwd, path)}
	if line > 0 {
		loc["line"] = line
	}
	return []map[string]any{loc}
}

func toToolKind(name string) string {
	switch name {
	case "read":
		return "read"
	case "write", "edit":
		return "edit"
	case "bash":
		return "execute"
	}
	return "other"
}

// set adds key to m unless v is nil (a JS `undefined`, dropped by JSON.stringify).
func set(m Update, key string, v any) {
	switch x := v.(type) {
	case nil:
		return
	case []map[string]any:
		if x == nil {
			return
		}
	case []any:
		if x == nil {
			return
		}
	}
	m[key] = v
}

func (s *Session) emitBashToolCall(kind, id, toolName string, args any, status string, locations []map[string]any, includeTerminal bool) {
	s.mu.Lock()
	s.bashToolCalls[id] = true
	s.mu.Unlock()
	title := toolName
	if c, ok := BashCommand(args); ok {
		title = c
	}
	u := Update{"sessionUpdate": kind, "toolCallId": id, "title": title, "kind": "execute", "status": status}
	set(u, "locations", locations)
	if includeTerminal {
		u["content"] = BashTerminalContent(id)
		u["_meta"] = BashTerminalInfoMeta(id, s.cwd)
	}
	s.emit(u)
}

func (s *Session) emitBashOutputUpdate(id, status string, result any, isError bool) {
	text := BashResultText(result)
	s.mu.Lock()
	previous := s.bashOutputSnapshots[id]
	s.bashOutputSnapshots[id] = text
	s.mu.Unlock()
	meta := map[string]any{}
	if delta := BashOutputDelta(previous, text); delta != "" {
		for k, v := range BashTerminalOutputMeta(id, delta) {
			meta[k] = v
		}
	}
	if status == "completed" || status == "failed" {
		for k, v := range BashTerminalExitMeta(id, BashExitCode(result, isError)) {
			meta[k] = v
		}
	}
	s.emit(Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status, "_meta": meta})
}

func (s *Session) cleanupToolCall(id string) {
	s.mu.Lock()
	delete(s.currentToolCalls, id)
	delete(s.toolCallsAwaitingOutput, id)
	delete(s.toolCallsHeldByDialog, id)
	delete(s.fileSnapshots, id)
	delete(s.fileMutation, id)
	delete(s.bashToolCalls, id)
	delete(s.bashOutputSnapshots, id)
	s.mu.Unlock()
}

// failUnfinishedToolCalls closes tool calls pi never executed (their stream was aborted or
// failed), which the client would otherwise keep showing as running.
func (s *Session) failUnfinishedToolCalls() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.currentToolCalls))
	for id := range s.currentToolCalls {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.emit(Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "failed"})
		s.cleanupToolCall(id)
	}
}

func (s *Session) setToolCallStatus(toolCallID, status string) {
	s.mu.Lock()
	s.currentToolCalls[toolCallID] = status
	s.mu.Unlock()
	s.emit(Update{"sessionUpdate": "tool_call_update", "toolCallId": toolCallID, "status": status})
}

// withToolCallsHeldForDialog shows started calls that have produced no output yet as pending while
// a dialog is open, since one of them is likely waiting on it. They resume as in_progress only on
// approval; after a decline pig ends the gated call, so it stays pending until then.
func (s *Session) withToolCallsHeldForDialog(run func() bool) {
	s.mu.Lock()
	s.openExtensionDialogs++
	var held []string
	for id := range s.toolCallsAwaitingOutput {
		if s.currentToolCalls[id] != "in_progress" {
			continue
		}
		s.toolCallsHeldByDialog[id] = true
		held = append(held, id)
	}
	s.mu.Unlock()
	for _, id := range held {
		s.setToolCallStatus(id, "pending")
	}

	approved := false
	func() {
		defer func() {
			s.mu.Lock()
			s.openExtensionDialogs--
			open := s.openExtensionDialogs
			var resume []string
			if approved && open == 0 {
				for id := range s.toolCallsHeldByDialog {
					if s.currentToolCalls[id] == "pending" {
						resume = append(resume, id)
					}
				}
			}
			if open == 0 {
				s.toolCallsHeldByDialog = map[string]bool{}
			}
			s.mu.Unlock()
			for _, id := range resume {
				s.setToolCallStatus(id, "in_progress")
			}
		}()
		approved = run()
	}()
}

func jsStr(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	return jsString(v)
}

func stringProp(source map[string]any, key string) string {
	if s, ok := source[key].(string); ok {
		return s
	}
	return ""
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (s *Session) handlePiEvent(ev Event) {
	s.mu.Lock()
	closed := s.disposed || s.terminalError != nil
	s.mu.Unlock()
	if closed {
		return
	}
	typ := jsStr(ev["type"], "")
	// Anything but a streaming delta ends the hold, so held text keeps its place in the stream.
	if typ != "message_update" {
		s.releaseAnswer()
	}
	switch typ {
	case "message_start":
		s.mu.Lock()
		s.messageHasThinking = false
		s.answerShown = false
		s.mu.Unlock()
	case "message_end":
		s.mu.Lock()
		s.usageVersion++
		s.mu.Unlock()
		go s.refreshContextUsage()
		msg := ev["message"]
		if custom := DisplayedCustomMessageText(msg); custom != "" {
			s.emitWithMessage(textChunk("agent_message_chunk", custom), msg)
		}
		m := asObject(msg)
		s.mu.Lock()
		pending := s.pending
		piSettled := pending != nil && pending.piSettled
		if pending == nil || piSettled || m == nil || m["role"] != "assistant" {
			s.mu.Unlock()
			return
		}
		reason := stringProp(m, "stopReason")
		if reason == "length" {
			pending.completionReason = StopMaxTokens
		} else {
			pending.completionReason = StopEndTurn
		}
		switch reason {
		case "error":
			pending.err = ToPromptError(errors.New(stringProp(m, "errorMessage")))
		case "aborted":
			s.cancelRequested = true
		default:
			if reason != "" {
				pending.err = nil
			}
		}
		s.mu.Unlock()
	case "session_info_changed":
		nameVal, has := ev["name"]
		now := nowISO()
		if !has {
			s.PublishTitle(nil, &now)
			break
		}
		if name, ok := nameVal.(string); ok {
			s.PublishTitle(&name, &now)
		}
	case "message_update":
		s.handleMessageUpdate(ev)
	case "tool_execution_start":
		s.handleToolStart(ev)
	case "tool_execution_update":
		s.handleToolUpdate(ev)
	case "tool_execution_end":
		s.handleToolEnd(ev)
	case "extension_error":
		source := stringProp(ev, "extensionPath")
		if source == "" {
			source = "unknown"
		}
		errText := stringProp(ev, "error")
		if errText == "" {
			errText = "unknown error"
		}
		var text string
		switch ev["event"] {
		case "command":
			text = "/" + strings.TrimPrefix(source, "command:") + " failed: " + errText
		case "skill_expansion":
			text = "Skill \"" + source + "\" could not be loaded: " + errText
		default:
			text = "Extension \"" + source + "\" error: " + errText
		}
		u := textChunk("agent_message_chunk", "\n\n"+text+"\n\n")
		u["_meta"] = map[string]any{"piAcp": map[string]any{"notify": map[string]any{"level": "error"}}}
		s.emit(u)
	case "extension_ui_request":
		run := func() {
			if err := s.handleExtensionUIRequest(ev); err != nil {
				if id := stringProp(ev, "id"); id != "" {
					_ = s.proc.SendExtensionUIResponse(map[string]any{"id": id, "cancelled": true})
				}
			}
		}
		if method := stringProp(ev, "method"); method == "select" || method == "confirm" {
			go run()
		} else {
			run()
		}
	case "auto_retry_start":
		s.emit(textChunk("agent_message_chunk", formatAutoRetryMessage(ev)))
	case "auto_retry_end":
		if success, ok := ev["success"].(bool); ok && !success {
			s.mu.Lock()
			if s.pending != nil {
				reason := jsTrim(stringProp(ev, "finalError"))
				var base *RequestError
				if reason != "" {
					base = ToPromptError(errors.New(reason))
				} else if s.pending.err != nil {
					base = ToPromptError(s.pending.err)
				} else {
					base = ToPromptError(errors.New(""))
				}
				if n, ok := asNumber(ev["attempt"]); ok && n == math.Trunc(n) && n >= 1 && n <= 9007199254740991 {
					attempt := int(n)
					word := "retries"
					if attempt == 1 {
						word = "retry"
					}
					base = &RequestError{Code: base.Code, Message: fmt.Sprintf("%s (after %d %s)", base.Message, attempt, word), Data: base.Data}
				}
				s.pending.err = base
			}
			s.mu.Unlock()
			break
		}
		if success, ok := ev["success"].(bool); !ok || !success {
			break
		}
		s.emit(textChunk("agent_message_chunk", "Retry finished, resuming."))
	case "compaction_start", "auto_compaction_start":
		if ev["reason"] == "manual" {
			break
		}
		s.emit(textChunk("agent_message_chunk", "Context nearing limit, running automatic compaction..."))
	case "compaction_end", "auto_compaction_end":
		s.mu.Lock()
		s.usageVersion++
		s.mu.Unlock()
		if ev["reason"] == "manual" {
			break
		}
		if ev["aborted"] == true {
			s.setPendingError(ToPromptError(errors.New("Compaction was cancelled.")))
			break
		}
		errMsg, hasErrMsg := ev["errorMessage"].(string)
		resultNull := false
		if v, has := ev["result"]; has && v == nil {
			resultNull = true
		}
		if hasErrMsg || resultNull {
			s.setPendingError(ToPromptError(errors.New(errMsg)))
			break
		}
		if !truthy(ev["result"]) {
			break
		}
		s.emit(textChunk("agent_message_chunk", "Automatic compaction finished; context was summarized to continue the session."))
	case "agent_start":
		s.mu.Lock()
		if s.pending != nil && !s.pending.piSettled {
			s.pending.modelStarted = true
		} else {
			s.untrackedRun = true
			if s.pending == nil {
				s.cancelRequested = false
			}
		}
		s.mu.Unlock()
	case "turn_end":
		// turn_end is a sub-step (e.g. tool_use); the ACP prompt waits for agent_settled.
	case "agent_end":
		// One low-level run ended; pig may still retry, compact or continue, so the turn stays open.
	case "agent_settled":
		s.failUnfinishedToolCalls()
		s.mu.Lock()
		if s.untrackedRun {
			s.untrackedRun = false
			startNext := s.pending == nil
			s.mu.Unlock()
			if startNext {
				s.startNextQueuedTurn()
			}
			break
		}
		turn := s.pending
		if turn != nil {
			turn.piSettled = true
		}
		s.mu.Unlock()
		if turn != nil {
			s.settleTurnGuarded(turn, false)
		}
	}
}

func (s *Session) handleMessageUpdate(ev Event) {
	ame := asObject(ev["assistantMessageEvent"])
	typ, _ := ame["type"].(string)
	switch typ {
	case "text_delta":
		if d, ok := ame["delta"].(string); ok {
			s.mu.Lock()
			show := s.answerShown || !s.messageHasThinking || s.answerHoldMs == 0
			if show {
				s.answerShown = true
				s.mu.Unlock()
				s.emitDelta("agent_message_chunk", d)
				return
			}
			if s.heldAnswer == "" {
				if ci, ok := contentIndexOf(ame); ok {
					c := ci
					s.heldAnswerIndex = &c
				}
				s.heldAnswerSince = time.Now()
			}
			s.heldAnswer += d
			active := s.answerTimerActive
			s.mu.Unlock()
			if !active {
				s.holdAnswer()
			}
			return
		}
	case "thinking_delta":
		if d, ok := ame["delta"].(string); ok {
			s.mu.Lock()
			s.messageHasThinking = true
			newBlock := false
			if ci, ok := contentIndexOf(ame); ok && s.heldAnswerIndex != nil && ci > *s.heldAnswerIndex {
				newBlock = true
			}
			held := s.answerTimerActive
			s.mu.Unlock()
			if newBlock {
				s.releaseAnswer()
			}
			s.emitDelta("agent_thought_chunk", d)
			if held {
				s.holdAnswer()
			}
			return
		}
	}
	if typ != "toolcall_start" && typ != "toolcall_delta" && typ != "toolcall_end" {
		return
	}
	s.releaseAnswer()
	var toolCall any
	if tc, ok := ame["toolCall"]; ok && tc != nil {
		toolCall = tc
	}
	if toolCall == nil {
		if partial := asObject(ame["partial"]); partial != nil {
			content, _ := partial["content"].([]any)
			idx := 0
			if ci, ok := contentIndexOf(ame); ok {
				idx = ci
			}
			if idx >= 0 && idx < len(content) {
				toolCall = content[idx]
			}
		}
	}
	if toolCall == nil && typ == "toolcall_start" {
		toolCall = map[string]any{"id": ame["id"], "name": ame["toolName"]}
	}
	tc := asObject(toolCall)
	id := jsStr(tc["id"], "")
	if id == "" {
		return
	}
	name := jsStr(tc["name"], "tool")
	var rawInput any
	if args, ok := tc["arguments"]; ok && truthy(args) && isJSObject(args) {
		rawInput = args
	} else if ps := jsStr(tc["partialArgs"], ""); ps != "" {
		var parsed any
		if json.Unmarshal([]byte(ps), &parsed) == nil {
			rawInput = parsed
		} else {
			rawInput = map[string]any{"partialArgs": ps}
		}
	}
	var locations []map[string]any
	if typ == "toolcall_end" {
		locations = toToolCallLocations(name, rawInput, s.cwd, 0)
	}
	s.mu.Lock()
	existing, has := s.currentToolCalls[id]
	if !has {
		s.currentToolCalls[id] = "pending"
	}
	s.mu.Unlock()
	status := "pending"
	if has {
		status = existing
	}
	switch {
	case IsBashTool(name):
		kind := "tool_call"
		if has {
			kind = "tool_call_update"
		}
		s.emitBashToolCall(kind, id, name, rawInput, status, locations, !has)
	case !has:
		u := Update{"sessionUpdate": "tool_call", "toolCallId": id, "title": name, "kind": toToolKind(name), "status": status}
		set(u, "locations", locations)
		set(u, "rawInput", rawInput)
		s.emit(u)
	default:
		// Keep rawInput current while arguments stream; the status stays as it is.
		u := Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status}
		set(u, "locations", locations)
		set(u, "rawInput", rawInput)
		s.emit(u)
	}
}

func isJSObject(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func (s *Session) handleToolStart(ev Event) {
	id := ""
	if v, ok := ev["toolCallId"]; ok && v != nil {
		id = jsString(v)
	} else {
		id = newUUID()
	}
	name := jsStr(ev["toolName"], "tool")
	args, hasArgs := ev["args"]
	s.mu.Lock()
	s.toolCallsAwaitingOutput[id] = true
	s.mu.Unlock()

	if IsBashTool(name) {
		locations := toToolCallLocations(name, args, s.cwd, 0)
		s.mu.Lock()
		_, has := s.currentToolCalls[id]
		s.currentToolCalls[id] = "in_progress"
		s.mu.Unlock()
		kind := "tool_call"
		if has {
			kind = "tool_call_update"
		}
		s.emitBashToolCall(kind, id, name, args, "in_progress", locations, !has)
		return
	}

	// Capture the file before it is mutated so a structured diff can be sent afterwards.
	line := 0
	if name == "edit" || name == "write" {
		s.mu.Lock()
		s.fileMutation[id] = true
		s.mu.Unlock()
		if p, ok := getToolPath(args); ok && p != "" {
			data, err := os.ReadFile(resolvePath(s.cwd, p))
			s.mu.Lock()
			if err != nil {
				s.fileSnapshots[id] = fileSnapshot{path: p}
			} else {
				old := string(data)
				s.fileSnapshots[id] = fileSnapshot{path: p, oldText: &old}
			}
			s.mu.Unlock()
			if err == nil && name == "edit" {
				for _, needle := range getEditOldTexts(args) {
					if n, ok := findUniqueLineNumber(string(data), needle); ok {
						line = n
						break
					}
				}
			}
		}
	}
	locations := toToolCallLocations(name, args, s.cwd, line)
	s.mu.Lock()
	_, has := s.currentToolCalls[id]
	s.currentToolCalls[id] = "in_progress"
	s.mu.Unlock()
	kind := "tool_call"
	if has {
		kind = "tool_call_update"
	}
	u := Update{"sessionUpdate": kind, "toolCallId": id, "status": "in_progress"}
	if !has {
		u["title"], u["kind"] = name, toToolKind(name)
	}
	set(u, "locations", locations)
	if hasArgs {
		set(u, "rawInput", args)
	}
	s.emit(u)
}

func textContent(text string) []any {
	return []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": text}}}
}

func (s *Session) handleToolUpdate(ev Event) {
	id := jsStr(ev["toolCallId"], "")
	if id == "" {
		return
	}
	partial, hasPartial := ev["partialResult"]
	s.mu.Lock()
	delete(s.toolCallsAwaitingOutput, id)
	delete(s.toolCallsHeldByDialog, id)
	if _, ok := s.currentToolCalls[id]; ok {
		s.currentToolCalls[id] = "in_progress"
	}
	isBash := s.bashToolCalls[id]
	isFile := s.fileMutation[id]
	s.mu.Unlock()
	if isBash {
		s.emitBashOutputUpdate(id, "in_progress", partial, false)
		return
	}
	text := ""
	if !isFile {
		text = ToolResultToText(partial)
	}
	u := Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "in_progress"}
	if text != "" {
		u["content"] = textContent(text)
	}
	if !isFile && hasPartial {
		u["rawOutput"] = partial
	}
	s.emit(u)
}

func (s *Session) handleToolEnd(ev Event) {
	id := jsStr(ev["toolCallId"], "")
	if id == "" {
		return
	}
	result, hasResult := ev["result"]
	isError := truthy(ev["isError"])
	s.mu.Lock()
	isBash := s.bashToolCalls[id]
	snap, hasSnap := s.fileSnapshots[id]
	s.mu.Unlock()
	status := "completed"
	if isError {
		status = "failed"
	}
	if isBash {
		s.emitBashOutputUpdate(id, status, result, isError)
		s.cleanupToolCall(id)
		return
	}
	text := ToolResultToText(result)
	var content []any
	hasDiff := false
	if !isError && hasSnap {
		if data, err := os.ReadFile(resolvePath(s.cwd, snap.path)); err == nil {
			newText := string(data)
			if snap.oldText == nil || newText != *snap.oldText {
				hasDiff = true
				var old any
				if snap.oldText != nil {
					old = *snap.oldText
				}
				content = []any{map[string]any{"type": "diff", "path": snap.path, "oldText": old, "newText": newText}}
			}
		}
	}
	if content == nil && !hasDiff && text != "" {
		content = textContent(text)
	}
	u := Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status}
	set(u, "content", content)
	if !hasDiff && hasResult {
		u["rawOutput"] = result
	}
	s.emit(u)
	s.cleanupToolCall(id)
}

func formatAutoRetryMessage(ev Event) string {
	attempt, ok1 := numberish(ev["attempt"])
	maxAttempts, ok2 := numberish(ev["maxAttempts"])
	delayMs, ok3 := numberish(ev["delayMs"])
	suffix := ""
	if reason := jsTrim(stringProp(ev, "errorMessage")); reason != "" {
		suffix = " " + reason
	}
	if !ok1 || !ok2 || !ok3 {
		return "Retrying..." + suffix
	}
	secs := math.Floor(delayMs/1000 + 0.5)
	if delayMs > 0 && secs == 0 {
		secs = 1
	}
	return fmt.Sprintf("Retrying (attempt %s/%s, waiting %ss)...%s", jsNumber(attempt), jsNumber(maxAttempts), jsNumber(secs), suffix)
}

// numberish is Number(v) for the values pig sends: numbers and numeric strings.
func numberish(v any) (float64, bool) {
	if f, ok := asNumber(v); ok {
		return f, !math.IsInf(f, 0) && !math.IsNaN(f)
	}
	if s, ok := v.(string); ok {
		f, err := strconv.ParseFloat(jsTrim(s), 64)
		if err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return f, true
		}
	}
	return 0, false
}

// ---- extension dialogs ----

func (s *Session) sendUI(resp map[string]any) {
	// A failed acknowledgement leaves nothing to do: the child is gone or will time the dialog out.
	_ = s.proc.SendExtensionUIResponse(resp)
}

func (s *Session) handleExtensionUIRequest(ev Event) error {
	id := stringProp(ev, "id")
	method := stringProp(ev, "method")
	if id == "" {
		return nil
	}
	// A dialog for a session the client doesn't know yet would be rejected.
	if method == "select" || method == "confirm" {
		s.mu.Lock()
		announced := s.announced
		ch := s.announcedCh
		s.mu.Unlock()
		if !announced {
			<-ch
			s.mu.Lock()
			closed := s.disposed || s.terminalError != nil
			s.mu.Unlock()
			if closed {
				return nil
			}
		}
	}
	switch method {
	case "select":
		s.withToolCallsHeldForDialog(func() bool { return s.handleSelect(ev, id) })
		return nil
	case "confirm":
		s.withToolCallsHeldForDialog(func() bool { return s.handleConfirm(ev, id) })
		return nil
	case "input", "editor":
		s.emit(textChunk("agent_message_chunk", fmt.Sprintf("Pi %s UI request is not supported in ACP yet; cancelling it.", method)))
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return nil
	case "notify":
		text := stringProp(ev, "message")
		if text == "" {
			text = "Pi notification"
		}
		level := stringProp(ev, "notifyType")
		if level == "" {
			level = "info"
		}
		u := textChunk("agent_message_chunk", text)
		u["_meta"] = map[string]any{"piAcp": map[string]any{"notify": map[string]any{"level": level}}}
		s.emit(u)
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return nil
	default:
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return nil
	}
}

func extensionUIToolCall(id string, ev Event) map[string]any {
	method := stringProp(ev, "method")
	if method == "" {
		method = "ui"
	}
	title := stringProp(ev, "title")
	if title == "" {
		title = "Pi " + method
	}
	rawInput := map[string]any{"method": method}
	for _, k := range extensionUIRawInputKeys {
		if v, ok := ev[k]; ok {
			rawInput[k] = v
		}
	}
	return map[string]any{"toolCallId": "pi-ui-" + id, "title": title, "kind": "other", "status": "pending", "rawInput": rawInput}
}

func (s *Session) requestExtensionPermission(id string, ev Event, options []PermissionOption) (PermissionResponse, bool) {
	// Show the text leading up to the dialog before the dialog itself.
	s.flushEmits()
	resp, err := s.conn.RequestPermission(PermissionRequest{SessionID: s.id, ToolCall: extensionUIToolCall(id, ev), Options: options})
	if err != nil {
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return PermissionResponse{}, false
	}
	return resp, true
}

func optionIndex(optionID string) (int, bool) {
	if !strings.HasPrefix(optionID, choiceOptionPrefix) {
		return 0, false
	}
	raw := optionID[len(choiceOptionPrefix):]
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || strconv.Itoa(n) != raw {
		return 0, false
	}
	return n, true
}

func (s *Session) handleSelect(ev Event, id string) bool {
	raw, _ := ev["options"].([]any)
	options := make([]string, 0, len(raw))
	for _, o := range raw {
		options = append(options, jsString(o))
	}
	if len(options) == 0 {
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return false
	}
	perm := make([]PermissionOption, len(options))
	for i, name := range options {
		perm[i] = PermissionOption{OptionID: fmt.Sprintf("%s%d", choiceOptionPrefix, i), Name: name, Kind: toPermissionOptionKind(name)}
	}
	resp, ok := s.requestExtensionPermission(id, ev, perm)
	if !ok {
		return false
	}
	if resp.Outcome.Outcome == "selected" {
		if idx, ok := optionIndex(resp.Outcome.OptionID); ok && idx < len(options) {
			s.sendUI(map[string]any{"id": id, "value": options[idx]})
			return perm[idx].Kind == "allow_once"
		}
	}
	s.sendUI(map[string]any{"id": id, "cancelled": true})
	return false
}

func (s *Session) handleConfirm(ev Event, id string) bool {
	resp, ok := s.requestExtensionPermission(id, ev, []PermissionOption{
		{OptionID: "yes", Name: "Yes", Kind: "allow_once"},
		{OptionID: "no", Name: "No", Kind: "reject_once"},
	})
	if !ok {
		return false
	}
	if resp.Outcome.Outcome == "cancelled" {
		s.sendUI(map[string]any{"id": id, "cancelled": true})
		return false
	}
	confirmed := resp.Outcome.Outcome == "selected" && resp.Outcome.OptionID == "yes"
	s.sendUI(map[string]any{"id": id, "confirmed": confirmed})
	return confirmed
}

// ---- session registry ----

// SessionManager is the default SessionRegistry.
type SessionManager struct {
	spawn SpawnFunc
	store Store

	mu       sync.Mutex
	sessions map[string]*Session
}

// NewSessionManager returns an empty manager.
func NewSessionManager(spawn SpawnFunc, store Store) *SessionManager {
	if spawn == nil {
		spawn = func(p SpawnParams) (Proc, error) {
			proc, err := pirpc.SpawnWithArgs(p.Cwd, p.PiCommand, p.SessionPath, nil)
			if err != nil {
				return nil, err
			}
			return proc, nil
		}
	}
	return &SessionManager{spawn: spawn, store: store, sessions: map[string]*Session{}}
}

// Create spawns a child and registers the session. pig manages persistence in its default
// location, so the sessions stay visible to the regular `pig` CLI.
func (m *SessionManager) Create(p SessionCreateParams) (ActiveSession, error) {
	proc, err := m.spawn(SpawnParams{Cwd: p.Cwd, PiCommand: p.PiCommand})
	if err != nil {
		var sc interface{ SpawnCode() string }
		if errors.As(err, &sc) {
			data := map[string]any{}
			if c := sc.SpawnCode(); c != "" {
				data["code"] = c
			}
			return nil, ErrInternal(data, err.Error())
		}
		return nil, err
	}
	state, serr := proc.GetState()
	id, file := "", ""
	if serr == nil {
		id, _ = state["sessionId"].(string)
		file, _ = state["sessionFile"].(string)
	}
	if id == "" {
		id = newUUID()
	}
	if file != "" {
		m.store.Upsert(StoredSession{SessionID: id, Cwd: p.Cwd, SessionFile: file})
	}
	sess := NewSession(SessionOptions{SessionID: id, Cwd: p.Cwd, McpServers: p.McpServers, Proc: proc, Conn: p.Conn, AutoTitle: true, Unannounced: true})
	m.mu.Lock()
	m.sessions[id] = sess
	m.mu.Unlock()
	return sess, nil
}

// MaybeGet returns a registered session or nil.
func (m *SessionManager) MaybeGet(id string) ActiveSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		return s
	}
	return nil
}

// Get returns a registered session or an invalid-params error.
func (m *SessionManager) Get(id string) (ActiveSession, error) {
	if s := m.MaybeGet(id); s != nil {
		return s, nil
	}
	return nil, ErrInvalidParams(nil, "Unknown sessionId: "+id)
}

// GetOrCreate registers a session around an existing child (session/load).
func (m *SessionManager) GetOrCreate(id string, p SessionCreateParams) ActiveSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		if p.Proc != nil && p.Proc != s.Proc() {
			p.Proc.Dispose()
		}
		return s
	}
	sess := NewSession(SessionOptions{SessionID: id, Cwd: p.Cwd, McpServers: p.McpServers, Proc: p.Proc, Conn: p.Conn, Unannounced: true})
	m.sessions[id] = sess
	return sess
}

// Close disposes a session's child and forgets the session.
func (m *SessionManager) Close(id string) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if ok {
		s.Dispose()
	}
}

// CloseAllExcept disposes every other session.
func (m *SessionManager) CloseAllExcept(keep string) {
	m.mu.Lock()
	var ids []string
	for id := range m.sessions {
		if id != keep {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Close(id)
	}
}

// DisposeAll disposes every session.
func (m *SessionManager) DisposeAll() { m.CloseAllExcept("") }
