package mockllm

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

func postJSON(t *testing.T, url string, payload any) (int, string, http.Header) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(body), resp.Header
}

func TestOpenAIStreamingToolCallsAndFinalReply(t *testing.T) {
	srv, err := NewServer(Config{
		ModelID: "porter-1",
		Turns: []spec.TurnSpec{
			{
				Thinking: "checking workspace",
				ToolCalls: []spec.ToolCallSpec{
					{
						Name:      "read",
						Arguments: map[string]any{"path": "README.md"},
					},
				},
			},
			{
				Text: "ALL_DONE_OPENAI",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	req1 := map[string]any{
		"model":  "porter-1",
		"stream": true,
		"messages": []map[string]any{
			{"role": "system", "content": "sys prompt"},
			{"role": "user", "content": "inspect README"},
		},
		"tools": []map[string]any{
			{"type": "function", "function": map[string]any{"name": "read"}},
		},
	}

	code, body, hdr := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", req1)
	if code != http.StatusOK {
		t.Fatalf("turn 1 status = %d, body = %s", code, body)
	}
	if !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", hdr.Get("Content-Type"))
	}
	if !strings.Contains(body, `"reasoning_content":"checking workspace"`) {
		t.Fatalf("expected reasoning_content in SSE stream:\n%s", body)
	}
	if !strings.Contains(body, `"name":"read"`) || !strings.Contains(body, `\"path\":\"README.md\"`) {
		t.Fatalf("expected tool call function+arguments in SSE stream:\n%s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected finish_reason tool_calls and [DONE]:\n%s", body)
	}

	// Non-streaming turn 2 via /chat/completions alias.
	req2 := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "system", "content": "sys prompt"},
			{"role": "user", "content": "inspect README"},
			{"role": "tool", "content": "readme body"},
		},
	}
	code2, body2, _ := postJSON(t, srv.URL()+"/chat/completions", req2)
	if code2 != http.StatusOK {
		t.Fatalf("turn 2 status = %d, body = %s", code2, body2)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body2), &parsed); err != nil {
		t.Fatalf("unmarshal non-streaming response: %v", err)
	}
	choices := parsed["choices"].([]any)
	choice0 := choices[0].(map[string]any)
	msg := choice0["message"].(map[string]any)
	if msg["content"] != "ALL_DONE_OPENAI" || choice0["finish_reason"] != "stop" {
		t.Fatalf("unexpected non-streaming response: %+v", parsed)
	}

	if srv.CompletedTurns() != 2 || srv.InFlight() != 0 {
		t.Fatalf("expected completed=2 inFlight=0, got %d/%d", srv.CompletedTurns(), srv.InFlight())
	}
	snap := srv.Snapshot()
	if len(snap) != 2 || snap[0].Role != "parent" || snap[0].SystemPrompt != "sys prompt" || len(snap[0].ToolNames) != 1 || snap[0].ToolNames[0] != "read" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestAnthropicStreamingToolUseAndFinalReply(t *testing.T) {
	srv, err := NewServer(Config{
		ModelID: "claude-porter",
		Turns: []spec.TurnSpec{
			{
				Thinking: "plan tool call",
				ToolCalls: []spec.ToolCallSpec{
					{
						ID:        "toolu_custom_1",
						Name:      "bash",
						Arguments: map[string]any{"command": "echo hi"},
					},
				},
			},
			{
				Thinking: "summarize",
				Text:     "ALL_DONE_ANTHROPIC",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	req1 := map[string]any{
		"model":  "claude-porter",
		"stream": true,
		"system": "anthropic sys",
		"messages": []map[string]any{
			{"role": "user", "content": []map[string]any{{"type": "text", "text": "run echo"}}},
		},
		"tools": []map[string]any{
			{"name": "bash"},
		},
	}
	code, body, hdr := postJSON(t, srv.URL()+"/v1/messages", req1)
	if code != http.StatusOK {
		t.Fatalf("turn 1 status = %d, body = %s", code, body)
	}
	if !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", hdr.Get("Content-Type"))
	}
	for _, needle := range []string{
		"event: message_start",
		"event: content_block_start",
		`"type":"thinking"`,
		`"type":"thinking_delta"`,
		`"type":"tool_use"`,
		`"id":"toolu_custom_1"`,
		`"name":"bash"`,
		`"type":"input_json_delta"`,
		"event: content_block_stop",
		"event: message_delta",
		`"stop_reason":"tool_use"`,
		"event: message_stop",
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("expected Anthropic SSE to contain %q:\n%s", needle, body)
		}
	}

	// Non-streaming turn 2 via /messages alias.
	req2 := map[string]any{
		"model":  "claude-porter",
		"stream": false,
		"system": "anthropic sys",
		"messages": []map[string]any{
			{"role": "user", "content": "continue"},
		},
	}
	code2, body2, _ := postJSON(t, srv.URL()+"/messages", req2)
	if code2 != http.StatusOK {
		t.Fatalf("turn 2 status = %d, body = %s", code2, body2)
	}
	var respDoc map[string]any
	if err := json.Unmarshal([]byte(body2), &respDoc); err != nil {
		t.Fatalf("unmarshal anthropic JSON: %v", err)
	}
	if respDoc["stop_reason"] != "end_turn" {
		t.Fatalf("expected stop_reason=end_turn, got %v", respDoc["stop_reason"])
	}
	blocks := respDoc["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("expected thinking + text blocks, got %+v", blocks)
	}
	if blocks[0].(map[string]any)["type"] != "thinking" || blocks[1].(map[string]any)["text"] != "ALL_DONE_ANTHROPIC" {
		t.Fatalf("unexpected anthropic blocks: %+v", blocks)
	}
}

func TestComposerPredictionDoesNotConsumeParentTurns(t *testing.T) {
	srv, err := NewServer(Config{
		Turns: []spec.TurnSpec{
			{Text: "PARENT_TURN_0"},
			{Text: "PARENT_TURN_1"},
		},
		PredictionReply: "predicted follow-up",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// Interleave a <composer-prediction> request before and between parent turns.
	predReq := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "<composer-prediction>suggest next prompt</composer-prediction>"},
		},
	}
	code, body, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", predReq)
	if code != http.StatusOK || !strings.Contains(body, "predicted follow-up") {
		t.Fatalf("unexpected prediction reply: code=%d body=%s", code, body)
	}
	if srv.CompletedTurns() != 0 {
		t.Fatalf("prediction turn must not increment CompletedTurns, got %d", srv.CompletedTurns())
	}

	parentReq := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "real user turn"},
		},
	}
	_, body1, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", parentReq)
	if !strings.Contains(body1, "PARENT_TURN_0") {
		t.Fatalf("expected PARENT_TURN_0, got %s", body1)
	}

	_, bodyPred2, _ := postJSON(t, srv.URL()+"/v1/messages", predReq)
	if !strings.Contains(bodyPred2, "predicted follow-up") {
		t.Fatalf("expected prediction reply on Anthropic path too, got %s", bodyPred2)
	}

	_, body2, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", parentReq)
	if !strings.Contains(body2, "PARENT_TURN_1") {
		t.Fatalf("expected PARENT_TURN_1, got %s", body2)
	}

	if srv.CompletedTurns() != 2 {
		t.Fatalf("expected 2 completed parent turns, got %d", srv.CompletedTurns())
	}

	// Verify default NO_PREDICTION when PredictionReply is empty.
	srv.SetConfig(Config{Turns: []spec.TurnSpec{{Text: "OK"}}})
	_, defaultPredBody, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", predReq)
	if !strings.Contains(defaultPredBody, "NO_PREDICTION") {
		t.Fatalf("expected default NO_PREDICTION, got %s", defaultPredBody)
	}
}

