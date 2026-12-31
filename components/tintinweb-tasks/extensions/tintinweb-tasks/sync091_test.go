package tintinweb_tasks_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tintinweb_tasks "github.com/MichaelKinsy/pigpen/tintinweb-tasks"
)

// TestTaskUpdateWarnsOnOpenBlockers covers v0.9.1 #71: a manual status move past open blockers applies
// and returns a warning naming them, while TaskExecute still refuses.
func TestTaskUpdateWarnsOnOpenBlockers(t *testing.T) {
	useEnv(t, "PI_TASKS", "off")
	useConfig(t, obj{})
	r := startRig(t, "")
	unping := r.onBus("subagents:rpc:ping", func(data any) {
		r.emit("subagents:rpc:ping:reply:"+data.(map[string]any)["requestId"].(string), obj{"success": true, "data": obj{"version": 2.0}})
	})
	defer unping()
	r.fireEvent("session_start", obj{"reason": "startup"})
	r.emit("subagents:ready", obj{})

	r.must("TaskCreate", obj{"subject": "Blocker", "description": "d"}) // #1
	r.must("TaskCreate", obj{"subject": "Blocked", "description": "d"}) // #2
	r.must("TaskUpdate", obj{"taskId": "2", "addBlockedBy": arr{"1"}})

	text := r.must("TaskUpdate", obj{"taskId": "2", "status": "in_progress"})
	if !contains(text, "warning") || !contains(text, "open blockers") || !contains(text, "#1") {
		t.Fatalf("expected an open-blocker warning naming #1, got %q", text)
	}
	if got := r.must("TaskGet", obj{"taskId": "2"}); !contains(got, "Status: in_progress") {
		t.Fatalf("the status change must still apply, got %q", got)
	}

	// Same status again: no repeated warning.
	if got := r.must("TaskUpdate", obj{"taskId": "2", "status": "in_progress"}); contains(got, "open blockers") {
		t.Fatalf("unchanged status must not repeat the blocker warning, got %q", got)
	}

	// Moving to completed with an open blocker warns too.
	if got := r.must("TaskUpdate", obj{"taskId": "2", "status": "completed"}); !contains(got, "open blockers") || !contains(got, "#1") {
		t.Fatalf("expected the blocker warning on completed, got %q", got)
	}

	// A combined status + addBlockedBy call sees the final blocker set.
	r.must("TaskCreate", obj{"subject": "Third", "description": "d"}) // #3
	combo := r.must("TaskUpdate", obj{"taskId": "3", "status": "in_progress", "addBlockedBy": arr{"1"}})
	if !contains(combo, "open blockers") || !contains(combo, "#1") {
		t.Fatalf("expected the combined update to warn, got %q", combo)
	}

	// Once the blocker is completed, no warning.
	r.must("TaskCreate", obj{"subject": "Fourth", "description": "d"}) // #4
	r.must("TaskUpdate", obj{"taskId": "4", "addBlockedBy": arr{"1"}})
	// #1 is still pending here; complete it first, then move #4.
	r.must("TaskUpdate", obj{"taskId": "1", "status": "completed"})
	if got := r.must("TaskUpdate", obj{"taskId": "4", "status": "in_progress"}); contains(got, "open blockers") {
		t.Fatalf("a completed blocker must not warn, got %q", got)
	}

	// TaskExecute still refuses an open blocker.
	r.must("TaskCreate", obj{"subject": "Exec", "description": "d", "agentType": "general-purpose"}) // #5
	r.must("TaskUpdate", obj{"taskId": "5", "addBlockedBy": arr{"4"}})
	r.must("TaskUpdate", obj{"taskId": "4", "status": "pending"}) // #4 is open again
	if got := r.must("TaskExecute", obj{"task_ids": arr{"5"}}); !contains(got, "blocked by #4") {
		t.Fatalf("TaskExecute must still refuse an open blocker, got %q", got)
	}
}

