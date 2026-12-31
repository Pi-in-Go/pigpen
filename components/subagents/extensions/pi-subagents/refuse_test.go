package pi_subagents_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	sub "github.com/MichaelKinsy/pigpen/pi-subagents"
)

// Everything the port does not run is refused with one message that names the original (refuse.go), and nothing runs.
// These are the port's own tests: the original has no such refusals.

const refusalHead = "@pi-in-go/pigpen-subagents (Go port) does not support "
const refusalTail = " yet. Install the original extension, npm:pi-subagents@0.91.0, which runs unchanged in PiG."

func refusedHost(t *testing.T) (*Host, *[]sub.ChildRequest) {
	t.Helper()
	calls := fakeChildren(t, nil)
	cwd := tmp(t)
	withTempHome(t)
	t.Setenv("PIG_SUBAGENT", "")
	writeFile(t, filepath.Join(cwd, ".pi", "agents", "helper.md"), agentMD("helper", "Helps", "You help."))
	return StartHost(t, Extension(), HostOptions{Cwd: cwd}), calls
}

func wantRefusal(t *testing.T, failure, feature string) {
	t.Helper()
	eq(t, failure, refusalHead+feature+refusalTail, "refusal")
}

func TestRefusalMessage(t *testing.T) {
	eq(t, sub.Refusal("x"), refusalHead+"x"+refusalTail, "the exact text")
}

// The v0.91 tool split: the eight core tools are declared directly (subagent_workflow is not ported), with no
// subagents_enable loader, bg_wait or subagent_supervisor.
func TestRegisteredToolsAreTheV091CoreSet(t *testing.T) {
	h, _ := refusedHost(t)
	var names []string
	for name := range h.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	eq(t, names, []string{
		"subagent", "subagent_agents", "subagent_reply", "subagent_resume",
		"subagent_status", "subagent_steer", "subagent_stop", "subagent_wait",
	}, "registered tools")
	for _, removed := range []string{"subagents_enable", "bg_wait", "subagent_supervisor"} {
		if h.tools[removed] {
			t.Errorf("%s is still registered", removed)
		}
	}
}

const actionRefusal = "subagent: action was replaced by tools of its own: subagent_agents, subagent_status, subagent_steer, subagent_resume, subagent_stop, subagent_wait (not from scripts), subagent_reply."

func TestLegacyActionsAreRefusedWithReplacementToolNames(t *testing.T) {
	h, calls := refusedHost(t)
	for _, action := range []string{"list", "get", "status", "stop", "interrupt", "resume", "steer", "reply", "validate", "inspector.open", "unknown"} {
		t.Run(action, func(t *testing.T) {
			_, failure := h.Tool("subagent", map[string]any{"action": action, "agent": "helper"})
			eq(t, failure, actionRefusal, "the replacement tools are named")
		})
	}
	_, failure := h.Tool("subagent", map[string]any{"action": "  "})
	eq(t, failure, actionRefusal, "a blank action is the same refusal")
	eq(t, len(*calls), 0, "no child started")
}

func TestEveryUnportedParameterIsRefused(t *testing.T) {
	h, calls := refusedHost(t)
	for _, name := range []string{"acceptance", "machine", "maxOutput", "toolBudget", "gate", "worktree", "isolation", "skill", "share"} {
		t.Run(name, func(t *testing.T) {
			_, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", name: "x"})
			wantRefusal(t, failure, "the `"+name+"` option")
		})
	}
	_, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "options": map[string]any{"acceptance": "checked", "maxOutput": map[string]any{"lines": 10}}})
	wantRefusal(t, failure, "the `acceptance`, `maxOutput` options")
	eq(t, len(*calls), 0, "no child started")
}

func TestPortedOptionsNeverTriggerTheInstallRefusal(t *testing.T) {
	h, calls := refusedHost(t)
	_, failure := h.Tool("subagent_resume", map[string]any{"id": "missing-run", "message": "go", "options": map[string]any{"timeoutMs": 1000, "context": "fresh", "outputMode": "file-only"}})
	if strings.Contains(failure, "Install the original extension") {
		t.Errorf("a ported option refused with the install message: %s", failure)
	}
	if !strings.Contains(failure, "was not found") {
		t.Errorf("resume still validates its target: %s", failure)
	}
	_, failure = h.Tool("subagent_status", map[string]any{"id": "missing-run", "includeProgress": true})
	if strings.Contains(failure, "Install the original extension") {
		t.Errorf("status + includeProgress refused with the install message: %s", failure)
	}
	if !strings.Contains(failure, "was not found") {
		t.Errorf("status still resolves its target: %s", failure)
	}
	_, failure = h.Tool("subagent_stop", map[string]any{"ids": []string{"missing-run"}})
	if strings.Contains(failure, "Install the original extension") {
		t.Errorf("stop refused with the install message: %s", failure)
	}
	if !strings.Contains(failure, "was not found") {
		t.Errorf("stop still resolves its target: %s", failure)
	}
	_, failure = h.Tool("subagent_resume", map[string]any{"id": "missing-run", "message": "go", "options": map[string]any{"cwd": "."}})
	if strings.Contains(failure, "Install the original extension") {
		t.Errorf("resume + cwd refused with the install message: %s", failure)
	}
	if !strings.Contains(failure, "was not found") {
		t.Errorf("resume still resolves its target: %s", failure)
	}
	_, failure = h.Tool("subagent_status", map[string]any{"includeProgress": "yes"})
	eq(t, failure, "includeProgress must be a boolean when provided.", "status validates includeProgress")
	eq(t, len(*calls), 0, "no child started")
}

