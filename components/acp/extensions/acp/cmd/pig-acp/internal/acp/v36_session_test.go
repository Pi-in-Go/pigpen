package acp

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func toolStatuses(conn *fakeConn, id string) []string {
	var out []string
	for _, u := range conn.all() {
		if (u.Update["sessionUpdate"] == "tool_call" || u.Update["sessionUpdate"] == "tool_call_update") && u.Update["toolCallId"] == id {
			out = append(out, str(u.Update["status"]))
		}
	}
	return out
}

func TestSessionToolApprovalHold(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	conn.nextPermission = PermissionResponse{Outcome: PermissionOutcome{Outcome: "selected", OptionID: "choice-0"}}
	newTestSession(cwdNow(t), proc, conn)
	proc.emit(Event{"type": "tool_execution_start", "toolCallId": "t1", "toolName": "bash", "args": map[string]any{"command": "sleep 60"}})
	proc.emit(Event{"type": "extension_ui_request", "id": "ui-1", "method": "select", "title": "Allow bash?", "options": []any{"Allow", "Deny"}})
	eventually(t, "the approval", func() bool { return len(proc.uiResponses()) == 1 })
	eventually(t, "the tool to resume", func() bool { return len(toolStatuses(conn, "t1")) == 3 })
	jsonEqual(t, toolStatuses(conn, "t1"), []any{"in_progress", "pending", "in_progress"})
	jsonEqual(t, proc.uiResponses(), []any{map[string]any{"id": "ui-1", "value": "Allow"}})
	// A rejection is not advertised as an approval.
	reqs := conn.permissions()
	jsonEqual(t, reqs[0].Options[1].Kind, "reject_once")
}

func TestSessionDeclinedToolStaysPendingUntilFailed(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	conn.nextPermission = PermissionResponse{Outcome: PermissionOutcome{Outcome: "selected", OptionID: "no"}}
	newTestSession(cwdNow(t), proc, conn)
	proc.emit(Event{"type": "tool_execution_start", "toolCallId": "t1", "toolName": "write", "args": map[string]any{"path": "a.txt"}})
	proc.emit(Event{"type": "extension_ui_request", "id": "ui-1", "method": "confirm", "title": "Allow write?", "message": "a.txt"})
	eventually(t, "the answer", func() bool { return len(proc.uiResponses()) == 1 && len(toolStatuses(conn, "t1")) == 2 })
	proc.emit(Event{"type": "tool_execution_end", "toolCallId": "t1", "isError": true,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "denied"}}}})
	eventually(t, "the failed update", func() bool { return len(toolStatuses(conn, "t1")) == 3 })
	jsonEqual(t, toolStatuses(conn, "t1"), []any{"in_progress", "pending", "failed"})
}

func TestSessionOrphanedToolCallsCloseOnSettle(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	s := newTestSession(cwdNow(t), proc, conn)
	p := s.Prompt("write it", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	proc.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{
		"type": "toolcall_start", "contentIndex": 0, "id": "t1", "toolName": "write"}})
	s.Cancel()
	proc.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{
		"type": "toolcall_end", "contentIndex": 0,
		"toolCall": map[string]any{"type": "toolCall", "id": "t1", "name": "write", "arguments": map[string]any{"path": "sub"}}}})
	proc.emit(Event{"type": "agent_end"})
	proc.emit(Event{"type": "agent_settled"})
	if r := wait(t, p); r.Reason != StopCancelled {
		t.Fatalf("result = %+v", r)
	}
	eventually(t, "the failed tool close", func() bool { return len(toolStatuses(conn, "t1")) == 3 })
	jsonEqual(t, toolStatuses(conn, "t1"), []any{"pending", "pending", "failed"})
}

func TestSessionRunningToolClosesWhenPiExits(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	s := newTestSession(cwdNow(t), proc, conn)
	p := s.Prompt("run it", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	proc.emit(Event{"type": "tool_execution_start", "toolCallId": "t1", "toolName": "read", "args": map[string]any{"path": "a.txt"}})
	eventually(t, "the tool start", func() bool { return len(toolStatuses(conn, "t1")) == 1 })
	proc.exit(errors.New("pi process exited (code=1, signal=null)"))
	r := wait(t, p)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "pi process exited") {
		t.Fatalf("result = %+v", r)
	}
	eventually(t, "the failed tool close", func() bool { return len(toolStatuses(conn, "t1")) == 2 })
	jsonEqual(t, toolStatuses(conn, "t1"), []any{"in_progress", "failed"})
}

