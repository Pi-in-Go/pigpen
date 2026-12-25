package pi_subagents

// bg_wait waits for this session's background work before the turn ends: the jobs pig-bg-tasks tracks, whose state it
// publishes on the event bus (`pig-bg-tasks:status`, primed by an emit of `pig-bg-tasks:status.request` — the two
// endpoints pig-bg-tasks documents for other extensions), and the async runs this plugin's own registry tracks.
// Nothing polls: the bus ends the task wait, the registry's own wake ends the run wait, and the call's cancellation
// and deadline bound both.
//
// The caller it exists for is a delegated child. A child is `pig --print`: it exits at the end of its turn and its
// session_shutdown kills every task it started, so a child that hands its answer back while a background command is
// still running both under-reports (the parent is told "done" before the work is) and loses the work. Waiting here —
// or letting extension.go's settle drain wait for it — is what makes the parent's exit-based settlement mean what it
// says: the run reports completion only after the tasks settle.
//
// The description and schema are the original's (tooldefs.json); what this port waits on is what this port has. PiG
// has no provider-job registry, so that scope of the original's description has nothing to wait for here, and the
// port says so rather than implying it waited (refuse.go's rule: never a silent fallback).

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	// bgTasksStatusChannel is pig-bg-tasks' SEND endpoint: this session's busy state as it changes, its initial state,
	// and the answer to a request below. One payload shape for all three, read live from its registry.
	bgTasksStatusChannel = "pig-bg-tasks:status"
	// bgTasksStatusRequest is its RECEIVE endpoint: ask for the current snapshot, answered on the send channel (the
	// bus is fire-and-forget, so a request can only be answered as another event).
	bgTasksStatusRequest = "pig-bg-tasks:status.request"
	// bgTasksPrimerTimeout bounds the first answer. pig-bg-tasks answers every request it hears, so silence within
	// this bound means the session has no pig-bg-tasks (an agent with `--no-extensions`, a child whose `tools` leave
	// out bash): the watch then reports the endpoint absent and the wait covers this session's runs only.
	bgTasksPrimerTimeout = 750 * time.Millisecond
	// bgWaitDefaultTimeout is the original's waitTool.defaultTimeoutMs fallback: 30 minutes. Like kimi's, which
	// dropped its default background timeout rather than invent one, a window is a bound on the wait, not on the work.
	bgWaitDefaultTimeout = 30 * time.Minute
	// bgDrainTimeout bounds the settle drain below. A task that never finishes must not pin a child's settlement (and
	// with it the parent's run) forever; on expiry the settle is released with the work still running.
	bgDrainTimeout = 30 * time.Minute
	// bgRunTick is the safety net under the registry's own wake: every run transition calls fleet.changed(), but a
	// wait that can outlive a missed broadcast must not hang until its timeout, so the run scope is re-checked once a
	// second as well. The bus, not this tick, is what ends a task wait.
	bgRunTick = time.Second
)

// bgTasksState is one snapshot of pig-bg-tasks' endpoint. `busy` is derived from `running` in the same payload, so a
// wait reads a state and never a log: flips may coalesce (its emitter is latest-wins), and the newest snapshot is the
// truthful answer either way.
type bgTasksState struct {
	seen    bool // an answer arrived: the endpoint is present in this session
	busy    bool
	running int
}

// bgTasksLine is the state as one line of a result: a session without the endpoint says so instead of implying its
// tasks were idle.
func (s bgTasksState) bgTasksLine() string {
	switch {
	case !s.seen:
		return "background tasks: pig-bg-tasks is not present in this session"
	case s.busy:
		return fmt.Sprintf("background tasks: %d running (pig-bg-tasks)", s.running)
	default:
		return "background tasks: idle (0 running)"
	}
}

// bgEndpoint records whether this session's pig-bg-tasks ever answered, so a session without it does not pay the
// primer bound on every settle (a delegated child settles once per turn).
var bgEndpoint struct {
	mu      sync.Mutex
	known   bool
	present bool
}

// bgTasksWatch is one call's subscription to the endpoint: the newest snapshot plus a wake for the next one. The wake
// is a capacity-1 channel and the snapshot is kept separately, so a flip that arrives before the waiter reads is
// folded into the snapshot it will read rather than queued behind an older one.
type bgTasksWatch struct {
	mu     sync.Mutex
	latest bgTasksState
	sig    chan struct{} // capacity 1: a wake, not a queue
	unsub  func()
}

