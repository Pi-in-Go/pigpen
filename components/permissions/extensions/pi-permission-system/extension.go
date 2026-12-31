// Package pi_permission_system is a Go port (partial) of @gotgenes/pi-permission-system: allow, ask and deny rules for tool
// calls, read from the global config. It ports the rule engine, the ask dialog (with session approvals), the tool_call gate for
// the tools and paths it can decide, self-protection, the skill gates and session auto-approve; see port/PORT.md for what is
// not ported.
package pi_permission_system

import (
	"os"
	"strings"
	"sync"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

type state struct {
	mu           sync.Mutex
	policy       *Policy
	config       Config
	baseline     surfaceBaseline
	skills       []skillLocation // every skill the last system prompt listed, denied ones included
	cwd          string
	approval     *AutoApproval
	sessionRules Ruleset
	// agentName is the last known active agent (session.resolveAgentName's knownAgentName).
	agentName string
}

func (s *state) reload() *Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.config = loadConfig()
	s.policy = NewPolicy(s.config)
	return s.policy
}

func (s *state) current() *Policy {
	s.mu.Lock()
	p := s.policy
	s.mu.Unlock()
	if p == nil {
		return s.reload()
	}
	return p
}

func syncStatus(ctx sdk.Context, st *state) {
	st.mu.Lock()
	approval := st.approval
	st.mu.Unlock()
	if approval != nil {
		approval.syncStatus(ctx)
	}
}

// legacyProjectNotice returns the notice for a trusted project's legacy pi-permissions.jsonc (or ""), skipping the
// file when it is the global legacy file itself (Pi run from home reports it once, as global).
func legacyProjectNotice(cwd string, trusted bool) string {
	if !trusted || cwd == "" {
		return ""
	}
	project := legacyProjectPolicyPath(cwd)
	sp, err := os.Stat(project)
	if err != nil {
		return ""
	}
	if global := legacyGlobalPolicyPath(); global != "" {
		if sg, err := os.Stat(global); err == nil && os.SameFile(sp, sg) {
			return ""
		}
	}
	replacement := projectConfigPath(cwd)
	return "'" + project + "' is no longer read; move its settings to '" + replacement + "' — see " + legacyFilesGuide
}

// decide gates one tool call against the current policy, the session approvals, the skill-read gate and
// self-protection, and refuses (fail-closed) a call a scope the port cannot read could change.
func (s *state) decide(ctx sdk.Context, name string, input map[string]any) Verdict {
	// Runtime knob and policy edits apply at the next tool call (v46.0.1): reload the config files here.
	p := s.reload()
	s.mu.Lock()
	session := append(Ruleset(nil), s.sessionRules...)
	skills, cwd := s.skills, s.cwd
	approval := s.approval
	autoApprove := approval != nil && approval.coversOwn()
	s.mu.Unlock()
	// The project's mcp.json joins the configured servers only for a trusted project, as PiG loads it.
	trusted, err := ctx.IsProjectTrusted()
	if err != nil {
		trusted = true
	}
	cwdNow := ctx.Cwd()
	v := p.DecideIn(name, input, session, cwdNow, trusted)
	if !v.Block {
		v = worstVerdict(v, skillRead(p, name, input, skills, cwd, session))
	}
	if !v.Block {
		if feature := s.unportedScope(ctx); feature != "" {
			v = unsupported(feature)
		}
	}
	if !v.Block {
		if a, ok := p.selfProtectionAsk(name, input, cwdNow, session); ok {
			v = Verdict{Ask: &a}
		}
	}
	if v.Ask != nil && !v.Ask.HumanOnly && autoApprove {
		return Verdict{}
	}
	return v
}

// recordSession stores an ask's session grant, so the next matching call is allowed without asking.
func (s *state) recordSession(a Ask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessionRules = append(s.sessionRules, a.sessionGrants()...)
}

// blockResult is the tool_call handler's block reply.
func blockResult(reason string) map[string]any {
	return map[string]any{"block": true, "reason": reason}
}

