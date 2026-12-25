package pi_subagents

import (
	"testing"
	"time"
)

// Internals for the external tests (run_host_test.go, which uses the fake host of package pi_subagents_test).

type ChildRequest = childRequest
type ChildResult = childResult

var (
	Eq           = eq
	WriteFile    = writeFile
	Tmp          = tmp
	AgentMD      = agentMD
	WithTempHome = withTempHome
	// SetChildSessionDir pins the directory a launch gives its child's session (the start hook derives it from the
	// host's session, which the fake reports without one); fork_host_test.go needs it set before a forked launch.
	// ChildSessionDirFor reads it back so a test can restore what it replaced.
	SetChildSessionDir = setChildSessionDir
	ChildSessionDirFor = childSessionDirFor
)

// ErrCancelled is the child runner's cancellation error: the run's control channel closed (a stop, an interrupt, or
// the deadline) and the child ended with it.
var ErrCancelled = errCancelled

// SetRunChild replaces the child runner for one test.
func SetRunChild(t *testing.T, f func(done <-chan struct{}, req ChildRequest) (ChildResult, error)) {
	old := runChild
	t.Cleanup(func() {
		// A detached child may still be starting when its test ends, and it reads the runner when it starts:
		// wait for the registry to settle first, so the swap is ordered after that read (the race detector sees
		// the otherwise unsynchronized pair, and a run that never settles must not hold the cleanup forever).
		waitForRunsToSettle()
		runChild = old
	})
	runChild = f
}

// waitForRunsToSettle waits for the runs still in the registry to end, or for a second.
func waitForRunsToSettle() {
	deadline := time.Now().Add(time.Second)
	for len(fleet.active()) > 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
}

// ToolParamNames are the parameters of the subagent tool's schema (the original's), and OriginalCommands its commands.
func ToolParamNames() []string {
	props, _ := toolDefs()[subagentName].Parameters["properties"].(map[string]any)
	var names []string
	for k := range props {
		names = append(names, k)
	}
	return names
}

var Refusal = refusal

// The event bridge (event_bridge.go) for the external tests: the two channels a session bridges on, and the link's
// ends a test drives — a parent listening for its children, a child serving its parent's operations, and a session
// sending to one of them.
var (
	EventToParentChannel    = eventToParentChannel
	EventToChildChannel     = eventToChildChannel
	CloseSessionLinkForTest = closeSessionLink
	SendToChildForTest      = sendToChild
	ServeParentLinkForTest  = serveParentLink
)

// bg_wait (bgwait.go) for the external tests: the endpoint's presence is cached for the whole process (a session
// without pig-bg-tasks must not pay the primer bound on every settle), so a test that wants to observe the endpoint
// answers for itself first clears it; and a parked question is what stops a wait on attention, so a test parks one
// without a child connection.
var (
	ResetBgEndpointForTest = func() {
		bgEndpoint.mu.Lock()
		bgEndpoint.known, bgEndpoint.present = false, false
		bgEndpoint.mu.Unlock()
	}
	SignalAttentionForTest = signalAttention
	ClearAttentionForTest  = clearAttention
	// ResetBgWaitForTest starts a wait test from a clean slate: the endpoint's presence is cached for the whole
	// process (a session without pig-bg-tasks must not pay the primer bound on every settle) and a parked question is
	// global too (contact_test.go parks one), so a wait that must run to its own condition clears both.
	ResetBgWaitForTest = func() {
		ResetBgEndpointForTest()
		attentionMu.Lock()
		parkedQuestion = ""
		attentionMu.Unlock()
	}
	// BgTasksPrimerBound is how long a wait gives the endpoint to answer before it reports the endpoint absent — a
	// test that must not hang on an endpoint nobody answers bounds its own wait by it.
	BgTasksPrimerBound = bgTasksPrimerTimeout
)

// The session id a start hook binds (parent.go) — a host test that fires session_start leaves one behind for every
// test after it, the way it leaves the session directory, so a test reads the id back and puts it where it found it.
var (
	ParentSessionIDForTest    = parentSessionIDFor
	SetParentSessionIDForTest = setParentSessionID
)

// ListenParentLinkForTest opens a parent link for a session at the agreed path (link.go) and returns how to close it.
func ListenParentLinkForTest(t *testing.T, session string) func() {
	t.Helper()
	l, err := listenParentLink(session)
	if err != nil {
		t.Fatalf("listenParentLink(%s): %v", session, err)
	}
	return l.close
}

// StartPaneFake is a scripted herdr-core whose parent terminal is "t1"; it returns its socket and a counter of the calls
// it got for a method.
func StartPaneFake(t *testing.T, answer string) (string, func(method string) int) {
	s, calls, _ := StartPaneFakeParams(t, answer)
	return s, calls
}

// StartPaneFakeParams is StartPaneFake that also returns the params of every call to a method.
func StartPaneFakeParams(t *testing.T, answer string) (string, func(method string) int, func(method string) []map[string]any) {
	r := newPaneRig(t, bothLabels, []string{"idle/0", "working/0", "blocked/1", "blocked/1", "working/1", "done/2"}, answer)
	return r.fake.socket, func(m string) int { return len(r.fake.calls(m)) }, r.fake.calls
}

// StartRexFake is a scripted rex CLI at /rex/bin/rex whose session is "session:s" and parent block "block:p"; it returns
// a counter of the calls it got for a command.
func StartRexFake(t *testing.T, answer string) func(cmd string) int {
	return newRexRig(t, []string{"idle", "working", "done"}, answer).count
}
