package tintinweb_subagents

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	protocolVersion = 2
	nudgeHold       = 200 * time.Millisecond // a completion notification is held this long for a consume. upstream: index.ts NUDGE_HOLD_MS
)

// app is the extension. upstream: src/index.ts.
type app struct {
	e   *sdk.Extension
	mgr *manager
	mu  sync.Mutex

	cwd             string
	defaultMaxTurns *int
	graceTurns      int
	sessionLayout   string
	cacheRetention  string
	shuttingDown    bool
	rpcUnsubs       []func()
	latest          *sdk.Context
	timers          map[string]*time.Timer
}

func newApp(e *sdk.Extension, start childStarter) *app {
	registerAgents(newRegistry())
	a := &app{e: e, timers: map[string]*time.Timer{}, sessionLayout: "per-parent", cacheRetention: "inherit"}
	a.mgr = newManager(start, a.onSettle)
	return a
}

// reload re-reads the custom agent files for a workspace.
func (a *app) reload(cwd string) {
	st := loadSettings(cwd)
	if st.MaxConcurrent > 0 {
		a.mgr.mu.Lock()
		a.mgr.maxConcurrent = st.MaxConcurrent
		a.mgr.mu.Unlock()
	}
	layout, cache := st.SessionLayout, st.CacheRetention
	if layout == "" {
		layout = "per-parent"
	}
	if cache == "" {
		cache = "inherit"
	}
	a.mu.Lock()
	a.defaultMaxTurns = st.DefaultMaxTurns
	a.graceTurns = st.GraceTurns
	a.sessionLayout = layout
	a.cacheRetention = cache
	a.mu.Unlock()
	setFallbackSubagent(st.FallbackSubagent)
	setDefaultsDisabled(st.DisableDefaultAgents != nil && *st.DisableDefaultAgents)
	custom, warnings := loadCustomAgents(cwd)
	ctx, hasCtx := a.context()
	for _, w := range warnings {
		if hasCtx && ctx.HasUI() {
			ctx.Notify("[pi-subagents] "+w, "warning")
		} else {
			fmt.Fprintf(os.Stderr, "[pi-subagents] %s\n", w)
		}
	}
	a.mu.Lock()
	a.cwd = cwd
	a.mu.Unlock()
	registerAgents(custom)
}

func (a *app) touch(ctx sdk.Context) {
	c := ctx
	a.mu.Lock()
	a.latest = &c
	a.mu.Unlock()
	if ctx.Cwd() != a.cwd {
		a.reload(ctx.Cwd())
	}
}

func (a *app) context() (sdk.Context, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.latest == nil {
		return sdk.Context{}, false
	}
	return *a.latest, true
}

// Extension returns the subagents extension. A child (TINTINWEB_SUBAGENT_DEPTH set) registers nothing: there is no
// nesting in this port.
func Extension() *sdk.Extension {
	e := sdk.New("tintinweb-subagents")
	if os.Getenv(depthEnv) != "" {
		return e
	}
	a := newApp(e, startRPCChild)
	a.register(e)
	return e
}

func (a *app) register(e *sdk.Extension) {
	a.rpcUnsubs = a.registerRPC(e.Events())
	e.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		a.touch(ctx)
		a.reload(ctx.Cwd())
		// Announce this extension, as the original does when it initializes. upstream: index.ts:827.
		_ = ctx.Events().Emit("subagents:ready", map[string]any{})
		return nil, nil
	})
	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, _ map[string]any) (any, error) { a.touch(ctx); return nil, nil })
	e.OnEvent(sdk.EventToolExecutionStart, func(ctx sdk.Context, _ map[string]any) (any, error) { a.touch(ctx); return nil, nil })
	e.OnSessionShutdown(func(ctx sdk.Context, _ map[string]any) (any, error) {
		a.mu.Lock()
		a.shuttingDown = true
		unsubs := a.rpcUnsubs
		a.rpcUnsubs = nil
		for key, t := range a.timers {
			t.Stop()
			delete(a.timers, key)
		}
		a.mu.Unlock()
		for _, unsub := range unsubs {
			if unsub != nil {
				unsub()
			}
		}
		// Stop every agent, marking the stops as session_end (not a user's). upstream: index.ts session_shutdown.
		a.mgr.abortAll("session_end")
		// Every agent is stopped and no more usage can arrive; emit disposed after the abort, as upstream does.
		_ = ctx.Events().Emit("subagents:disposed", map[string]any{})
		return nil, nil
	})
	a.registerTools(e)
	e.Command("agents", "List the agent types and the running agents", a.agentsCommand)
}

