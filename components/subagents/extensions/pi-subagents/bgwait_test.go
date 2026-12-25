package pi_subagents_test

// bg_wait (bgwait.go): the wait itself, the event-bus endpoint that ends it, and the settle drain a delegated child
// runs. The endpoint is a real listener on the session's bus, so these tests drive it the way pig-bg-tasks does —
// one `events.dispatch` per snapshot — rather than through an internal seam.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sub "github.com/MichaelKinsy/pigpen/pi-subagents"
)

// bgStatus is one payload of pig-bg-tasks' status endpoint: the shape every emission carries (busy derived from
// running in the same snapshot), which is what a wait reads.
func bgStatus(busy bool, running int) map[string]any {
	return map[string]any{
		"event": "status", "busy": busy, "running": running,
		"session": "s", "cause": "request", "ts": "2026-01-01T00:00:00Z",
	}
}

// activeBgListeners are the endpoint's live listener ids: every `events.on` for the channel minus the ones an
// `events.off` closed (a wait that returned unsubscribes, and a dispatch to a closed listener is an error).
func activeBgListeners(h *Host) []string {
	closed := map[string]bool{}
	for _, call := range h.CallsTo("events.off") {
		if id, ok := call.Args["handlerId"].(string); ok {
			closed[id] = true
		}
	}
	var ids []string
	for _, call := range h.CallsTo("events.on") {
		if call.Args["channel"] != "pig-bg-tasks:status" {
			continue
		}
		id, _ := call.Args["handlerId"].(string)
		if !closed[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// waitForBgSubscription waits until the extension has a live subscription to the endpoint — the tool subscribes when
// it runs, so a dispatch before that has no listener to reach.
func waitForBgSubscription(t *testing.T, h *Host) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(activeBgListeners(h)) > 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the extension never subscribed to pig-bg-tasks:status")
}

// dispatchBgStatus delivers one snapshot the way pig-bg-tasks does — one events.dispatch to every live listener — and
// fails the test when a listener does.
func dispatchBgStatus(t *testing.T, h *Host, busy bool, running int) {
	t.Helper()
	payload, err := json.Marshal(bgStatus(busy, running))
	if err != nil {
		t.Fatalf("marshal the status payload: %v", err)
	}
	ids := activeBgListeners(h)
	if len(ids) == 0 {
		t.Fatal("no live listener on pig-bg-tasks:status")
	}
	for _, id := range ids {
		if _, failure := h.roundTrip(map[string]any{"method": "events.dispatch", "args": map[string]any{
			"handlerId": id, "channel": "pig-bg-tasks:status", "json": json.RawMessage(payload),
		}}); failure != "" {
			t.Fatalf("dispatch to %s: %s", id, failure)
		}
	}
}

// bgWaitReply is one bg_wait answer. The tool call runs off the test goroutine (a wait blocks), so the raw result
// crosses back and is read here: a t.Fatalf from a goroutine is not allowed.
type bgWaitReply struct {
	raw     json.RawMessage
	failure string
}

// startBgWait runs bg_wait in the background and returns its channel.
func startBgWait(h *Host, params map[string]any) chan bgWaitReply {
	ch := make(chan bgWaitReply, 1)
	go func() {
		raw, failure := h.Tool("bg_wait", params)
		ch <- bgWaitReply{raw: raw, failure: failure}
	}()
	return ch
}

// waitBgWait is a wait that must return within d.
func waitBgWait(t *testing.T, ch <-chan bgWaitReply, d time.Duration) bgWaitReply {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(d):
		t.Fatal("bg_wait did not return in time")
		return bgWaitReply{}
	}
}

// expectBgWaiting asserts a wait is still blocked after d.
func expectBgWaiting(t *testing.T, ch <-chan bgWaitReply, d time.Duration, what string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("bg_wait returned while it should still be waiting (%s): failure=%q result=%s", what, r.failure, r.raw)
	case <-time.After(d):
	}
}

// wantContent asserts the result's text.
func wantContent(t *testing.T, r bgWaitReply, substrings ...string) string {
	t.Helper()
	eq(t, r.failure, "", "bg_wait's failure text")
	content := toolContent(t, r.raw)
	for _, want := range substrings {
		if !strings.Contains(content, want) {
			t.Errorf("bg_wait's result is missing %q:\n%s", want, content)
		}
	}
	return content
}

