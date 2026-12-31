package tintinweb_subagents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for the v0.19.0 → v0.27.0 sync: Claude Code tool names and mcp selectors, cache retention, session layout,
// authoritative isolation, zero-tool refusal, saved subagents:record fallback, RPC additions, human durations and
// the event bus lifecycle additions.

func TestClaudeCodeToolNamesAndMcpSelectors(t *testing.T) {
	t.Run("maps built-in names case-insensitively and Glob/MultiEdit to their pi names", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ntools: Read, Grep, glob, LS, Bash, Edit, MultiEdit, Write, WebFetch\n---\nPrompt.")
		a := r.agent("cc")
		eq(t, a.BuiltinToolNames, []string{"read", "grep", "find", "ls", "bash", "edit", "write", "WebFetch"})
		eq(t, a.McpToolPatterns, []string(nil))
	})
	t.Run("routes bare mcp entries to mcpToolPatterns", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ntools: Read, mcp__github__search_code, mcp__radius__*\n---\nPrompt.")
		a := r.agent("cc")
		eq(t, a.BuiltinToolNames, []string{"read"})
		eq(t, a.McpToolPatterns, []string{"mcp__github__search_code", "mcp__radius__*"})
	})
	t.Run("reads a server-level mcp entry as the whole server", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ntools: read, mcp__radius, mcp__a__b, mcp__c__*\n---\nPrompt.")
		eq(t, r.agent("cc").McpToolPatterns, []string{"mcp__radius__*", "mcp__a__b", "mcp__c__*"})
	})
	t.Run("reads disallowedTools and maps its names", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ndisallowedTools: Write, Glob\n---\nPrompt.")
		eq(t, r.agent("cc").DisallowedTools, []string{"Write", "write", "Glob", "find"})
	})
	t.Run("keeps the exact deny entry next to the built-in it maps to", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ndisallowed_tools: glob, read\n---\nPrompt.")
		eq(t, r.agent("cc").DisallowedTools, []string{"glob", "find", "read"})
	})
	t.Run("prefers disallowed_tools when both keys are present", func(t *testing.T) {
		r := newCARig(t)
		r.writeAgent("cc", "---\ndisallowed_tools: bash\ndisallowedTools: write\n---\nPrompt.")
		eq(t, r.agent("cc").DisallowedTools, []string{"bash"})
	})
	t.Run("serializes mcp patterns and cache_retention round-trip", func(t *testing.T) {
		r := newCARig(t)
		c := &agentConfig{Description: "CC", SystemPrompt: "Body.", Enabled: true, PromptMode: "replace",
			BuiltinToolNames: []string{"read"}, McpToolPatterns: []string{"mcp__srv__tool", "mcp__other__*"}, CacheRetention: "short"}
		r.writeAgent("cc", serializeAgentFile(c))
		a := r.agent("cc")
		eq(t, a.BuiltinToolNames, []string{"read"})
		eq(t, a.McpToolPatterns, []string{"mcp__srv__tool", "mcp__other__*"})
		eq(t, a.CacheRetention, "short")
	})
}

