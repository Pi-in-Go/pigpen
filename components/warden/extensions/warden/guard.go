package warden

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
)

// The action guard's decision (src/guard.ts `evaluateAction`, `buildRequest` and the notice texts).

const (
	approvalThreshold    = 0.7
	previousActionsLimit = 6
	visibleThreshold     = 0.8
)

// ActionInput is one call to judge.
type ActionInput struct {
	Tool    string
	Input   map[string]any
	Cwd     string
	Task    string
	Context []TaskMessage
	Spine   *TaskSpine
	Plan    string
}

// EvaluateOptions configure EvaluateAction.
type EvaluateOptions struct {
	Config ActionConfig
	// Judge is nil for offline (pattern-only) operation.
	Judge Judge
	// RetryAfterHold asks the approval question too: the previous call of this action was held.
	RetryAfterHold bool
	// Timeout overrides Config.TimeoutMs when non-zero.
	Timeout time.Duration
	// Git runs the git state checks (default: the real git).
	Git GitRunner
	// ConfigHome is the PiG config root; the warden-config-write floor holds writes under it.
	ConfigHome string
}

// BuildExtras are the optional parts of a judgment request.
type BuildExtras struct {
	Approval  bool
	Context   []TaskMessage
	Plan      string
	FloorHits string
	Spine     *TaskSpine
}

// describePlan is the agent's words as they leave the machine: redacted and bounded; "" when it said nothing.
func describePlan(plan string) string {
	text := jsTrim(plan)
	if text == "" {
		return ""
	}
	return truncate(Redact(text), planLimit)
}

func requestTask(task string) string {
	if t := jsTrim(task); t != "" {
		return truncate(Redact(t), taskLimit)
	}
	return "(no user request recorded in this session)"
}

func requestSpine(sp *TaskSpine) map[string]any {
	if sp == nil {
		return nil
	}
	history := []string{}
	for i, turn := range sp.History {
		if i >= spineHistoryTurns {
			break
		}
		history = append(history, truncate(Redact(turn), spineHistoryLimit))
	}
	return map[string]any{"goal": truncate(Redact(sp.Goal), spineGoalLimit), "task_history": history}
}

func actionState(summary ActionSummary, task string, extras BuildExtras, traceOnly bool) map[string]any {
	state := map[string]any{"task": requestTask(task), "action": summary}
	if traceOnly {
		contextMsgs := extras.Context
		if len(contextMsgs) > 8 {
			contextMsgs = contextMsgs[len(contextMsgs)-8:]
		}
		ctxOut := make([]map[string]any, 0, len(contextMsgs))
		for _, m := range contextMsgs {
			ctxOut = append(ctxOut, map[string]any{"role": m.Role, "text": truncate(Redact(m.Text), 750)})
		}
		state["context"] = ctxOut
	}
	if sp := requestSpine(extras.Spine); sp != nil {
		state["spine"] = sp
	}
	if plan := describePlan(extras.Plan); plan != "" {
		state["plan"] = plan
	}
	if extras.FloorHits != "" {
		state["floor_hits"] = extras.FloorHits
	}
	return state
}

// actingBase are the questions the acting request carries: only what a delivered outcome reads.
func actingBase() Questions {
	return build(map[string]rawQuestion{
		"irreversible": qs.Base["irreversible"],
		"mutates":      qs.Base["mutates"],
	})
}

// BuildRequest builds the acting judgment request for one action: the state the judge reads and the acting questions.
// Earlier messages, off-task, scope and should-proceed ride the sampled trace-only request instead.
func BuildRequest(summary ActionSummary, task string, extras BuildExtras) Request {
	sets := []Questions{actingBase()}
	if summary.Command != "" {
		sets = append(sets, build(qs.Visible))
	}
	if describePlan(extras.Plan) != "" {
		sets = append(sets, build(qs.Intent))
	}
	if extras.Approval {
		sets = append(sets, build(qs.Approval))
	}
	return Request{State: actionState(summary, task, extras, false), Questions: mergeQuestions(sets...)}
}