func TestAsyncRunsDetach(t *testing.T) {
	h, calls := refusedHost(t)
	raw, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "async": true})
	eq(t, failure, "", "async runs")
	if !strings.Contains(string(raw), "Async: helper [run-") {
		t.Errorf("receipt: %s", raw)
	}
	_, failure = h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "async": "yes"})
	eq(t, failure, "async must be a boolean when provided.", "async type")
	_, failure = h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "async": false})
	eq(t, failure, "", "async false is the port's foreground run")
	deadline := time.Now().Add(2 * time.Second)
	for len(*calls) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	eq(t, len(*calls) >= 2, true, "the detached child ran as well as the foreground one")
}

func TestWorkflowRunsAreRefused(t *testing.T) {
	h, calls := refusedHost(t)
	cases := []struct {
		params  map[string]any
		feature string
	}{
		{map[string]any{"workflowScript": "return 1", "async": true}, "workflow runs (`workflowScript`)"},
		{map[string]any{"workflowScriptPath": "w.js"}, "workflow runs (`workflowScriptPath`)"},
		{map[string]any{"workflow": "review", "args": map[string]any{"task": "x"}}, "workflow runs (`workflow`)"},
		{map[string]any{"workflowScript": "return 1", "workflowScriptPath": "w.js"}, "workflow runs (`workflowScript`, `workflowScriptPath`)"},
		{map[string]any{"agent": "helper", "task": "t", "workflowScript": "return 1"}, "workflow runs (`workflowScript`)"},
		{map[string]any{"agent": "helper", "task": "t", "options": map[string]any{"chain": []any{map[string]any{"agent": "helper"}}}}, "parallel and chain runs (`chain`)"},
	}
	for i, c := range cases {
		_, failure := h.Tool("subagent", c.params)
		t.Logf("case %d", i)
		wantRefusal(t, failure, c.feature)
	}
	eq(t, len(*calls), 0, "nothing ran")
}

func TestParallelAndChainRunsAreRefused(t *testing.T) {
	h, calls := refusedHost(t)
	for _, name := range []string{"tasks", "chain", "parallel", "concurrency", "chainDir", "chainName"} {
		t.Run(name, func(t *testing.T) {
			_, failure := h.Tool("subagent", map[string]any{name: []any{map[string]any{"agent": "helper", "task": "t"}}})
			wantRefusal(t, failure, "parallel and chain runs (`"+name+"`)")
		})
	}
	_, failure := h.Tool("subagent", map[string]any{"tasks": []any{map[string]any{"agent": "helper", "task": "t"}}, "async": true, "concurrency": 2})
	wantRefusal(t, failure, "parallel and chain runs (`tasks`, `concurrency`)")
	eq(t, len(*calls), 0, "nothing ran")
}

// subagent_agents lists and describes agents; the list caps at 30 and narrows with search (v0.91).
func TestAgentsToolListsSearchesAndSuggests(t *testing.T) {
	h, cases := refusedHost(t)
	dir := h.opts.Cwd
	for i := 0; i < 40; i++ {
		name := "bulk-" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		writeFile(t, filepath.Join(dir, ".pi", "agents", name+".md"), agentMD(name, "Handles odd work "+name, "x"))
	}
	raw, failure := h.Tool("subagent_agents", map[string]any{"agentScope": "project"})
	eq(t, failure, "", "list")
	content := toolContent(t, raw)
	rows := 0
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "- ") {
			rows++
		}
	}
	eq(t, rows, 30, "list cap")
	if !strings.Contains(content, "+24 more; narrow with subagent_agents({search:\"<term>\"})") {
		t.Errorf("overflow line:\n%s", content)
	}
	raw, failure = h.Tool("subagent_agents", map[string]any{"agentScope": "project", "search": "BULK-07"})
	eq(t, failure, "", "search")
	content = toolContent(t, raw)
	if !strings.Contains(content, "- bulk-07 (project): Handles odd work bulk-07") || strings.Contains(content, "more; narrow") {
		t.Errorf("search result:\n%s", content)
	}
	raw, failure = h.Tool("subagent_agents", map[string]any{"agent": "helper"})
	eq(t, failure, "", "get")
	content = toolContent(t, raw)
	if !strings.HasPrefix(content, "Agent: helper (project)") {
		t.Errorf("get:\n%s", content)
	}
	_, failure = h.Tool("subagent_agents", map[string]any{"agent": "helpr"})
	if !strings.Contains(failure, "not found") || !strings.Contains(failure, "Did you mean 'helper'?") {
		t.Errorf("unknown agent suggestion: %s", failure)
	}
	_, failure = h.Tool("subagent_agents", map[string]any{"capabilities": true})
	wantRefusal(t, failure, "the `capabilities` option")
	eq(t, len(*cases), 0, "no child started")
}

