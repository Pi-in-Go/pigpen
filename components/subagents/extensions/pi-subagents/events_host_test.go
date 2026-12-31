package pi_subagents_test

import (
	"strings"
	"testing"
	"time"
)

func waitForEmitted(t *testing.T, h *Host, channel string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var out []map[string]any
		for _, call := range h.CallsTo("events.emit") {
			if call.Args["channel"] != channel {
				continue
			}
			payload, _ := call.Args["json"].(map[string]any)
			out = append(out, payload)
		}
		if len(out) >= want {
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d %s events", want, channel)
	return nil
}

// A foreground single launch emits task:subagent:lifecycle started then completed, with the launch label as its
// description and no prompt text, and the fleet emits subagent:jobs-changed.
func TestLifecycleAndJobsChangedEvents(t *testing.T) {
	h, _ := refusedHost(t)
	raw, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "label": "Fix login retry"})
	eq(t, failure, "", "the foreground run")
	if !strings.Contains(toolContent(t, raw), "ok") {
		t.Errorf("result: %s", raw)
	}
	events := waitForEmitted(t, h, "task:subagent:lifecycle", 2)
	var statuses []string
	for _, event := range events {
		statuses = append(statuses, fmtString(event["status"]))
		eq(t, event["agent"], "helper", "agent")
		eq(t, event["description"], "Fix login retry", "launch label is the description")
		eq(t, event["mode"], "foreground", "mode")
		if _, hasTask := event["task"]; hasTask {
			t.Errorf("the lifecycle payload carries no prompt text: %#v", event)
		}
	}
	eq(t, statuses[0], "started", "started first")
	eq(t, statuses[1], "completed", "then completed")
	eq(t, events[1]["success"], true, "success on completion")
	if _, ok := events[0]["success"]; ok {
		t.Errorf("started carries no success: %#v", events[0])
	}
	jobs := waitForEmitted(t, h, "subagent:jobs-changed", 1)
	eq(t, jobs[0]["version"], float64(1), "jobs-changed payload")
}

func fmtString(v any) string {
	s, _ := v.(string)
	return s
}
