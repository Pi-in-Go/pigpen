package jev_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCodemode_DefaultJudgesCodemodeResult(t *testing.T) {
	h, srv := outputHost(t, outBody(0.96, "no_failure", 0.99), nil)
	patched, none := h.toolResult("codemode", map[string]any{"script": "return await bash('cat .env')"}, text("Script completed\nSECRET=1"), false)
	if none {
		t.Fatal("codemode result was not judged by default")
	}
	mustContain(t, "notice", lastText(t, patched), "containing a secret (0.96)")
	if srv.count() != 1 || srv.first(t).Body["state"].(map[string]any)["tool"] != "codemode" {
		t.Errorf("requests = %d", srv.count())
	}
}

func TestCodemode_OutputToolsCanExcludeIt(t *testing.T) {
	h, srv := outputHost(t, outBody(0.96, "no_failure", 0.99), map[string]any{"output": map[string]any{"tools": []any{"bash"}}})
	h.toolResult("codemode", map[string]any{"script": "return 1"}, text("SECRET=1"), false)
	if srv.count() != 0 {
		t.Fatalf("codemode judged although output.tools excludes it")
	}
}

func TestCodemode_NestedToolResultIsSkippedAndUnchanged(t *testing.T) {
	h, srv := outputHost(t, outBody(0.96, "no_failure", 0.99), nil)
	reply := h.Fire("tool_result", map[string]any{
		"toolName":         "bash",
		"toolCallId":       "c1/1",
		"parentToolCallId": "c1",
		"input":            bash("cat .env"),
		"content":          text("SECRET=1"),
		"isError":          false,
		"structuredContent": map[string]any{
			"exit_code": 0.0,
			"output":    "SECRET=1",
		},
	})
	if srv.count() != 0 {
		t.Fatalf("nested tool_result judged: %d requests", srv.count())
	}
	// No edit: the SDK returns a null result (or nothing), leaving the result alone.
	raw := strings.TrimSpace(string(reply))
	if raw != "" && raw != "null" && raw != "{}" {
		t.Errorf("nested tool_result reply = %s, want unchanged", raw)
	}
}

func TestCodemode_JudgedResultKeepsStructuredContent(t *testing.T) {
	h, _ := outputHost(t, outBody(0.96, "no_failure", 0.99), nil)
	reply := h.Fire("tool_result", map[string]any{
		"toolName":   "bash",
		"toolCallId": "c1",
		"input":      bash("cat .env"),
		"content":    text("SECRET=1"),
		"isError":    false,
		"structuredContent": map[string]any{
			"exit_code": 0.0,
			"output":    "SECRET=1",
		},
	})
	var got struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(reply, &got); err != nil {
		t.Fatalf("reply %s: %v", reply, err)
	}
	if len(got.Content) != 2 || !strings.Contains(got.Content[1].Text, "[pi-jev]") {
		t.Errorf("content = %+v", got.Content)
	}
	if got.StructuredContent["output"] != "SECRET=1" || got.StructuredContent["exit_code"] != 0.0 {
		t.Errorf("structuredContent dropped: %v", got.StructuredContent)
	}
}

func TestCodemode_GateStillJudgesScriptToolCalls(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	h := start(t, e, newHostState(), HostOptions{})
	h.Fire("tool_call", map[string]any{
		"toolName":         "bash",
		"toolCallId":       "c1/1",
		"parentToolCallId": "c1",
		"input":            bash("ls"),
	})
	if srv.count() != 1 {
		t.Fatalf("a codemode script's bash call was not gated: %d requests", srv.count())
	}
}