func TestStopTakesIdLists(t *testing.T) {
	h, _ := refusedHost(t)
	_, failure := h.Tool("subagent_stop", map[string]any{"ids": []string{"missing-1", "missing-2"}})
	if !strings.Contains(failure, "missing-1") || !strings.Contains(failure, "missing-2") {
		t.Errorf("every id gets a reply line: %s", failure)
	}
	_, failure = h.Tool("subagent_stop", map[string]any{"ids": []string{"one", "two"}, "drain": true})
	eq(t, failure, "subagent_stop: drain and childId take a single id.", "drain takes one id")
	_, failure = h.Tool("subagent_stop", map[string]any{"ids": []string{}})
	eq(t, failure, "subagent_stop requires a run id.", "empty ids")
	_, failure = h.Tool("subagent_stop", map[string]any{"ids": []string{"missing"}, "interrupt": true})
	if !strings.Contains(failure, "missing") {
		t.Errorf("interrupt list: %s", failure)
	}
}

// A child whose agent lists +name/-name tool modifiers is refused before launch (v0.91).
func TestToolModifierAgentsAreRefusedBeforeLaunch(t *testing.T) {
	h, calls := refusedHost(t)
	writeFile(t, filepath.Join(h.opts.Cwd, ".pi", "agents", "mod.md"), "---\nname: mod\ndescription: Mod\ntools: read, +codemode\n---\n\nMod.\n")
	_, failure := h.Tool("subagent", map[string]any{"agent": "mod", "task": "t"})
	if !strings.Contains(failure, "lists Pi tool modifier entry in `tools`: +codemode") {
		t.Errorf("modifier refusal: %s", failure)
	}
	eq(t, len(*calls), 0, "no child started")
}

func TestTaskAndActionErrorsAreTheOriginals(t *testing.T) {
	h, calls := refusedHost(t)
	_, failure := h.Tool("subagent", map[string]any{})
	eq(t, failure, "subagent: this call names no child, so nothing ran. Pass agent and task for one, subagent({agent, task}), or tasks:[{agent, task}] for several in parallel.", "nothing to run")
	_, failure = h.Tool("subagent", map[string]any{"agent": "  ", "task": "t"})
	eq(t, failure, "Structured single-child execution requires agent to be a non-empty string.", "blank agent")
	_, failure = h.Tool("subagent", map[string]any{"agent": "helper", "task": 5})
	eq(t, failure, "Structured single-child task must be a string when provided.", "task type")
	_, failure = h.Tool("subagent", map[string]any{"agent": "helper"})
	wantRefusal(t, failure, "a run without `task`")
	_, failure = h.Tool("subagent", map[string]any{"agent": "helpr", "task": "t"})
	if !strings.Contains(failure, "Unknown agent 'helpr'") || !strings.Contains(failure, "Did you mean 'helper'?") {
		t.Errorf("unknown agent suggestion: %s", failure)
	}
	eq(t, len(*calls), 0, "no child started")
}

func TestUnportedToolsRefuse(t *testing.T) {
	h, _ := refusedHost(t)
	_, failure := h.Tool("subagent_wait", map[string]any{})
	wantRefusal(t, failure, "waiting for background work (`subagent_wait`)")
}

// The original's other slash commands are not registered: a command the port lacks is not offered, and the README says so.
// /subagents-fleet (the fleet inspector) and the port's own /run-chain are registered unless config turns commands off.
func TestTheOriginalsOtherCommandsAreNotRegistered(t *testing.T) {
	h, _ := refusedHost(t)
	for _, name := range []string{"subagents", "run", "subagent-cost", "subagents-doctor", "subagents-guide", "subagents-stop", "subagents-steer", "subagents-watchdog", "prompt-workflow"} {
		if h.cmds[name] {
			t.Errorf("/%s is registered", name)
		}
	}
	if !h.cmds["run-chain"] {
		t.Error("the port's own /run-chain is gone")
	}
	if !h.cmds["subagents-fleet"] {
		t.Error("the fleet inspector's /subagents-fleet is gone")
	}
}

