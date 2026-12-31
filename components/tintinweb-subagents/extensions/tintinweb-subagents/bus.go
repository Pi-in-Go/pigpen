package tintinweb_subagents

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The cross-extension protocol over the event bus, version 2: ping, spawn, stop, consume, steer, get and list, each
// answered on `<channel>:reply:<requestId>` with {success, data|error}. upstream: src/cross-extension-rpc.ts.

// rpcFeatures are the additions this build supports; a caller detects them through ping's features list.
// Upstream's full list also has owned-lifecycle and workflow-* features, which this port does not ship.
var rpcFeatures = []string{
	"consume", "steer", "get", "list", "stop-settles", "settling", "notification-pending", "saved-records",
}

const (
	stopSettleTimeoutMs    = 5_000
	stopSettleTimeoutMaxMs = 60_000
)

func (a *app) registerRPC(bus sdk.EventBus) []func() {
	var unsubs []func()
	handle := func(channel string, fn func(ctx sdk.Context, params map[string]any) (any, error)) {
		unsub, _ := bus.On(channel, func(ctx sdk.Context, raw any) error {
			params, _ := raw.(map[string]any)
			requestID, _ := params["requestId"].(string)
			reply := map[string]any{"success": true}
			data, err := fn(ctx, params)
			if err != nil {
				reply = map[string]any{"success": false, "error": err.Error()}
			} else if data != nil {
				reply["data"] = data
			}
			return ctx.Events().Emit(channel+":reply:"+requestID, reply)
		})
		if unsub != nil {
			unsubs = append(unsubs, unsub)
		}
	}
	handle("subagents:rpc:ping", func(sdk.Context, map[string]any) (any, error) {
		return map[string]any{"version": protocolVersion, "features": rpcFeatures}, nil
	})
	handle("subagents:rpc:spawn", a.rpcSpawn)
	handle("subagents:rpc:stop", func(_ sdk.Context, p map[string]any) (any, error) {
		id, _ := p["agentId"].(string)
		timeoutMs := float64(stopSettleTimeoutMs)
		if v, ok := p["settleTimeoutMs"]; ok {
			f, isNumber := v.(float64)
			if !isNumber || math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, errors.New("settleTimeoutMs must be a number of milliseconds")
			}
			timeoutMs = math.Min(math.Max(f, 0), stopSettleTimeoutMaxMs)
		}
		r := a.mgr.get(id)
		if r == nil {
			return nil, errors.New("Agent not found")
		}
		if !a.mgr.abort(r) && a.mgr.isSettled(r) {
			return nil, errors.New("Agent is not running")
		}
		return map[string]any{"settled": a.mgr.waitSettled(r, time.Duration(timeoutMs)*time.Millisecond)}, nil
	})
	handle("subagents:rpc:consume", func(_ sdk.Context, p map[string]any) (any, error) {
		id, _ := p["agentId"].(string)
		r := a.mgr.resolve(id)
		if r == nil || !a.mgr.consume(r.ID) {
			return nil, errors.New("Agent not found or still running")
		}
		a.stopNotificationTimer(r.ID)
		return nil, nil
	})
	handle("subagents:rpc:steer", func(ctx sdk.Context, p map[string]any) (any, error) {
		id, _ := p["agentId"].(string)
		msg, ok := p["message"].(string)
		if !ok || strings.TrimSpace(msg) == "" {
			return nil, errors.New("Steer message must be a non-empty string")
		}
		r := a.mgr.get(id)
		if r == nil {
			return nil, errors.New("Agent not found")
		}
		if err := a.mgr.steer(r, msg); err != nil {
			return nil, errors.New("Agent is not running")
		}
		info := a.mgr.info(r)
		info["message"] = msg
		_ = ctx.Events().Emit("subagents:steered", info)
		return nil, nil
	})
	handle("subagents:rpc:get", func(ctx sdk.Context, p map[string]any) (any, error) {
		id, _ := p["agentId"].(string)
		if r := a.mgr.get(id); r != nil {
			return map[string]any{"agent": a.mgr.snapshot(r)}, nil
		}
		if saved, ok := findSavedRecord(ctx, id, false); ok {
			return map[string]any{"agent": savedInfo(saved)}, nil
		}
		return nil, errors.New("Agent not found")
	})
	handle("subagents:rpc:list", func(sdk.Context, map[string]any) (any, error) {
		return map[string]any{"agents": a.mgr.snapshots()}, nil
	})
	return unsubs
}