// TestTaskStopUnconfirmed covers v0.9.1 #46/#69: a failed or timed-out stop RPC is reported as not
// confirmed while the task is still marked completed.
func TestTaskStopUnconfirmed(t *testing.T) {
	t.Run("stop RPC error reports not confirmed and completes the task", func(t *testing.T) {
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{})
		r := startRig(t, "")
		m := installSubagents(r)
		defer m.unsub()
		r.must("TaskCreate", obj{"subject": "Ghost", "description": "d", "agentType": "general-purpose"})
		r.must("TaskExecute", obj{"task_ids": arr{"1"}})
		m.mu.Lock()
		m.spawned = nil // pi-subagents no longer knows the agent
		m.mu.Unlock()

		got := r.must("TaskStop", obj{"task_id": "1"})
		if !contains(got, "stop requested — not confirmed") || !contains(got, "reconcile") {
			t.Fatalf("expected an unconfirmed stop message, got %q", got)
		}
		if g := r.must("TaskGet", obj{"taskId": "1"}); !contains(g, "Status: completed") {
			t.Fatalf("the task must still be marked completed, got %q", g)
		}
	})

	t.Run("stop RPC timeout reports not confirmed and completes the task", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(150*time.Millisecond, 100*time.Millisecond)()
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{})
		r := startRig(t, "")
		unping := r.onBus("subagents:rpc:ping", func(data any) {
			r.emit("subagents:rpc:ping:reply:"+data.(map[string]any)["requestId"].(string), obj{"success": true, "data": obj{"version": 2.0}})
		})
		defer unping()
		unspawn := r.onBus("subagents:rpc:spawn", func(data any) {
			r.emit("subagents:rpc:spawn:reply:"+data.(map[string]any)["requestId"].(string), obj{"success": true, "data": obj{"id": "agent-timeout"}})
		})
		defer unspawn()
		r.emit("subagents:ready", obj{})
		r.must("TaskCreate", obj{"subject": "Slow stop", "description": "d", "agentType": "general-purpose"})
		r.must("TaskExecute", obj{"task_ids": arr{"1"}})

		got := r.must("TaskStop", obj{"task_id": "1"})
		if !contains(got, "stop requested — not confirmed") {
			t.Fatalf("expected an unconfirmed stop message, got %q", got)
		}
		if g := r.must("TaskGet", obj{"taskId": "1"}); !contains(g, "Status: completed") {
			t.Fatalf("the task must still be marked completed, got %q", g)
		}
	})
}

// delayedSpawnMock answers the first immediate spawns and holds the rest so a test can deliver a reply
// after TaskExecute's spawn timeout.
type delayedSpawnMock struct {
	t *testing.T
	r *rig

	mu        sync.Mutex
	pending   []string
	stopped   []string
	count     int
	immediate int
	unsubs    []func()
}

func installDelayedSpawn(t *testing.T, r *rig, immediate int) *delayedSpawnMock {
	m := &delayedSpawnMock{t: t, r: r, immediate: immediate}
	m.unsubs = append(m.unsubs, r.onBus("subagents:rpc:ping", func(data any) {
		r.emit("subagents:rpc:ping:reply:"+data.(map[string]any)["requestId"].(string), obj{"success": true, "data": obj{"version": 2.0}})
	}))
	m.unsubs = append(m.unsubs, r.onBus("subagents:rpc:spawn", func(data any) {
		d := data.(map[string]any)
		requestID := d["requestId"].(string)
		m.mu.Lock()
		m.count++
		n := m.count
		if n <= m.immediate {
			m.mu.Unlock()
			r.emit("subagents:rpc:spawn:reply:"+requestID, obj{"success": true, "data": obj{"id": fmt.Sprintf("agent-%d", n)}})
			return
		}
		m.pending = append(m.pending, requestID)
		m.mu.Unlock()
	}))
	m.unsubs = append(m.unsubs, r.onBus("subagents:rpc:stop", func(data any) {
		d := data.(map[string]any)
		requestID := d["requestId"].(string)
		agentID, _ := d["agentId"].(string)
		m.mu.Lock()
		m.stopped = append(m.stopped, agentID)
		m.mu.Unlock()
		r.emit("subagents:rpc:stop:reply:"+requestID, obj{"success": true})
	}))
	r.emit("subagents:ready", obj{})
	return m
}

func (m *delayedSpawnMock) replyLate(agentID string) {
	m.mu.Lock()
	if len(m.pending) == 0 {
		m.mu.Unlock()
		m.t.Fatal("no pending spawn request to answer")
	}
	requestID := m.pending[0]
	m.pending = m.pending[1:]
	m.mu.Unlock()
	m.r.emit("subagents:rpc:spawn:reply:"+requestID, obj{"success": true, "data": obj{"id": agentID}})
}

func (m *delayedSpawnMock) stoppedAgents() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.stopped...)
}

func (m *delayedSpawnMock) unsub() {
	for _, u := range m.unsubs {
		u()
	}
}

