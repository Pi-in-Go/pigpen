// Package pi_subagents is a Go port (partial) of pi-subagents: delegation to child sessions. It ports the agent and chain
// definitions, their discovery, the `subagent` tool's list and get actions, and the tool-activation loader; see port/PORT.md.
package pi_subagents

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	extensionID   = "pi-subagents"
	subagentName  = "subagent"
	asyncWidget   = "subagent-async"
	promptSnippet = "For operator-requested delegation, use subagents; compose multi-child work in one workflow call."
)

//go:embed tooldefs.json
var tooldefsJSON []byte

type toolDef struct {
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

func toolDefs() map[string]toolDef {
	var defs map[string]toolDef
	if err := json.Unmarshal(tooldefsJSON, &defs); err != nil {
		panic("pi-subagents: tooldefs.json: " + err.Error())
	}
	return defs
}

func textResult(text string, isError bool) sdk.ToolResult {
	return sdk.ToolResult{Content: text, IsError: isError}
}

func init() {
	registerAction("list", []string{"agentScope", "capabilities"}, func(ctx sdk.Context, params map[string]any) (any, error) {
		return manageOutcome(listAgents(ctx.Cwd(), params))
	})
	registerAction("get", []string{"agent", "agentScope"}, func(ctx sdk.Context, params map[string]any) (any, error) {
		return manageOutcome(getAgent(ctx.Cwd(), params))
	})
}

// manageOutcome is the tool result of a management action.
func manageOutcome(r manageResult) (any, error) {
	if r.isError {
		// Pi reports a refused action as a failed tool call: the content, empty details, the error flag on the event
		return nil, sdk.NewToolError(r.text)
	}
	return explicitOK{Content: r.text, Details: map[string]any{"mode": "management", "results": []any{}}}, nil
}

// Extension returns the subagents extension.
func Extension() *sdk.Extension {
	e := sdk.New(extensionID)
	defs := toolDefs()
	cfg := loadExtensionConfig()

	// Bind the session's event bus on each tool call too: a host that never fired session_start (or a tool test) still
	// gets the lifecycle and jobs-changed events, and a session_start binding covers commands and restored runs.
	guard := func(fn sdk.ToolFunc) sdk.ToolFunc {
		return func(ctx sdk.Context, params map[string]any) (any, error) {
			bindHostEvents(ctx)
			if cfg.issue != "" {
				return nil, sdk.NewToolError(cfg.issue)
			}
			return fn(ctx, params)
		}
	}

	// The nine v0.91 core tools without subagent_workflow (workflow scripts are refused by the port): subagent starts
	// children, and the other seven manage them from their own tools. subagent_wait is declared and refused (bg_wait
	// was never ported). contact_supervisor is the child's question channel (contact.go), declared only in a delegated
	// child where it works — a top-level session has no supervisor of its own to contact.
	registerTool := func(name, label string, fn sdk.ToolFunc) {
		def := defs[name]
		e.RegisterTool(sdk.ToolDefinition{Name: name, Label: label, Description: def.Description, Parameters: def.Parameters, Execute: guard(fn)})
	}
	e.RegisterTool(sdk.ToolDefinition{
		Name: subagentName, Label: "Subagent", Description: defs[subagentName].Description, Parameters: defs[subagentName].Parameters,
		PromptSnippet:    promptSnippet,
		PromptGuidelines: []string{"Do not invoke subagents unless the operator requested delegation directly or through applicable instructions."},
		Execute:          guard(executeSubagent),
	})
	registerTool("subagent_agents", "Subagent Agents", executeAgentsTool)
	registerTool("subagent_status", "Subagent Status", executeStatusTool)
	registerTool("subagent_steer", "Subagent Steer", executeSteerTool)
	registerTool("subagent_resume", "Subagent Resume", executeResumeTool)
	registerTool("subagent_stop", "Subagent Stop", executeStopTool)
	registerTool("subagent_wait", "Subagent Wait", refuseTool("waiting for background work (`subagent_wait`)"))
	registerTool("subagent_reply", "Subagent Reply", executeReplyTool)
	if os.Getenv("PIG_SUBAGENT") == "1" {
		e.RegisterTool(sdk.ToolDefinition{
			Name: "contact_supervisor", Label: "Contact Supervisor",
			Description: "Ask the supervising session for direction when you are blocked on a decision only it can make: sends the question and blocks for its answer (at most five minutes), then returns it. If it does not answer, continue with your best judgment. Do not use it for work you can do yourself.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message": map[string]any{"type": "string", "description": "The question or direction you need from the supervisor."},
				},
				"required": []string{"message"},
			},
			Execute: executeContactSupervisor,
		})
	}

	if cfg.issue == "" && cfg.enableSlashCommands {
		e.Command("run-chain", "Run a .chain.md chain: /run-chain <chain> <task> (Go port addition)", runChainCommand)
		e.Command("subagents-fleet", "Show the subagent fleet inspector (Go port: the original's SubagentFleetComponent; its text view without a UI): /subagents-fleet", fleetCommand)
	}

	// completion notices render in the transcript as one compact ● line (notify.go)
	e.MessageRenderer(subagentNotifyType, notifyRenderer)

	e.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		bindHostEvents(ctx)
		// The original asks git for the repository root while it starts (recovery of its worktrees); the port probes the
		// same way and has no worktrees to recover.
		_, _ = ctx.Exec("git", []string{"-C", ctx.Cwd(), "rev-parse", "--show-toplevel"})
		_ = ctx.SetWidget(asyncWidget, nil)
		// the async agents view: the registry's runs as the `subagent-async` widget rows, live while children run
		dir := ""
		if f, err := ctx.GetSessionFile(); err == nil && f != nil {
			dir, _ = ctx.SessionManager().GetSessionDir()
		}
		setChildSessionDir(dir)
		id := ""
		if sid, err := ctx.SessionManager().GetSessionID(); err == nil {
			id = sid
			setParentSessionID(id)
			startSessionLink(id) // this session's children talk to it over the parent link (link.go)
		}
		if parent := os.Getenv("PIG_PARENT_SESSION"); parent != "" {
			// this process is a delegated child: serve the parent link's operations on its own session
			go serveParentLink(parent, parentSessionIDFor(), func(op string, req map[string]any) error {
				switch op {
				case "steer":
					message, _ := req["message"].(string)
					return ctx.SendUserMessage(message, "steer") // the host queues it at the turn's next safe point
				case "event":
					// a parent's bridge event (event_bridge.go): re-emit it on this session's bus. An event that names no
					// channel, or one this bus refuses, is dropped like every bridge event that cannot be delivered.
					channel, _ := req["channel"].(string)
					if channel == "" {
						return nil
					}
					return ctx.Events().Emit(channel, req["data"])
				default:
					return fmt.Errorf("unknown link operation %q", op)
				}
			})
		}
		// The event bridge (event_bridge.go): this session's two bus channels — the ones carrying a contained event
		// for the session across the link — and the bus a child's pushed event is re-emitted on.
		bindBridgeListeners(ctx)
		setBridgeEmitter(func(channel string, data any) error { return ctx.Events().Emit(channel, data) })
		setCompletionSender(func(content string, display bool) error {
			// the original's pi.sendMessage for its completion notifications: triggerTurn wakes the model
			return ctx.SendMessage(subagentNotifyType, content, display, sdk.SendMessageOptions{TriggerTurn: sdk.Bool(true)})
		})
		setQuestionSender(func(content string, display bool) error {
			// a child's parked question wakes the session the same way (contact.go)
			return ctx.SendMessage(subagentQuestionType, content, display, sdk.SendMessageOptions{TriggerTurn: sdk.Bool(true)})
		})
		fleet.reset()
		// The fleet this session had re-attaches from its sidecar (sidecar.go): the runs it showed before the process
		// exited, a run that had not finished paused — and from here every transition is written back to it.
		fleet.restore(dir, id)
		fleet.bindPersist(dir, id)
		fleet.setSink(func(rows []string) { _ = ctx.SetWidget(asyncWidget, rows) })
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionShutdown, func(ctx sdk.Context, _ map[string]any) (any, error) {
		// the last snapshot of the session's fleet — a run still going is recorded paused — before stopAll cancels
		// its child; it also silences every later write, so those cancellations cannot rewrite it as `stopped`
		fleet.finalizePersist()
		fleet.stopAll()
		setChildSessionDir("")
		setParentSessionID("")
		closeSessionLink()
		setCompletionSender(nil)
		setQuestionSender(nil)
		setBridgeEmitter(nil)    // a child's push arriving now is refused, never emitted into a dead session's bus
		releaseBridgeListeners() // the pair this session bound at start
		closeInspectTempFiles()  // the inspect snapshots' blocking handles close, then the copies are removed
		fleet.setSink(nil)
		fleetJobsEventEnabled.Store(false)
		_ = ctx.SetWidget(asyncWidget, nil)
		return nil, nil
	})
	return e
}