func TestEnableSlashCommandsFalseRegistersNoCommands(t *testing.T) {
	withTempHome(t)
	home := os.Getenv("HOME")
	writeFile(t, filepath.Join(home, ".pi", "agent", "extensions", "subagent", "config.json"), `{"enableSlashCommands":false}`)
	t.Setenv("PIG_SUBAGENT", "")
	h := StartHost(t, Extension(), HostOptions{Cwd: tmp(t)})
	if len(h.cmds) != 0 {
		t.Errorf("commands: %v", h.cmds)
	}
	if !h.tools["subagent"] {
		t.Error("tools stay registered")
	}
}

func TestRemovedSettingsRefuseToolCalls(t *testing.T) {
	withTempHome(t)
	home := os.Getenv("HOME")
	writeFile(t, filepath.Join(home, ".pi", "agent", "extensions", "subagent", "config.json"), `{"toolActivation":"auto"}`)
	t.Setenv("PIG_SUBAGENT", "")
	h := StartHost(t, Extension(), HostOptions{Cwd: tmp(t)})
	_, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t"})
	eq(t, failure, "config.toolActivation was removed: the core subagent tools are always declared and the rare ones load through tool search. Delete the key.", "removed setting")
}

// A session that declined project trust ignores project agents and settings, refuses an explicit project scope, and
// leaves user-scope lookup working.
func TestProjectTrustDeclined(t *testing.T) {
	calls := fakeChildren(t, nil)
	home := withTempHome(t)
	cwd := tmp(t)
	writeFile(t, filepath.Join(cwd, ".pi", "agents", "proj.md"), agentMD("proj", "Project", "p"))
	writeFile(t, filepath.Join(home, ".pi", "agent", "agents", "user.md"), agentMD("user", "User", "u"))
	writeFile(t, filepath.Join(cwd, ".pi", "settings.json"), `{"subagents":{"defaultModel":"p/project-model"}}`)
	h := StartHost(t, Extension(), HostOptions{Cwd: cwd, OnCall: func(method string, args map[string]any) (map[string]any, string) {
		if method == "isProjectTrusted" {
			return map[string]any{"trusted": false}, ""
		}
		return map[string]any{}, ""
	}})
	_, failure := h.Tool("subagent", map[string]any{"agent": "proj", "task": "t"})
	if !strings.HasPrefix(failure, "Unknown agent 'proj'") {
		t.Errorf("project agent is ignored: %s", failure)
	}
	_, failure = h.Tool("subagent", map[string]any{"agent": "user", "task": "t"})
	eq(t, failure, "", "user agent runs")
	if args := (*calls)[0].Args; strings.Contains(strings.Join(args, " "), "p/project-model") {
		t.Errorf("project settings were read: %v", args)
	}
	_, failure = h.Tool("subagent", map[string]any{"agent": "user", "task": "t", "agentScope": "project"})
	eq(t, failure, `agentScope: "project" requires project trust. This session declined trust for `+cwd+`, so project agents and project subagent settings are ignored. Re-run with agentScope: "user" or approve the project folder.`, "explicit project scope")
	raw, failure := h.Tool("subagent_agents", map[string]any{})
	eq(t, failure, "", "list")
	content := toolContent(t, raw)
	if strings.Contains(content, "proj") || !strings.Contains(content, "user") {
		t.Errorf("list ignores project agents:\n%s", content)
	}
	eq(t, len(*calls), 1, "only the user child ran")
}

// Literal "null"/"false" placeholders some models send are ignored; a task containing the word null is unchanged.
func TestNullPlaceholdersAreUnset(t *testing.T) {
	h, calls := refusedHost(t)
	raw, failure := h.Tool("subagent", map[string]any{
		"agent": "helper", "task": "t", "cwd": "null", "model": "null", "context": "null",
		"output": nil, "acceptance": "null", "workflowScript": "null", "workflow": "false",
		"async": "false", "options": map[string]any{"acceptance": "null", "includeProgress": "null"},
	})
	eq(t, failure, "", "nulls and false are ignored")
	if !strings.Contains(string(raw), "ok") {
		t.Errorf("result: %s", raw)
	}
	raw, failure = h.Tool("subagent", map[string]any{"agent": "helper", "task": "keep the null value", "output": "false"})
	eq(t, failure, "", "a task containing null and output false run")
	if !strings.Contains(string(raw), "ok") {
		t.Errorf("result: %s", raw)
	}
	eq(t, len(*calls), 2, "two children ran")
}