func TestCacheRetentionFrontmatterAndSetting(t *testing.T) {
	r := newCARig(t)
	for _, v := range []string{"none", "short", "long"} {
		r.writeAgent("cache-"+v, "---\ncache_retention: "+v+"\n---\n\nPrompt.")
	}
	r.writeAgent("cache-inherit", "---\ncache_retention: inherit\n---\n\nPrompt.")
	r.writeAgent("cache-bogus", "---\ncache_retention: 1h\n---\n\nPrompt.")
	loaded := r.load()
	eq(t, loaded.m["cache-none"].CacheRetention, "none")
	eq(t, loaded.m["cache-short"].CacheRetention, "short")
	eq(t, loaded.m["cache-long"].CacheRetention, "long")
	eq(t, loaded.m["cache-inherit"].CacheRetention, "")
	eq(t, loaded.m["cache-bogus"].CacheRetention, "")

	eq(t, sanitizeSettings(obj{"cacheRetention": "short"}).CacheRetention, "short")
	eq(t, sanitizeSettings(obj{"cacheRetention": "inherit"}).CacheRetention, "inherit")
	eq(t, sanitizeSettings(obj{"cacheRetention": "1h"}).CacheRetention, "")
	eq(t, sanitizeSettings(obj{"cacheRetention": 3.0}).CacheRetention, "")

	rig := startRig(t)
	cwd := rig.Host.opts.Cwd
	writeSettings(t, filepath.Join(cwd, ".pi", "subagents.json"), `{"cacheRetention":"short"}`)
	rig.app.reload(cwd)
	rig.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "Plan"})
	eq(t, rig.fleet.wait(t, 1)[0].spec.CacheRetention, "short")

	writeSettings(t, filepath.Join(cwd, ".pi", "agents", "cache-long.md"), "---\ndescription: Long cache\ncache_retention: long\n---\n\nPrompt.")
	rig.app.reload(cwd)
	rig.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "cache-long"})
	eq(t, rig.fleet.wait(t, 2)[1].spec.CacheRetention, "long")
}

func TestCacheRetentionReachesTheChildEnvironment(t *testing.T) {
	for _, tc := range []struct{ retention, parent, want string }{
		{"long", "", "long"},
		{"short", "long", "short"},
		{"inherit", "long", "long"},
		{"", "long", "long"},
	} {
		useFakePig(t, "ok")
		envFile := t.TempDir() + "/env"
		t.Setenv("FAKE_PIG_ENV_FILE", envFile)
		if tc.parent == "" {
			t.Setenv("PI_CACHE_RETENTION", "")
			os.Unsetenv("PI_CACHE_RETENTION")
		} else {
			t.Setenv("PI_CACHE_RETENTION", tc.parent)
		}
		c, err := startRPCChild(context.Background(), childSpec{Prompt: "p", Cwd: t.TempDir(), CacheRetention: tc.retention})
		eq(t, err, nil)
		_, err = c.wait()
		eq(t, err, nil)
		got, _ := os.ReadFile(envFile)
		eq(t, string(got), tc.want)
	}
}

func TestSessionLayoutSettingAndChildSessionDir(t *testing.T) {
	eq(t, sanitizeSettings(obj{"sessionLayout": "flat"}).SessionLayout, "flat")
	eq(t, sanitizeSettings(obj{"sessionLayout": "per-parent"}).SessionLayout, "per-parent")
	eq(t, sanitizeSettings(obj{"sessionLayout": "nested"}).SessionLayout, "")

	r := startRig(t)
	cwd := r.Host.opts.Cwd
	eq(t, r.app.sessionLayout, "per-parent")
	r.setSession("parent-id", "/sessions/parent.jsonl")
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "Plan"})
	eq(t, r.fleet.wait(t, 1)[0].spec.SessionDir, filepath.Join("/sessions", "parent-id"))

	writeSettings(t, filepath.Join(cwd, ".pi", "subagents.json"), `{"sessionLayout":"flat"}`)
	r.app.reload(cwd)
	eq(t, r.app.sessionLayout, "flat")
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "Plan"})
	eq(t, r.fleet.wait(t, 2)[1].spec.SessionDir, "")
	eq(t, r.fleet.wait(t, 2)[1].spec.PersistSession, false)

	os.MkdirAll(filepath.Join(cwd, ".pi", "agents"), 0o755)
	os.WriteFile(filepath.Join(cwd, ".pi", "agents", "own.md"), []byte("---\ndescription: Own dir\npersist_session: true\nsession_dir: .seams/sessions\n---\n\nPrompt."), 0o644)
	r.app.reload(cwd)
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "own"})
	spec := r.fleet.wait(t, 3)[2].spec
	eq(t, spec.SessionDir, filepath.Join(cwd, ".seams", "sessions"))
	eq(t, spec.PersistSession, true)

	eq(t, childArgs(childSpec{SessionDir: "/s/x", PersistSession: true}), []string{"--mode", "rpc", "--session-dir", "/s/x"})
	eq(t, childArgs(childSpec{SessionDir: "/s/x"}), []string{"--mode", "rpc", "--no-session", "--session-dir", "/s/x"})
}