// TestTaskExecuteSpawnTimeoutLateReply covers v0.9.1 #48: a timed-out spawn leaves the task in_progress and
// keeps listening for a late reply for the late-reply window.
func TestTaskExecuteSpawnTimeoutLateReply(t *testing.T) {
	t.Run("links a late-replying agent so its completion settles the task", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(100*time.Millisecond, 100*time.Millisecond)()
		defer tintinweb_tasks.SetLateReplyWindow(5 * time.Second)()
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{})
		r := startRig(t, "")
		m := installDelayedSpawn(t, r, 0)
		defer m.unsub()
		r.must("TaskCreate", obj{"subject": "Slow", "description": "d", "agentType": "general-purpose"})

		text := r.must("TaskExecute", obj{"task_ids": arr{"1"}})
		if !contains(text, "spawn timed out") {
			t.Fatalf("expected a spawn timeout message, got %q", text)
		}
		if got := r.must("TaskGet", obj{"taskId": "1"}); !contains(got, "Status: in_progress") {
			t.Fatalf("a timeout must leave the task in_progress, got %q", got)
		}

		m.replyLate("agent-late")
		got := r.must("TaskGet", obj{"taskId": "1"})
		if !contains(got, "Status: in_progress") || !contains(got, "agent-late") {
			t.Fatalf("the late reply must link the agent, got %q", got)
		}
		if stopped := m.stoppedAgents(); len(stopped) != 0 {
			t.Fatalf("a linked late agent must not be stopped, got %v", stopped)
		}

		r.emit("subagents:completed", obj{"id": "agent-late", "result": "done"})
		if after := r.must("TaskGet", obj{"taskId": "1"}); !contains(after, "Status: completed") {
			t.Fatalf("the late agent's completion must settle the task, got %q", after)
		}
	})

	t.Run("stops a late-replying agent when the task was reset in the meantime", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(100*time.Millisecond, 100*time.Millisecond)()
		defer tintinweb_tasks.SetLateReplyWindow(5 * time.Second)()
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{})
		r := startRig(t, "")
		m := installDelayedSpawn(t, r, 0)
		defer m.unsub()
		r.must("TaskCreate", obj{"subject": "Slow", "description": "d", "agentType": "general-purpose"})

		r.must("TaskExecute", obj{"task_ids": arr{"1"}})
		r.must("TaskUpdate", obj{"taskId": "1", "status": "pending"})

		m.replyLate("agent-orphan")
		if stopped := m.stoppedAgents(); len(stopped) != 1 || stopped[0] != "agent-orphan" {
			t.Fatalf("the late agent must be stopped, got %v", stopped)
		}
		got := r.must("TaskGet", obj{"taskId": "1"})
		if !contains(got, "Status: pending") || contains(got, "agent-orphan") {
			t.Fatalf("a reset task must not adopt the late agent, got %q", got)
		}
	})

	t.Run("ignores a reply arriving after the late-reply window", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(100*time.Millisecond, 100*time.Millisecond)()
		defer tintinweb_tasks.SetLateReplyWindow(100 * time.Millisecond)()
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{})
		r := startRig(t, "")
		m := installDelayedSpawn(t, r, 0)
		defer m.unsub()
		r.must("TaskCreate", obj{"subject": "Slow", "description": "d", "agentType": "general-purpose"})

		r.must("TaskExecute", obj{"task_ids": arr{"1"}})
		deadline := time.Now().Add(3 * time.Second)
		for {
			left := false
			for ch, ids := range r.extBusSnapshot() {
				if strings.HasPrefix(ch, "subagents:rpc:spawn:reply:") && len(ids) > 0 {
					left = true
				}
			}
			if !left {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the late-reply listener was not removed after the window")
			}
			time.Sleep(5 * time.Millisecond)
		}

		m.replyLate("agent-too-late")
		got := r.must("TaskGet", obj{"taskId": "1"})
		if contains(got, "agent-too-late") {
			t.Fatalf("a reply after the window must be ignored, got %q", got)
		}
		if stopped := m.stoppedAgents(); len(stopped) != 0 {
			t.Fatalf("a reply after the window must not stop anything, got %v", stopped)
		}
	})

	t.Run("stops a late-replying agent after a session switch instead of linking a reused task ID", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(100*time.Millisecond, 100*time.Millisecond)()
		defer tintinweb_tasks.SetLateReplyWindow(5 * time.Second)()
		useEnv(t, "PI_TASKS", "")
		useConfig(t, obj{})
		r := startRig(t, "")
		m := installDelayedSpawn(t, r, 0)
		defer m.unsub()
		r.fireEvent("session_start", obj{"reason": "startup"})
		r.must("TaskCreate", obj{"subject": "Slow", "description": "d", "agentType": "general-purpose"})
		r.must("TaskExecute", obj{"task_ids": arr{"1"}})

		// /new: the store moves to session B's file, where task IDs restart at 1.
		r.setSession("s2", true)
		r.fireEvent("session_start", obj{"reason": "new"})
		r.must("TaskCreate", obj{"subject": "Unrelated", "description": "d"})
		r.must("TaskUpdate", obj{"taskId": "1", "status": "in_progress"})

		m.replyLate("agent-stray")
		if stopped := m.stoppedAgents(); len(stopped) != 1 || stopped[0] != "agent-stray" {
			t.Fatalf("a late agent after a session switch must be stopped, got %v", stopped)
		}
		got := r.must("TaskGet", obj{"taskId": "1"})
		if !contains(got, "Unrelated") || contains(got, "agent-stray") {
			t.Fatalf("the new session's task 1 must not adopt the stray agent, got %q", got)
		}
	})

	t.Run("keeps a cascaded task in_progress on spawn timeout and links the late agent", func(t *testing.T) {
		defer tintinweb_tasks.SetRPCTimeouts(100*time.Millisecond, 100*time.Millisecond)()
		defer tintinweb_tasks.SetLateReplyWindow(5 * time.Second)()
		useEnv(t, "PI_TASKS", "off")
		useConfig(t, obj{"autoCascade": true})
		r := startRig(t, "")
		m := installDelayedSpawn(t, r, 1)
		defer m.unsub()
		r.fireEvent("turn_start", obj{})
		r.must("TaskCreate", obj{"subject": "A", "description": "d", "agentType": "general-purpose"})
		r.must("TaskCreate", obj{"subject": "B", "description": "d", "agentType": "general-purpose"})
		r.must("TaskUpdate", obj{"taskId": "2", "addBlockedBy": arr{"1"}})
		r.must("TaskExecute", obj{"task_ids": arr{"1"}})

		// Completing agent-1 cascades into task 2, whose spawn times out and must stay in_progress.
		r.emit("subagents:completed", obj{"id": "agent-1", "result": "ok"})
		if mid := r.must("TaskGet", obj{"taskId": "2"}); !contains(mid, "Status: in_progress") {
			t.Fatalf("a cascaded timeout must keep the task in_progress, got %q", mid)
		}
		m.replyLate("agent-late")
		if got := r.must("TaskGet", obj{"taskId": "2"}); !contains(got, "agent-late") {
			t.Fatalf("the late cascade reply must link the agent, got %q", got)
		}
	})
}