func TestChildTurnRoutingAndErrorInjection(t *testing.T) {
	srv, err := NewServer(Config{
		ParentMarker: "[PARENT_SESSION]",
		Turns: []spec.TurnSpec{
			{Text: "PARENT_OK"},
			{StatusCode: http.StatusBadRequest, ErrorBody: `{"error":{"message":"bad request injected"}}`},
		},
		ChildTurns: []spec.TurnSpec{
			{ToolCalls: []spec.ToolCallSpec{{Name: "double_num", Arguments: map[string]any{"n": 21}}}},
			{Text: "CHILD_RESULT_42"},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	parentReq := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "[PARENT_SESSION] spawn child"},
		},
		"tools": []map[string]any{
			{"type": "function", "function": map[string]any{"name": "task"}},
		},
	}
	childReq := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "compute double_num(21)"},
		},
		"tools": []map[string]any{
			{"type": "function", "function": map[string]any{"name": "double_num"}},
		},
	}

	codeP1, bodyP1, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", parentReq)
	if codeP1 != http.StatusOK || !strings.Contains(bodyP1, "PARENT_OK") {
		t.Fatalf("unexpected parent turn 1: %d %s", codeP1, bodyP1)
	}

	codeC1, bodyC1, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", childReq)
	if codeC1 != http.StatusOK || !strings.Contains(bodyC1, `"name":"double_num"`) {
		t.Fatalf("unexpected child turn 1: %d %s", codeC1, bodyC1)
	}

	codeC2, bodyC2, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", childReq)
	if codeC2 != http.StatusOK || !strings.Contains(bodyC2, "CHILD_RESULT_42") {
		t.Fatalf("unexpected child turn 2: %d %s", codeC2, bodyC2)
	}

	// Second parent turn injects HTTP 400.
	codeP2, bodyP2, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", parentReq)
	if codeP2 != http.StatusBadRequest || !strings.Contains(bodyP2, "bad request injected") {
		t.Fatalf("expected HTTP 400 error injection, got %d %s", codeP2, bodyP2)
	}

	snap := srv.Snapshot()
	if len(snap) != 4 {
		t.Fatalf("expected 4 recorded requests, got %d", len(snap))
	}
	if snap[0].Role != "parent" || snap[1].Role != "child" || snap[2].Role != "child" || snap[3].Role != "parent" {
		t.Fatalf("unexpected recorded roles: %+v", snap)
	}
}