// explicitOK is a successful result that says so (the original's tool results carry isError: false).
type explicitOK struct {
	Content string
	Details any
}

func (r explicitOK) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Content string `json:"content"`
		Details any    `json:"details,omitempty"`
		IsError bool   `json:"is_error"`
	}{r.Content, r.Details, false})
}

// cancellation closes when the request is cancelled or the run is aborted (the user pressed Escape, the session ended):
// a child still running then is stopped.
func cancellation(ctx sdk.Context) (<-chan struct{}, func()) {
	var run <-chan struct{}
	if sig := ctx.Signal(); sig != nil {
		run = sig.Done()
	}
	return eitherDone(ctx.Done(), run)
}

// findChain returns the chain called name; of several with that name (user, then project) the last one wins.
func findChain(chains []ChainConfig, name string) *ChainConfig {
	var found *ChainConfig
	for i := range chains {
		if chains[i].Name == name || chains[i].LocalName == name {
			found = &chains[i]
		}
	}
	return found
}

// runOne is the single-agent run: {agent, task}, the original's one-child form.
func runOne(ctx sdk.Context, params map[string]any) (any, error) {
	if params["agent"] == nil && params["task"] == nil {
		return nil, sdk.NewToolError("Execution requires either { agent, task? } for one child, a named workflow resource, or a non-empty workflowScript or workflowScriptPath for orchestration.")
	}
	name, _ := params["agent"].(string)
	name = jsTrim(name)
	if name == "" {
		return nil, sdk.NewToolError("Structured single-child execution requires agent to be a non-empty string.")
	}
	task, taskIsString := params["task"].(string)
	if params["task"] != nil && !taskIsString {
		return nil, sdk.NewToolError("Structured single-child task must be a string when provided.")
	}
	if task == "" {
		return nil, sdk.NewToolError(refusal("a run without `task`"))
	}
	// The launch deadline resolves before the agent does (the original's resolveSingleAgentLaunchTimeout runs in
	// execute, above the single-agent dispatch); `checkpointBeforeDeadlineMs` is validated with it, and `output` needs
	// the agent's own default, so it is resolved below with the run.
	timeoutMs, msg := runTimeoutParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	checkpointMs, msg := checkpointParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if msg := nestedBlocked(os.Getenv); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	requested, _ := params["cwd"].(string)
	requestCwd := resolveRequestedPath(ctx.Cwd(), requested)
	trusted := ctxProjectTrusted(ctx)
	scope := ResolveExecutionAgentScope(params["agentScope"])
	if !trusted && scope == ScopeProject {
		return nil, sdk.NewToolError(projectScopeTrustMessage(requestCwd))
	}
	d := DiscoverAgentsTrusted(requestCwd, scope, trusted)
	a, msg := ResolveAgentName(name, d.Agents)
	if a == nil {
		if diag := blockingDiagnostic(name, nil, d.Diagnostics); diag != nil {
			msg = fmt.Sprintf("Agent '%s' has invalid configuration: %s", name, diag.Error)
		} else if msg == "" {
			avail := strings.Join(sortedNames(d.Agents), ", ")
			if avail == "" {
				avail = "none"
			}
			if suggestion := suggestAgentName(name, d.Agents); suggestion != "" {
				msg = fmt.Sprintf("Unknown agent '%s'. Did you mean '%s'? Available: %s.", name, suggestion, avail)
			} else {
				msg = fmt.Sprintf("Unknown agent '%s'. Available: %s.", name, avail)
			}
		}
		return nil, sdk.NewToolError(msg)
	}
	if msg := assertNoToolModifierEntries(a.Name, a.Tools); msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	defaults, err := subagentSettingsForTrusted(requestCwd, scope, trusted)
	if err != nil {
		return nil, sdk.NewToolError(err.Error())
	}
	withDefaults := defaults.apply(*a)
	a = &withDefaults
	cwd, err := resolveRunCwd(ctx.Cwd(), requested)
	if err != nil {
		return nil, sdk.NewToolError(err.Error())
	}
	if w := noExtensionsWarning(a); w != "" {
		ctx.Notify(w, "warning")
	}
	model, _ := params["model"].(string)
	includeProgress, msg := includeProgressParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	async, msg := asyncParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if !async {
		// the original steers the pre-deadline checkpoint on async single runs only
		checkpointMs = 0
	}
	outputFile, msg := outputParam(params, a.Output)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	contextMode, msg := contextParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	outputMode, msg := outputModeParam(params)
	if msg != "" {
		return nil, sdk.NewToolError(msg)
	}
	if params["outputMode"] == nil && a.OutputMode != "" {
		outputMode = a.OutputMode // the agent's frontmatter default, between the call and "inline"
	}
	var forkID string
	if contextMode == "fork" || (params["context"] == nil && a.DefaultContext == "fork") {
		// explicit fork is strict with the original's errors; the agent's implicit `defaultContext: fork` prefers a
		// branch and falls back to fresh when the parent session cannot make one (the original's canUseImplicitFork)
		id, ferr := forkParentSession(ctx, childSessionDirFor())
		switch {
		case ferr == nil:
			forkID = id
		case params["context"] != nil:
			return nil, sdk.NewToolError(ferr.Error())
		}
	}
	label := ""
	if raw, isString := params["label"].(string); isString {
		label = jsTrim(raw)
	}
	run := fleet.beginRun("single", a.Name, task, cwd)
	run.setLabel(label)
	run.setOutputMode(outputMode)
	if forkID != "" {
		run.setForkID(forkID)
	}
	outputPath := singleOutputPath(outputFile, run.id, childSessionDirFor())
	run.setLaunchOptions(timeoutMs, checkpointMs, outputPath) // the child's prompt gets the output instruction (run.go)
	if async {
		startAsyncRunOn(run, cwd, a, task, model)
		details := map[string]any{"mode": "single", "results": []any{}, "asyncId": run.id}
		if includeProgress {
			details["progress"] = []any{detachedProgressRecord(a, task, model)}
		}
		return explicitOK{Content: asyncStartedMessage(a.Name, run.id), Details: details}, nil
	}
	done, stop := cancellation(ctx)
	defer stop()
	out, st, err := runAgent(done, cwd, a, task, model, paneHostFor(ctx, defaults), run)
	if err != nil {
		return nil, sdk.NewToolError(err.Error())
	}
	details := map[string]any{"mode": "single", "agent": a.Name}
	if includeProgress {
		details["progress"] = []any{progressRecordOf(st, 0, fleetNow(), effectiveModel(a, model))}
	}
	return explicitOK{Content: out, Details: details}, nil
}