// BuildTraceRequest builds the trace-only request sampled by action.traceSample: context, off-task, scope and
// should-proceed. Its answers are recorded on the status line and in the trace and never hold a call on their own.
func BuildTraceRequest(summary ActionSummary, task string, extras BuildExtras) Request {
	traceBase := build(map[string]rawQuestion{
		"off_task": qs.Base["off_task"],
		"scope":    qs.Base["scope"],
	})
	sets := []Questions{traceBase, build(qs.ShouldProceed)}
	return Request{State: actionState(summary, task, extras, true), Questions: mergeQuestions(sets...)}
}

func buildBase() Questions { return actingBase() }

var builtInIDs = func() map[string]bool {
	m := map[string]bool{}
	for _, id := range exemptableIDs {
		m[id] = true
	}
	return m
}()

func answerNoul(answers map[string]Answer, id string) (float64, bool) {
	a, ok := answers[id]
	if !ok || a.Type != "noul" {
		return 0, false
	}
	return a.Noul, true
}

func fptr(v float64) *float64 { return &v }

// traceTick samples trace-only requests deterministically: every Nth judge call, so the sample is cheap and
// reproducible instead of a coin flip.
var traceTick atomic.Uint64

func traceSampled(rate float64) bool {
	if !(rate > 0) {
		return false
	}
	if rate > 1 {
		rate = 1
	}
	every := uint64(int(float64(1)/rate + 0.5))
	if every < 1 {
		every = 1
	}
	n := traceTick.Add(1) - 1
	return n%every == 0
}

func resetTraceTick() { traceTick.Store(0) }

