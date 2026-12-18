package diff

import (
	"strings"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/allowlist"
)

func TestExtractFromRawBodiesOpenAIAndCompare(t *testing.T) {
	req1 := `{
		"model": "porter-1",
		"messages": [
			{"role": "system", "content": "You are Hermes."},
			{"role": "user", "content": "Read hello.txt"}
		],
		"tools": [
			{"type": "function", "function": {"name": "read_file", "parameters": {"type": "object", "required": ["path"], "properties": {"path": {"type": "string"}, "offset": {"type": "integer"}}}}},
			{"type": "function", "function": {"name": "write_file", "parameters": {"type": "object", "required": ["path", "content"], "properties": {"path": {"type": "string"}, "content": {"type": "string"}}}}}
		]
	}`
	req2 := `{
		"model": "porter-1",
		"messages": [
			{"role": "system", "content": "You are Hermes."},
			{"role": "user", "content": "Read hello.txt"},
			{"role": "assistant", "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"hello.txt\"}"}}]},
			{"role": "tool", "tool_call_id": "c1", "content": "1|hello world"}
		]
	}`

	tools, sys, results := ExtractFromRawBodies([]string{req1, req2})
	if !strings.Contains(sys, "You are Hermes.") {
		t.Fatalf("expected system prompt, got %q", sys)
	}
	if len(tools) != 2 || tools["read_file"].Properties["offset"] != "number" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	if len(results) != 1 || results[0].Tool != "read_file" || !strings.Contains(results[0].Content, "hello world") {
		t.Fatalf("unexpected tool results: %+v", results)
	}

	up := LaneCapture{
		Label:       "upstream",
		ExitCode:    0,
		Turns:       2,
		Tools:       tools,
		ToolResults: results,
		Files:       map[string]string{"out.txt": "ok\n"},
		NetAttempts: 3, // upstream telemetry allowed
	}
	port := LaneCapture{
		Label:       "port",
		ExitCode:    0,
		Turns:       2,
		Tools:       tools,
		ToolResults: results,
		Files:       map[string]string{"out.txt": "ok\n"},
		NetAttempts: 0,
	}

	res := Compare(up, port, CompareOptions{
		RequiredSharedTools:  []string{"read_file", "write_file"},
		CompareSchemas:       true,
		RequireSameTurnCount: true,
		PortToolResultContains: map[string]string{
			"read_file": "hello world",
		},
	})
	if !res.OK() {
		t.Fatalf("expected PASS, got failures: %v", res.Failures)
	}
}

func TestCompareCatchesSchemaFileAndNetDrift(t *testing.T) {
	up := LaneCapture{
		Label:    "upstream",
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]ToolSchema{
			"read_file": {Name: "read_file", Required: []string{"path"}, Properties: map[string]string{"path": "string", "limit": "number"}},
			"terminal":  {Name: "terminal", Required: []string{"command"}, Properties: map[string]string{"command": "string"}},
		},
		Files: map[string]string{"out.txt": "upstream\n"},
	}
	port := LaneCapture{
		Label:    "port",
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]ToolSchema{
			// Port wrongly requires `limit` (optional in upstream) and changed its type to string; also dropped `terminal`.
			"read_file": {Name: "read_file", Required: []string{"path", "limit"}, Properties: map[string]string{"path": "string", "limit": "string"}},
		},
		Files:       map[string]string{"out.txt": "port-diff\n"},
		NetAttempts: 1,
	}

	res := Compare(up, port, CompareOptions{CompareSchemas: true})
	if res.OK() {
		t.Fatalf("expected Compare to fail on missing tool, schema drift, file diff, and net attempt")
	}
	joined := strings.Join(res.Failures, "\n")
	for _, want := range []string{"terminal", "schema drift", "out.txt", "external network"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected failure mentioning %q, got:\n%s", want, joined)
		}
	}
	if len(res.MismatchGroups) == 0 {
		t.Fatalf("expected structured MismatchGroups on drift")
	}
}

