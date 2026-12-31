package pi_permission_system

import (
	"strings"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The ask flow: the approval dialog (the original's authority/permission-prompt-component.ts and
// local-user-authorizer.ts, rendered here with PiG's select/input dialogs instead of the original's inline keybind
// component), its denial text (presentation/agent-renderer.ts renderUserDenial, renderUnavailableDenial and
// renderUnansweredDenial, in the port's compact clause style), and the session grants a "for this session"
// approval records (session/session-rules.ts, presentation/pattern-suggest.ts).

// AskSession is what an approval "for this session" records: wildcard patterns on one surface, with the label
// the dialog offers them under. An empty Surface means the ask offers no session option, as the original's skill
// gates (which carry no SessionApproval) and self-protected asks do not. Patterns may name several grants (a bash
// chain's one pattern per asking unit); Pattern mirrors the first when the option is a single pattern.
type AskSession struct {
	Surface  string
	Pattern  string
	Patterns []string
	Label    string
}

// Ask is a call the policy asks about: everything the dialog and a session approval need.
type Ask struct {
	// Surface is the gated surface: the tool name, "bash", "skill", "path" or "external_directory" (with the
	// directional member when one is proven).
	Surface string
	// Pattern is the rule pattern that asked, "" when only the universal default fired, or a synthetic floor
	// sentinel (<indirection-bash-wrapper>, <opaque-bash-wrapper>, <policy-file>, <relaxed-pi-launch>).
	Pattern string
	// Value is the decision value shown to the human: a bash command, a path, a skill name. It is never rendered
	// back to the model (agent-renderer.ts §7 renders the command nowhere).
	Value string
	// Tool is the invoked tool's name when the surface is not it (a skill-read ask, a shell alias).
	Tool string
	// Session is the "for this session" option; its Surface is "" when there is none.
	Session AskSession
	// HumanOnly marks a self-protected ask: only a human may approve it. Auto-approve never answers it, and it
	// carries no session option.
	HumanOnly bool
}

// toolAsk builds the ask for a decided rule on a valueless surface (a tool by name).
func toolAsk(surface string, r Rule) Ask {
	return Ask{Surface: surface, Pattern: patternOf(r), Session: AskSession{Surface: surface, Pattern: "*", Label: `Yes, allow tool "` + surface + `" for this session`}}
}

// bashAsk builds the ask for the bash surface: the command is the dialog's value and the session grant's
// vocabulary (suggestSessionPattern: deriveSuggestionValue reads check.command for bash).
func bashAsk(command string, r Rule) Ask {
	pattern := suggestBashPattern(command)
	session := AskSession{}
	if pattern != "" {
		session = AskSession{Surface: "bash", Pattern: pattern, Label: `Yes, allow bash "` + pattern + `" for this session`}
	}
	return Ask{Surface: "bash", Pattern: patternOf(r), Value: jsTrim(command), Session: session}
}

// skillAsk builds the ask on the skill surface (the skill-read and skill-input gates); the original carries no
// session approval on either, so there is no "for this session" option.
func skillAsk(skill, tool string) Ask {
	return Ask{Surface: "skill", Value: skill, Tool: tool}
}

// mcpAsk builds the ask on the MCP surface: the decision value is the candidate the deciding rule matched, and
// the session option is the exact Pi tool name for a built-in `mcp__server__tool` call (never the wider server
// prefix) or, for a proxy call, the server pattern its target suggests (pattern-suggest.ts
// suggestExactSessionPattern and suggestSessionPattern) — and only when that pattern grants one server: a bare
// or meta target would suggest `*` or `mcp_*`, which matches every tool of every server, and the port offers no
// session option wider than one server (divergence from the original, which offers them; session rules here
// carry none of the original's baseline rules to keep such a grant narrow).
func mcpAsk(tool string, found Found) Ask {
	pattern := suggestMcpPattern(found.Value)
	switch {
	case isPiMcpToolName(tool):
		pattern = tool // the exact tool, never the wider server prefix
	case !mcpServerScopedPattern(pattern):
		pattern = "" // no session option wider than one server
	}
	session := AskSession{}
	if pattern != "" {
		session = AskSession{Surface: "mcp", Pattern: pattern, Label: `Yes, allow mcp tool "` + pattern + `" for this session`}
	}
	return Ask{Surface: "mcp", Pattern: patternOf(found.Rule), Value: found.Value, Tool: tool, Session: session}
}

// mcpServerScopedPattern reports whether a suggested session pattern grants exactly one server: `server:*` for
// a qualified target and `server_*` for a munged one. The suggestions a bare target produces (`*`) and a meta
// target produces (`mcp_*`, from `mcp_call`, `mcp_list`, `mcp_status` and the rest) match every server's tools,
// so the dialog offers no session grant for those asks.
func mcpServerScopedPattern(pattern string) bool {
	if len(pattern) <= 2 {
		return false
	}
	if sep := pattern[len(pattern)-2]; sep != ':' && sep != '_' {
		return false
	}
	prefix := pattern[:len(pattern)-2]
	return prefix != "" && prefix != "mcp"
}

// suggestMcpPattern is pattern-suggest.ts suggestMcpPattern: a qualified target (`server:tool`) suggests
// `server:*`, a munged one (`server_tool`) `server_*`, a bare target the catch-all.
func suggestMcpPattern(target string) string {
	trimmed := jsTrim(target)
	if i := strings.IndexByte(trimmed, ':'); i > 0 {
		return trimmed[:i] + ":*"
	}
	if i := strings.IndexByte(trimmed, '_'); i > 0 {
		return trimmed[:i] + "_*"
	}
	return "*"
}

func patternOf(r Rule) string {
	if r.Origin.Layer == "config" || r.Origin.Layer == "session" {
		return r.Pattern
	}
	if strings.HasPrefix(r.Pattern, "<") && strings.HasSuffix(r.Pattern, ">") {
		return r.Pattern
	}
	return ""
}

// floorAsk is the ask a rule's allow is floored to when the port cannot stand in for what the original does with it
// (a wrapper, a guarded command, a command it cannot read). Denies and asks pass through; auto-approve answers
// it later with every other ask.
func (p *Policy) floorAsk(a Ask) Verdict {
	return Verdict{Ask: &a}
}

// pathAsk is the ask on a path surface (the path and external_directory gates), carrying the session grant of the
// resolved path on the gate's own surface.
func pathAsk(surface, pattern, value string) Verdict {
	label := `Yes, allow path "` + value + `" for this session`
	if surfaceFamilyOf(surface) == "external_directory" {
		label = `Yes, allow access to external directory "` + value + `" for this session`
	}
	return Verdict{Ask: &Ask{Surface: surface, Pattern: pattern, Value: value,
		Session: AskSession{Surface: surface, Pattern: value, Label: label}}}
}

// ── the dialog ───────────────────────────────────────────────────────────────

const (
	approveOption        = "Approve"
	denyOption           = "Deny"
	denyWithReasonOption = "Deny with a reason"
)

// askTitle is the dialog title: the surface and, when there is one, the value the human is approving. Truncated so
// a long command cannot take the whole picker.
func askTitle(a Ask) string {
	title := extensionID + ": " + a.Surface
	if a.Value != "" {
		v := a.Value
		if w := []rune(v); len(w) > 160 {
			v = string(w[:160]) + "..."
		}
		title += ": " + v
	}
	return title
}

// askDenial is the agent-facing render of a human's denial (renderUserDenial in the port's compact clause style).
// The command is never echoed back; a path or skill name is, because the model cannot recover which operand fired.
func askDenial(a Ask, reason string) string {
	var b strings.Builder
	b.WriteString("The user denied this '" + a.Surface + "' call")
	if a.Value != "" && a.Surface != "bash" {
		b.WriteString(" '" + a.Value + "'")
	}
	if a.Tool != "" && a.Tool != a.Surface {
		b.WriteString(" for tool '" + a.Tool + "'")
	}
	if a.Pattern != "" {
		b.WriteString(" (rule '" + a.Pattern + "')")
	}
	b.WriteString(".")
	out := tagged(b.String())
	if reason != "" {
		out += " Reason: " + reason + "."
	}
	return out
}

// askUnavailable is the render when no interactive UI could answer (renderUnavailableDenial, compact style).
func askUnavailable(a Ask) string {
	return tagged("This '" + a.Surface + "' call requires approval, but no interactive UI is available.")
}

// askUnanswered is the render when a prompt nobody answered expired within its window (renderUnansweredDenial,
// compact style). It says nobody answered rather than that no UI exists, and never claims the user refused.
func askUnanswered(a Ask, timeoutMs int) string {
	var b strings.Builder
	b.WriteString("Nobody answered the approval prompt for this '" + a.Surface + "' call")
	if a.Value != "" && a.Surface != "bash" {
		b.WriteString(" '" + a.Value + "'")
	}
	if a.Tool != "" && a.Tool != a.Surface {
		b.WriteString(" for tool '" + a.Tool + "'")
	}
	if a.Pattern != "" {
		b.WriteString(" (rule '" + a.Pattern + "')")
	}
	b.WriteString(" within " + jsNumber(float64(timeoutMs)/1000) + "s.")
	return tagged(b.String())
}

// askDecision is what the dialog came back with.
type askDecision struct {
	approved, forSession bool
	reason               string // a denial reason the human typed, "" for none
	unavailable          bool   // no UI could answer; the refusal says so
	unanswered           bool   // the prompt window expired without an answer
	timeoutMs            int
}

// promptAsk runs the approval dialog. Anything but an explicit choice denies (a dismissal, a timeout, a host UI
// failure), fail-closed as the original denies when no live authority can answer. timeoutMs > 0 arms the prompt's
// answer window; a prompt that expires unanswered denies with the unanswered render.
func promptAsk(ctx sdk.Context, a Ask, sessionable bool, timeoutMs int) askDecision {
	if !ctx.HasUI() {
		return askDecision{unavailable: true}
	}
	options := []string{approveOption}
	if sessionable && a.Session.Surface != "" {
		options = append(options, a.Session.Label)
	}
	options = append(options, denyOption, denyWithReasonOption)
	started := time.Now()
	var selected any
	var ok bool
	var err error
	if timeoutMs > 0 {
		selected, ok, err = ctx.SelectWithOptions(askTitle(a), options, sdk.DialogOptions{Timeout: float64(timeoutMs)})
	} else {
		selected, ok, err = ctx.Select(askTitle(a), options)
	}
	if err != nil || !ok {
		if err == nil && !ok && timeoutMs > 0 && time.Since(started) >= time.Duration(timeoutMs)*time.Millisecond {
			return askDecision{unanswered: true, timeoutMs: timeoutMs}
		}
		return askDecision{}
	}
	switch choice, _ := selected.(string); choice {
	case approveOption:
		return askDecision{approved: true}
	case denyWithReasonOption:
		reason, rok, _ := ctx.Input("Denial reason", "")
		if r, is := reason.(string); rok && is && jsTrim(r) != "" {
			return askDecision{reason: jsTrim(r)}
		}
		return askDecision{}
	default:
		if a.Session.Surface != "" && sessionable && choice == a.Session.Label {
			return askDecision{approved: true, forSession: true}
		}
		return askDecision{}
	}
}

// sessionGrants is the session rules an approval records: one allow rule per grant, on the bare path families
// expanded to both directional members (SessionRules.approve), so a grant sits on a surface the next check names.
func (a Ask) sessionGrants() Ruleset {
	if a.Session.Surface == "" {
		return nil
	}
	patterns := a.Session.Patterns
	if len(patterns) == 0 {
		if a.Session.Pattern == "" {
			return nil
		}
		patterns = []string{a.Session.Pattern}
	}
	var out Ruleset
	for _, pattern := range patterns {
		for _, surface := range sessionSurfaces(a.Session.Surface) {
			out = append(out, Rule{Surface: surface, Pattern: pattern, Action: "allow",
				Origin: RuleOrigin{Layer: "session", GrantedBy: "prompt"}})
		}
	}
	return out
}

// sessionSurfaces is surfaceFamilyMembers: the two directional members of a bare path family, else the surface.
func sessionSurfaces(surface string) []string {
	switch surface {
	case "path":
		return []string{"path_read", "path_write"}
	case "external_directory":
		return []string{"external_directory_read", "external_directory_write"}
	}
	return []string{surface}
}
