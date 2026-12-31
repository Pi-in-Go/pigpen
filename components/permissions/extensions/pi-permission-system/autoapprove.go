package pi_permission_system

import (
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Port of src/authority/auto-approval.ts, src/authority/auto-approve-command.ts and src/config/launch-flags.ts:
// this session's auto-approve scopes, in memory only, turned on by `--auto-approve` or
// `/permission-system:auto-approve`. A deny still denies, and a self-protected ask is never auto-approved.

const autoApproveCommand = "permission-system:auto-approve"

type autoApproveScope struct {
	kind      string // "own", "forwarded" or "agent"
	agentName string
}

type autoApproveEntry struct {
	scope  autoApproveScope
	setter string // "flag" or "command"
}

// AutoApproval is one session's auto-approve state: which scopes are on and what turned each on, in order.
type AutoApproval struct {
	entries []autoApproveEntry
}

func scopeKey(scope autoApproveScope) string {
	if scope.kind == "agent" {
		return "agent:" + scope.agentName
	}
	return scope.kind
}

func scopeLabel(scope autoApproveScope) string {
	if scope.kind == "agent" {
		return "agent " + scope.agentName
	}
	return scope.kind
}

func (a *AutoApproval) enable(scope autoApproveScope, setter string) {
	key := scopeKey(scope)
	for i := range a.entries {
		if scopeKey(a.entries[i].scope) == key {
			a.entries[i] = autoApproveEntry{scope: scope, setter: setter}
			return
		}
	}
	a.entries = append(a.entries, autoApproveEntry{scope: scope, setter: setter})
}

func (a *AutoApproval) disable(scope *autoApproveScope) {
	if scope == nil {
		a.entries = nil
		return
	}
	key := scopeKey(*scope)
	kept := a.entries[:0]
	for _, e := range a.entries {
		if scopeKey(e.scope) != key {
			kept = append(kept, e)
		}
	}
	a.entries = kept
}

func (a *AutoApproval) isActive() bool { return len(a.entries) > 0 }

// coversOwn reports whether this session's own asks are auto-approved (the own scope, or an all-scopes reset
// that turned own and forwarded on).
func (a *AutoApproval) coversOwn() bool {
	for _, e := range a.entries {
		if e.scope.kind == "own" {
			return true
		}
	}
	return false
}

func (a *AutoApproval) describe() string {
	if len(a.entries) == 0 {
		return "off"
	}
	parts := make([]string, len(a.entries))
	for i, e := range a.entries {
		parts[i] = scopeLabel(e.scope) + " (" + e.setter + ")"
	}
	return strings.Join(parts, ", ")
}

func (a *AutoApproval) activeAgentNames() []string {
	var out []string
	for _, e := range a.entries {
		if e.scope.kind == "agent" {
			out = append(out, e.scope.agentName)
		}
	}
	return out
}

func (a *AutoApproval) setAll(on bool) {
	if on {
		a.enable(autoApproveScope{kind: "own"}, "command")
		a.enable(autoApproveScope{kind: "forwarded"}, "command")
	} else {
		a.disable(nil)
	}
}

// syncStatus shows the auto-approve indicator while any scope is on, and clears it otherwise.
func (a *AutoApproval) syncStatus(ctx sdk.Context) {
	if a.isActive() {
		ctx.SetStatus(extensionID, "auto-approve")
	} else {
		ctx.SetStatus(extensionID, "")
	}
}

// applyLaunchFlag turns on this node's own and forwarded asks when the process was launched with
// `--auto-approve`, then shows the indicator. Called as a session starts.
func (a *AutoApproval) applyLaunchFlag(ctx sdk.Context) {
	a.entries = nil
	if v, err := ctx.GetFlag("auto-approve"); err == nil {
		if on, ok := v.(bool); ok && on {
			a.enable(autoApproveScope{kind: "own"}, "flag")
			a.enable(autoApproveScope{kind: "forwarded"}, "flag")
		}
	}
	a.syncStatus(ctx)
}

// ── the /permission-system:auto-approve command ─────────────────────────────

const autoApproveSyntax = "on|off [own|forwarded|agent <name>] | status | help"

const autoApproveUsageText = `Usage: /` + autoApproveCommand + ` ` + autoApproveSyntax + "\n" +
	"  on       auto-approve this session's own asks and every forwarded ask\n" +
	"  on own | on forwarded | on agent <name>   turn on one scope\n" +
	"  off      turn every scope off; off <scope> turns one off\n" +
	"Asks every authorizer link defers are allowed instead of prompted; a deny still denies. Nothing is written to a file."

var autoApproveWholeArguments = []string{
	"on", "off", "on own", "on forwarded", "off own", "off forwarded", "status", "help",
}

type autoApproveRequest struct {
	kind   string // "on", "off", "summary", "status", "help" or "usage"
	scopes []autoApproveScope
	scope  *autoApproveScope
}

func parseAutoApproveArgs(args string) autoApproveRequest {
	words := strings.FieldsFunc(args, isJSSpace)
	if len(words) == 0 {
		return autoApproveRequest{kind: "summary"}
	}
	verb := strings.ToLower(words[0])
	rest := words[1:]
	switch verb {
	case "status":
		if len(rest) == 0 {
			return autoApproveRequest{kind: "status"}
		}
		return autoApproveRequest{kind: "usage"}
	case "help":
		return autoApproveRequest{kind: "help"}
	case "on":
		if len(rest) == 0 {
			return autoApproveRequest{kind: "on", scopes: []autoApproveScope{{kind: "own"}, {kind: "forwarded"}}}
		}
		scope, ok := parseAutoApproveScope(rest)
		if !ok {
			return autoApproveRequest{kind: "usage"}
		}
		return autoApproveRequest{kind: "on", scopes: []autoApproveScope{scope}}
	case "off":
		if len(rest) == 0 {
			return autoApproveRequest{kind: "off"}
		}
		scope, ok := parseAutoApproveScope(rest)
		if !ok {
			return autoApproveRequest{kind: "usage"}
		}
		return autoApproveRequest{kind: "off", scope: &scope}
	default:
		return autoApproveRequest{kind: "usage"}
	}
}

func parseAutoApproveScope(words []string) (autoApproveScope, bool) {
	if len(words) == 0 {
		return autoApproveScope{}, false
	}
	switch strings.ToLower(words[0]) {
	case "own":
		if len(words) == 1 {
			return autoApproveScope{kind: "own"}, true
		}
	case "forwarded":
		if len(words) == 1 {
			return autoApproveScope{kind: "forwarded"}, true
		}
	case "agent":
		if len(words) == 2 {
			return autoApproveScope{kind: "agent", agentName: words[1]}, true
		}
	}
	return autoApproveScope{}, false
}

func completeAutoApproveArgs(argumentPrefix string, agentNames []string) []sdk.AutocompleteItem {
	typed := strings.ToLower(strings.Join(strings.FieldsFunc(argumentPrefix, isJSSpace), " "))
	if argumentPrefix != "" && strings.TrimLeftFunc(argumentPrefix, isJSSpace) != "" {
		// Keep runs of whitespace collapsed in the typed prefix; trailing space means the next word.
		trimmed := strings.TrimLeftFunc(argumentPrefix, isJSSpace)
		typed = strings.ToLower(strings.Join(strings.FieldsFunc(trimmed, isJSSpace), " "))
		if len(trimmed) > 0 && strings.HasSuffix(trimmed, " ") {
			typed += " "
		}
	}
	values := append([]string{}, autoApproveWholeArguments...)
	for _, name := range agentNames {
		values = append(values, "off agent "+name)
	}
	var out []sdk.AutocompleteItem
	for _, v := range values {
		if strings.HasPrefix(strings.ToLower(v), typed) {
			out = append(out, sdk.AutocompleteItem{Value: v, Label: v})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func handleAutoApproveCommand(args string, ctx sdk.Context, approval *AutoApproval) {
	req := parseAutoApproveArgs(args)
	switch req.kind {
	case "usage":
		ctx.Notify(autoApproveUsageText, "warning")
		return
	case "help":
		ctx.Notify(autoApproveUsageText, "info")
		return
	case "summary":
		ctx.Notify("auto-approve: "+approval.describe()+"\nUsage: "+autoApproveSyntax, "info")
		return
	case "status":
		ctx.Notify("auto-approve: "+approval.describe(), "info")
		return
	case "on":
		for _, scope := range req.scopes {
			approval.enable(scope, "command")
		}
	case "off":
		approval.disable(req.scope)
	}
	approval.syncStatus(ctx)
	ctx.Notify("auto-approve: "+approval.describe(), "info")
}