// Every parameter of the original's schema is read; anything else is refused by name, and a named run that does not
// exist is an error before anything waits.
func TestBgWaitOptionValidation(t *testing.T) {
	h, _ := refusedHost(t)
	cases := []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"x": 1}, "bg_wait does not accept `x`; its options are all, id, nonBlocking, stopOnAttention, timeoutMs."},
		{map[string]any{"all": "yes"}, "all must be a boolean when provided."},
		{map[string]any{"stopOnAttention": 1}, "stopOnAttention must be a boolean when provided."},
		{map[string]any{"nonBlocking": true}, "nonBlocking requires id."},
		{map[string]any{"nonBlocking": true, "id": "run-1", "all": true}, "nonBlocking cannot be combined with all."},
		{map[string]any{"id": 5}, "id must be a string when provided."},
		{map[string]any{"timeoutMs": 0}, "timeoutMs must be a positive integer."},
		{map[string]any{"timeoutMs": 2147483648}, "timeoutMs must be a positive integer no larger than 2147483647."},
		{map[string]any{"id": "run-404"}, `bg_wait: no run "run-404" in this session.`},
	}
	for _, c := range cases {
		_, failure := h.Tool("bg_wait", c.params)
		if !strings.Contains(failure, c.want) {
			t.Errorf("bg_wait %v: failure %q does not contain %q", c.params, failure, c.want)
		}
	}
}

// A session with no pig-bg-tasks (an agent with `--no-extensions`, a child whose `tools` leave out bash) must not
// hang on an endpoint that will never answer: the primer's bound is the whole cost, and the result says the endpoint
// is absent instead of implying the tasks were idle.
func TestBgWaitSaysSoWhenTheSessionHasNoPigBgTasks(t *testing.T) {
	sub.ResetBgWaitForTest()
	h, _ := refusedHost(t)
	start := time.Now()
	raw, failure := h.Tool("bg_wait", map[string]any{})
	eq(t, failure, "", "no endpoint is not an error")
	content := toolContent(t, raw)
	if !strings.Contains(content, "pig-bg-tasks is not present in this session") {
		t.Errorf("the absent endpoint is not named:\n%s", content)
	}
	if !strings.Contains(content, "nothing was active") {
		t.Errorf("nothing was active, and the result says so:\n%s", content)
	}
	if elapsed := time.Since(start); elapsed > sub.BgTasksPrimerBound+time.Second {
		t.Errorf("the wait took %v: it waited on the window instead of the endpoint's bound", elapsed)
	}
}

// The core of it: a wait over the session's tasks ends when the endpoint reports idle, and not before. The snapshots
// arrive as events — nothing polls, and the wait returns the state it found.
func TestBgWaitWaitsForTheSessionTasksToSettle(t *testing.T) {
	sub.ResetBgWaitForTest()
	h, _ := refusedHost(t)
	wait := startBgWait(h, map[string]any{})
	waitForBgSubscription(t, h)
	dispatchBgStatus(t, h, true, 2)
	expectBgWaiting(t, wait, 250*time.Millisecond, "two tasks are running")

	dispatchBgStatus(t, h, false, 0)
	content := wantContent(t, waitBgWait(t, wait, 5*time.Second), "background work settled", "background tasks: idle (0 running)")
	if !strings.Contains(content, "async runs: none were active") {
		t.Errorf("the runs line is missing:\n%s", content)
	}
}

// A named run waits on that run: the call blocks while the child runs and returns with its state when it settles.
func TestBgWaitWaitsForANamedRun(t *testing.T) {
	sub.ResetBgWaitForTest()
	release := make(chan struct{})
	sub.SetRunChild(t, func(done <-chan struct{}, req sub.ChildRequest) (sub.ChildResult, error) {
		select {
		case <-release:
			return sub.ChildResult{Stdout: "ok"}, nil
		case <-done:
			return sub.ChildResult{}, sub.ErrCancelled
		}
	})
	cwd := tmp(t)
	writeFile(t, filepath.Join(cwd, ".pi", "agents", "helper.md"), agentMD("helper", "Helps", "You help."))
	h := StartHost(t, Extension(), HostOptions{Cwd: cwd})

	raw, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "async": true})
	eq(t, failure, "", "the async run")
	receipt := string(raw)
	open, closeBracket := strings.Index(receipt, "["), strings.Index(receipt, "]")
	if open < 0 || closeBracket < open {
		t.Fatalf("the receipt names no run: %s", receipt)
	}
	runID := receipt[open+1 : closeBracket]

	wait := startBgWait(h, map[string]any{"id": runID})
	expectBgWaiting(t, wait, 300*time.Millisecond, "the child is still running")
	close(release)
	wantContent(t, waitBgWait(t, wait, 5*time.Second), "background work settled", "async runs: "+runID+" complete")
}