func TestWaitForTurnsAndReset(t *testing.T) {
	srv, err := NewServer(Config{
		Turns: []spec.TurnSpec{
			{Text: "SLOW_1", DelayMs: 120},
			{Text: "FAST_2"},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	req := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "hello"},
		},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			code, _, _ := postJSON(t, srv.OpenAIBaseURL()+"/chat/completions", req)
			if code != http.StatusOK {
				t.Errorf("unexpected status %d", code)
			}
		}()
	}

	if err := srv.WaitForTurns(2, 2*time.Second); err != nil {
		t.Fatalf("WaitForTurns(2): %v", err)
	}
	wg.Wait()

	if srv.CompletedTurns() != 2 || srv.InFlight() != 0 {
		t.Fatalf("expected completed=2 inFlight=0, got %d/%d", srv.CompletedTurns(), srv.InFlight())
	}

	// Timeout case when waiting for a turn that never arrives.
	if err := srv.WaitForTurns(3, 50*time.Millisecond); err == nil {
		t.Fatal("expected timeout waiting for turn 3")
	}

	srv.Reset()
	if srv.CompletedTurns() != 0 || len(srv.Snapshot()) != 0 {
		t.Fatalf("expected clean state after Reset: completed=%d snap=%d", srv.CompletedTurns(), len(srv.Snapshot()))
	}
}

