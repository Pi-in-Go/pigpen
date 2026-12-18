package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/diff"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/mockllm"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

func TestFlowCaptureAndExpandFlowVars(t *testing.T) {
	vars := make(map[string]string)
	err := CaptureFlowVars(
		map[string]string{
			"itemId":   "/created/id",
			"countNum": "/created/count",
		},
		[]string{`{"created":{"id":"rec-991","count":7}}`},
		vars,
	)
	if err != nil {
		t.Fatalf("CaptureFlowVars: %v", err)
	}
	if vars["itemId"] != "rec-991" || vars["countNum"] != "7" {
		t.Fatalf("unexpected captured vars: %+v", vars)
	}

	// Duplicate capture must fail closed.
	if err := CaptureFlowVars(map[string]string{"itemId": "/created/id"}, []string{`{"created":{"id":"other"}}`}, vars); err == nil {
		t.Fatalf("expected error on duplicate capture")
	}

	orig := map[string]any{
		"path": "items/{{itemId}}.json",
		"nested": map[string]any{
			"label": "n={{countNum}}",
		},
		"list": []any{"{{itemId}}", 42},
	}
	expanded, err := ExpandFlowVars(orig, vars)
	if err != nil {
		t.Fatalf("ExpandFlowVars: %v", err)
	}
	if expanded["path"] != "items/rec-991.json" {
		t.Fatalf("unexpected expanded path: %v", expanded["path"])
	}
	if expanded["nested"].(map[string]any)["label"] != "n=7" {
		t.Fatalf("unexpected expanded nested: %v", expanded["nested"])
	}
	if expanded["list"].([]any)[0] != "rec-991" {
		t.Fatalf("unexpected expanded list: %v", expanded["list"])
	}
	// Original map must not be mutated.
	if orig["path"] != "items/{{itemId}}.json" {
		t.Fatalf("ExpandFlowVars mutated original args map")
	}

	// Reject dot/dotdot path traversal and missing variables.
	for _, bad := range []struct {
		tmpl string
		vars map[string]string
	}{
		{"items/{{id}}", map[string]string{"id": ".."}},
		{"items/{{id}}/x", map[string]string{"id": "."}},
		{"items/{{id}}", map[string]string{"id": "../secret"}},
		{"items/{{id}}", map[string]string{"id": `foo\..\bar`}},
		{".{{id}}/x", map[string]string{"id": "."}},
		{"items/{{missing}}", map[string]string{}},
	} {
		if _, err := ExpandFlowVars(map[string]any{"path": bad.tmpl}, bad.vars); err == nil {
			t.Errorf("expected error for tmpl=%q vars=%+v", bad.tmpl, bad.vars)
		}
	}
}

