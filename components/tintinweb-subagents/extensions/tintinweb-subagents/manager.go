package tintinweb_subagents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The agent manager: records, the concurrency limit and the queue. upstream: src/agent-manager.ts (the background
// slots, spawn, abort, steer and consume).

const defaultMaxConcurrent = 10 // background agents running at once. upstream: agent-manager.ts:55

// stopReasonSessionEnd marks an agent stopped by the session shutting down (not by the user or caller).
const stopReasonSessionEnd = "session_end"

// agent statuses. upstream: src/types.ts AgentRecord.status.
const (
	statusQueued    = "queued"
	statusRunning   = "running"
	statusCompleted = "completed"
	statusSteered   = "steered" // wrapped up at the turn limit
	statusStopped   = "stopped"
	statusAborted   = "aborted"
	statusError     = "error"
)

type agentRecord struct {
	ID, Type, Description, Name       string
	ToolCallID                        string // the Agent call that started a background agent (the notification's <tool-use-id>)
	Handle, Alias                     string // how the agent is addressed besides its id: its type (explore, explore-2) and its name
	Status                            string
	Result, Error                     string
	StopReason                        string // "session_end": stopped by the session shutting down, not by the user
	SessionFile                       string // the child's persisted session, when it has one
	Background                        bool
	StartedAt, CompletedAt            time.Time
	ToolUses, Tokens, Turns           int
	InputTokens, OutputTokens         int
	CacheReadTokens, CacheWriteTokens int
	Cost                              float64
	WrappedUp                         bool
	Consumed                          bool
	NotificationPending               bool // a background completion is held and has not reached the model yet

	spec    childSpec
	child   child
	done    chan struct{}
	cancel  context.CancelFunc
	stopped bool // stopped by the user or the parent (not a failure)
	started chan struct{}
}

func newAgentID() string {
	b := make([]byte, 9)
	rand.Read(b)
	return hex.EncodeToString(b)[:17]
}

type manager struct {
	mu            sync.Mutex
	records       map[string]*agentRecord
	order         []string
	maxConcurrent int
	running       int
	queue         []*agentRecord
	start         childStarter
	// onSettle runs once a record has settled (completed, stopped or failed).
	onSettle func(*agentRecord)
}

func newManager(start childStarter, onSettle func(*agentRecord)) *manager {
	return &manager{records: map[string]*agentRecord{}, maxConcurrent: defaultMaxConcurrent, start: start, onSettle: onSettle}
}

func (m *manager) get(id string) *agentRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.records[id]
}

var notHandle = regexp.MustCompile(`[^a-z0-9_-]+`)

// handleBase is the slug of a type or a name: lowercase, `[a-z0-9_-]` only. upstream: mention.ts handleBase.
func handleBase(s string) string {
	slug := notHandle.ReplaceAllString(strings.ToLower(s), "-")
	slug = strings.Trim(slug, "-")
	if r := []rune(slug); len(r) > 32 {
		slug = strings.TrimRight(string(r[:32]), "-")
	}
	if slug == "" {
		return "agent"
	}
	return slug
}

// assignHandle is base, else base-2, base-3, ... the first form no agent holds. The caller holds m.mu.
func (m *manager) assignHandle(base string) string {
	taken := map[string]bool{}
	for _, r := range m.records {
		taken[r.Handle], taken[r.Alias] = true, true
	}
	candidate := base
	for n := 2; taken[candidate]; n++ {
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
	return candidate
}

// resolveID accepts an agent id, a unique prefix of one, or an agent's name.
func (m *manager) resolve(idOrName string) *agentRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.records[idOrName]; r != nil {
		return r
	}
	var found *agentRecord
	for _, id := range m.order {
		r := m.records[id]
		if idOrName != "" && (strings.HasPrefix(id, idOrName) || r.Handle == idOrName || r.Alias == idOrName || (r.Name != "" && r.Name == idOrName)) {
			if found != nil {
				return nil
			}
			found = r
		}
	}
	return found
}