// watchBgTasks subscribes to this session's status endpoint and asks it for the current snapshot. Subscribe first,
// then request — the order pig-bg-tasks documents — so a flip between the two cannot be missed. A session known to
// have no endpoint subscribes to nothing: the watch reports it absent at once.
func watchBgTasks(ctx sdk.Context) *bgTasksWatch {
	w := &bgTasksWatch{sig: make(chan struct{}, 1), unsub: func() {}}
	bgEndpoint.mu.Lock()
	known, present := bgEndpoint.known, bgEndpoint.present
	bgEndpoint.mu.Unlock()
	if known && !present {
		return w
	}
	unsub, err := ctx.Events().On(bgTasksStatusChannel, func(_ sdk.Context, data any) error {
		w.publish(data)
		return nil
	})
	if err != nil {
		return w // no listener, so no answer: the primer below times out and the watch reports the endpoint absent
	}
	w.unsub = unsub
	_ = ctx.Events().Emit(bgTasksStatusRequest, map[string]any{})
	return w
}

// publish applies one status payload. A payload that is not the endpoint's object is dropped: an unrelated emit on
// this channel must not read as "idle".
func (w *bgTasksWatch) publish(data any) {
	obj, ok := data.(map[string]any)
	if !ok {
		return
	}
	if _, ok := obj["busy"].(bool); !ok {
		return
	}
	s := bgTasksState{seen: true, busy: obj["busy"].(bool)}
	switch n := obj["running"].(type) {
	case float64:
		s.running = int(n)
	case int:
		s.running = n
	}
	w.mu.Lock()
	w.latest = s
	w.mu.Unlock()
	bgEndpoint.mu.Lock()
	bgEndpoint.known, bgEndpoint.present = true, true
	bgEndpoint.mu.Unlock()
	select {
	case w.sig <- struct{}{}:
	default:
	}
}

// state is the newest snapshot.
func (w *bgTasksWatch) state() bgTasksState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.latest
}

// waitFirst waits for the endpoint's answer to the request above. Silence within the bound means the session has no
// pig-bg-tasks: the state stays unseen, the endpoint is recorded absent for this session, and every later read
// reports that instead of waiting on an answer that will never come.
func (w *bgTasksWatch) waitFirst(ctx sdk.Context) {
	if w.state().seen {
		return
	}
	timer := time.NewTimer(bgTasksPrimerTimeout)
	defer timer.Stop()
	for {
		select {
		case <-w.sig:
			if w.state().seen {
				break
			}
			continue
		case <-timer.C:
			bgEndpoint.mu.Lock()
			if !bgEndpoint.known {
				bgEndpoint.known, bgEndpoint.present = true, false
			}
			bgEndpoint.mu.Unlock()
			return
		case <-ctx.Done():
			return
		}
		break
	}
}

// close unsubscribes. The SDK's On returns the unsubscribe (its subscription has no implicit one), so a wait that
// returns must release its listener or the session keeps one for every call it ever made.
func (w *bgTasksWatch) close() {
	if w.unsub != nil {
		w.unsub()
		w.unsub = nil
	}
}

// bgWaitScope is one call's inputs, normalized from the original's schema.
type bgWaitScope struct {
	id              string // one run, exact or by prefix
	all             bool   // every item active when the call began, else the first
	nonBlocking     bool
	stopOnAttention bool
	timeout         time.Duration
}

// bgWaitOptions are the original's schema keys (tooldefs.json). Anything else is refused by name: this port never
// accepts an option it does not read.
var bgWaitOptions = []string{"all", "id", "nonBlocking", "stopOnAttention", "timeoutMs"}