// TestWidgetSpinnerSessionShutdown covers v0.9.1 #65: session_shutdown disposes the spinner ticker and the
// next session restarts it when a task is still active.
func TestWidgetSpinnerSessionShutdown(t *testing.T) {
	useEnv(t, "PI_TASKS", "off")
	useConfig(t, obj{})
	var mu sync.Mutex
	active := 0
	restoreTicker := tintinweb_tasks.SetTicker(func(d time.Duration, fn func()) func() {
		mu.Lock()
		active++
		mu.Unlock()
		stopped := false
		return func() {
			mu.Lock()
			if !stopped {
				stopped = true
				active--
			}
			mu.Unlock()
		}
	})
	defer restoreTicker()
	activeTickers := func() int {
		mu.Lock()
		defer mu.Unlock()
		return active
	}

	r := startRig(t, "")
	t.Cleanup(func() { r.fireEvent("session_shutdown", obj{"reason": "quit"}) })
	r.fireEvent("session_start", obj{"reason": "startup"})
	r.must("TaskCreate", obj{"subject": "Spin", "description": "d"})
	r.must("TaskUpdate", obj{"taskId": "1", "status": "in_progress"})
	if got := activeTickers(); got != 1 {
		t.Fatalf("expected one spinner ticker while a task is in progress, got %d", got)
	}

	r.fireEvent("session_shutdown", obj{"reason": "quit"})
	if got := activeTickers(); got != 0 {
		t.Fatalf("session_shutdown must dispose the spinner ticker, got %d", got)
	}

	r.fireEvent("session_start", obj{"reason": "resume"})
	if got := activeTickers(); got != 1 {
		t.Fatalf("the next session must restart the ticker for an active task, got %d", got)
	}
}