func (m *manager) list() []*agentRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*agentRecord, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.records[id])
	}
	return out
}

// spawn creates an agent: it starts at once, or is queued behind the concurrency limit (background agents only;
// a foreground agent is not limited, as `maxConcurrentForeground` defaults to unlimited). upstream: agent-manager.ts spawn.
func (m *manager) spawn(typ, description, name string, spec childSpec, background bool) *agentRecord {
	r := &agentRecord{ID: newAgentID(), Type: typ, Description: description, Name: name, Background: background, spec: spec,
		done: make(chan struct{}), started: make(chan struct{}), Status: statusQueued, StartedAt: time.Now()}
	m.mu.Lock()
	m.records[r.ID] = r
	m.order = append(m.order, r.ID)
	r.Handle = m.assignHandle(handleBase(typ))
	if name != "" {
		r.Alias = m.assignHandle(handleBase(name))
	}
	if background && m.running >= m.maxConcurrent {
		m.queue = append(m.queue, r)
		m.mu.Unlock()
		return r
	}
	if background {
		m.running++
	}
	r.Status = statusRunning
	m.mu.Unlock()
	go m.run(r)
	return r
}

// run executes one agent to completion, then releases its slot and starts the next queued agent.
func (m *manager) run(r *agentRecord) {
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	r.cancel = cancel // abort reads it under the lock
	r.StartedAt = time.Now()
	m.mu.Unlock()
	c, err := m.start(ctx, r.spec)
	close(r.started)
	var res *childResult
	if err == nil {
		m.mu.Lock()
		r.child = c
		stop := r.stopped
		m.mu.Unlock()
		if stop {
			c.abort()
		}
		res, err = c.wait()
	}
	m.mu.Lock()
	r.CompletedAt = time.Now()
	switch {
	case r.stopped:
		r.Status = statusStopped
		if res != nil {
			r.Result = res.Text
		}
	case err != nil:
		r.Status = statusError
		r.Error = err.Error()
	// A hard abort keeps "aborted"; then a failed final turn is an "error"; then "steered" or "completed".
	// upstream: agent-manager.ts:850-862.
	case res.Aborted:
		r.Status = statusAborted
	case res.Failure != "":
		r.Status = statusError
		r.Error = res.Failure
	case res.WrappedUp:
		r.Status = statusSteered
	default:
		r.Status = statusCompleted
	}
	if res != nil {
		r.Result, r.ToolUses, r.Tokens, r.Turns, r.WrappedUp = res.Text, res.ToolUses, res.Tokens, res.Turns, res.WrappedUp
		r.SessionFile = res.SessionFile
		r.InputTokens, r.OutputTokens = res.InputTokens, res.OutputTokens
		r.CacheReadTokens, r.CacheWriteTokens, r.Cost = res.CacheReadTokens, res.CacheWriteTokens, res.Cost
	}
	if r.Background {
		r.NotificationPending = !r.Consumed
		m.running--
	}
	var next *agentRecord
	if len(m.queue) > 0 && m.running < m.maxConcurrent {
		next = m.queue[0]
		m.queue = m.queue[1:]
		m.running++
		next.Status = statusRunning
	}
	m.mu.Unlock()
	cancel()
	if m.onSettle != nil {
		m.onSettle(r)
	}
	close(r.done)
	if next != nil {
		go m.run(next)
	}
}

// awaitStartup waits until the agent has been started (it may be queued first), or fails.
func (m *manager) awaitStartup(r *agentRecord, timeout time.Duration) error {
	select {
	case <-r.started:
		return nil
	case <-r.done:
		return nil
	case <-time.After(timeout):
		return errors.New("the agent did not start in time")
	}
}