func TestSessionAutoTitle(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	proc.getStateFn = func() (map[string]any, error) { return map[string]any{}, nil }
	var mu sync.Mutex
	var assigned []string
	proc.setSessionNameFn = func(name string) error {
		mu.Lock()
		assigned = append(assigned, name)
		mu.Unlock()
		return nil
	}
	s := NewSession(SessionOptions{SessionID: "s1", Cwd: cwdNow(t), Proc: proc, Conn: conn, AutoTitle: true})
	title := "Fix thread titles"
	p := s.Prompt("hello", nil, &title)
	settledTurn(proc)
	if r := wait(t, p); r.Reason != StopEndTurn {
		t.Fatalf("result = %+v", r)
	}
	eventually(t, "the session name", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(assigned) == 1
	})
	eventually(t, "the title update", func() bool {
		for _, u := range conn.ofKind("session_info_update") {
			if u.Update["title"] == title {
				return true
			}
		}
		return false
	})
	second := "Second title"
	p2 := s.Prompt("second", nil, &second)
	settledTurn(proc)
	wait(t, p2)
	mu.Lock()
	defer mu.Unlock()
	if len(assigned) != 1 {
		t.Errorf("assigned = %v", assigned)
	}
}

func TestSessionPreservesExistingTitleAndForwardsChanges(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	proc.getStateFn = func() (map[string]any, error) { return map[string]any{"sessionName": "Manual title"}, nil }
	s := NewSession(SessionOptions{SessionID: "s1", Cwd: cwdNow(t), Proc: proc, Conn: conn, AutoTitle: true})
	title := "Automatic title"
	p := s.Prompt("hello", nil, &title)
	settledTurn(proc)
	wait(t, p)
	eventually(t, "manual title", func() bool {
		for _, u := range conn.ofKind("session_info_update") {
			if u.Update["title"] == "Manual title" {
				return true
			}
		}
		return false
	})
	proc.emit(Event{"type": "session_info_changed", "name": "Extension title"})
	proc.emit(Event{"type": "session_info_changed", "name": "Extension title"})
	proc.emit(Event{"type": "session_info_changed", "name": 123})
	proc.emit(Event{"type": "session_info_changed"})
	settle(t, s)
	var titles []any
	for _, u := range conn.ofKind("session_info_update") {
		if v, ok := u.Update["title"]; ok {
			titles = append(titles, v)
		}
	}
	jsonEqual(t, titles, []any{"Manual title", "Extension title", nil})
}

func TestSessionUsageCostAndStopReasons(t *testing.T) {
	stats := SessionStats{"contextUsage": map[string]any{"tokens": 100.0, "contextWindow": 100000.0}, "cost": 0.0906}
	jsonEqual(t, toUsageUpdate(stats), map[string]any{"sessionUpdate": "usage_update", "used": int64(100), "size": int64(100000), "cost": map[string]any{"amount": 0.0906, "currency": "USD"}})
	for _, cost := range []any{0.0, -1.0, nil, "x"} {
		u := toUsageUpdate(SessionStats{"contextUsage": map[string]any{"tokens": 100.0, "contextWindow": 100000.0}, "cost": cost})
		if _, ok := u["cost"]; ok {
			t.Errorf("cost %v was included", cost)
		}
	}
	conn, proc := newFakeConn(), newFakeProc()
	s := newTestSession(cwdNow(t), proc, conn)
	p := s.Prompt("hello", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	proc.emit(Event{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []any{}, "stopReason": "length"}})
	proc.emit(Event{"type": "agent_settled"})
	if r := wait(t, p); r.Reason != StopMaxTokens {
		t.Fatalf("length result = %+v", r)
	}
	p2 := s.Prompt("hello", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	proc.emit(Event{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []any{}, "stopReason": "error", "errorMessage": "Invalid API key"}})
	proc.emit(Event{"type": "agent_settled"})
	r2 := wait(t, p2)
	re, ok := r2.Err.(*RequestError)
	if !ok || re.Code != -32000 || !strings.Contains(re.Message, "Invalid API key") {
		t.Fatalf("error result = %+v", r2)
	}
}