func TestAgentIsolationSchemaIsAPlainStringEnum(t *testing.T) {
	resetTypes()
	t.Cleanup(resetTypes)
	s := agentToolSchema(currentRegistry(), loadToolSpecs()["Agent"])
	props := s["properties"].(map[string]any)
	iso, ok := props["isolation"].(map[string]any)
	eq(t, ok, true)
	eq(t, iso["type"], "string")
	eq(t, iso["enum"], []any{"off", "worktree"})
	_, hasAnyOf := iso["anyOf"]
	eq(t, hasAnyOf, false)
}

func TestAuthoritativeAgentFileIsolation(t *testing.T) {
	r := startRig(t)
	cwd := r.Host.opts.Cwd
	agents := map[string]string{
		"solo":   "---\ndescription: Solo\nisolated: true\nextensions: true\n---\n\nPrompt.",
		"open":   "---\ndescription: Open\nisolated: false\nextensions: true\n---\n\nPrompt.",
		"unset":  "---\ndescription: Unset\nextensions: true\n---\n\nPrompt.",
		"isoff":  "---\ndescription: Off\nisolation: off\nextensions: true\n---\n\nPrompt.",
		"iswork": "---\ndescription: Work\nisolation: worktree\nextensions: true\n---\n\nPrompt.",
	}
	os.MkdirAll(filepath.Join(cwd, ".pi", "agents"), 0o755)
	for name, body := range agents {
		os.WriteFile(filepath.Join(cwd, ".pi", "agents", name+".md"), []byte(body), 0o644)
	}
	r.app.reload(cwd)

	// The agent file's isolated: wins in both directions; an unset file defers to the call.
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "solo", "isolated": false})
	eq(t, r.fleet.wait(t, 1)[0].spec.Isolated, true)
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "open", "isolated": true})
	eq(t, r.fleet.wait(t, 2)[1].spec.Isolated, false)
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "unset", "isolated": true})
	eq(t, r.fleet.wait(t, 3)[2].spec.Isolated, true)

	// The agent file's isolation: wins over the call's: off vetoes worktree, worktree vetoes off (and is refused here).
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "isoff", "isolation": "worktree"})
	eq(t, r.fleet.wait(t, 4)[3].spec.Isolation, "off")
	_, failure := r.tool("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "iswork", "isolation": "off"})
	eq(t, strings.Contains(failure, `isolation: "worktree" is not supported by this port`), true)
	eq(t, r.fleet.count(), 4)
	_, failure = r.tool("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "unset", "isolation": "worktree"})
	eq(t, strings.Contains(failure, `isolation: "worktree" is not supported by this port`), true)
}

func TestZeroToolsRefusal(t *testing.T) {
	r := startRig(t)
	cwd := r.Host.opts.Cwd
	writeAgent := func(name, body string) {
		os.MkdirAll(filepath.Join(cwd, ".pi", "agents"), 0o755)
		os.WriteFile(filepath.Join(cwd, ".pi", "agents", name+".md"), []byte(body), 0o644)
	}
	writeAgent("nofetch", "---\ndescription: No fetch\ntools: WebFetch\nextensions: false\n---\n\nPrompt.")
	writeAgent("none", "---\ndescription: No tools\ntools: none\nextensions: false\n---\n\nPrompt.")
	writeAgent("foo", "---\ndescription: Foo\ntools: Foo\nextensions: true\n---\n\nPrompt.")
	writeAgent("extoff", "---\ndescription: Ext\ntools: ext:foo\nextensions: false\n---\n\nPrompt.")
	writeAgent("denied", "---\ndescription: Denied\ntools: Foo, read\nextensions: false\ndisallowed_tools: read\n---\n\nPrompt.")
	writeAgent("cc", "---\ndescription: CC\ntools: Read, Glob\nextensions: false\n---\n\nPrompt.")
	r.app.reload(cwd)

	_, failure := r.tool("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "nofetch", "run_in_background": true})
	eq(t, strings.Contains(failure, "Agent 'nofetch' would be spawned with zero tools — refusing. Its tools list resolved to nothing: unrecognized [WebFetch]."), true)
	_, failure = r.tool("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "extoff", "run_in_background": true})
	eq(t, strings.Contains(failure, "resolved to nothing: recognized but matched no tools in this session [ext:foo]."), true)
	_, failure = r.tool("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "denied", "run_in_background": true})
	eq(t, strings.Contains(failure, "resolved to nothing: unrecognized [Foo]."), true)
	eq(t, r.fleet.count(), 0)

	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "none", "run_in_background": true})
	eq(t, r.fleet.wait(t, 1)[0].spec.Tools, []string{})
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "foo", "run_in_background": true})
	eq(t, r.fleet.wait(t, 2)[1].spec.Tools, []string{"Foo"})
	r.must("Agent", obj{"prompt": "p", "description": "d", "subagent_type": "cc", "run_in_background": true})
	eq(t, r.fleet.wait(t, 3)[2].spec.Tools, []string{"read", "find"})
	// A child whose tools list resolved to nothing is refused before any process starts.
	eq(t, childArgs(childSpec{Tools: []string{}}), []string{"--mode", "rpc", "--no-session", "--no-tools"})
}