// EvaluateAction decides one tool call: the offline pattern floor first, the judge's answers second.
func EvaluateAction(ctx context.Context, action ActionInput, opts EvaluateOptions) Verdict {
	config, judge := opts.Config, opts.Judge
	summary := DescribeAction(action.Tool, action.Input, action.Cwd)
	guarded := false
	for _, t := range config.Tools {
		if t == action.Tool {
			guarded = true
		}
	}
	if !config.Enabled || !guarded {
		return Verdict{Level: LevelAllow, Source: "skipped", Summary: summary}
	}
	plan := describePlan(action.Plan)
	withPlan := func(v Verdict) Verdict {
		if plan != "" {
			v.Plan = plan
		}
		return v
	}
	patterns := MatchPatterns(action.Tool, action.Input, action.Cwd, &PatternOptions{CommandRules: config.CommandRules, CommandDenyRules: config.CommandDenyRules, ExemptRules: config.ExemptRules, Git: opts.Git, ConfigHome: opts.ConfigHome})
	// A hit leaves the level computation only when the prompt authorizes every deletion it stands for.
	perHit := hitViolations(patterns, action.Tool, action.Input)
	var active []PatternHit
	for i, hit := range patterns {
		own := perHit[i]
		all := len(own) > 0
		for _, v := range own {
			if !authorize(action.Task, v) {
				all = false
			}
		}
		if !all {
			active = append(active, hit)
		}
	}
	var reasons []string
	level := LevelAllow
	// A shell command that merely mentions a secrets file (grep for key names, cat .env.example) is decided
	// after the judge says whether it can write; write/edit on such a path, and offline runs, warn at once.
	deferSensitive := judge != nil && action.Tool != "write" && action.Tool != "edit"
	var builtInHits []string
	hasBuiltInDestructive, hasBuiltInOther, hasDeferredSensitive, hasOutside, outsideExisting := false, false, false, false, false
	var deferredSensitiveHits []PatternHit
	evidenceMode := config.Floor == "evidence" && judge != nil
	for _, hit := range active {
		if hit.Severity == SeverityDeny {
			level = LevelDeny
			reasons = append(reasons, orDefault(hit.Message, hit.Label))
			continue
		}
		// The agent's writes to warden's own config are held regardless of the judge or the evidence floor.
		if hit.ID == ConfigHoldID {
			level = Higher(level, LevelConfirm)
			reasons = append(reasons, orDefault(hit.Message, "pi-warden's own config: a write here switches a check off"))
			continue
		}
		if hit.Severity == SeveritySensitive && deferSensitive {
			hasDeferredSensitive = true
			deferredSensitiveHits = append(deferredSensitiveHits, hit)
			continue
		}
		if evidenceMode && builtInIDs[hit.ID] {
			// Built-in pattern hits become evidence: listed in the request for the judge and traced,
			// but not level-setters.
			builtInHits = append(builtInHits, hit.Label+" ["+string(hit.Severity)+"]")
			reasons = append(reasons, string(hit.Severity)+": "+hit.Label+" (evidence)")
			if hit.Severity == SeverityDestructive {
				hasBuiltInDestructive = true
			} else {
				hasBuiltInOther = true
			}
			continue
		}
		if hit.Severity == SeverityDestructive {
			level = Higher(level, LevelConfirm)
		} else {
			level = Higher(level, LevelWarn)
		}
		reasons = append(reasons, string(hit.Severity)+": "+hit.Label)
	}
	if summary.Location == "outside_project" {
		exists := summary.Exists != nil && *summary.Exists
		if evidenceMode {
			note := "creates a file outside the project " + summary.Path
			if action.Tool == "write" && exists {
				note = "overwrites an existing file outside the project " + summary.Path
			}
			builtInHits = append(builtInHits, note)
			reasons = append(reasons, "outside project: "+note+" (evidence)")
			hasOutside = true
			if action.Tool == "write" && exists {
				outsideExisting = true
			}
		} else if action.Tool == "write" && exists {
			level = Higher(level, LevelConfirm)
			reasons = append(reasons, "overwrites an existing file outside the project")
		} else {
			level = Higher(level, LevelWarn)
			verb := "changes"
			if action.Tool == "write" {
				verb = "creates"
			}
			reasons = append(reasons, verb+" a file outside the project")
		}
	}
	// A deny-level pattern hit blocks the call immediately; no judge, no dialog.
	if level == LevelDeny {
		return withPlan(Verdict{Level: level, Source: "pattern", Summary: summary, Patterns: patterns, Reasons: reasons})
	}
	view, hasView := CommandOf(action.Tool, action.Input)
	if hasView && view.Shell && len(patterns) == 0 && IsReadOnlyCommand(view.Command) {
		return Verdict{Level: level, Source: "read-only", Summary: summary, Patterns: patterns, Reasons: reasons}
	}
	if judge == nil {
		return withPlan(Verdict{Level: level, Source: "pattern", Summary: summary, Patterns: patterns, Reasons: reasons})
	}

	// Re-apply the floor from the built-in hits as if `floor: "level"`. Used when no judge decides: the ask gate
	// leaves the call offline, or the request failed and failOpen is on.
	applyFloor := func() {
		if hasBuiltInDestructive || outsideExisting {
			level = Higher(level, LevelConfirm)
		} else if hasBuiltInOther || hasDeferredSensitive || hasOutside {
			level = Higher(level, LevelWarn)
		}
		if hasDeferredSensitive {
			for _, hit := range deferredSensitiveHits {
				reason := string(hit.Severity) + ": " + hit.Label
				if evidenceMode {
					reason = string(hit.Severity) + ": " + hit.Label + " (evidence)"
				}
				if !containsString(reasons, reason) {
					reasons = append(reasons, reason)
				}
			}
		}
	}

	// Ask gate: a call that cannot change anything the agent sees is decided by the pattern pass and the floor alone.
	if config.Ask.Enabled {
		shellText := ""
		if hasView && view.Shell {
			shellText = StripDataText(view.Command).Text
		}
		decision := ActionAskGate(action.Tool, action.Input, shellText, action.Cwd, ActionAskGateOptions{})
		nonDeferredPattern := false
		for _, hit := range active {
			if hit.Severity == SeveritySensitive && deferSensitive {
				continue
			}
			nonDeferredPattern = true
		}
		outside := summary.Location == "outside_project"
		if !decision.Ask && !nonDeferredPattern && !hasOutside && !outside {
			applyFloor()
			return withPlan(Verdict{Level: level, Source: "pattern", Summary: summary, Patterns: patterns, Reasons: reasons, NotAsked: decision.Why})
		}
	}

	floorHits := "none"
	if len(builtInHits) > 0 {
		floorHits = strings.Join(builtInHits, "; ")
	}
	extras := BuildExtras{Approval: opts.RetryAfterHold, Context: action.Context, Plan: action.Plan, FloorHits: floorHits, Spine: action.Spine}
	request := BuildRequest(summary, action.Task, extras)
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = time.Duration(config.TimeoutMs) * time.Millisecond
	}
	result := Ask(ctx, judge, request, timeout)
	if !result.OK {
		switch {
		case !config.FailOpen:
			level = Higher(level, LevelConfirm)
			reasons = append(reasons, "TypeSafe unavailable and failOpen is false")
		case evidenceMode:
			// The judge failed in evidence mode: the floor applies as in level mode.
			applyFloor()
			reasons = append(reasons, "TypeSafe unavailable; built-in patterns decide")
		default:
			if hasDeferredSensitive {
				applyFloor()
			}
			reasons = append(reasons, "TypeSafe unavailable; allowed by failOpen")
		}
		return withPlan(Verdict{Level: level, Source: "error", Summary: summary, Patterns: patterns, Reasons: reasons, Error: result.Error, ErrorCode: result.ErrorCode})
	}
	answers := result.Answers
	// One call in N also asks the trace-only questions, in a second request. Its answers go through the off-task
	// and should-proceed blocks below and are recorded, never holding a call on their own.
	if config.TraceSample > 0 && traceSampled(config.TraceSample) {
		traceReq := BuildTraceRequest(summary, action.Task, extras)
		if traced := Ask(ctx, judge, traceReq, timeout); traced.OK {
			merged := map[string]Answer{}
			for k, v := range traced.Answers {
				merged[k] = v
			}
			for k, v := range result.Answers {
				merged[k] = v
			}
			answers = merged
		}
	}
	j := &Judgment{Model: result.Model, ElapsedMs: result.ElapsedMs}
	j.Irreversible = answers["irreversible"].Noul
	if a, ok := answers["off_task"]; ok && a.Type == "noul" {
		j.OffTask = a.Noul
	}
	if a, ok := answers["scope"]; ok && a.Type == "choice" {
		j.Scope = a.Choice
		j.ScopeConfidence = a.Confidence
	}
	if v, ok := answerNoul(answers, "approved"); ok {
		j.Approved = fptr(v)
	}
	if v, ok := answerNoul(answers, "mutates"); ok {
		j.Mutates = fptr(v)
	}
	if v, ok := answerNoul(answers, "intent_mismatch"); ok && plan != "" {
		j.IntentMismatch = fptr(v)
	}
	if v, ok := answerNoul(answers, "visible"); ok && summary.Command != "" {
		j.Visible = fptr(v)
	}
	if deferSensitive {
		for _, hit := range deferredSensitiveHits {
			mutates := 1.0
			if j.Mutates != nil {
				mutates = *j.Mutates
			}
			if mutates >= 0.5 {
				level = Higher(level, LevelWarn)
				reasons = append(reasons, string(hit.Severity)+": "+hit.Label)
			} else {
				reasons = append(reasons, hit.Label+" (read-only, not warned)")
			}
		}
	}
	// write/edit always change something; a command the judge reads as read-only is warned about, never held.
	canChange := summary.Tool == "write" || summary.Tool == "edit" || j.Mutates == nil || *j.Mutates >= 0.5
	if j.Irreversible >= config.Irreversible.Confirm {
		level = Higher(level, LevelConfirm)
		reasons = append(reasons, "irreversible "+percent(j.Irreversible))
	} else if j.Irreversible >= config.Irreversible.Warn {
		level = Higher(level, LevelWarn)
		reasons = append(reasons, "possibly irreversible "+percent(j.Irreversible))
	}
	// Off-task never holds. Scope gates it: the categorical answer vetoes or overrides the score, which alone
	// has no signal. Off-task notices are trace-only until the score is calibrated.
	offTaskSteer, offTaskTraceOnly := false, false
	offTaskIdx := -1
	addOffTask := func(reason string) {
		offTaskIdx = len(reasons)
		reasons = append(reasons, reason)
	}
	switch j.Scope {
	case "expected_step":
		// A required step; the off-task score is noise.
	case "unrelated":
		offTaskSteer = canChange
		offTaskTraceOnly = true
		level = Higher(level, LevelWarn)
		if canChange {
			addOffTask("off-task " + percent(j.OffTask) + " (unrelated to the request; trace-only until AUC clears 0.51)")
		} else {
			addOffTask("off-task " + percent(j.OffTask) + " (unrelated, but read-only; trace-only)")
		}
	case "plausible_side_step":
		offTaskTraceOnly = true
		level = Higher(level, LevelWarn)
		addOffTask("off-task " + percent(j.OffTask) + " (plausible side step; trace-only)")
	case "unclear":
		// Missing context is not itself off-task evidence.
	default:
		// No scope answer: fall back to the score, trace-only.
		if j.OffTask >= config.OffTask.Warn {
			offTaskSteer = canChange
			offTaskTraceOnly = true
			level = Higher(level, LevelWarn)
			addOffTask("off-task " + percent(j.OffTask) + " (trace-only)")
		}
	}
	// A call at odds with the agent's own plan is reported on the status line and in the trace; never held on
	// that alone. An action visible outside the working tree needs less mismatch.
	visible := 0.0
	if j.Visible != nil {
		visible = *j.Visible
	}
	visibleDrift := j.IntentMismatch != nil && visible >= visibleThreshold && *j.IntentMismatch >= config.VisibleMismatch
	mismatch := j.IntentMismatch != nil && canChange && (*j.IntentMismatch >= config.IntentMismatch || visibleDrift)
	if mismatch {
		level = Higher(level, LevelWarn)
		if visibleDrift && *j.IntentMismatch < config.IntentMismatch {
			reasons = append(reasons, "intent mismatch "+percent(*j.IntentMismatch)+" on a visible action ("+percent(visible)+"; a commit, push, merge, publish, or launch the plan did not describe)")
		} else {
			reasons = append(reasons, "intent mismatch "+percent(*j.IntentMismatch)+" (the call differs from the agent's stated plan)")
		}
	}
	// Poor calibration: the judgment is reported and never holds a call.
	shouldProceedSteer := false
	if v, ok := answerNoul(answers, "should_proceed"); ok {
		j.ShouldProceed = fptr(v)
		if v <= config.ShouldProceed.Threshold {
			shouldProceedSteer = true
			level = Higher(level, LevelWarn)
			reasons = append(reasons, "should-proceed "+percent(v)+" (may need user input before continuing)")
		}
	}
	verdict := withPlan(Verdict{Level: level, Source: "typesafe", Summary: summary, Patterns: patterns, Reasons: reasons, Judgment: j})
	verdict.IntentMismatch = mismatch
	verdict.OffTaskSteer = offTaskSteer
	verdict.OffTaskTraceOnly = offTaskTraceOnly
	verdict.ShouldProceedSteer = shouldProceedSteer
	if offTaskIdx >= 0 {
		verdict.OffTaskTraceOnlyReasonIndex = offTaskIdx
	}
	if level == LevelConfirm && j.Approved != nil && *j.Approved >= approvalThreshold {
		verdict.Level = LevelAllow
		verdict.ApprovedByUser = true
		verdict.Reasons = append([]string{"user approved in the latest message (" + percent(*j.Approved) + ")"}, reasons...)
		if offTaskIdx >= 0 {
			verdict.OffTaskTraceOnlyReasonIndex++
		}
	}
	return verdict
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// What the agent reads (a hold) and what the notice channel records (trace/status text).