// abort stops a running or queued agent; it reports false for one that is not running. A stop reason ("session_end")
// marks the stop as the session's, not the user's. upstream: agent-manager.ts abort.
func (m *manager) abort(r *agentRecord, reason ...string) bool {
	m.mu.Lock()
	switch r.Status {
	case statusQueued:
		for i, q := range m.queue {
			if q == r {
				m.queue = append(m.queue[:i], m.queue[i+1:]...)
				break
			}
		}
		if len(reason) > 0 && reason[0] != "" {
			r.StopReason = reason[0]
		}
		r.Status, r.stopped, r.CompletedAt = statusStopped, true, time.Now()
		if r.Background {
			r.NotificationPending = !r.Consumed
		}
		m.mu.Unlock()
		close(r.started)
		if m.onSettle != nil {
			m.onSettle(r)
		}
		close(r.done)
		return true
	case statusRunning:
		r.stopped = true
		if len(reason) > 0 && reason[0] != "" {
			r.StopReason = reason[0]
		}
		c := r.child
		cancel := r.cancel
		m.mu.Unlock()
		if c != nil {
			c.abort()
		} else if cancel != nil {
			cancel()
		}
		return true
	}
	m.mu.Unlock()
	return false
}

// steer sends a message into a running agent. upstream: the steer_subagent tool.
func (m *manager) steer(r *agentRecord, message string) error {
	m.mu.Lock()
	status, c := r.Status, r.child
	m.mu.Unlock()
	if status != statusRunning || c == nil {
		return fmt.Errorf("Agent %s is not running (status: %s).", r.ID, status)
	}
	return c.steer(message)
}

// consume marks a finished agent's result as handed to the model, so its notification is not sent. It reports
// false for an unknown or still-running agent. upstream: agent-manager.ts consumeResult.
func (m *manager) consume(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[id]
	if r == nil || r.Status == statusRunning || r.Status == statusQueued {
		return false
	}
	r.Consumed = true
	r.NotificationPending = false
	return true
}

// abortAll stops every agent (the session ends). A reason ("session_end") marks the stops as the session's.
func (m *manager) abortAll(reason ...string) {
	for _, r := range m.list() {
		m.abort(r, reason...)
	}
}

// isSettled reports whether an agent's run has finished (its done channel is closed).
func (m *manager) isSettled(r *agentRecord) bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// isSettling reports whether a terminal record's run is still unwinding. upstream: agent-manager.ts isSettling.
func (m *manager) isSettling(r *agentRecord) bool {
	return !m.isSettled(r)
}

// waitSettled waits up to timeout for an agent's run to finish; it reports whether it settled in time.
// upstream: agent-manager.ts waitForSettled.
func (m *manager) waitSettled(r *agentRecord, timeout time.Duration) bool {
	if timeout <= 0 {
		return m.isSettled(r)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-r.done:
		return true
	case <-timer.C:
		return false
	}
}

func msOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func durationMsBetween(start, end time.Time, now int64) int64 {
	if !end.IsZero() {
		return end.Sub(start).Milliseconds()
	}
	return now - start.UnixMilli()
}

// usageReported is the pi Usage shape reports carry, or nil when nothing was spent. upstream: usage.ts toReportedUsage.
func usageReported(input, output, cacheRead, cacheWrite int, cost float64, fallbackTotal int) map[string]any {
	if input == 0 && output == 0 && cacheRead == 0 && cacheWrite == 0 && cost == 0 && fallbackTotal == 0 {
		return nil
	}
	total := input + output + cacheRead + cacheWrite
	if total == 0 {
		total = fallbackTotal
	}
	return map[string]any{
		"input": input, "output": output, "cacheRead": cacheRead, "cacheWrite": cacheWrite,
		"totalTokens": total,
		"cost":        map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": cost},
	}
}

// infoLocked builds the SubagentInfo shape the lifecycle events and RPC snapshots carry. Caller holds m.mu.
func (m *manager) infoLocked(r *agentRecord, now int64) map[string]any {
	info := map[string]any{
		"id": r.ID, "type": r.Type, "description": r.Description, "status": r.Status, "depth": 1,
		"startedAt":  msOf(r.StartedAt),
		"durationMs": durationMsBetween(r.StartedAt, r.CompletedAt, now),
		"toolUses":   r.ToolUses,
	}
	if !r.CompletedAt.IsZero() {
		info["completedAt"] = msOf(r.CompletedAt)
	}
	if r.Result != "" {
		info["result"] = r.Result
	}
	if r.Error != "" {
		info["error"] = r.Error
	}
	if r.StopReason != "" {
		info["stopReason"] = r.StopReason
	}
	if r.SessionFile != "" {
		info["sessionFile"] = r.SessionFile
	}
	if usage := usageReported(r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.Cost, r.Tokens); usage != nil {
		info["usage"] = usage
	}
	if r.Tokens > 0 {
		info["tokens"] = map[string]any{"input": r.InputTokens, "output": r.OutputTokens, "total": r.Tokens}
	}
	return info
}