// onSettle announces a finished agent on the bus and, for a background one, to the model. upstream: index.ts:560-600.
func (a *app) onSettle(r *agentRecord) {
	ctx, ok := a.context()
	if !ok {
		return
	}
	// Persist the final record so get_subagent_result and resume can answer after eviction or a reload.
	if entry := a.mgr.recordEntry(r); entry != nil {
		_ = ctx.AppendEntry(agentRecordEntryType, entry)
	}
	if usage := a.mgr.usageEvent(r); usage != nil {
		_ = ctx.Events().Emit("subagents:usage", usage)
	}
	data := a.mgr.info(r)
	channel := "subagents:completed"
	if isErrorStatus(r.Status) {
		channel = "subagents:failed"
	}
	_ = ctx.Events().Emit(channel, data)
	if !r.Background {
		return
	}
	a.mgr.mu.Lock()
	consumed := r.Consumed
	a.mgr.mu.Unlock()
	if consumed {
		return
	}
	a.scheduleNudge(r.ID, func() {
		a.mgr.mu.Lock()
		consumed := r.Consumed
		r.NotificationPending = false
		a.mgr.mu.Unlock()
		if consumed {
			return
		}
		turn := true
		_ = ctx.SendMessage("subagent-notification", formatTaskNotification(r, 500), true, sdk.SendMessageOptions{DeliverAs: "followUp", TriggerTurn: &turn})
	})
}