func TestChildToolArgsForMcpAndDisallowed(t *testing.T) {
	eq(t, childArgs(childSpec{Tools: []string{"read"}, McpToolPatterns: []string{"mcp__srv__*"}, DisallowedTools: []string{"bash", "bash"}}),
		[]string{"--mode", "rpc", "--no-session", "--tools", "read,mcp__srv__*", "--exclude-tools", "bash,bash"})
	eq(t, childArgs(childSpec{Tools: []string{}, McpToolPatterns: []string{"mcp__srv__keep"}}),
		[]string{"--mode", "rpc", "--no-session", "--tools", "mcp__srv__keep"})
	eq(t, childArgs(childSpec{McpToolPatterns: []string{"mcp__srv__keep"}}),
		[]string{"--mode", "rpc", "--no-session", "--tools", "*,mcp__srv__keep"})
}

func toolResult(r *rig, name string, params obj) (string, map[string]any, string) {
	r.t.Helper()
	raw, failure := r.Host.Tool(name, params)
	if failure != "" {
		return "", nil, failure
	}
	var res struct {
		Content string         `json:"content"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		r.t.Fatalf("tool result %s: %v", raw, err)
	}
	return res.Content, res.Details, ""
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestGetSubagentResultDetailsAndSavedRecord(t *testing.T) {
	r := startRig(t)
	id := idFrom(t, r.must("Agent", obj{"prompt": "p", "description": "bug hunt", "subagent_type": "Explore", "name": "scout"}))
	c := r.fleet.wait(t, 1)[0]
	c.finish("the full result")
	r.waitEmitted("subagents:completed")
	waitFor(t, func() bool { return len(r.entriesCopy()) > 0 })

	// The live result carries the id and status in details.
	text, details, failure := toolResult(r, "get_subagent_result", obj{"agent_id": id})
	eq(t, failure, "")
	eq(t, strings.Contains(text, "Agent: "+id+"\nType: Explore | Status: completed | Tool uses: 3 | 1.5k token | Duration: "), true)
	eq(t, details["agentId"], id)
	eq(t, details["id"], id)
	eq(t, details["status"], statusCompleted)
	eq(t, details["description"], "bug hunt")
	eq(t, details["subagentType"], "Explore")
	eq(t, details["toolUses"], float64(3))
	eq(t, details["tokens"], "1.5k token")

	// Once the live record is gone (eviction or reload), the answer comes from the session's saved record.
	r.evict(id)
	text, details, failure = toolResult(r, "get_subagent_result", obj{"agent_id": id})
	eq(t, failure, "")
	for _, want := range []string{"Agent: " + id, "Type: Explore | Status: completed | Duration: ", "Finished: ", " (<1m ago)\n", "Description: bug hunt\n", "saved record", "the full result"} {
		eq(t, strings.Contains(text, want), true)
	}
	eq(t, regexp.MustCompile(`Finished: \d{4}-\d\d-\d\dT\d\d:\d\dZ \(<1m ago\)\n`).MatchString(text), true)
	eq(t, details["agentId"], id)
	eq(t, details["status"], statusCompleted)

	// By name and by type handle, case-insensitively, with no live record or tombstone.
	text, _, _ = toolResult(r, "get_subagent_result", obj{"agent_id": "Scout"})
	eq(t, strings.Contains(text, "Agent: "+id), true)
	text, _, _ = toolResult(r, "get_subagent_result", obj{"agent_id": "Explore"})
	eq(t, strings.Contains(text, "the full result"), true)
	// The saved record also answers subagents:rpc:get by id, marked saved.
	reply := r.request("subagents:rpc:get", obj{"agentId": id})
	eq(t, reply["success"], true)
	agent := reply["data"].(map[string]any)["agent"].(map[string]any)
	eq(t, agent["id"], id)
	eq(t, agent["saved"], true)
	eq(t, agent["status"], statusCompleted)
}

func TestSavedRecordOutcomesAndFinishedAge(t *testing.T) {
	r := startRig(t)
	old := time.Now().Add(-2*24*time.Hour - 3*time.Hour).UnixMilli()
	project := func(data obj) obj {
		return obj{"type": "custom", "customType": "subagents:record", "data": data}
	}
	r.setEntries([]obj{
		project(obj{"id": "old-1", "type": "Explore", "description": "Old", "status": statusCompleted, "result": "OLD", "startedAt": old - 5000, "completedAt": old, "handle": "explore"}),
		project(obj{"id": "old-2", "type": "Explore", "description": "Newer", "status": statusCompleted, "result": "NEWER", "startedAt": old - 1000, "completedAt": old - 500, "handle": "explore"}),
		project(obj{"id": "err-1", "type": "Plan", "description": "Failed", "status": statusError, "error": "provider error", "result": "THE-PARTIAL", "startedAt": old - 5000, "completedAt": old}),
		project(obj{"id": "lost-1", "type": "Plan", "description": "Lost", "status": statusRunning, "startedAt": old, "background": true}),
	})

	text, details, _ := toolResult(r, "get_subagent_result", obj{"agent_id": "err-1"})
	eq(t, strings.Contains(text, "Status: error |"), true)
	eq(t, strings.Contains(text, "Error: provider error\n\nPartial output before the failure:\nTHE-PARTIAL"), true)
	for _, want := range []string{"Finished: ", "(2d ago)\n"} {
		eq(t, strings.Contains(text, want), true)
	}
	eq(t, details["status"], statusError)
	eq(t, details["error"], "provider error")

	text, details, _ = toolResult(r, "get_subagent_result", obj{"agent_id": "lost-1"})
	eq(t, strings.Contains(text, "Status: stopped (stopped when the previous session ended, before completion — output is partial; the task was NOT finished)"), true)
	eq(t, details["status"], statusStopped)

	// A handle needs no live record or tombstone; the latest saved record wins, and case does not matter.
	text, _, _ = toolResult(r, "get_subagent_result", obj{"agent_id": "Explore"})
	eq(t, strings.Contains(text, "Agent: old-2"), true)
	eq(t, strings.Contains(text, "NEWER"), true)
	eq(t, strings.Contains(text, "OLD"), false)

	// subagents:rpc:get is exact by id and reports a lost running record as stopped.
	reply := r.request("subagents:rpc:get", obj{"agentId": "lost-1"})
	agent := reply["data"].(map[string]any)["agent"].(map[string]any)
	eq(t, agent["status"], statusStopped)
	eq(t, agent["stopReason"], stopReasonSessionEnd)
	eq(t, r.request("subagents:rpc:get", obj{"agentId": "Explore"}), obj{"success": false, "error": "Agent not found"})
}

func TestRPCNotificationPendingGetListAndConsume(t *testing.T) {
	r := startRig(t)
	reply := r.request("subagents:rpc:spawn", obj{"type": "Explore", "prompt": "x", "options": obj{"description": "pending check"}})
	id := reply["data"].(map[string]any)["id"].(string)
	c := r.fleet.wait(t, 1)[0]
	c.finish("done")
	<-r.app.mgr.get(id).done

	getAgent := func() map[string]any {
		rep := r.request("subagents:rpc:get", obj{"agentId": id})
		eq(t, rep["success"], true)
		return rep["data"].(map[string]any)["agent"].(map[string]any)
	}
	agent := getAgent()
	eq(t, agent["notificationPending"], true)
	eq(t, agent["status"], statusCompleted)
	eq(t, agent["id"], id)
	eq(t, agent["type"], "Explore")
	eq(t, agent["description"], "pending check")
	eq(t, agent["depth"], float64(1))

	list := r.request("subagents:rpc:list", obj{})
	agents := list["data"].(map[string]any)["agents"].([]any)
	eq(t, len(agents), 1)
	eq(t, agents[0].(map[string]any)["notificationPending"], true)

	// A consume cancels the held notification, and the snapshot no longer says pending.
	eq(t, r.request("subagents:rpc:consume", obj{"agentId": id}), obj{"success": true})
	agent = getAgent()
	_, present := agent["notificationPending"]
	eq(t, present, false)
	time.Sleep(nudgeHold + 100*time.Millisecond)
	eq(t, len(r.messages()), 0)
}

func TestRPCSteerAndValidation(t *testing.T) {
	r := startRig(t)
	reply := r.request("subagents:rpc:spawn", obj{"type": "general-purpose", "prompt": "x"})
	id := reply["data"].(map[string]any)["id"].(string)
	c := r.fleet.wait(t, 1)[0]

	eq(t, r.request("subagents:rpc:steer", obj{"agentId": id, "message": "   "}), obj{"success": false, "error": "Steer message must be a non-empty string"})
	eq(t, r.request("subagents:rpc:steer", obj{"agentId": "nope", "message": "go"}), obj{"success": false, "error": "Agent not found"})

	got := make(chan obj, 1)
	r.onBus("subagents:steered", func(d any) { got <- d.(map[string]any) })
	eq(t, r.request("subagents:rpc:steer", obj{"agentId": id, "message": "go left"}), obj{"success": true})
	eq(t, c.steered, []string{"go left"})
	ev := <-got
	eq(t, ev["id"], id)
	eq(t, ev["message"], "go left")

	c.finish("done")
	<-r.app.mgr.get(id).done
	eq(t, r.request("subagents:rpc:steer", obj{"agentId": id, "message": "late"}), obj{"success": false, "error": "Agent is not running"})
}

type stubbornChild struct {
	release chan struct{}
	mu      sync.Mutex
	aborted bool
}

func (c *stubbornChild) wait() (*childResult, error) {
	<-c.release
	c.mu.Lock()
	defer c.mu.Unlock()
	return &childResult{Text: "partial"}, nil
}
func (c *stubbornChild) steer(string) error { return nil }
func (c *stubbornChild) abort() {
	c.mu.Lock()
	c.aborted = true
	c.mu.Unlock()
}

func TestRPCStopSettleTimeout(t *testing.T) {
	r := startRig(t)
	var mu sync.Mutex
	var stubborn *stubbornChild
	r.app.mgr.start = func(context.Context, childSpec) (child, error) {
		c := &stubbornChild{release: make(chan struct{})}
		mu.Lock()
		stubborn = c
		mu.Unlock()
		return c, nil
	}
	reply := r.request("subagents:rpc:spawn", obj{"type": "Plan", "prompt": "x"})
	id := reply["data"].(map[string]any)["id"].(string)
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stubborn != nil
	})
	mu.Lock()
	stubbornChild := stubborn
	mu.Unlock()

	eq(t, r.request("subagents:rpc:stop", obj{"agentId": id, "settleTimeoutMs": "10"}), obj{"success": false, "error": "settleTimeoutMs must be a number of milliseconds"})
	eq(t, r.request("subagents:rpc:stop", obj{"agentId": "nope"}), obj{"success": false, "error": "Agent not found"})

	rep := r.request("subagents:rpc:stop", obj{"agentId": id, "settleTimeoutMs": float64(20)})
	eq(t, rep, obj{"success": true, "data": obj{"settled": false}})
	close(stubbornChild.release)
	<-r.app.mgr.get(id).done
	eq(t, r.app.mgr.get(id).Status, statusStopped)
	eq(t, r.request("subagents:rpc:stop", obj{"agentId": id}), obj{"success": false, "error": "Agent is not running"})
}

func TestSubagentsUsageDisposedAndShutdownTimers(t *testing.T) {
	r := startRig(t)
	usageCh := make(chan obj, 4)
	disposed := make(chan struct{}, 4)
	r.onBus("subagents:usage", func(d any) { usageCh <- d.(map[string]any) })
	r.onBus("subagents:disposed", func(any) { disposed <- struct{}{} })

	first := idFrom(t, r.must("Agent", obj{"prompt": "p", "description": "first", "subagent_type": "Plan"}))
	second := idFrom(t, r.must("Agent", obj{"prompt": "p", "description": "second", "subagent_type": "Plan"}))
	// Two children: first finishes (its notification is held), second keeps running until shutdown stops it.
	children := r.fleet.wait(t, 2)
	children[0].finishWith(&childResult{Text: "x", Tokens: 1500, InputTokens: 100, OutputTokens: 200, CacheWriteTokens: 300})
	r.waitEmitted("subagents:completed")
	usage := <-usageCh
	eq(t, usage["id"], first)
	eq(t, usage["type"], "Plan")
	eq(t, usage["description"], "first")
	eq(t, usage["depth"], float64(1))
	u := usage["usage"].(map[string]any)
	eq(t, u["input"], float64(100))
	eq(t, u["output"], float64(200))
	eq(t, u["cacheWrite"], float64(300))
	eq(t, u["totalTokens"], float64(600))

	waitFor(t, func() bool {
		r.app.mu.Lock()
		defer r.app.mu.Unlock()
		return len(r.app.timers) == 1
	})
	r.Fire("session_shutdown", obj{"reason": "quit"})
	select {
	case <-disposed:
	case <-time.After(2 * time.Second):
		t.Fatal("subagents:disposed was not emitted")
	}
	r.app.mu.Lock()
	eq(t, len(r.app.timers), 0)
	r.app.mu.Unlock()
	time.Sleep(nudgeHold + 100*time.Millisecond)
	eq(t, len(r.messages()), 0)

	// The running agent stopped by the shutdown is marked session_end, not as the user's stop.
	waitFor(t, func() bool {
		r.app.mgr.mu.Lock()
		defer r.app.mgr.mu.Unlock()
		rec := r.app.mgr.records[second]
		return rec != nil && rec.StopReason == stopReasonSessionEnd
	})
	<-r.app.mgr.get(second).done
	rec := r.app.mgr.get(second)
	r.app.mgr.mu.Lock()
	status, stopReason := rec.Status, rec.StopReason
	r.app.mgr.mu.Unlock()
	eq(t, status, statusStopped)
	eq(t, stopReason, stopReasonSessionEnd)
	eq(t, statusNote(status, stopReason), " (stopped when the previous session ended, before completion — output is partial; the task was NOT finished)")
}

func TestChildAbortFailsTheRunAsAnError(t *testing.T) {
	useFakePig(t, "child-abort")
	c, err := startRPCChild(context.Background(), childSpec{Prompt: "p", Cwd: t.TempDir()})
	eq(t, err, nil)
	res, err := c.wait()
	eq(t, err, nil)
	eq(t, res.Failure, "aborted by guard")

	m := newManager(startRPCChild, nil)
	rec := m.spawn("Plan", "d", "", childSpec{Prompt: "p", Cwd: t.TempDir()}, false)
	<-rec.done
	eq(t, rec.Status, statusError)
	eq(t, rec.Error, "aborted by guard")
}

func TestResumeResetsBudgetAndInheritsParentThinking(t *testing.T) {
	r := startRig(t)
	r.setThinking("high")
	id := idFrom(t, r.must("Agent", obj{"prompt": "first", "description": "d", "subagent_type": "Plan", "max_turns": float64(2)}))
	c1 := r.fleet.wait(t, 1)[0]
	eq(t, c1.spec.Thinking, "high")
	eq(t, c1.spec.MaxTurns, 2)
	c1.finish("the first answer")
	r.waitEmitted("subagents:completed")

	// Resume runs the previous agent's type (ignoring a different subagent_type), keeps the prior run's budget
	// when neither the file nor the call sets one, and inherits the parent's thinking level.
	r.must("Agent", obj{"prompt": "more", "description": "d", "subagent_type": "general-purpose", "resume": id})
	c2 := r.fleet.wait(t, 2)[1]
	eq(t, c2.spec.Thinking, "high")
	eq(t, c2.spec.MaxTurns, 2)
	rec := r.app.mgr.list()
	eq(t, rec[len(rec)-1].Type, "Plan")

	// The resumed run's turn counter starts from zero, not from the earlier run's.
	c2.finishWith(&childResult{Text: "second answer", Turns: 1})
	r.waitEmitted("subagents:completed")
	lastStatusAndTurns := func() (string, int) {
		r.app.mgr.mu.Lock()
		defer r.app.mgr.mu.Unlock()
		rec := r.app.mgr.records[r.app.mgr.order[len(r.app.mgr.order)-1]]
		return rec.Status, rec.Turns
	}
	waitFor(t, func() bool {
		status, _ := lastStatusAndTurns()
		return status == statusCompleted
	})
	_, turns := lastStatusAndTurns()
	eq(t, turns, 1)

	// A call's explicit max_turns overrides the earlier run's budget.
	r.must("Agent", obj{"prompt": "again", "description": "d", "subagent_type": "Plan", "resume": id, "max_turns": float64(5)})
	eq(t, r.fleet.wait(t, 3)[2].spec.MaxTurns, 5)
}

func TestFormatElapsedAndAge(t *testing.T) {
	eq(t, formatElapsed(999), "0s")
	eq(t, formatElapsed(4000), "4s")
	eq(t, formatElapsed(763000), "12m 43s")
	eq(t, formatElapsed((3*3600+37*60+17)*1000), "3h 37m 17s")
	eq(t, formatElapsed((24+2)*3600*1000+3*60*1000), "1d 2h 3m")
	eq(t, formatElapsed(3599600), "1h 0m 0s")
	const base = int64(1_000_000_000_000)
	eq(t, formatAge(base+30_000, base), "<1m")
	eq(t, formatAge(base, base+42*60_000), "42m")
	eq(t, formatAge(base, base+5*3600_000), "5h")
	eq(t, formatAge(base, base+3*86_400_000), "3d")
}