// Extension returns the permission gate.
func Extension() *sdk.Extension {
	e := sdk.New(extensionID)
	st := &state{approval: &AutoApproval{}}

	// This process's launch flag: --auto-approve turns auto-approve on for this session only. Pi fills a flag's
	// value after the factory returns, so session_start reads it, not this body.
	e.Flag("auto-approve", sdk.FlagOptions{
		Type:        sdk.FlagBoolean,
		Description: "Auto-approve every ask the authorizer chain defers, in this session and for its subagents; a deny still denies",
	})

	e.RegisterCommand(autoApproveCommand, sdk.CommandOptions{
		Description: autoApproveSyntax + " — auto-approve asks every authorizer link defers, for this session only",
		GetArgumentCompletions: func(argumentPrefix string) ([]sdk.AutocompleteItem, error) {
			st.mu.Lock()
			names := st.approval.activeAgentNames()
			st.mu.Unlock()
			return completeAutoApproveArgs(argumentPrefix, names), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			handleAutoApproveCommand(args, ctx, st.approval)
			return nil
		},
	})

	e.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		p := st.reload()
		st.mu.Lock()
		st.baseline.reset()
		st.skills = nil
		st.sessionRules = nil
		st.agentName = ""
		st.mu.Unlock()
		// Every launch resets the session's auto-approve scopes, then the flag is read.
		st.approval.entries = nil
		st.approval.applyLaunchFlag(ctx)
		if st.config.Issue != "" {
			ctx.Notify(st.config.Issue, "warning")
		}
		for _, warning := range st.config.Warnings {
			ctx.Notify(warning, "warning")
		}
		trusted, err := ctx.IsProjectTrusted()
		if err != nil {
			trusted = true
		}
		if note := legacyProjectNotice(ctx.Cwd(), trusted); note != "" {
			ctx.Notify(note, "warning")
		}
		if len(st.config.Unported) > 0 {
			ctx.Notify(refusal("the config option(s) '"+strings.Join(st.config.Unported, "', '")+"' (they are accepted and ignored)"), "warning")
		}
		if feature := st.unportedScope(ctx); feature != "" {
			ctx.Notify(refusal(feature)+" Until then every call the port would allow is blocked.", "warning")
		}
		if msg := detectPermissiveBashFallback(st.config.Permission); msg != "" {
			ctx.Notify(msg, "warning")
		}
		_ = p
		return nil, nil
	})
	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		p := st.reload()
		syncStatus(ctx, st)
		// Every skill the prompt lists, denied ones included, for the skill-read gate (listedSkills).
		prompt, _ := ctx.GetSystemPrompt()
		agent := ""
		if entries, err := ctx.GetEntries(); err == nil {
			agent = agentFromEntries(entries)
		}
		if agent == "" {
			agent = agentFromSystemPrompt(prompt)
		}
		if agent != "" {
			st.mu.Lock()
			st.agentName = agent
			st.mu.Unlock()
		}
		skills := listedSkillEntries(prompt)
		st.mu.Lock()
		st.skills, st.cwd = skills, ctx.Cwd()
		st.mu.Unlock()
		// Withhold the tools the policy denies outright, and restore ones it no longer denies.
		trusted, terr := ctx.IsProjectTrusted()
		if terr != nil {
			trusted = true
		}
		active, err := ctx.GetActiveTools()
		if err != nil {
			return nil, nil
		}
		registered := map[string]bool{}
		if all, err := ctx.GetAllTools(); err == nil {
			for _, t := range all {
				registered[t.Name] = true
			}
		}
		st.mu.Lock()
		res := st.baseline.resolveExposed(active, registered, func(n string) bool { return !p.IsToolFullyDenied(n, ctx.Cwd(), trusted) })
		st.mu.Unlock()
		ctx.SetActiveTools(res.exposed)
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionShutdown, func(ctx sdk.Context, _ map[string]any) (any, error) {
		st.mu.Lock()
		st.sessionRules = nil
		st.mu.Unlock()
		st.approval.disable(nil)
		ctx.SetStatus(extensionID, "")
		return nil, nil
	})
	e.OnEvent(sdk.EventToolCall, func(ctx sdk.Context, data map[string]any) (any, error) {
		name, _ := data["toolName"].(string)
		input, _ := data["input"].(map[string]any)
		v := st.decide(ctx, name, input)
		if v.Ask != nil {
			// The skill gates carry no session approval in the original, so their dialog offers none.
			timeoutMs := st.current().promptTimeoutMs
			d := promptAsk(ctx, *v.Ask, v.Ask.Surface != "skill", timeoutMs)
			if !d.approved {
				if d.unanswered {
					return blockResult(askUnanswered(*v.Ask, d.timeoutMs)), nil
				}
				if d.unavailable {
					return blockResult(askUnavailable(*v.Ask)), nil
				}
				return blockResult(askDenial(*v.Ask, d.reason)), nil
			}
			if d.forSession {
				st.recordSession(*v.Ask)
			}
		}
		if v.Block {
			return blockResult(v.Reason), nil
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventInput, st.skillInput)
	return e
}
