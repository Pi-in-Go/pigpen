package pi_subagents

// The v0.91 typed tool surface: `subagent` starts children, and the other core tools manage them. Each tool collects
// the flat request the original's typed-tools.ts builds and hands it to the same handler the old `subagent` action
// path used. The old `subagent({action: ...})` surface is refused with the replacement tool names.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const actionRefusal = "subagent: action was replaced by tools of its own: subagent_agents, subagent_status, subagent_steer, subagent_resume, subagent_stop, subagent_wait (not from scripts), subagent_reply."

const noChildMessage = "subagent: this call names no child, so nothing ran. Pass agent and task for one, subagent({agent, task}), or tasks:[{agent, task}] for several in parallel."

var boolToolParams = map[string]bool{
	"async": true, "interrupt": true, "includeProgress": true, "worktree": true, "all": true,
	"nonBlocking": true, "stopOnAttention": true, "drain": true, "focus": true,
}

// normalizeToolParams drops the exact "null" string some models send for every unset field, ignores workflow:"false",
// maps output:"false" to boolean false and converts string booleans some providers send for declared boolean fields.
func normalizeToolParams(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw))
	for key, value := range raw {
		if value == nil {
			continue
		}
		if s, isString := value.(string); isString {
			if s == "null" {
				continue
			}
			if key == "workflow" && s == "false" {
				continue
			}
			if key == "output" && s == "false" {
				out[key] = false
				continue
			}
			if boolToolParams[key] && (s == "true" || s == "false") {
				out[key] = s == "true"
				continue
			}
		}
		out[key] = value
	}
	return out
}

// mergeOptions lowers a tool's `options` object into the flat request (typed-tools.ts flattenSubagentToolOptions):
// each option lands at the top level, a top-level field and an option with different values is refused, and an
// option of exact "null" is ignored.
func mergeOptions(tool string, params map[string]any) (map[string]any, string) {
	raw, present := params["options"]
	if !present {
		return params, ""
	}
	options, isObject := raw.(map[string]any)
	if !isObject {
		return nil, tool + ": options must be an object."
	}
	out := make(map[string]any, len(params))
	for key, value := range params {
		if key != "options" {
			out[key] = value
		}
	}
	for key, value := range normalizeToolParams(options) {
		if existing, exists := out[key]; exists && !reflect.DeepEqual(existing, value) {
			return nil, fmt.Sprintf("subagent: '%s' given both at the top level and in options with different values; give each once.", key)
		}
		out[key] = value
	}
	return out, ""
}

// refuseToolParams refuses every present parameter outside the tool's set and the options ported everywhere.
func refuseToolParams(params map[string]any, allowed map[string]bool) string {
	var set []string
	for _, key := range present(params) {
		if !allowed[key] && !portedEverywhere[key] {
			set = append(set, key)
		}
	}
	if len(set) > 0 {
		return refusal(optionsFeature(set))
	}
	return ""
}

// ctxProjectTrusted is the session's project trust: only an explicit false (a host answer with trusted:false) is
// untrusted; an absent host answer (older hosts, the test host's default) keeps the trusted default.
func ctxProjectTrusted(ctx sdk.Context) bool {
	trusted, err := ctx.IsProjectTrusted()
	if err != nil {
		return true
	}
	return trusted
}

// resolveRequestedPath is the original's resolveRequestedCwd: a relative path joins the base and the result is clean.
func resolveRequestedPath(base, requested string) string {
	if requested == "" {
		return base
	}
	path := filepath.Clean(requested)
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, requested)
	}
	return path
}