// rpcSpawn starts a background agent for another extension (pi-tasks' TaskExecute).
func (a *app) rpcSpawn(ctx sdk.Context, p map[string]any) (any, error) {
	if _, ok := a.context(); !ok {
		return nil, errors.New("No active session")
	}
	typ, _ := p["type"].(string)
	prompt, _ := p["prompt"].(string)
	opts, _ := p["options"].(map[string]any)
	description, _ := opts["description"].(string)
	model, _ := opts["model"].(string)
	isolation, _ := opts["isolation"].(string)
	isolated, _ := opts["isolated"].(bool)
	var maxTurns int
	if f, ok := opts["maxTurns"].(float64); ok {
		maxTurns = int(f)
	}
	r, err := a.start(ctx, typ, prompt, description, "", model, "", isolation, maxTurns, true, isolated)
	if err != nil {
		return nil, err
	}
	if err := a.mgr.awaitStartup(r, 30*time.Second); err != nil {
		return nil, err
	}
	return map[string]any{"id": r.ID}, nil
}

// resolveConfiguredSessionDir resolves an agent file's session_dir against the workspace. upstream: agent-runner.ts.
func resolveConfiguredSessionDir(sessionDir, cwd string) string {
	if sessionDir == "" {
		return ""
	}
	if sessionDir == "~" {
		h, _ := os.UserHomeDir()
		return h
	}
	if strings.HasPrefix(sessionDir, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, sessionDir[2:])
	}
	if filepath.IsAbs(sessionDir) {
		return filepath.Clean(sessionDir)
	}
	return filepath.Join(cwd, sessionDir)
}

// resolveChildSessionDir is where a persisted child session goes: session_dir frontmatter wins, else the
// sessionLayout setting: `per-parent` nests in a folder named after the spawning session, beside its file;
// `flat` leaves pi's own session directory in charge. upstream: agent-runner.ts session layout.
func resolveChildSessionDir(ctx sdk.Context, cwd string, cfg *agentConfig, layout string) string {
	if cfg != nil && cfg.SessionDir != "" {
		return resolveConfiguredSessionDir(cfg.SessionDir, cwd)
	}
	if layout == "" || layout == "per-parent" {
		file, err := ctx.GetSessionFile()
		if err != nil || file == nil || *file == "" {
			return ""
		}
		id, err := ctx.GetSessionID()
		if err != nil || id == "" {
			return ""
		}
		return filepath.Join(filepath.Dir(*file), id)
	}
	return ""
}

// zeroToolsRefusal refuses an agent whose tools list resolved to nothing, as Claude Code does: an agent with no tool
// can only narrate calls it cannot make. A plain `tools: none` (no unknown or unmatched entries) is allowed.
// upstream: agent-runner.ts zero-tool spawns.
func zeroToolsRefusal(cfg *agentConfig, typ string, isolated bool) error {
	var names []string
	if cfg.BuiltinToolNames == nil {
		names = builtinToolNames
	} else {
		names = cfg.BuiltinToolNames
	}
	denied := map[string]bool{}
	for _, n := range cfg.DisallowedTools {
		denied[n] = true
	}
	var unrecognized []string
	if cfg.BuiltinToolNames != nil {
		for _, n := range cfg.BuiltinToolNames {
			if !slices.Contains(builtinToolNames, n) {
				unrecognized = append(unrecognized, n)
			}
		}
	}
	// Extension tools are possible when extensions load (and the agent is not isolated). A child loads its own
	// extensions, so this port cannot enumerate them; treat a non-disabled extensions setting as possible.
	extensionsOn := !isolated && cfg.Extensions != false
	var unmatchedExt []string
	if !extensionsOn {
		unmatchedExt = cfg.ExtSelectors
	}
	if len(unrecognized) == 0 && len(unmatchedExt) == 0 {
		return nil
	}
	for _, n := range names {
		if slices.Contains(builtinToolNames, n) && !denied[n] {
			return nil
		}
	}
	if extensionsOn {
		return nil
	}
	var reasons []string
	if len(unrecognized) > 0 {
		reasons = append(reasons, "unrecognized ["+strings.Join(unrecognized, ", ")+"]")
	}
	if len(unmatchedExt) > 0 {
		reasons = append(reasons, "recognized but matched no tools in this session ["+strings.Join(unmatchedExt, ", ")+"]")
	}
	return fmt.Errorf("Agent '%s' would be spawned with zero tools — refusing. Its tools list resolved to nothing: %s. Fix the agent's tools frontmatter or pass a different subagent_type.", typ, strings.Join(reasons, "; "))
}

