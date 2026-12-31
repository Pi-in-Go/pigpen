package pi_subagents

// The v0.91 host events: `task:subagent:lifecycle` for a foreground single run (started, then completed/failed/aborted;
// payload has no prompt text) and `subagent:jobs-changed` ({version:1}), emitted as the run registry changes in a UI
// session so hosts can refresh without polling. Both use the session's bus bound at session start or at a tool call;
// a session with no bus, or after shutdown, drops them without failing the run.

import (
	"strings"
	"sync/atomic"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	lifecycleEvent   = "task:subagent:lifecycle"
	jobsChangedEvent = "subagent:jobs-changed"
)

var fleetJobsEventEnabled atomic.Bool

// bindHostEvents binds this session's event bus as the emitter for lifecycle/jobs-changed and the bridge (event_bridge.go),
// and records whether the host has a UI (jobs-changed fires only in UI sessions, as upstream's job tracker does).
func bindHostEvents(ctx sdk.Context) {
	setBridgeEmitter(func(channel string, data any) error { return ctx.Events().Emit(channel, data) })
	fleetJobsEventEnabled.Store(ctx.HasUI())
}

func emitJobsChanged() {
	if !fleetJobsEventEnabled.Load() {
		return
	}
	_ = emitOnThisSession(jobsChangedEvent, map[string]any{"version": 1})
}

func emitLifecycle(id, status, agent, description string, success *bool) {
	payload := map[string]any{
		"id": id, "status": status, "agent": agent, "description": description, "mode": "foreground",
	}
	if success != nil {
		payload["success"] = *success
	}
	_ = emitOnThisSession(lifecycleEvent, payload)
}

// runDescription is the lifecycle description: the launch label when set, else the agent's description, else its name.
func runDescription(a *AgentConfig, label string) string {
	if trimmed := strings.TrimSpace(label); trimmed != "" {
		return trimmed
	}
	if a != nil {
		if trimmed := strings.TrimSpace(a.Description); trimmed != "" {
			return trimmed
		}
		if a.Name != "" {
			return a.Name
		}
	}
	return ""
}