// executeSubagent is the typed `subagent` tool: it starts a child (one with agent and task; parallel tasks and
// workflow scripts are refused by the port) and refuses every old action-shaped call with the replacement tools.
func executeSubagent(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	if has(params, "action") {
		return nil, sdk.NewToolError(actionRefusal)
	}
	merged, msg := mergeOptions("subagent", params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if has(merged, "action") {
		return nil, sdk.NewToolError(actionRefusal)
	}
	if msg := refuseUnsupported(merged, ""); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if merged["agent"] == nil && merged["task"] == nil {
		return nil, sdk.NewToolError(noChildMessage)
	}
	return runOne(ctx, merged)
}

func executeAgentsTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	merged, msg := mergeOptions("subagent_agents", params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	params = merged
	if msg := refuseToolParams(params, map[string]bool{"agent": true, "search": true, "agentScope": true, "cwd": true}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	cwd := ctx.Cwd()
	if requested, isString := params["cwd"].(string); isString && strings.TrimSpace(requested) != "" {
		cwd = resolveRequestedPath(cwd, requested)
	}
	trusted := ctxProjectTrusted(ctx)
	if has(params, "agent") {
		return manageOutcome(getAgentTrusted(cwd, params, trusted))
	}
	return manageOutcome(listAgentsTrusted(cwd, params, trusted))
}

func executeStatusTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	if msg := refuseToolParams(params, map[string]bool{"id": true, "view": true, "index": true, "lines": true, "includeProgress": true}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	switch view, _ := params["view"].(string); view {
	case "children":
		return nil, sdk.NewToolError(refusal("the `children.list` action"))
	case "debug":
		if !has(params, "id") {
			return nil, sdk.NewToolError(`subagent_status: view "debug" needs id.`)
		}
		return nil, sdk.NewToolError(refusal("the `debug.run` action"))
	}
	return actions["status"].run(ctx, params)
}

func executeSteerTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	if msg := refuseToolParams(params, map[string]bool{"id": true, "message": true, "index": true, "mode": true}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if mode, isString := params["mode"].(string); isString && mode != "steer" && mode != "follow_up" && mode != "auto" {
		return nil, sdk.NewToolError("subagent_steer mode must be 'steer', 'follow_up', or 'auto'.")
	}
	return actions["steer"].run(ctx, params)
}

func executeResumeTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	merged, msg := mergeOptions("subagent_resume", params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if msg := refuseToolParams(merged, map[string]bool{
		"id": true, "message": true, "task": true, "index": true, "timeoutMs": true, "maxRuntimeMs": true,
		"checkpointBeforeDeadlineMs": true, "model": true, "cwd": true,
	}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	return actions["resume"].run(ctx, merged)
}

func resultTextAndOK(res any, err error) (string, bool) {
	if err != nil {
		return err.Error(), false
	}
	switch result := res.(type) {
	case explicitOK:
		return result.Content, true
	case sdk.ToolResult:
		return result.Content, !result.IsError
	case string:
		return result, true
	}
	encoded, _ := json.Marshal(res)
	return string(encoded), true
}

func executeStopTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	var ids []string
	if rawIDs, present := params["ids"]; present {
		switch list := rawIDs.(type) {
		case []any:
			for _, item := range list {
				if s, isString := item.(string); isString && strings.TrimSpace(s) != "" {
					ids = append(ids, strings.TrimSpace(s))
				}
			}
		case []string:
			ids = append(ids, list...)
		default:
			return nil, sdk.NewToolError("subagent_stop requires ids to be an array of run ids.")
		}
	}
	if len(ids) == 0 {
		return nil, sdk.NewToolError("subagent_stop requires a run id.")
	}
	if len(ids) > 1 && (has(params, "drain") || has(params, "childId")) {
		return nil, sdk.NewToolError("subagent_stop: drain and childId take a single id.")
	}
	if msg := refuseToolParams(params, map[string]bool{"ids": true, "interrupt": true}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	actionName := "stop"
	if params["interrupt"] == true {
		actionName = "interrupt"
	}
	lines := make([]string, 0, len(ids))
	anyOK := false
	for _, id := range ids {
		res, err := actions[actionName].run(ctx, map[string]any{"id": id})
		text, ok := resultTextAndOK(res, err)
		anyOK = anyOK || ok
		line := strings.Join(strings.Fields(text), " ")
		if !strings.Contains(line, id) {
			line = id + ": " + line
		}
		lines = append(lines, line)
	}
	joined := strings.Join(lines, "\n")
	if !anyOK {
		return nil, sdk.NewToolError(joined)
	}
	return explicitOK{Content: joined, Details: map[string]any{"mode": "management", "results": []any{}}}, nil
}

func executeReplyTool(ctx sdk.Context, raw map[string]any) (any, error) {
	params := normalizeToolParams(raw)
	if msg := refuseToolParams(params, map[string]bool{"replyTo": true, "message": true, "to": true}); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if has(params, "replyTo") {
		params["id"] = params["replyTo"]
	} else if has(params, "to") {
		params["id"] = params["to"]
	}
	return actions["reply"].run(ctx, params)
}