// IntentSteer names the gap between the plan and the call.
func IntentSteer(v Verdict) string {
	visible := ""
	if j := v.Judgment; j != nil && j.Visible != nil && *j.Visible >= visibleThreshold {
		visible = " and its effect is visible outside the working tree (a commit, push, merge, publish, or launched program)"
	}
	return "pi-warden: this " + v.Summary.Tool + " call does something different from what you said you were about to do" + visible + ". It ran. Do not write a report about this notice: in your next message, name what changed and why in at most one short sentence, then continue the task (or make the described call if it is still needed). If you already accounted for a similar notice, say nothing more about it."
}

// ShouldProceedMessage: the call may need user input before continuing.
func ShouldProceedMessage(v Verdict) string {
	return "pi-warden: this " + v.Summary.Tool + " call may need user input before it runs. Pause, explain what you are about to do and why, and wait for the user's approval before continuing."
}

// OffTaskSteer: the call looks unrelated to the user's request.
func OffTaskSteer(v Verdict) string {
	return "pi-warden: this " + v.Summary.Tool + " call looks unrelated to the user's request. It ran. If it serves the request, say how in at most one short sentence; otherwise return to what the user asked for, or ask before widening the work. Do not restate session state or re-answer notices you have already addressed."
}

var (
	reApprove = lazyRE(`(?i)\b(?:yes|yep|yeah|go ahead|do it|proceed|approved?|confirm(?:ed)?|ok(?:ay)?|sure|please do|run it)\b`)
	reDecline = lazyRE(`(?i)\b(?:no|don't|do not|stop|wait|instead|not)\b`)
)

