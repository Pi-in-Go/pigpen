package pi_subagents

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFormatCurrentContextUsage(t *testing.T) {
	eq(t, formatCurrentContextUsage(tokenUsage{Window: 84_000, WindowKnown: true}, 200_000), "ctx 84k/200k (42%)", "the current window")
	eq(t, formatCurrentContextUsage(tokenUsage{Window: 84_000, WindowPeak: 86_000, WindowKnown: true}, 200_000), "ctx 84k/200k (42%)", "a close peak is not repeated")
	eq(t, formatCurrentContextUsage(tokenUsage{Window: 30_000, WindowPeak: 150_000, WindowKnown: true}, 200_000), "ctx 30k/200k (15%), peak 150k", "after a compaction")
	eq(t, formatCurrentContextUsage(tokenUsage{}, 200_000), "", "no window")
	eq(t, formatCurrentContextUsage(tokenUsage{Window: 1000, WindowKnown: true}, 0), "", "no limit")
}

const statusUsageTranscript = `{"type":"session","id":"c1","version":3,"timestamp":"2024-01-01T00:00:00Z","cwd":"/w"}
{"type":"message","id":"m1","timestamp":"2024-01-01T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"Task: find it"}]}}
{"type":"message","id":"m2","timestamp":"2024-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"found it"}],"stopReason":"stop","model":"p/m","usage":{"input":40000,"output":1160000,"cacheRead":44000,"cacheWrite":0,"totalTokens":1244000}}}
`

func TestStatusShowsContextUsage(t *testing.T) {
	path := filepath.Join(tmp(t), "2024_test_c1.jsonl")
	writeFile(t, path, statusUsageTranscript)
	limitFor := func(model string) int {
		if model == "p/m" {
			return 200_000
		}
		return 0
	}
	r := &runRecord{id: "run-ctx", mode: "single", name: "worker", task: "t", cwd: "/work", startedAt: fleetT.Add(-time.Second)}
	s := r.addStep("worker", "t", "")
	s.state = stateComplete
	s.startedAt = fleetT.Add(-time.Second)
	s.endedAt = fleetT
	s.session = path
	liveStep := &stepRecord{agent: "worker", state: stateRunning, startedAt: fleetT.Add(-time.Second), session: path}
	list := statusListTextFor([]*runRecord{{id: "run-live", mode: "single", name: "worker", cwd: "/work", startedAt: fleetT, steps: []*stepRecord{liveStep}}}, fleetT, limitFor)
	if !strings.Contains(list, "ctx 84k/200k (42%) | 1.2M tok") {
		t.Errorf("status list lacks context usage:\n%s", list)
	}
	status := statusRunTextFor(r, limitFor)
	if !strings.Contains(status, "1. worker complete, ctx 84k/200k (42%), 1.2M tok") {
		t.Errorf("run status lacks context usage:\n%s", status)
	}
	// without a known limit only the tokens spent remain
	bare := statusRunTextFor(r, nil)
	if strings.Contains(bare, "ctx ") || !strings.Contains(bare, "1.2M tok") {
		t.Errorf("unknown limit should omit ctx only:\n%s", bare)
	}
	// stored usage/context limit (a status fixture) is read directly
	s.tokens = tokenUsage{Total: 1_200_000, Window: 84_000, WindowPeak: 90_000, Known: true, WindowKnown: true}
	s.contextLimit = 200_000
	eq(t, strings.Contains(statusRunText(r), "ctx 84k/200k (42%), 1.2M tok"), true, "stored usage")
}

func TestLabelNamesTheStepRow(t *testing.T) {
	r := &runRecord{id: "run-label", mode: "single", name: "worker", label: "Fix login retry", task: "t", cwd: "/work", startedAt: fleetT}
	s := r.addStep("worker", "t", "")
	s.state = stateComplete
	s.startedAt = fleetT
	s.endedAt = fleetT
	if !strings.Contains(statusRunText(r), "1. Fix login retry (worker) complete") {
		t.Errorf("label row:\n%s", statusRunText(r))
	}
}