// bgWaitScopeOf reads one call's parameters. The messages are the port's own (the original's schema errors are not
// pinned here), except timeoutMs, whose text is runTimeoutParam's — shared with every deadline option in the port.
func bgWaitScopeOf(params map[string]any) (bgWaitScope, string) {
	scope := bgWaitScope{stopOnAttention: true, timeout: bgWaitDefaultTimeout}
	var unknown []string
	for _, k := range present(params) {
		if !slices.Contains(bgWaitOptions, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return scope, fmt.Sprintf("bg_wait does not accept %s; its options are %s.", quoteList(unknown), strings.Join(bgWaitOptions, ", "))
	}
	if has(params, "id") {
		id, isString := params["id"].(string)
		if !isString {
			return scope, "id must be a string when provided."
		}
		scope.id = jsTrim(id)
	}
	for _, name := range []string{"all", "nonBlocking", "stopOnAttention"} {
		if !has(params, name) {
			continue
		}
		b, isBool := params[name].(bool)
		if !isBool {
			return scope, name + " must be a boolean when provided."
		}
		switch name {
		case "all":
			scope.all = b
		case "nonBlocking":
			scope.nonBlocking = b
		case "stopOnAttention":
			scope.stopOnAttention = b
		}
	}
	if scope.nonBlocking {
		if scope.id == "" {
			return scope, "nonBlocking requires id."
		}
		if scope.all {
			return scope, "nonBlocking cannot be combined with all."
		}
	}
	if ms, msg := runTimeoutParam(params); msg != "" {
		return scope, msg
	} else if ms > 0 {
		scope.timeout = time.Duration(ms) * time.Millisecond
	}
	return scope, ""
}

// executeBgWait is the tool: resolve first, wait second, and never wait on work that was not active when the call
// began (the original's contract for `{ }` and `{ all: true }`).
func executeBgWait(ctx sdk.Context, params map[string]any) (any, error) {
	scope, msg := bgWaitScopeOf(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	var target *runRecord
	if scope.id != "" {
		run, matches := fleet.resolveRun(scope.id)
		switch {
		case matches == 0:
			return nil, sdk.NewToolError(fmt.Sprintf("bg_wait: no run %q in this session. Run ids are run-N (subagent({ action: \"status\" })); background task ids are not addressable here — wait for this session's tasks with {} or { all: true }, or read them with bg_list.", scope.id))
		case matches > 1:
			return nil, sdk.NewToolError(fmt.Sprintf("bg_wait: %q is a prefix of %d runs; give the exact run id.", scope.id, matches))
		}
		target = run
	}
	watch := watchBgTasks(ctx)
	defer watch.close()
	watch.waitFirst(ctx)

	// The work this call waits for: the endpoint's tasks (busy when the call began) and the runs active when it began.
	// A named run waits on that run alone — the original's `id` is run-scoped, and `all` is ignored beside it.
	var runs []*runRecord
	if scope.id != "" {
		runs = []*runRecord{target}
	} else {
		runs = fleet.liveRuns()
	}
	tasksBusy := scope.id == "" && watch.state().busy
	if !tasksBusy && len(runs) == 0 {
		return bgWaitResult("bg_wait: nothing was active in this session when the call began.", watch, runs), nil
	}
	if scope.nonBlocking {
		return bgWaitResult(nonBlockingReceipt(scope), watch, runs), nil
	}
	return bgWaitFor(ctx, scope, watch, runs, tasksBusy)
}

// bgWaitFor blocks until the scope's condition holds, its window expires, the call is cancelled, or (unless
// stopOnAttention is false) a child parks a question. Every evaluation of the condition goes through
// fleet.awaitChange, which runs it with the registry's lock held: the check and the wake it registers are one step,
// so a transition between them cannot be missed.
func bgWaitFor(ctx sdk.Context, scope bgWaitScope, watch *bgTasksWatch, runs []*runRecord, tasksBusy bool) (any, error) {
	deadline := time.NewTimer(scope.timeout)
	defer deadline.Stop()
	tick := time.NewTicker(bgRunTick)
	defer tick.Stop()
	// A wait that keeps waiting through attention registers no wake at all: a nil channel blocks forever, which is
	// exactly what stopOnAttention: false means here.
	var attention <-chan struct{}
	if scope.stopOnAttention {
		attention = attentionWait()
	}
	runSignal := ctx.Signal()
	runDone := runSignalDone(runSignal)
	for {
		changed, settled := fleet.awaitChange(func() bool { return bgWaitSettled(scope, watch, runs, tasksBusy) })
		if settled {
			return bgWaitResult("bg_wait: background work settled.", watch, runs), nil
		}
		select {
		case <-changed:
		case <-watch.sig:
		case <-tick.C:
		case <-attention:
			if scope.stopOnAttention {
				fleet.dropChange(changed)
				return bgWaitResult(attentionNotice(parkedAttentionLabel()), watch, runs), nil
			}
		case <-ctx.Done():
			fleet.dropChange(changed)
			return nil, sdk.NewToolError("bg_wait was cancelled.")
		case <-runDone:
			fleet.dropChange(changed)
			return nil, sdk.NewToolError("bg_wait was cancelled.")
		case <-deadline.C:
			fleet.dropChange(changed)
			return bgWaitResult(bgTimeoutNotice(scope.timeout), watch, runs), nil
		}
	}
}

// bgWaitSettled is the wait's condition, evaluated with fleet.mu held (fleet.awaitChange's contract). The endpoint's
// snapshot is read through the watch's own lock, which nothing here holds, so the two locks never nest the other way.
func bgWaitSettled(scope bgWaitScope, watch *bgTasksWatch, runs []*runRecord, tasksBusy bool) bool {
	tasksIdle := !tasksBusy || !watch.state().busy
	switch {
	case scope.id != "":
		return !runStillLive(runs[0])
	case scope.all:
		return tasksIdle && everyRunSettled(runs)
	default:
		// the first of what was active when the call began: a task that goes idle, or any run that settles
		if tasksBusy && !watch.state().busy {
			return true
		}
		return len(runs) > 0 && anyRunSettled(runs)
	}
}

// anyRunSettled and everyRunSettled read runs under fleet.mu: they are only ever called from a check awaitChange
// runs in that critical section (runStillLive, in fleet.go, is the same rule).
func anyRunSettled(runs []*runRecord) bool {
	for _, r := range runs {
		if !runStillLive(r) {
			return true
		}
	}
	return false
}

func everyRunSettled(runs []*runRecord) bool {
	for _, r := range runs {
		if runStillLive(r) {
			return false
		}
	}
	return true
}

// runSignalDone turns the run signal into the channel a wait selects on. ctx.Signal is nil while no run is active,
// and a nil channel blocks forever, which is exactly right: there is nothing to cancel then.
func runSignalDone(sig context.Context) <-chan struct{} {
	if sig == nil {
		return nil
	}
	return sig.Done()
}

// nonBlockingReceipt is the original's nonBlocking answer: resolve, subscribe, return. Both sources wake this session
// natively already (a completion notification for a run, pig-bg-tasks' task notification for a job), so there is no
// subscription to persist here — the receipt says that instead of implying one was made.
func nonBlockingReceipt(scope bgWaitScope) string {
	return fmt.Sprintf("bg_wait: non-blocking — no wait registered. Run %s settles with this session's native completion notification and this session's tasks with pig-bg-tasks' own task notification; take a snapshot with bg_list or subagent({ action: \"status\" }).", scope.id)
}

// attentionNotice is the original's stopOnAttention answer: the wait ended because a child needs direction, and the
// work it was waiting for keeps running.
func attentionNotice(label string) string {
	if label == "" {
		return "bg_wait: stopped for attention — a child session needs direction; answer it with subagent({ action: \"reply\", id: \"<run-id>\", message: \"your direction\" }). Background work keeps running."
	}
	return fmt.Sprintf("bg_wait: stopped for attention — %s needs direction; answer it with subagent({ action: \"reply\", id: \"%s\", message: \"your direction\" }). Background work keeps running.", label, label)
}

// bgTimeoutNotice is the original's window expiry: a non-error result that names the work still running, so the model
// reads the state instead of looping on the wait.
func bgTimeoutNotice(timeout time.Duration) string {
	return fmt.Sprintf("bg_wait: window elapsed after %dms with background work still running.", timeout.Milliseconds())
}

// bgWaitResult is one call's answer: what was waited on and what was found, both sources named separately, as the
// tool result every other tool here returns (a bare string would reach the host without its content envelope).
func bgWaitResult(head string, watch *bgTasksWatch, runs []*runRecord) sdk.ToolResult {
	lines := []string{head, watch.state().bgTasksLine()}
	if len(runs) == 0 {
		lines = append(lines, "async runs: none were active")
		return sdk.ToolResult{Content: strings.Join(lines, "\n")}
	}
	states := make([]string, 0, len(runs))
	for _, r := range runs {
		states = append(states, fmt.Sprintf("%s %s", r.id, r.state()))
	}
	lines = append(lines, "async runs: "+strings.Join(states, ", "))
	return sdk.ToolResult{Content: strings.Join(lines, "\n")}
}

// drainBgTasks holds a delegated child's settlement until its own pig-bg-tasks jobs are idle (extension.go's
// agent_before_settle hook). It is the original's "headless runs auto-drain current-session subagent work at
// agent_end" against this harness's endpoint: the child's turn is over and its answer is written, and the run must
// not report completion — or let session_shutdown kill the tasks — while the work it started is still running.
// Bounded and cancellable, so a shutdown, an abort or a task that never finishes releases the settle instead of
// pinning it, and silent when this session has no pig-bg-tasks (the common case costs one cached lookup).
func drainBgTasks(ctx sdk.Context) {
	bgEndpoint.mu.Lock()
	known, present := bgEndpoint.known, bgEndpoint.present
	bgEndpoint.mu.Unlock()
	if known && !present {
		return
	}
	watch := watchBgTasks(ctx)
	defer watch.close()
	watch.waitFirst(ctx)
	if !watch.state().busy {
		return
	}
	deadline := time.NewTimer(bgDrainTimeout)
	defer deadline.Stop()
	runDone := runSignalDone(ctx.Signal())
	for watch.state().busy {
		select {
		case <-watch.sig:
		case <-deadline.C:
			return
		case <-ctx.Done():
			return
		case <-runDone:
			return
		}
	}
}
