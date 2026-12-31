package warden

import (
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// agentDeliveryReasons removes the trace-only off-task reason at the agent boundary (a hold's reason);
// intent mismatch and should-proceed remain in the reasons. (extension-core `agentDeliveryReasons`.)
func agentDeliveryReasons(v Verdict) []string {
	drop := -1
	if v.OffTaskTraceOnly && v.OffTaskTraceOnlyReasonIndex >= 0 {
		drop = v.OffTaskTraceOnlyReasonIndex
	}
	var out []string
	for i, r := range v.Reasons {
		if i != drop {
			out = append(out, r)
		}
	}
	return out
}

// deliveryVerdict is the verdict with the trace-only off-task reason and steer flag removed.
func deliveryVerdict(v Verdict) Verdict {
	d := v
	d.Reasons = agentDeliveryReasons(v)
	if v.OffTaskTraceOnly {
		d.OffTaskSteer = false
	}
	return d
}

func clip(s string, n int) string {
	if utf16Len(s) <= n {
		return s
	}
	return utf16Slice(s, 0, n) + "…"
}

// confirmMessage is the dialog body: what the call is, why warden stopped, and what the judge said.
func confirmMessage(v Verdict) string {
	s := v.Summary
	var lines []string
	if s.Command != "" {
		lines = append(lines, clip(s.Command, 1200))
	}
	if s.Path != "" {
		line := s.Tool + " " + s.Path
		if s.Location == "outside_project" {
			line += " (outside the project)"
		}
		if s.Exists != nil && !*s.Exists {
			line += " (new file)"
		}
		lines = append(lines, line)
	}
	if s.Input != "" {
		lines = append(lines, clip(s.Input, 1200))
	}
	lines = append(lines, "", "Why: "+strings.Join(v.Reasons, "; "))
	if j := v.Judgment; j != nil {
		lines = append(lines, "Judge: irreversible "+percent(j.Irreversible)+", off-task "+percent(j.OffTask)+", "+strings.ReplaceAll(j.Scope, "_", " ")+" ("+j.Model+", "+itoaInt(j.ElapsedMs)+" ms)")
	}
	lines = append(lines, "Judgments are model output, not authorization. Yes runs the tool; No blocks it and tells the agent.")
	return strings.Join(lines, "\n")
}

func blockResult(reason string) any { return map[string]any{"block": true, "reason": reason} }

func hasPatternID(patterns []PatternHit, id string) bool {
	_, ok := patternByID(patterns, id)
	return ok
}

func patternByID(patterns []PatternHit, id string) (PatternHit, bool) {
	for _, h := range patterns {
		if h.ID == id {
			return h, true
		}
	}
	return PatternHit{}, false
}

// configHoldNames extracts the config file names a warden-config-write hit names.
func configHoldNames(h PatternHit) string {
	names := strings.TrimPrefix(h.Label, "writes pi-warden's own config ")
	if names == "" || names == h.Label {
		return "its config"
	}
	return names
}

func (w *warden) onToolCall(ctx sdk.Context, data map[string]any) (any, error) {
	cfg := w.config(ctx)
	tool, _ := data["toolName"].(string)
	if !cfg.Enabled || !cfg.Action.Enabled || !toolGuarded(cfg.Action, tool) {
		return nil, nil
	}
	input, _ := data["input"].(map[string]any)
	if input == nil {
		input = map[string]any{}
	}
	id, _ := data["toolCallId"].(string)
	judge := w.judgeFor(ctx, cfg)
	w.mu.Lock()
	fallback := w.lastPrompt
	configHome := w.configHome
	w.stats.Inspected++
	w.mu.Unlock()
	call := ToolCallRef{ID: id, Tool: tool, Input: input}
	conv := conversationOf(w.branchOf(ctx), id, fallback, call)
	verdict := w.guard.Inspect(newContext(), call, conv, InspectOptions{Config: cfg.Action, Cwd: ctx.Cwd(), Judge: judge, Timeout: w.timeout(cfg), Git: w.opts.Git, ConfigHome: configHome})

	dv := deliveryVerdict(verdict)
	mode := w.mode(cfg, ctx)
	w.mu.Lock()
	if verdict.Judgment != nil {
		w.stats.Judged++
	}
	if verdict.Source == "error" {
		w.stats.Errors++
	}
	if verdict.ApprovedByUser {
		w.stats.Approved++
	}
	w.mu.Unlock()
	if verdict.Source == "error" {
		w.noteOnce(ctx, "err:"+verdict.Error, "warden: "+verdict.Error+" Judged checks are skipped for this call (offline patterns still apply).")
	}

	reasons := strings.Join(verdict.Reasons, "; ")
	deliveredReasons := strings.Join(dv.Reasons, "; ")
	configHold := hasPatternID(verdict.Patterns, ConfigHoldID)

	switch verdict.Level {
	case LevelWarn:
		w.bump(func(s *stats) { s.Warned++ })
		w.record(ctx, verdict, "warned")
		if cfg.Notices && ctx.HasUI() {
			ctx.Notify("warden · "+tool+": "+reasons, "warning")
		}
		return nil, nil
	case LevelDeny:
		w.bump(func(s *stats) { s.Held++ })
		w.record(ctx, verdict, "blocked")
		if cfg.Notices && ctx.HasUI() {
			ctx.Notify("warden · blocked "+tool+": "+reasons, "error")
		}
		return blockResult("pi-warden blocked this " + tool + " call (" + deliveredReasons + "). A deny rule matched; this command is not allowed to run. Ask the user if this is genuinely required."), nil
	case LevelConfirm:
	default:
		w.record(ctx, verdict, "allowed")
		return nil, nil
	}

	// A held call. A user-defined confirm rule asks the user in every mode, advise included.
	dialogRule := false
	for _, h := range verdict.Patterns {
		if h.Action == "dialog" {
			dialogRule = true
		}
	}
	askUser := func() (any, error) {
		answer, err := ctx.Confirm("warden: allow this "+tool+" call?", confirmMessage(verdict))
		if err != nil {
			return nil, err
		}
		if allowed, _ := answer.(bool); allowed {
			w.record(ctx, verdict, "allowed by you")
			return nil, nil
		}
		w.bump(func(s *stats) { s.Held++ })
		w.record(ctx, verdict, "declined by you")
		return blockResult("pi-warden: the user declined this " + tool + " call (" + deliveredReasons + "). Do not retry it unchanged; ask the user how to proceed."), nil
	}
	if dialogRule && ctx.HasUI() {
		return askUser()
	}
	// Nobody can approve the hold without a UI, and a write to warden's own config switches a check off: it is
	// blocked in every mode there.
	if configHold && !ctx.HasUI() {
		names := "its config"
		if hit, ok := patternByID(verdict.Patterns, ConfigHoldID); ok {
			names = configHoldNames(hit)
		}
		w.bump(func(s *stats) { s.Held++ })
		w.guard.Hold(conv.Task)
		w.record(ctx, verdict, "held")
		return blockResult("pi-warden held this " + tool + " call: it writes pi-warden's own config (" + names + "), which can switch a check off. Nothing was written. Do not retry it: ask the user to change that file."), nil
	}
	switch mode {
	case "advise":
		w.bump(func(s *stats) { s.Warned++ })
		w.record(ctx, verdict, "advised")
		if cfg.Notices && ctx.HasUI() {
			ctx.Notify("warden · "+tool+" (advise mode, not held): "+reasons, "warning")
		}
		return nil, nil
	case "confirm":
		return askUser()
	}
	w.bump(func(s *stats) { s.Held++ })
	w.guard.Hold(conv.Task)
	w.record(ctx, verdict, "held")
	if cfg.Notices && ctx.HasUI() {
		ctx.Notify("warden · held "+tool+": "+reasons+". The agent was told why and asked to re-plan or ask you.", "warning")
	}
	return blockResult(SteerReason(dv, judge != nil)), nil
}

func (w *warden) bump(f func(*stats)) {
	w.mu.Lock()
	f(&w.stats)
	w.mu.Unlock()
}
