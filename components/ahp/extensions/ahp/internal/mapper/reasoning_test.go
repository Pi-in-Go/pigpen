package mapper_test

import (
	"testing"
	"time"

	"github.com/microsoft/agent-host-protocol/clients/go/ahptypes"

	"github.com/MichaelKinsy/pigpen/ahp/internal/mapper"
)

func timedRun(t *testing.T, steps []any, outcome mapper.Outcome) replayed {
	t.Helper()
	now := int64(0)
	m := mapper.NewTurnMapper(turnID, 0, mapper.Options{
		WorkingDirectory: "/ws",
		Now:              func() time.Time { return time.UnixMilli(now) },
	})
	actions := []ahptypes.StateAction{mapper.UserTurnStarted(turnID, "Hello", "1970-01-01T00:00:00.000Z")}
	for _, step := range steps {
		switch s := step.(type) {
		case int64:
			now += s
		case map[string]any:
			actions = append(actions, m.Handle(s)...)
		}
	}
	if outcome == mapper.OutcomeDefault {
		actions = append(actions, m.Finish(mapper.OutcomeDefault, "")...)
	} else {
		actions = append(actions, m.Finish(outcome, "")...)
	}
	return replayed{actions: actions, state: reduce(t, actions)}
}

func TestReasoningTiming(t *testing.T) {
	r := timedRun(t, []any{
		pi.agentStart(),
		pi.assistantStart(),
		pi.thinking(0, "Plan"),
		int64(1000),
		pi.thinking(0, " more"),
		int64(500),
		pi.text(1, "Answer"),
		int64(2000),
		pi.thinking(2, "Check"),
		int64(250),
		pi.toolStart(3, "call-1", "read"),
		pi.toolEnd(3, "call-1", "read", obj{"path": "notes.txt"}),
		pi.assistantEnd(nil),
		obj{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "read", "args": obj{"path": "notes.txt"}},
		int64(4000),
		pi.execEnd("call-1", "read", "notes", false),
	}, mapper.OutcomeDefault)

	parts := list(r.state, "turns", 0, "responseParts")
	if len(parts) != 4 {
		t.Fatalf("parts = %#v", parts)
	}
	equal(t, parts[0], obj{
		"kind": "reasoning", "id": turnID + ":0:0", "content": "Plan more",
		"startedAt": "1970-01-01T00:00:00.000Z", "duration": 1500,
	}, "reasoning 1")
	equal(t, parts[1], obj{"kind": "markdown", "id": turnID + ":0:1", "content": "Answer"}, "markdown")
	equal(t, parts[2], obj{
		"kind": "reasoning", "id": turnID + ":0:2", "content": "Check",
		"startedAt": "1970-01-01T00:00:03.500Z", "duration": 250,
	}, "reasoning 2")
}

func TestReasoningRunSpansBlocksAndRetries(t *testing.T) {
	r := timedRun(t, []any{
		pi.agentStart(), pi.assistantStart(),
		pi.thinking(0, "First\n\n"),
		pi.thinking(1, "Second"),
		pi.streamError("temporary failure", false),
		obj{"type": "message_end", "message": obj{"role": "assistant", "stopReason": "error", "errorMessage": "temporary failure"}},
		pi.agentEnd(true),
		pi.agentStart(), pi.assistantStart(),
		pi.thinking(0, "Third"),
		int64(1000),
		pi.text(1, "Answer"),
		pi.assistantEnd(nil),
	}, mapper.OutcomeDefault)

	parts := list(r.state, "turns", 0, "responseParts")
	if len(parts) != 2 {
		t.Fatalf("parts = %#v", parts)
	}
	equal(t, parts[0], obj{
		"kind": "reasoning", "id": turnID + ":0:0", "content": "First\n\nSecond\n\nThird",
		"startedAt": "1970-01-01T00:00:00.000Z", "duration": 1000,
	}, "reasoning run")
	equal(t, parts[1], obj{"kind": "markdown", "id": turnID + ":1:1", "content": "Answer"}, "markdown")
}

func TestReasoningRunEndsWithTurnUnlessCancelled(t *testing.T) {
	steps := []any{pi.agentStart(), pi.assistantStart(), pi.thinking(0, "Plan"), int64(700)}
	steered := timedRun(t, append(append([]any{}, steps...), obj{"type": "message_start", "message": obj{"role": "user", "content": "Change"}}), mapper.OutcomeDefault)
	for _, outcome := range []mapper.Outcome{mapper.OutcomeDefault, mapper.OutcomeError, mapper.OutcomeCancelled} {
		r := timedRun(t, steps, outcome)
		parts := list(r.state, "turns", 0, "responseParts")
		if len(parts) == 0 {
			t.Fatalf("%s: no part", outcome)
		}
		part := parts[0].(obj)
		if outcome == mapper.OutcomeCancelled {
			if _, has := part["duration"]; has {
				t.Fatalf("cancelled turn recorded reasoning duration: %#v", part)
			}
		} else if part["duration"] != float64(700) {
			t.Fatalf("%s duration = %v, want 700", outcome, part["duration"])
		}
	}
	if d := list(steered.state, "turns", 0, "responseParts")[0].(obj)["duration"]; d != float64(700) {
		t.Fatalf("steered turn reasoning duration = %v, want 700", d)
	}
}

func TestReasoningKeepsThinkingActivity(t *testing.T) {
	r := runActivity(t, []obj{
		pi.agentStart(), obj{"type": "message_start", "message": obj{"role": "assistant"}},
		pi.thinking(0, "hmm"),
		pi.text(1, "done"),
		pi.settled(),
	})
	equal(t, activities(r.actions), []string{mapper.ThinkingActivity, mapper.RespondingActivity, "<cleared>"}, "activities")
}

func TestCompactionActivityAndNotification(t *testing.T) {
	// Run the compaction events through the mapper with a result and an abort.
	completed := runActivity(t, []obj{
		pi.agentStart(),
		obj{"type": "compaction_start", "reason": "manual"},
		obj{"type": "compaction_end", "reason": "manual", "aborted": false, "result": obj{"summary": "s"}},
		pi.settled(),
	})
	equal(t, activities(completed.actions), []string{mapper.ThinkingActivity, mapper.CompactingActivity, "<cleared>"}, "completed activities")
	parts := partsOfKind(completed.state, "systemNotification")
	if len(parts) != 1 || str(parts[0], "content") != mapper.CompactionNotice {
		t.Fatalf("compaction notification = %#v", parts)
	}
	aborted := runActivity(t, []obj{
		pi.agentStart(),
		obj{"type": "compaction_start", "reason": "manual"},
		obj{"type": "compaction_end", "reason": "manual", "aborted": true},
		pi.settled(),
	})
	equal(t, activities(aborted.actions), []string{mapper.ThinkingActivity, mapper.CompactingActivity, "<cleared>"}, "aborted activities")
	if parts := partsOfKind(aborted.state, "systemNotification"); len(parts) != 0 {
		t.Fatalf("aborted compaction must not announce: %#v", parts)
	}
}