func TestOpenAIResponsesStreamingAndJSONToolCallsAndRecording(t *testing.T) {
	srv, err := NewServer(Config{
		ModelID: "porter-1",
		Turns: []spec.TurnSpec{
			{
				ToolCalls: []spec.ToolCallSpec{
					{
						ID:        "call_exec_1",
						Name:      "exec_command",
						Arguments: map[string]any{"cmd": "cat demo.txt"},
					},
				},
			},
			{
				Text: "RESPONSES_STREAM_DONE",
			},
			{
				Text: "RESPONSES_JSON_DONE",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// Turn 1: streaming SSE function_call via /v1/responses with function + hosted + custom tools.
	req1 := map[string]any{
		"model":        "porter-1",
		"stream":       true,
		"instructions": "Be terse and precise.",
		"input": []map[string]any{
			{
				"type":    "message",
				"role":    "developer",
				"content": []map[string]any{{"type": "input_text", "text": "Developer rule"}},
			},
			{
				"type":    "message",
				"role":    "user",
				"content": []map[string]any{{"type": "input_text", "text": "read demo.txt"}},
			},
		},
		"tools": []map[string]any{
			{
				"type":        "function",
				"name":        "exec_command",
				"description": "Run a shell command",
				"parameters": map[string]any{
					"type":       "object",
					"required":   []string{"cmd"},
					"properties": map[string]any{"cmd": map[string]any{"type": "string"}},
				},
			},
			{
				"type": "custom",
				"name": "apply_patch",
			},
			{
				"type": "web_search",
			},
		},
	}
	code1, body1, hdr1 := postJSON(t, srv.OpenAIBaseURL()+"/responses", req1)
	if code1 != http.StatusOK {
		t.Fatalf("turn 1 status=%d body=%s", code1, body1)
	}
	if !strings.Contains(hdr1.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", hdr1.Get("Content-Type"))
	}
	for _, needle := range []string{
		"event: response.created",
		"event: response.output_item.added",
		`"type":"function_call"`,
		`"call_id":"call_exec_1"`,
		`"name":"exec_command"`,
		"event: response.function_call_arguments.delta",
		"event: response.function_call_arguments.done",
		"event: response.output_item.done",
		"event: response.completed",
	} {
		if !strings.Contains(body1, needle) {
			t.Fatalf("expected /v1/responses SSE tool call to contain %q:\n%s", needle, body1)
		}
	}

	// Turn 2: streaming SSE text reply with function_call + function_call_output in input.
	req2 := map[string]any{
		"model":  "porter-1",
		"stream": true,
		"input": []map[string]any{
			{"type": "message", "role": "user", "content": "read demo.txt"},
			{"type": "function_call", "call_id": "call_exec_1", "name": "exec_command", "arguments": `{"cmd":"cat demo.txt"}`},
			{"type": "function_call_output", "call_id": "call_exec_1", "output": "alpha\nbeta\n"},
		},
	}
	code2, body2, hdr2 := postJSON(t, srv.OpenAIBaseURL()+"/responses", req2)
	if code2 != http.StatusOK {
		t.Fatalf("turn 2 status=%d body=%s", code2, body2)
	}
	if !strings.Contains(hdr2.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream on turn 2, got %q", hdr2.Get("Content-Type"))
	}
	for _, needle := range []string{
		"event: response.created",
		"event: response.output_item.added",
		`"type":"message"`,
		"event: response.output_text.delta",
		"event: response.output_text.done",
		"RESPONSES_STREAM_DONE",
		"event: response.output_item.done",
		"event: response.completed",
	} {
		if !strings.Contains(body2, needle) {
			t.Fatalf("expected /v1/responses SSE text to contain %q:\n%s", needle, body2)
		}
	}

	// Turn 3: non-streaming JSON via /responses alias with string input.
	req3 := map[string]any{
		"model":  "porter-1",
		"stream": false,
		"input":  "say done",
	}
	code3, body3, hdr3 := postJSON(t, srv.URL()+"/responses", req3)
	if code3 != http.StatusOK {
		t.Fatalf("turn 3 status=%d body=%s", code3, body3)
	}
	if !strings.Contains(hdr3.Get("Content-Type"), "application/json") {
		t.Fatalf("expected application/json on non-streaming turn 3, got %q", hdr3.Get("Content-Type"))
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body3), &doc); err != nil {
		t.Fatalf("unmarshal responses JSON: %v", err)
	}
	if doc["object"] != "response" || doc["status"] != "completed" {
		t.Fatalf("unexpected responses JSON envelope: %+v", doc)
	}
	outList, _ := doc["output"].([]any)
	if len(outList) != 1 || !strings.Contains(body3, "RESPONSES_JSON_DONE") {
		t.Fatalf("unexpected responses JSON output: %+v", doc)
	}

	// Verify RecordedRequest captured ToolNames, Tools, SystemPrompt, and ToolResults.
	snap := srv.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("expected 3 recorded requests, got %d", len(snap))
	}
	if snap[0].Path != "/v1/responses" || !strings.Contains(snap[0].SystemPrompt, "Be terse and precise.") || !strings.Contains(snap[0].SystemPrompt, "Developer rule") {
		t.Fatalf("unexpected turn 1 recorded request: %+v", snap[0])
	}
	if len(snap[0].ToolNames) != 3 || snap[0].ToolNames[0] != "exec_command" || snap[0].ToolNames[1] != "apply_patch" || snap[0].ToolNames[2] != "web_search" {
		t.Fatalf("unexpected recorded toolNames: %+v", snap[0].ToolNames)
	}
	if len(snap[0].Tools) != 3 || snap[0].Tools[0].Name != "exec_command" || snap[0].Tools[0].Parameters == nil {
		t.Fatalf("unexpected recorded tools: %+v", snap[0].Tools)
	}
	if len(snap[1].ToolResults) != 1 || snap[1].ToolResults[0].CallID != "call_exec_1" || snap[1].ToolResults[0].Tool != "exec_command" || snap[1].ToolResults[0].Content != "alpha\nbeta\n" {
		t.Fatalf("unexpected recorded toolResults on turn 2: %+v", snap[1].ToolResults)
	}
	if snap[2].MessagesCount != 1 {
		t.Fatalf("expected MessagesCount=1 for string input, got %d", snap[2].MessagesCount)
	}
}