func TestCompareMismatchGroupsJSONAndAllowlistTracker(t *testing.T) {
	up := LaneCapture{
		Label:    "upstream",
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]ToolSchema{
			"read_file": {Name: "read_file", Required: []string{"path"}, Properties: map[string]string{"path": "string", "limit": "number"}},
			"legacy_op": {Name: "legacy_op", Required: []string{"id"}, Properties: map[string]string{"id": "string"}},
		},
		ToolResults: []ToolTurnResult{
			{CallID: "c1", Tool: "read_file", Content: `{"ok":true,"lines":10}`},
		},
		Files: map[string]string{
			"state.json": `{"version":1,"mode":"strict"}`,
		},
	}
	port := LaneCapture{
		Label:    "port",
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]ToolSchema{
			"read_file":  {Name: "read_file", Required: []string{"path"}, Properties: map[string]string{"path": "string", "limit": "string"}},
			"port_extra": {Name: "port_extra"},
		},
		ToolResults: []ToolTurnResult{
			{CallID: "c1", Tool: "read_file", Content: `{"ok":true,"lines":20}`},
		},
		Files: map[string]string{
			"state.json": `{"version":2,"mode":"strict"}`,
		},
	}

	var res CompareResult = Compare(up, port, CompareOptions{
		CaseID:         "json-diff-case",
		CompareSchemas: true,
	})
	if res.OK() {
		t.Fatalf("expected Compare to fail without allowlist")
	}

	// Verify MismatchGroups covers schema, toolResults JSON, and workspace JSON file.
	channels := make(map[string]bool)
	for _, grp := range res.MismatchGroups {
		channels[grp.Channel] = true
	}
	if !channels["tool"] || !channels["json"] {
		t.Fatalf("expected MismatchGroups on tool and json channels, got %+v", res.MismatchGroups)
	}

	// Now wire AllowlistTracker matching missing legacy_op, read_file schema drift, port_extra, and state.json.
	al, err := allowlist.Parse([]byte(`{
		"entries": [
			{"id":"allow-legacy","channel":"surface","case":"json-diff-case","subject":"legacy_op","class":"ON_PURPOSE","refFile":"README.md","why":"deprecated"},
			{"id":"allow-extra","channel":"surface","case":"json-diff-case","subject":"port_extra","class":"PORT_EXTRA","refFile":"README.md","why":"extra tool"},
			{"id":"allow-schema","channel":"tool","case":"json-diff-case","subject":"read_file","class":"LISTED","refFile":"README.md","why":"schema diff"},
			{"id":"allow-state","channel":"e2e","case":"json-diff-case","subject":"state.json","class":"ON_PURPOSE","refFile":"README.md","why":"state version"}
		]
	}`), "test.json")
	if err != nil {
		t.Fatalf("allowlist.Parse: %v", err)
	}
	tr := allowlist.NewTracker(al)
	resAllowed := Compare(up, port, CompareOptions{
		CaseID:           "json-diff-case",
		CompareSchemas:   true,
		AllowlistTracker: tr,
	})
	if !resAllowed.OK() {
		t.Fatalf("expected allowlisted Compare to pass, got failures: %v", resAllowed.Failures)
	}
	if stale := tr.StaleEntries(); len(stale) != 0 {
		t.Fatalf("expected 0 stale allowlist entries after diff Compare, got %+v", stale)
	}
}

func TestExtractFromRawBodies_OpenAIResponsesAPI(t *testing.T) {
	body1 := `{
		"model": "porter-1",
		"instructions": "Codex instructions",
		"tools": [
			{"type": "function", "name": "exec_command", "parameters": {"type": "object", "required": ["cmd"], "properties": {"cmd": {"type": "string"}, "yield_time_ms": {"type": "number"}}}},
			{"type": "custom", "name": "apply_patch"},
			{"type": "web_search"}
		],
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "run ls"}]}
		]
	}`
	body2 := `{
		"model": "porter-1",
		"tools": [
			{"type": "function", "name": "exec_command", "parameters": {"type": "object", "required": ["cmd"], "properties": {"cmd": {"type": "string"}}}}
		],
		"input": [
			{"type": "message", "role": "user", "content": "run ls"},
			{"type": "function_call", "call_id": "call_1", "name": "exec_command", "arguments": "{\"cmd\":\"ls\"}"},
			{"type": "function_call_output", "call_id": "call_1", "output": "demo.txt\n"}
		]
	}`
	tools, sys, results := ExtractFromRawBodies([]string{body1, body2})
	if sys != "Codex instructions" {
		t.Fatalf("expected instructions system prompt, got %q", sys)
	}
	for _, want := range []string{"exec_command", "apply_patch", "web_search"} {
		if _, ok := tools[want]; !ok {
			t.Fatalf("missing tool %q in extracted tools %+v", want, tools)
		}
	}
	if len(tools["exec_command"].Required) != 1 || tools["exec_command"].Required[0] != "cmd" || tools["exec_command"].Properties["cmd"] != "string" {
		t.Fatalf("unexpected exec_command schema: %+v", tools["exec_command"])
	}
	if len(results) != 1 || results[0].CallID != "call_1" || results[0].Tool != "exec_command" || results[0].Content != "demo.txt\n" {
		t.Fatalf("unexpected extracted Responses tool results: %+v", results)
	}
}
