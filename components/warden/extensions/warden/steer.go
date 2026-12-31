package warden

import (
	"fmt"
	"strings"

	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The notice channel (v2.0): a guard notice writes to the trace, the status line and the recent-verdicts widget;
// it never enters the conversation as a custom message. Text the agent must follow (a stuck or quick-repeat nudge)
// is appended to the next run's system prompt as standing text. A hold still reaches the agent as the tool result
// of the call it held.

// notice records one notice on the trace and status line. A repeat of the same notice is held back (critical
// notices skip that check). False means the notice was held back as a repeat.
func (w *warden) notice(ctx sdk.Context, critical bool, content string) bool {
	w.mu.Lock()
	repeat := w.repeats.Seen(content)
	if !critical && repeat {
		w.stats.SteersSkipped++
		w.mu.Unlock()
		return false
	}
	w.stats.Steers++
	w.mu.Unlock()
	w.addTrace(ctx, content)
	return true
}

// queueStanding queues text the agent must follow for the next run's system prompt. It rides one run only.
func (w *warden) queueStanding(text string) {
	t := jsTrim(text)
	if t == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.standing {
		if s == t {
			return
		}
	}
	if len(w.standing) >= 8 {
		w.standing = w.standing[len(w.standing)-7:]
	}
	w.standing = append(w.standing, t)
}

// takeStanding returns the queued standing text and clears it: one-run text, like the original's tip/appendix.
func (w *warden) takeStanding() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.takeStandingLocked()
}

// takeStandingLocked is takeStanding for a caller that already holds w.mu.
func (w *warden) takeStandingLocked() string {
	if len(w.standing) == 0 {
		return ""
	}
	text := strings.Join(w.standing, "\n\n")
	w.standing = nil
	return text
}

// ---------------------------------------------------------------------------
// The trace: one line per verdict, in the widget and /warden trace.

func previewOf(v Verdict) string {
	s := v.Summary
	switch {
	case s.Command != "":
		return clip(strings.Join(strings.Fields(s.Command), " "), 60)
	case s.Path != "":
		return s.Path
	}
	return ""
}

// traceLine renders one verdict for the user: what warden did, to which call, and why.
func traceLine(v Verdict, outcome string) string {
	parts := []string{"warden", outcome, v.Summary.Tool}
	if p := previewOf(v); p != "" {
		parts = append(parts, p)
	}
	if len(v.Reasons) > 0 {
		parts = append(parts, strings.Join(v.Reasons, "; "))
	} else if v.Source == "read-only" {
		parts = append(parts, "read-only")
	}
	if v.NotAsked != "" {
		parts = append(parts, "not asked: "+v.NotAsked)
	}
	return strings.Join(parts, " · ")
}

func (w *warden) record(ctx sdk.Context, v Verdict, outcome string) {
	if v.Source == "read-only" {
		return
	}
	w.addTrace(ctx, traceLine(v, outcome))
}

func (w *warden) addTrace(ctx sdk.Context, line string) {
	w.mu.Lock()
	w.trace = append(w.trace, traceEntry{At: w.opts.Now(), Line: line})
	if len(w.trace) > 30 {
		w.trace = w.trace[len(w.trace)-30:]
	}
	w.mu.Unlock()
	w.refresh(ctx)
}

// refresh redraws the status line and the recent-verdicts widget.
func (w *warden) refresh(ctx sdk.Context) {
	if !ctx.HasUI() {
		return
	}
	cfg := w.config(ctx)
	if !cfg.Enabled {
		ctx.SetStatus(statusKey, "warden: off · /warden enable")
		_ = ctx.SetWidget(widgetKey, []string(nil))
		return
	}
	w.mu.Lock()
	s := w.stats
	var lines []string
	from := max(0, len(w.trace)-4)
	for _, t := range w.trace[from:] {
		lines = append(lines, t.At.Format("15:04:05")+" "+t.Line)
	}
	w.mu.Unlock()
	ctx.SetStatus(statusKey, fmt.Sprintf("warden: %s · %s · %d checked, %d held", w.statusBackend(cfg), cfg.Mode, s.Inspected, s.Held))
	if len(lines) > 0 {
		_ = ctx.SetWidget(widgetKey, lines)
	}
}

// statusBackend names the judge in the status line, or says why the chosen one is not in use (warden then runs
// its offline patterns only).
func (w *warden) statusBackend(cfg Config) string {
	short := describeBackendShort(cfg.Backend)
	switch {
	case cfg.Backend == BackendNone:
		return short
	case cfg.Consent != cfg.Backend:
		return "offline (" + short + " not agreed to)"
	case cfg.Backend == BackendTypeSafe && w.opts.Getenv(typesafe.EnvAPIKey) == "":
		return "offline (typesafe: no " + typesafe.EnvAPIKey + ")"
	}
	return short
}

func describeBackendShort(b string) string {
	switch b {
	case BackendTypeSafe:
		return "typesafe"
	case BackendOwnModel:
		return "own model"
	}
	return "offline"
}

func describeBackend(b, target string) string {
	switch b {
	case BackendTypeSafe:
		return "TypeSafe judge at " + target
	case BackendOwnModel:
		return "your session model " + target + " as judge"
	}
	return "offline patterns only"
}

// targetOf names where a backend sends: the TypeSafe URL, or the session model.
func (w *warden) targetOf(ctx sdk.Context, backend string) string {
	switch backend {
	case BackendTypeSafe:
		return TypeSafeTarget(w.opts.Getenv)
	case BackendOwnModel:
		if info, err := ctx.GetModelInfo(); err == nil && info != nil {
			return info.Provider + "/" + info.ID
		}
		return "the session model"
	}
	return ""
}

// branchOf reads the session branch. A failed read is reported once (it means the plan and the earlier
// messages are unavailable) and the guard carries on with the latest prompt alone: a broken session mirror never
// blocks a tool call.
func (w *warden) branchOf(ctx sdk.Context) []sdk.BranchEntry {
	branch, err := ctx.GetBranch()
	if err != nil {
		w.noteOnce(ctx, "branch", "warden could not read the session ("+err.Error()+"): judging with your latest prompt only.")
		return nil
	}
	return branch
}