// info is a record's SubagentInfo, as the lifecycle events carry it.
func (m *manager) info(r *agentRecord) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.infoLocked(r, time.Now().UnixMilli())
}

// usageEvent is the per-message subagents:usage payload this port can report: one per run at settle, carrying the
// spend the child's session stats reported. upstream: index.ts onUsage.
func (m *manager) usageEvent(r *agentRecord) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	usage := usageReported(r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.Cost, r.Tokens)
	if usage == nil {
		return nil
	}
	data := map[string]any{
		"id": r.ID, "type": r.Type, "description": r.Description, "depth": 1, "usage": usage,
	}
	if r.spec.Model != "" {
		data["model"] = r.spec.Model
	}
	if r.spec.Thinking != "" {
		data["thinking"] = r.spec.Thinking
	}
	return data
}

// snapshotLocked is the RPC get/list shape: SubagentInfo plus notificationPending and settling. Caller holds m.mu.
func (m *manager) snapshotLocked(r *agentRecord, now int64) map[string]any {
	snap := m.infoLocked(r, now)
	terminal := r.Status != statusRunning && r.Status != statusQueued
	if terminal && !m.isSettled(r) {
		snap["settling"] = true
	}
	if r.NotificationPending && !r.Consumed {
		snap["notificationPending"] = true
	}
	return snap
}

func (m *manager) snapshot(r *agentRecord) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked(r, time.Now().UnixMilli())
}

// snapshots returns every record (any status), newest first. upstream: agent-manager.ts listAgents.
func (m *manager) snapshots() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	recs := make([]*agentRecord, 0, len(m.order))
	for _, id := range m.order {
		if r := m.records[id]; r != nil {
			recs = append(recs, r)
		}
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].StartedAt.After(recs[j].StartedAt) })
	now := time.Now().UnixMilli()
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		out = append(out, m.snapshotLocked(r, now))
	}
	return out
}

// agentRecordEntryType is the session entry a finished agent appends, so get_subagent_result can answer after
// eviction or a reload. upstream: agent-record-entry.ts AGENT_RECORD_ENTRY_TYPE.
const agentRecordEntryType = "subagents:record"

// agentRecordEntry is the persisted snapshot of a finished agent.
type agentRecordEntry struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Result      string `json:"result,omitempty"`
	Error       string `json:"error,omitempty"`
	StartedAt   int64  `json:"startedAt"`
	CompletedAt int64  `json:"completedAt,omitempty"`
	SessionFile string `json:"sessionFile,omitempty"`
	Handle      string `json:"handle,omitempty"`
	Alias       string `json:"alias,omitempty"`
	StopReason  string `json:"stopReason,omitempty"`
	Background  bool   `json:"background,omitempty"`
}

// recordEntry snapshots a record for the session log. upstream: agent-record-entry.ts agentRecordEntryData.
func (m *manager) recordEntry(r *agentRecord) *agentRecordEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.ID == "" || r.Type == "" || r.Status == "" {
		return nil
	}
	return &agentRecordEntry{
		ID: r.ID, Type: r.Type, Description: r.Description, Status: r.Status,
		Result: r.Result, Error: r.Error,
		StartedAt: msOf(r.StartedAt), CompletedAt: msOf(r.CompletedAt),
		SessionFile: r.SessionFile, Handle: r.Handle, Alias: r.Alias,
		StopReason: r.StopReason, Background: r.Background,
	}
}