// start builds the child's spec from the agent type and spawns it.
func (a *app) start(ctx sdk.Context, typ, prompt, description, name, model, thinking, isolation string, maxTurns int, background, isolated bool) (*agentRecord, error) {
	a.mu.Lock()
	cwd := a.cwd
	cacheSetting := a.cacheRetention
	layout := a.sessionLayout
	a.mu.Unlock()
	res := resolveSpawnType(typ)
	if !res.OK {
		return nil, errors.New(res.Message)
	}
	resolved := res.Type
	cfg := getAgentConfig(resolved)
	if cfg == nil {
		return nil, fmt.Errorf("Unknown agent type: %q", typ)
	}
	// Frontmatter is authoritative: an agent file's isolated: and isolation: override the call or RPC caller.
	effIsolated := isolated
	if cfg.Isolated != nil {
		effIsolated = *cfg.Isolated
	}
	effIsolation := isolation
	if cfg.Isolation != "" {
		effIsolation = cfg.Isolation
	}
	if effIsolation == "worktree" {
		return nil, errors.New(`isolation: "worktree" is not supported by this port: worktree isolation is deferred. Use isolation: "off" or omit it.`)
	}
	if err := zeroToolsRefusal(cfg, resolved, effIsolated); err != nil {
		return nil, err
	}
	parentPrompt := ""
	if cfg.PromptMode == "append" {
		parentPrompt, _ = ctx.GetSystemPrompt()
	}
	system := buildAgentPrompt(cfg, cwd, detectEnv(ctx, cwd), parentPrompt)
	cache := cfg.CacheRetention
	if cache == "" {
		cache = cacheSetting
	}
	spec := childSpec{
		Prompt: prompt, SystemPrompt: system, PromptMode: "replace", Cwd: cwd, Thinking: thinking,
		Tools: cfg.BuiltinToolNames, Isolated: effIsolated || cfg.Extensions == false, Isolation: effIsolation,
		McpToolPatterns: cfg.McpToolPatterns, DisallowedTools: cfg.DisallowedTools,
		CacheRetention: cache,
		SessionDir:     resolveChildSessionDir(ctx, cwd, cfg, layout),
		PersistSession: cfg.PersistSession != nil && *cfg.PersistSession,
	}
	if cfg.IsDefault && cfg.Name == "Explore" {
		spec.Model = "" // the original's haiku default falls back to the parent's model when it is not available; this port never forces it
	} else {
		spec.Model = cfg.Model
	}
	if model != "" {
		spec.Model = model
	}
	if spec.Thinking == "" {
		spec.Thinking = cfg.Thinking
	}
	// Without a model or thinking level of its own the child follows the parent's current ones.
	if parent, ok := a.context(); ok {
		if spec.Model == "" {
			spec.Model = parent.ModelQualified()
		}
		if spec.Thinking == "" {
			if level, err := parent.GetThinkingLevel(); err == nil {
				spec.Thinking = level
			}
		}
	}
	switch {
	case maxTurns > 0:
		spec.MaxTurns = maxTurns
	case cfg.MaxTurns != nil:
		spec.MaxTurns = *cfg.MaxTurns
	default:
		a.mu.Lock()
		if a.defaultMaxTurns != nil {
			spec.MaxTurns = *a.defaultMaxTurns
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	spec.GraceTurns = a.graceTurns
	a.mu.Unlock()
	if description == "" {
		description = strings.Join(strings.Fields(prompt)[:min(5, len(strings.Fields(prompt)))], " ")
	}
	return a.mgr.spawn(resolved, description, name, spec, background), nil
}