func TestSessionSteeringCancelOrder(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	var mu sync.Mutex
	var calls []string
	proc.clearQueueHook = func() { mu.Lock(); calls = append(calls, "clear_queue"); mu.Unlock() }
	proc.abortHook = func() { mu.Lock(); calls = append(calls, "abort"); mu.Unlock() }
	s := newTestSession(cwdNow(t), proc, conn)
	p := s.Prompt("first", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	if err := s.Steer("steered", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	jsonEqual(t, calls, []any{"clear_queue", "abort"})
	mu.Unlock()
	if got := proc.steerList(); len(got) != 1 || got[0].Message != "steered" {
		t.Errorf("steers = %+v", got)
	}
	proc.emit(Event{"type": "agent_settled"})
	if r := wait(t, p); r.Reason != StopCancelled {
		t.Fatalf("result = %+v", r)
	}
}

func TestAgentSteeringExtension(t *testing.T) {
	conn := newFakeConn()
	proc := newFakeProc()
	proc.getStateFn = func() (map[string]any, error) {
		return map[string]any{"thinkingLevel": "medium", "model": map[string]any{"provider": "test", "id": "model"}}, nil
	}
	sess := NewSession(SessionOptions{SessionID: "s1", Cwd: cwdNow(t), Proc: proc, Conn: conn})
	a, _ := testAgent(conn)
	a.sessions = &realSessionLookup{sess}
	init, err := a.Initialize(InitializeRequest{ProtocolVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if init.Meta == nil || init.Meta["steering"] == nil {
		t.Errorf("initialize meta = %v", init.Meta)
	}
	turn := sess.Prompt("first", nil, nil)
	proc.emit(Event{"type": "agent_start"})
	res, err := a.ExtMethod("_session/steering", map[string]any{"sessionId": "s1", "prompt": []any{map[string]any{"type": "text", "text": "do this instead"}}})
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, res, map[string]any{"outcome": "injected"})
	if got := proc.steerList(); len(got) != 1 || got[0].Message != "do this instead" {
		t.Errorf("steers = %+v", got)
	}
	proc.emit(Event{"type": "agent_settled"})
	wait(t, turn)

	idle, err := a.ExtMethod("_session/steering", map[string]any{
		"sessionId": "s1", "prompt": []any{map[string]any{"type": "text", "text": "x"}},
		"_meta": map[string]any{"steering": map[string]any{"idleBehavior": "promptRequired"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, idle, map[string]any{"outcome": "promptRequired", "reason": "noRunningTurn"})
}

type realSessionLookup struct{ s ActiveSession }

func (r *realSessionLookup) Create(SessionCreateParams) (ActiveSession, error) { return r.s, nil }
func (r *realSessionLookup) MaybeGet(id string) ActiveSession {
	if id == r.s.ID() {
		return r.s
	}
	return nil
}
func (r *realSessionLookup) Get(id string) (ActiveSession, error) { return r.s, nil }
func (r *realSessionLookup) GetOrCreate(string, SessionCreateParams) ActiveSession {
	return r.s
}
func (r *realSessionLookup) Close(string)          {}
func (r *realSessionLookup) CloseAllExcept(string) {}
func (r *realSessionLookup) DisposeAll()           {}

func TestAgentDeleteStopsRunningSession(t *testing.T) {
	conn := newFakeConn()
	proc := newFakeProc()
	proc.getStateFn = func() (map[string]any, error) {
		return map[string]any{"sessionId": "s1", "sessionFile": filepath.Join(t.TempDir(), "s1.jsonl"), "thinkingLevel": "medium"}, nil
	}
	a, _ := testAgent(conn)
	a.sessions = NewSessionManager(func(SpawnParams) (Proc, error) { return proc, nil }, a.store)
	sess, err := a.sessions.Create(SessionCreateParams{Cwd: cwdNow(t), Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	sess.Announce(nil)
	p := sess.Prompt("one", nil, nil)
	eventually(t, "the prompt", func() bool { return len(proc.promptList()) == 1 })
	if _, err := a.DeleteSession(DeleteSessionRequest{SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, p); r.Reason != StopCancelled {
		t.Fatalf("result = %+v", r)
	}
	if proc.disposeCount() != 1 || a.sessions.MaybeGet("s1") != nil {
		t.Errorf("disposed=%d registered=%v", proc.disposeCount(), a.sessions.MaybeGet("s1"))
	}
}

func TestAgentLoadReplaysToolInputsAndCustomMessages(t *testing.T) {
	conn := newFakeConn()
	a, _ := testAgent(conn)
	dir := t.TempDir()
	proc := newFakeProc()
	proc.getLevelsFn = func() ([]string, error) { return []string{"medium"}, nil }
	proc.getModelsFn = func() (map[string]any, error) { return map[string]any{"models": []any{}}, nil }
	proc.getStateFn = func() (map[string]any, error) { return map[string]any{"thinkingLevel": "medium"}, nil }
	proc.getMessagesFn = func() (map[string]any, error) {
		return map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": "/ping abc"},
			map[string]any{"role": "custom", "customType": "ping", "content": "pong abc", "display": true},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "toolCall", "id": "call_bash", "name": "bash", "arguments": map[string]any{"command": "ls -la"}},
				map[string]any{"type": "toolCall", "id": "call_read", "name": "read", "arguments": map[string]any{"path": "README.md", "offset": 40}},
			}},
			map[string]any{"role": "toolResult", "toolCallId": "call_bash", "toolName": "bash", "isError": true,
				"content": []any{map[string]any{"type": "text", "text": "x"}}},
			map[string]any{"role": "toolResult", "toolCallId": "call_read", "toolName": "read",
				"content": []any{map[string]any{"type": "text", "text": "y"}}},
		}}, nil
	}
	a.store = newMemStore(StoredSession{SessionID: "s1", Cwd: dir, SessionFile: filepath.Join(dir, "s.jsonl")})
	a.spawn = func(SpawnParams) (Proc, error) { return proc, nil }
	a.sessions = NewSessionManager(a.spawn, a.store)
	if _, err := a.LoadSession(LoadSessionRequest{SessionID: "s1", Cwd: dir, McpServers: []any{}}); err != nil {
		t.Fatal(err)
	}
	var calls []Update
	var chunks []string
	for _, u := range conn.all() {
		up := u.Update
		if up["sessionUpdate"] == "tool_call" {
			calls = append(calls, up)
		}
		if up["sessionUpdate"] == "user_message_chunk" || up["sessionUpdate"] == "agent_message_chunk" {
			if text, ok := asObject(up["content"])["text"].(string); ok {
				chunks = append(chunks, str(up["sessionUpdate"])+":"+text)
			}
		}
	}
	jsonEqual(t, chunks, []any{"user_message_chunk:/ping abc", "agent_message_chunk:\n\npong abc\n\n"})
	var bash, read Update
	for _, c := range calls {
		switch c["toolCallId"] {
		case "call_bash":
			bash = c
		case "call_read":
			read = c
		}
	}
	if bash["title"] != "ls -la" || bash["status"] != "failed" {
		t.Errorf("bash call = %v", bash)
	}
	if read["status"] != "completed" {
		t.Errorf("read status = %v", read["status"])
	}
	jsonEqual(t, read["rawInput"], map[string]any{"path": "README.md", "offset": 40.0})
	jsonEqual(t, read["locations"], []any{map[string]any{"path": filepath.Join(dir, "README.md"), "line": 40.0}})
	jsonEqual(t, read["kind"], "read")
}

func TestSessionAnnounceHoldsUpdates(t *testing.T) {
	conn, proc := newFakeConn(), newFakeProc()
	s := NewSession(SessionOptions{SessionID: "s1", Cwd: cwdNow(t), Proc: proc, Conn: conn, Unannounced: true})
	s.SetStartupInfo("pig v1\n")
	proc.emit(Event{"type": "message_end", "message": map[string]any{"role": "custom", "customType": "hi", "content": "welcome", "display": true}})
	time.Sleep(20 * time.Millisecond)
	if n := len(conn.all()); n != 0 {
		t.Fatalf("%d updates before announce", n)
	}
	s.Announce(nil)
	s.Announce(nil)
	eventually(t, "the held output", func() bool { return len(conn.all()) == 2 })
	var texts []string
	for _, u := range conn.all() {
		texts = append(texts, str(asObject(u.Update["content"])["text"]))
	}
	jsonEqual(t, texts, []any{"pig v1\n", "\n\nwelcome\n\n"})
}

func TestAgentPromptStripsLeadingWhitespaceForSlashCommands(t *testing.T) {
	conn := newFakeConn()
	proc := newFakeProc()
	proc.getStateFn = func() (map[string]any, error) { return map[string]any{}, nil }
	var sent []string
	proc2 := newFakeProc()
	proc2.getStateFn = proc.getStateFn
	sess := &fakeSession{id: "s1", proc: proc2, conn: conn, promptFn: func(msg string, _ []Image) TurnResult {
		sent = append(sent, msg)
		return TurnResult{Reason: StopEndTurn}
	}}
	_ = proc
	a, _ := testAgent(conn)
	a.sessions = &fakeSessions{session: sess, anyID: true}
	if _, err := a.Prompt(promptText("s1", "  /skill:foo do it")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prompt(promptText("s1", "  keep my spaces")); err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, sent, []any{"/skill:foo do it", "  keep my spaces"})
}

func TestDeltaCoalescingAndThinkHold(t *testing.T) {
	t.Setenv("PI_ACP_THINK_HOLD_MS", "10000")
	conn, proc := newFakeConn(), newFakeProc()
	s := newTestSession(cwdNow(t), proc, conn)
	proc.emit(Event{"type": "message_start", "message": map[string]any{"role": "assistant"}})
	proc.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "thinking_delta", "delta": "think"}})
	proc.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "answer"}})
	// The answer is held while reasoning may still arrive.
	time.Sleep(30 * time.Millisecond)
	s.flushEmits()
	texts := []string{}
	for _, u := range conn.ofKind("agent_message_chunk") {
		texts = append(texts, str(asObject(u.Update["content"])["text"]))
	}
	jsonEqual(t, texts, []any{})
	proc.emit(Event{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []any{}, "stopReason": "stop"}})
	eventually(t, "the held answer", func() bool { return len(conn.ofKind("agent_message_chunk")) == 1 })
	if got := str(asObject(conn.ofKind("agent_message_chunk")[0].Update["content"])["text"]); got != "answer" {
		t.Errorf("answer = %q", got)
	}

	t.Setenv("PI_ACP_THINK_HOLD_MS", "0")
	conn2, proc2 := newFakeConn(), newFakeProc()
	s2 := newTestSession(cwdNow(t), proc2, conn2)
	proc2.emit(Event{"type": "message_start", "message": map[string]any{"role": "assistant"}})
	proc2.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "thinking_delta", "delta": "think"}})
	proc2.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "now"}})
	settle(t, s2)
	if len(conn2.ofKind("agent_message_chunk")) != 1 {
		t.Errorf("answer not streamed immediately: %v", conn2.all())
	}

	// First delta goes at once; the burst that follows is coalesced.
	conn3, proc3 := newFakeConn(), newFakeProc()
	s3 := newTestSession(cwdNow(t), proc3, conn3)
	for _, d := range []string{"one", " ", "two", " ", "three"} {
		proc3.emit(Event{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": d}})
	}
	eventually(t, "the first delta", func() bool { return len(conn3.ofKind("agent_message_chunk")) == 1 })
	eventually(t, "the coalesced burst", func() bool { return len(conn3.ofKind("agent_message_chunk")) == 2 })
	var got []string
	for _, u := range conn3.ofKind("agent_message_chunk") {
		got = append(got, str(asObject(u.Update["content"])["text"]))
	}
	jsonEqual(t, got, []any{"one", " two three"})
	_ = s3
}

func TestAgentCommandsWaitIsBounded(t *testing.T) {
	conn := newFakeConn()
	proc := newFakeProc()
	proc.getStateFn = func() (map[string]any, error) { return map[string]any{"thinkingLevel": "medium"}, nil }
	proc.getCommandsFn = func(timeoutMs int) (map[string]any, error) {
		if timeoutMs <= 0 || timeoutMs > 10000 {
			t.Errorf("get_commands timeout = %d", timeoutMs)
		}
		return map[string]any{"commands": []any{}}, nil
	}
	a, sch := testAgent(conn)
	a.sessions = &fakeSessions{session: &fakeSession{id: "s1", cwd: cwdNow(t), proc: proc}}
	if _, err := a.NewSession(newSessionReq(cwdNow(t))); err != nil {
		t.Fatal(err)
	}
	sch.drain()
	if len(proc.commandsTimeouts) != 1 || proc.commandsTimeouts[0] != piCommandsTimeoutMs {
		t.Errorf("timeouts = %v", proc.commandsTimeouts)
	}
}