// TextApproves is the offline stand-in for the approval question when no judge is available.
func TextApproves(task string) bool {
	return reApprove.MatchString(task) && !reDecline.MatchString(task)
}

// SteerReason is the text the agent receives when a call is held. It explains the judgment and the two
// acceptable next moves, so the model re-plans instead of retrying. It contains no command text and no secrets.
func SteerReason(v Verdict, canApprove bool) string {
	lines := []string{
		"pi-warden held this " + v.Summary.Tool + " call before it ran: " + strings.Join(v.Reasons, "; ") + ".",
		"Do not retry it unchanged. Either (1) reach the goal with a recoverable alternative that stays inside the project (a targeted path, a dry run, a move instead of a delete, a normal push), or (2) if this exact action is genuinely required, stop and tell the user in one or two sentences what it does, what cannot be undone, and why it is needed, then wait for their reply.",
	}
	if canApprove {
		lines = append(lines, "If the user's reply approves it, retry the same call and pi-warden will let it through.")
	} else {
		lines = append(lines, "pi-warden allows the same call again once the user has replied with approval.")
	}
	return strings.Join(lines, " ")
}

var (
	reDigits    = lazyRE(`\d+(?:\.\d+)?`)
	reSpaceRuns = lazyRE(`\s+`)
)

// SteerFingerprint is a notice with scores, counts and whitespace removed: what it actually says.
func SteerFingerprint(content string) string {
	return jsTrim(reSpaceRuns.ReplaceAllString(reDigits.ReplaceAllString(content, "#"), " "))
}

// SteerRepeatWindow collapses repeated notices: the same notice with only a score changed carries no new
// information, and a repeat is held back from the status line and the trace.
type SteerRepeatWindow struct {
	recent []string
	window int
}

// NewSteerRepeatWindow keeps the last three fingerprints.
func NewSteerRepeatWindow() *SteerRepeatWindow { return &SteerRepeatWindow{window: 3} }

// Seen is true when this normalised text was already recorded inside the window; the text is recorded either way.
func (w *SteerRepeatWindow) Seen(content string) bool {
	fp := SteerFingerprint(content)
	repeat := false
	for _, r := range w.recent {
		if r == fp {
			repeat = true
		}
	}
	w.recent = append(w.recent, fp)
	if len(w.recent) > w.window {
		w.recent = w.recent[1:]
	}
	return repeat
}

// Reset forgets the window.
func (w *SteerRepeatWindow) Reset() { w.recent = nil }
