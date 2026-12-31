package rpiv_todo

import (
	"math"
	"slices"
)

var taskStatuses = map[string]bool{
	statusPending:    true,
	statusInProgress: true,
	statusCompleted:  true,
	statusDeleted:    true,
}

func isSafeInteger(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && math.Abs(f) <= 9007199254740991
}

// isTask validates one persisted task down to every field the renderer reads; a snapshot holding a
// malformed one is skipped whole. upstream: state/replay.ts isTask.
func isTask(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	id, ok := number(m["id"])
	if !ok || !isSafeInteger(id) {
		return false
	}
	if _, ok := m["subject"].(string); !ok {
		return false
	}
	status, ok := m["status"].(string)
	if !ok || !taskStatuses[status] {
		return false
	}
	for _, key := range []string{"description", "activeForm", "owner"} {
		if value, exists := m[key]; exists {
			if _, ok := value.(string); !ok {
				return false
			}
		}
	}
	if value, exists := m["blockedBy"]; exists {
		deps, ok := numberList(value)
		if !ok {
			return false
		}
		for _, dep := range deps {
			if !isSafeInteger(dep) {
				return false
			}
		}
	}
	if value, exists := m["metadata"]; exists {
		switch value.(type) {
		case map[string]any, []any:
		default:
			return false
		}
	}
	return true
}

// isTaskDetails is the defensive discriminator for persisted details, down to every task: a snapshot from
// an older or corrupt session is skipped whole so replay keeps the last valid one.
// upstream: state/replay.ts:39-45.
func isTaskDetails(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	raw, ok := m["tasks"].([]any)
	if !ok {
		return false
	}
	for _, r := range raw {
		if !isTask(r) {
			return false
		}
	}
	next, ok := number(m["nextId"])
	return ok && isSafeInteger(next)
}

// taskFromJSON decodes one validated persisted task.
func taskFromJSON(m map[string]any) task {
	t := task{Status: statusPending}
	if id, ok := number(m["id"]); ok {
		t.ID = int(id)
	}
	t.Subject, _ = m["subject"].(string)
	if s, ok := m["status"].(string); ok {
		t.Status = s
	}
	if s, ok := m["description"].(string); ok {
		t.Description = strPtr(s)
	}
	if s, ok := m["activeForm"].(string); ok {
		t.ActiveForm = strPtr(s)
	}
	if s, ok := m["owner"].(string); ok {
		t.Owner = strPtr(s)
	}
	if deps, ok := numberList(m["blockedBy"]); ok && len(deps) > 0 {
		t.BlockedBy = slices.Clone(deps)
	}
	if md, ok := m["metadata"].(map[string]any); ok {
		t.Metadata = map[string]any{}
		for k, v := range md {
			t.Metadata[k] = v
		}
	}
	return t
}

// stateOf builds a fresh TaskState from a validated snapshot; copies each task so replay never aliases branch data.
func stateOf(d map[string]any) taskState {
	raw := d["tasks"].([]any)
	tasks := make([]task, 0, len(raw))
	for _, r := range raw {
		tasks = append(tasks, taskFromJSON(r.(map[string]any)))
	}
	next, _ := number(d["nextId"])
	return taskState{Tasks: tasks, NextID: int(next)}
}

// replayFromBranch walks the branch in order and returns the last persisted snapshot. Custom entries of
// type rpiv-todo-state are authoritative once any exist (written for every state-changing call, including
// calls made through another tool); branches with none replay from toolResult snapshots. With neither it
// returns an empty state. It is pure of the store. upstream: state/replay.ts:58-83.
func replayFromBranch(entries []map[string]any) taskState {
	var fromEntries, fromToolResults *taskState
	for _, entry := range entries {
		if entry["type"] == "custom" {
			if entry["customType"] == stateEntryType && isTaskDetails(entry["data"]) {
				st := stateOf(entry["data"].(map[string]any))
				fromEntries = &st
			}
			continue
		}
		if entry["type"] != "message" {
			continue
		}
		msg, _ := entry["message"].(map[string]any)
		if msg == nil || msg["role"] != "toolResult" || msg["toolName"] != toolName {
			continue
		}
		if !isTaskDetails(msg["details"]) {
			continue
		}
		st := stateOf(msg["details"].(map[string]any))
		fromToolResults = &st
	}
	if fromEntries != nil {
		return *fromEntries
	}
	if fromToolResults != nil {
		return *fromToolResults
	}
	return freshState()
}