// scheduleNudge holds the completion notification for nudgeHold. The timer is disposed on session_shutdown.
func (a *app) scheduleNudge(key string, send func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	if t := a.timers[key]; t != nil {
		t.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(nudgeHold, func() {
		a.mu.Lock()
		if a.timers[key] == timer {
			delete(a.timers, key)
		}
		shutting := a.shuttingDown
		a.mu.Unlock()
		if shutting {
			return
		}
		send()
	})
	a.timers[key] = timer
}

// stopNotificationTimer cancels a held completion notification, leaving the agent's result consumed state to its caller.
func (a *app) stopNotificationTimer(id string) {
	a.mu.Lock()
	if t := a.timers[id]; t != nil {
		t.Stop()
		delete(a.timers, id)
	}
	a.mu.Unlock()
}

// escapeXML escapes &, < and >, as the original does. upstream: src/xml.ts.
func escapeXML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// isErrorStatus: the statuses announced on subagents:failed. upstream: index.ts:576.
func isErrorStatus(status string) bool {
	return status == statusError || status == statusStopped || status == statusAborted
}

// statusLabel is the human-readable label of a finished agent. upstream: index.ts getStatusLabel.
func statusLabel(r *agentRecord) string {
	switch r.Status {
	case statusError:
		e := r.Error
		if e == "" {
			e = "unknown"
		}
		return "Error: " + e
	case statusAborted:
		return "Aborted (max turns exceeded)"
	case statusSteered:
		return "Wrapped up (turn limit)"
	case statusStopped:
		return "Stopped"
	}
	return "Done"
}

// statusNote is the parenthetical note of a non-normal outcome. upstream: src/status-note.ts getStatusNote.
func statusNote(status string, stopReason ...string) string {
	reason := ""
	if len(stopReason) > 0 {
		reason = stopReason[0]
	}
	switch status {
	case statusStopped:
		if reason == stopReasonSessionEnd {
			return " (stopped when the previous session ended, before completion — output is partial; the task was NOT finished)"
		}
		return " (STOPPED BY THE USER before completion — output is partial; the task was NOT finished)"
	case statusAborted:
		return " (aborted — hit the turn limit before completion; output may be incomplete)"
	case statusSteered:
		return " (wrapped up at the turn limit — output may be partial)"
	}
	return ""
}

// foregroundOutcomeNote is statusNote for a foreground caller, which already holds the whole output.
// upstream: src/status-note.ts getForegroundOutcomeNote.
func foregroundOutcomeNote(status string) string {
	switch status {
	case statusStopped:
		return " (STOPPED BY THE USER — everything the agent produced is above; the task is unfinished)"
	case statusAborted:
		return " (aborted at the turn limit — everything the agent produced is above; the task is unfinished)"
	case statusSteered:
		return " (wrapped up at the turn limit — everything the agent produced is above; the task may be unfinished)"
	}
	return ""
}

// partialOutputSuffix is the output a failed run produced, as a labelled suffix ("" when there is none).
// upstream: src/status-note.ts partialOutputSuffix.
func partialOutputSuffix(result string) string {
	if p := strings.TrimSpace(result); p != "" {
		return "\n\nPartial output before the failure:\n" + p
	}
	return ""
}

// formatTaskNotification is the completion notice the model receives. upstream: index.ts formatTaskNotification.
func formatTaskNotification(r *agentRecord, resultMaxLen int) string {
	preview := "No output."
	if r.Result != "" {
		preview = r.Result
		if u := []rune(preview); len(u) > resultMaxLen {
			preview = string(u[:resultMaxLen]) + "\n...(truncated, use get_subagent_result for full output)"
		}
	}
	dur := r.CompletedAt.Sub(r.StartedAt).Milliseconds()
	lines := []string{"<task-notification>", "<task-id>" + r.ID + "</task-id>"}
	if r.ToolCallID != "" {
		lines = append(lines, "<tool-use-id>"+escapeXML(r.ToolCallID)+"</tool-use-id>")
	}
	return strings.Join(append(lines,
		"<status>"+escapeXML(statusLabel(r))+"</status>",
		fmt.Sprintf("<summary>Agent \"%s\" %s%s</summary>", escapeXML(r.Description), r.Status, statusNote(r.Status, r.StopReason)),
		"<result>"+escapeXML(preview)+"</result>",
		fmt.Sprintf("<usage><total_tokens>%d</total_tokens><tool_uses>%d</tool_uses><duration_ms>%d</duration_ms></usage>", r.Tokens, r.ToolUses, dur),
		"</task-notification>",
	), "\n")
}

// formatElapsed is elapsed time on a screen a person reads: `4s`, `12m 43s`, `3h 37m 17s`, `1d 2h 3m`.
// Whole seconds under a minute; past that the seconds round, carrying upward. upstream: workflow/progress.ts formatElapsed.
func formatElapsed(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 60_000 {
		return fmt.Sprintf("%ds", ms/1000)
	}
	days := ms / 86_400_000
	hours := (ms % 86_400_000) / 3_600_000
	minutes := (ms % 3_600_000) / 60_000
	seconds := (ms%60_000 + 500) / 1000
	if seconds == 60 {
		seconds = 0
		minutes++
	}
	if minutes == 60 {
		minutes = 0
		hours++
	}
	if hours == 24 {
		hours = 0
		days++
	}
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
	}
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}

// formatAge is the coarse age of a past timestamp: `<1m`, `42m`, `5h`, `3d` (floored). upstream: ui/agent-widget.ts formatAge.
func formatAge(timestampMs, nowMs int64) string {
	minutes := (nowMs - timestampMs) / 60_000
	if minutes < 1 {
		return "<1m"
	}
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dd", hours/24)
}

var _ = context.Background