func TestFlowMockLLM_MultiTurnCaptureSubstitutionAndDiffNormalization(t *testing.T) {
	turns := []spec.TurnSpec{
		{
			ToolCalls: []spec.ToolCallSpec{
				{ID: "c1", Name: "create_item", Arguments: map[string]any{"name": "alpha"}},
			},
			FlowCapture: map[string]string{"itemId": "/id"},
		},
		{
			ToolCalls: []spec.ToolCallSpec{
				{ID: "c2", Name: "get_item", Arguments: map[string]any{"id": "{{itemId}}"}},
			},
		},
		{
			Text: "FLOW_DONE",
		},
	}

	// Run two independent mockllm servers (upstream returns "up-111", port returns "port-999").
	runLane := func(generatedID string) (diff.LaneCapture, []string) {
		srv, err := mockllm.NewServer(mockllm.Config{
			Turns:       turns,
			ModelID:     "porter-1",
			CaptureFlow: CaptureFlowVars,
			ExpandFlow:  ExpandFlowVars,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		// Simulate Turn 1 request -> returns create_item tool call.
		// Simulate Turn 2 request containing create_item result with generatedID -> returns get_item({id: generatedID}).
		// Simulate Turn 3 request containing get_item result with generatedID -> returns FLOW_DONE.
		ctx := context.Background()
		req1 := `{"model":"porter-1","messages":[{"role":"user","content":"go"}]}`
		req2 := `{"model":"porter-1","messages":[{"role":"user","content":"go"},{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"create_item","arguments":"{\"name\":\"alpha\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"{\"id\":\"` + generatedID + `\",\"ok\":true}"}]}`
		req3 := `{"model":"porter-1","messages":[{"role":"user","content":"go"},{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"create_item","arguments":"{\"name\":\"alpha\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"{\"id\":\"` + generatedID + `\",\"ok\":true}"},{"role":"assistant","tool_calls":[{"id":"c2","type":"function","function":{"name":"get_item","arguments":"{\"id\":\"` + generatedID + `\"}"}}]},{"role":"tool","tool_call_id":"c2","content":"{\"id\":\"` + generatedID + `\",\"name\":\"alpha\"}"}]}`

		var secondRespArgs string
		for idx, body := range []string{req1, req2, req3} {
			respBody := postMockChat(ctx, t, srv.OpenAIBaseURL()+"/chat/completions", body)
			if idx == 1 {
				var parsed map[string]any
				_ = json.Unmarshal([]byte(respBody), &parsed)
				choices := parsed["choices"].([]any)
				msg := choices[0].(map[string]any)["message"].(map[string]any)
				tcs := msg["tool_calls"].([]any)
				secondRespArgs = tcs[0].(map[string]any)["function"].(map[string]any)["arguments"].(string)
			}
		}
		if !strings.Contains(secondRespArgs, generatedID) {
			t.Fatalf("expected turn 2 tool call args to substitute %q, got %s", generatedID, secondRespArgs)
		}

		snaps := srv.Snapshot()
		rawBodies := make([]string, len(snaps))
		for i, s := range snaps {
			rawBodies[i] = s.RawBody
		}
		tools, sysText, toolResults := diff.ExtractFromRawBodies(rawBodies)
		return diff.LaneCapture{
			Label:       generatedID,
			ExitCode:    0,
			Turns:       len(snaps),
			Tools:       tools,
			ToolResults: toolResults,
			SystemText:  sysText,
			Files:       map[string]string{},
			FlowVars:    srv.FlowVars(),
		}, srv.FlowErrors()
	}

	upCap, upErrs := runLane("up-111")
	portCap, portErrs := runLane("port-999")
	if len(upErrs) > 0 || len(portErrs) > 0 {
		t.Fatalf("unexpected flow errors: up=%v port=%v", upErrs, portErrs)
	}

	// Diff comparison with FlowResponseRefs MUST succeed and normalize dynamic IDs to {"$flow_binding":"itemId"}.
	cmp := diff.Compare(upCap, portCap, diff.CompareOptions{
		FlowCapturePointers: collectFlowCapturePointers(turns),
		FlowResponseRefs:    []string{"itemId"},
	})
	if !cmp.OK() || len(cmp.MismatchGroups) != 0 {
		t.Fatalf("expected flow-normalized diff to have 0 failures and 0 mismatches, got failures=%v mismatches=%+v", cmp.Failures, cmp.MismatchGroups)
	}

	norm := diff.NormalizeFlowCapture(upCap, collectFlowCapturePointers(turns), []string{"itemId"})
	if !strings.Contains(norm.ToolResults[0].Content, `"$flow_binding":"itemId"`) {
		t.Fatalf("expected normalized $flow_binding in tool result, got %s", norm.ToolResults[0].Content)
	}
}

func TestRunSuite_FlowResponseRefsVerified(t *testing.T) {
	dir := t.TempDir()
	binFile := filepath.Join(dir, "demo-bin")
	_ = os.WriteFile(binFile, []byte("bin"), 0o755)

	var seen atomic.Int32
	deps := RunnerDeps{
		NewSandbox: func(baseDir, name string) (SandboxEnv, error) {
			return newFakeSandbox(baseDir, name, func(_ *fakeSandbox, _ string, _ []string, _ []string) (CommandResult, error) {
				seen.Add(1)
				return CommandResult{ExitCode: 0, Stdout: "DONE"}, nil
			})
		},
		NewMockLLM: func(_ MockLLMConfig) (MockLLM, error) {
			return &fakeFlowMockLLM{vars: map[string]string{"itemId": "id-1"}}, nil
		},
	}

	suite := &spec.Suite{
		Name:   "flow-ref-suite",
		Agent:  "demo",
		Binary: binFile,
		Scenarios: []spec.Scenario{
			{
				ID:               "flow-ok",
				Prompt:           "hi",
				FlowResponseRefs: []string{"itemId"},
				Turns:            []spec.TurnSpec{{Text: "DONE"}},
				Expect:           spec.ExpectSpec{FinalTextContains: []string{"DONE"}},
			},
			{
				ID:               "flow-missing",
				Prompt:           "hi",
				FlowResponseRefs: []string{"missingVar"},
				Turns:            []spec.TurnSpec{{Text: "DONE"}},
				Expect:           spec.ExpectSpec{FinalTextContains: []string{"DONE"}},
			},
		},
	}

	rep, err := RunSuite(context.Background(), suite, RunOptions{Jobs: 1}, deps)
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	if len(rep.Cases) != 2 || rep.Cases[0].Status != StatusPass || rep.Cases[1].Status != StatusFail {
		t.Fatalf("expected case 0 PASS and case 1 FAIL (missing flow ref), got %+v", rep.Cases)
	}
}

type fakeFlowMockLLM struct {
	fakeMockLLM
	vars map[string]string
	errs []string
}

func (m *fakeFlowMockLLM) FlowVars() map[string]string { return m.vars }
func (m *fakeFlowMockLLM) FlowErrors() []string        { return m.errs }

func postMockChat(ctx context.Context, t *testing.T, url, body string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s returned %d: %s", url, resp.StatusCode, string(raw))
	}
	return string(raw)
}