// stopOnAttention is the original's default: a child that parks a question stops the wait, with the question's label
// so the model can answer it. Set false, the wait runs through it.
func TestBgWaitStopsForAttention(t *testing.T) {
	sub.ResetBgWaitForTest()
	h, _ := refusedHost(t)
	wait := startBgWait(h, map[string]any{})
	waitForBgSubscription(t, h)
	dispatchBgStatus(t, h, true, 1)
	expectBgWaiting(t, wait, 250*time.Millisecond, "a task is running")

	sub.SignalAttentionForTest("run-7")
	t.Cleanup(func() { sub.ClearAttentionForTest("run-7") })
	content := wantContent(t, waitBgWait(t, wait, 5*time.Second), "stopped for attention", "run-7")
	if !strings.Contains(content, "background tasks: 1 running") {
		t.Errorf("the work it stopped waiting for is named:\n%s", content)
	}

	// stopOnAttention: false registers no wake for it, so the wait runs through the question to the idle snapshot
	again := startBgWait(h, map[string]any{"stopOnAttention": false})
	waitForBgSubscription(t, h)
	dispatchBgStatus(t, h, true, 1)
	sub.SignalAttentionForTest("run-8")
	t.Cleanup(func() { sub.ClearAttentionForTest("run-8") })
	expectBgWaiting(t, again, 250*time.Millisecond, "stopOnAttention is false")
	dispatchBgStatus(t, h, false, 0)
	wantContent(t, waitBgWait(t, again, 5*time.Second), "background work settled")
}

// A window that expires is the original's window_elapsed: a non-error result that names the work still running, so
// the model reads the state instead of looping on the wait. The work itself keeps running.
func TestBgWaitWindowExpiryIsANonErrorResult(t *testing.T) {
	sub.ResetBgWaitForTest()
	h, _ := refusedHost(t)
	wait := startBgWait(h, map[string]any{"timeoutMs": 400})
	waitForBgSubscription(t, h)
	dispatchBgStatus(t, h, true, 1)
	wantContent(t, waitBgWait(t, wait, 5*time.Second),
		"window elapsed after 400ms", "background tasks: 1 running", "async runs: none were active")
}

// The settle drain: a delegated child holds its final settlement while its own tasks are running, and releases when
// they settle. Without it the child exits at the end of its turn, its session_shutdown kills the tasks, and the
// parent is told the run was done while the work was still running.
func TestDelegatedChildSettlesOnlyAfterItsBackgroundTasks(t *testing.T) {
	sub.ResetBgWaitForTest()
	t.Setenv("PIG_SUBAGENT", "1")
	h := StartHost(t, Extension(), HostOptions{Cwd: tmp(t)})
	if !h.Registered("agent_before_settle") {
		t.Fatal("a delegated child does not register the settle drain")
	}
	settled := make(chan struct{})
	go func() {
		h.Fire("agent_before_settle", map[string]any{"outcome": "completed"})
		close(settled)
	}()
	waitForBgSubscription(t, h)
	dispatchBgStatus(t, h, true, 2)

	select {
	case <-settled:
		t.Fatal("the settle returned while the child's tasks were running")
	case <-time.After(300 * time.Millisecond):
	}
	dispatchBgStatus(t, h, false, 0)
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("the settle never returned after the tasks settled")
	}
}

// A top-level session settles without waiting: the drain is a delegated child's, so an interactive session keeps
// handing control back at the end of its turn while its tasks run behind it.
func TestTopLevelSessionDoesNotHoldItsSettle(t *testing.T) {
	sub.ResetBgWaitForTest()
	h := StartHost(t, Extension(), HostOptions{Cwd: tmp(t)})
	if h.Registered("agent_before_settle") {
		t.Error("a top-level session registered the settle drain")
	}
}