// includeProgressParam reads `includeProgress`: set, the result carries the run's full progress record (the original's
// AgentProgress; its subagent-executor.ts adds details.progress only when the flag is set, default false).
func includeProgressParam(params map[string]any) (bool, string) {
	v, ok := params["includeProgress"]
	if !ok || v == nil {
		return false, ""
	}
	if b, isBool := v.(bool); isBool {
		return b, ""
	}
	return false, "includeProgress must be a boolean when provided."
}

// runChainCommand is `/run-chain <chain> <task>`: the chain files are the original's format; running them this way is an
// addition (the original runs chains through its scripted workflows).
func runChainCommand(ctx sdk.Context, args string) error {
	fields := strings.SplitN(jsTrim(args), " ", 2)
	if fields[0] == "" || len(fields) < 2 || jsTrim(fields[1]) == "" {
		ctx.Notify("Usage: /run-chain <chain> <task>", "error")
		return nil
	}
	if msg := nestedBlocked(os.Getenv); msg != "" {
		ctx.Notify(msg, "error")
		return nil
	}
	trusted := ctxProjectTrusted(ctx)
	d := DiscoverAgentsAllTrusted(ctx.Cwd(), trusted)
	chain := findChain(d.Chains, fields[0])
	if chain == nil {
		ctx.Notify(fmt.Sprintf("Unknown chain '%s'.", fields[0]), "error")
		return nil
	}
	defaults, err := subagentSettingsForTrusted(ctx.Cwd(), ScopeBoth, trusted)
	if err != nil {
		ctx.Notify(err.Error(), "error")
		return nil
	}
	agents := MergeAgentsForScope(ScopeBoth, d.User, d.Project, d.Builtin, d.Package)
	for i := range agents {
		agents[i] = defaults.apply(agents[i])
	}
	for _, s := range chain.Steps {
		if a, _ := ResolveAgentName(s.Agent, agents); a != nil {
			if msg := assertNoToolModifierEntries(a.Name, a.Tools); msg != "" {
				ctx.Notify(msg, "error")
				return nil
			}
			if w := noExtensionsWarning(a); w != "" {
				ctx.Notify(w, "warning")
			}
		}
	}
	done, stop := cancellation(ctx)
	defer stop()
	out, err := runChain(done, ctx.Cwd(), chain, agents, jsTrim(fields[1]), func(s string) { ctx.Notify(s, "info") }, paneHostFor(ctx, defaults))
	if err != nil {
		ctx.Notify(err.Error(), "error")
		return nil
	}
	ctx.Notify(out, "info")
	return nil
}

// paneHostFor is the pane runner for this session, or nil when children run hidden (the settings, the terminal's
// environment, the platform). An in-memory parent session has no directory, so the runner uses a temporary one.
func paneHostFor(ctx sdk.Context, s subagentSettings) paneRunner {
	herdr, rex := panesEnabled(s, os.Getenv, runtime.GOOS), rexPanesEnabled(s, os.Getenv, runtime.GOOS)
	if !herdr && !rex {
		return nil
	}
	dir := ""
	if f, err := ctx.GetSessionFile(); err == nil && f != nil {
		dir, _ = ctx.SessionManager().GetSessionDir()
	}
	if herdr {
		return &paneHost{socket: os.Getenv("HC_TERMINAL_SOCKET"), parent: os.Getenv("HC_TERMINAL_ID"), sessionDir: dir, notify: ctx.Notify}
	}
	return &rexHost{bin: rexBinary(os.Getenv), session: os.Getenv("REX_SESSION"), parent: os.Getenv("REX_BLOCK"), sessionDir: dir, notify: ctx.Notify}
}