func TestDropUnansweredTrailingToolCalls(t *testing.T) {
	entry := func(name string, message map[string]any) map[string]any {
		return map[string]any{"type": "message", "id": name, "message": message}
	}
	call := func(id string, callIDs ...string) map[string]any {
		content := make([]any, 0, len(callIDs))
		for _, callID := range callIDs {
			content = append(content, map[string]any{"type": "toolCall", "id": callID, "name": "subagent", "arguments": map[string]any{}})
		}
		return entry(id, map[string]any{"role": "assistant", "content": content})
	}
	result := func(callID string) map[string]any {
		return entry("result-"+callID, map[string]any{"role": "toolResult", "toolCallId": callID, "content": []any{}})
	}
	user := entry("user", map[string]any{"role": "user", "content": "prompt"})
	ids := func(entries []map[string]any) []string {
		out := make([]string, len(entries))
		for i, e := range entries {
			out[i], _ = e["id"].(string)
		}
		return out
	}

	entries, dropped := dropUnansweredTrailingToolCalls([]map[string]any{user, call("read", "call-read"), result("call-read"), call("launch", "call-live")})
	eq(t, dropped, true, "an unanswered tail is dropped")
	eq(t, ids(entries), []string{"user", "read", "result-call-read"}, "kept through the last answered message")
	entries, dropped = dropUnansweredTrailingToolCalls([]map[string]any{user, call("parallel", "call-a", "call-b"), result("call-a")})
	eq(t, dropped, true, "a partial result goes with its message")
	eq(t, ids(entries), []string{"user"}, "only the user message remains")
	entries, _ = dropUnansweredTrailingToolCalls([]map[string]any{user, call("parallel", "call-a", "call-b"), map[string]any{"type": "custom_message", "id": "notice"}, result("call-a")})
	eq(t, ids(entries), []string{"user"}, "a notice between the message and result goes too")
	entries, _ = dropUnansweredTrailingToolCalls([]map[string]any{user, call("launch", "call-live"), map[string]any{"type": "label", "id": "label"}})
	eq(t, ids(entries), []string{"user"}, "a trailing label goes with the message")
	entries, dropped = dropUnansweredTrailingToolCalls([]map[string]any{user, call("read", "call-read"), result("call-read")})
	eq(t, dropped, false, "a fully answered transcript is unchanged")
	eq(t, ids(entries), []string{"user", "read", "result-call-read"}, "unchanged entries")
}

func TestForkThinkingSanitize(t *testing.T) {
	entries := []map[string]any{
		{"type": "message", "id": "m1", "message": map[string]any{
			"role": "assistant", "provider": "anthropic",
			"content": []any{
				map[string]any{"type": "thinking", "thinkingSignature": "sig", "text": "hmm"},
				map[string]any{"type": "redacted_thinking", "data": "enc"},
				map[string]any{"type": "text", "text": "hi"},
			},
		}},
	}
	verbatim := []map[string]any{entries[0], {"type": "message", "id": "m2", "message": map[string]any{"role": "assistant", "provider": "anthropic", "content": []any{map[string]any{"type": "thinking", "thinkingSignature": "sig2"}}}}}
	eq(t, sanitizeUnsafeThinkingBlocks(verbatim, false), true, "a verbatim fork drops redacted thinking")
	blocks, _ := verbatim[0]["message"].(map[string]any)["content"].([]any)
	eq(t, len(blocks), 2, "signed thinking survives a verbatim fork")
	contextEdit := []map[string]any{
		{"type": "message", "id": "m1", "message": map[string]any{"role": "assistant", "provider": "anthropic", "content": []any{map[string]any{"type": "text", "text": "a"}}}},
		{"type": "context_edit", "id": "e1", "targetId": "m1", "replacement": map[string]any{"content": []any{map[string]any{"type": "thinking", "thinkingSignature": "sig"}}}},
	}
	eq(t, sanitizeUnsafeThinkingBlocks(contextEdit, false), true, "a context edit drops signed thinking")
	eq(t, len(contextEdit[1]["replacement"].(map[string]any)["content"].([]any)), 0, "replacement content")
}
