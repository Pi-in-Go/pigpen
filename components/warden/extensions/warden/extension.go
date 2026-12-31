// Package warden is a Go port of DevMortimer's pi-warden (MIT, synced to v2.23.1, 79f863a8): guardrails
// that steer instead of interrupt. It reads each tool call before it runs and holds the irreversible ones,
// notices a call that is off-task or off-plan on the status line and in the trace, breaks stuck loops and
// repeated calls, and flags a done claim that nothing checked.
//
// It is opt-in (`/warden enable`), discloses what leaves the machine before anything does, and judges with
// either TypeSafe's Jev or the session's own model; with neither it still runs its offline pattern checks.
package warden

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	steerType  = "pi-warden-steer" // the original's customType, so a session that holds its steers reads the same on either
	statusType = "pigpen-warden-status"
	statusKey  = "pigpen-warden"
	widgetKey  = "pigpen-warden"
)

// Options configure the extension; the zero value is the real thing. Tests inject the judge and git.
type Options struct {
	Getenv func(string) string
	Git    GitRunner
	// NewJudge builds the judge for the configured backend; nil uses the real backends.
	NewJudge func(ctx sdk.Context, cfg Config, budget *Budget, getenv func(string) string) (Judge, error)
	Now      func() time.Time
}

type stats struct {
	Inspected, Judged, Held, Warned, Approved, Errors    int
	Steers, SteersSkipped, Stuck, DoneChecks, Unverified int
}

type traceEntry struct {
	At   time.Time
	Line string
}

type warden struct {
	opts Options

	mu     sync.Mutex
	loaded bool
	cfg    Config
	// userRaw and projectRaw are the config snapshots read once at session start.
	userRaw    []byte
	projectRaw []byte
	cfgPath    string
	configHome string
	loadErr    string
	guard      *ActionGuard
	window     *AttemptWindow
	evidence   *RunEvidence
	budget     *Budget
	repeats    *SteerRepeatWindow

	// standing is text the agent must follow, appended to the next run's system prompt.
	standing     []string
	doneNudged   bool
	continuation bool
	lastPrompt   string
	noted        map[string]bool
	stats        stats
	trace        []traceEntry
}

// Extension returns the guard.
func Extension() *sdk.Extension { return New(Options{}) }

// New returns the guard with injectable parts.
func New(o Options) *sdk.Extension {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	w := &warden{opts: o, guard: NewActionGuard(), evidence: EmptyEvidence(), budget: &Budget{}, repeats: NewSteerRepeatWindow(), noted: map[string]bool{}}
	e := sdk.New("warden")
	e.Command("warden", "Guardrails that steer: /warden [status|enable|disable|mode|backend|test|trace]", w.command)
	e.OnEvent(sdk.EventSessionStart, w.onSessionStart)
	e.OnEvent(sdk.EventBeforeAgentStart, w.onBeforeAgentStart)
	e.OnEvent(sdk.EventAgentStart, w.onAgentStart)
	e.OnEvent(sdk.EventTurnEnd, func(sdk.Context, map[string]any) (any, error) { w.guard.TurnEnd(); return nil, nil })
	e.OnEvent(sdk.EventToolCall, w.onToolCall)
	e.OnEvent(sdk.EventToolResult, w.onToolResult)
	e.OnEvent(sdk.EventAgentEnd, w.onAgentEnd)
	e.OnEvent(sdk.EventSessionShutdown, func(sdk.Context, map[string]any) (any, error) { w.guard.Wait(); return nil, nil })
	e.EntryRenderer(DoneNoteType, func(_ sdk.Context, entry map[string]any, _ sdk.EntryRenderOptions, _ int) ([]string, error) {
		if note, ok := DoneNoteFromEntry(entry); ok {
			return []string{DoneNoteLine(note)}, nil
		}
		return nil, nil
	})
	return e
}

// ---------------------------------------------------------------------------
// Configuration.

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// applyEnv applies the run's environment overrides: PIGPEN_WARDEN_ENABLED turns warden on for a headless
// run, PIGPEN_WARDEN_BACKEND names its backend (setting it is the consent), PIGPEN_WARDEN_MODE picks the
// mode. They apply to that run only and are never written to the config file.
func applyEnv(cfg *Config, getenv func(string) string) {
	if truthy(getenv("PIGPEN_WARDEN_ENABLED")) {
		cfg.Enabled = true
		if b := strings.ToLower(strings.TrimSpace(getenv("PIGPEN_WARDEN_BACKEND"))); b == BackendTypeSafe || b == BackendOwnModel {
			cfg.Backend, cfg.Consent = b, b
		}
	}
	if m := strings.ToLower(strings.TrimSpace(getenv("PIGPEN_WARDEN_MODE"))); m == "steer" || m == "confirm" || m == "advise" {
		cfg.Mode = m
	}
}

// load reads both config files once for the session (the user file, and the project file when the project is
// trusted) and builds the session snapshot; every guarded call reuses it. A mid-session edit applies from the
// next session, and a /warden command updates the snapshot in the same step.
func (w *warden) load(ctx sdk.Context) {
	home, homeErr := ctx.ConfigHome()
	path := ""
	var userRaw []byte
	var err error
	if homeErr == nil {
		path = ConfigPath(home)
		userRaw, err = ReadConfigRaw(path)
	}
	var projectRaw []byte
	if trusted, terr := ctx.IsProjectTrusted(); terr == nil && trusted && ctx.Cwd() != "" {
		projectRaw, _ = ReadConfigRaw(ProjectConfigPath(ctx.Cwd()))
	}
	w.cfgPath = path
	w.configHome = ""
	if homeErr == nil {
		w.configHome = home
	}
	w.userRaw, w.projectRaw = userRaw, projectRaw
	w.loadErr = ""
	cfg := DefaultConfig()
	if homeErr != nil {
		w.loadErr = "warden: could not find the PiG config directory: " + homeErr.Error() + ". Defaults are in use."
	} else if err != nil {
		w.loadErr = "warden: could not read " + path + ": " + err.Error() + ". Defaults are in use."
	} else if built, berr := BuildConfig(userRaw, projectRaw); berr != nil {
		w.loadErr = "warden: could not read " + path + ": " + berr.Error() + ". Defaults are in use."
	} else {
		cfg = built
	}
	applyEnv(&cfg, w.opts.Getenv)
	w.cfg, w.loaded = cfg, true
	w.budget.Max = cfg.MaxRequests
}

func (w *warden) config(ctx sdk.Context) Config {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.loaded {
		w.load(ctx)
	}
	return w.cfg
}

// update applies a command's change to the user file and to the running configuration, and saves the file. The
// project snapshot is unchanged; the environment's overrides stay in the running configuration only.
func (w *warden) update(ctx sdk.Context, change func(*Config)) (Config, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.loaded {
		w.load(ctx)
	}
	userCfg, err := BuildConfig(w.userRaw, nil)
	if err != nil {
		userCfg = DefaultConfig()
	}
	change(&userCfg)
	if err := SaveConfig(w.cfgPath, userCfg); err != nil {
		return w.cfg, err
	}
	if raw, merr := json.Marshal(userCfg); merr == nil {
		w.userRaw = raw
	}
	next, berr := BuildConfig(w.userRaw, w.projectRaw)
	if berr != nil {
		next = DefaultConfig()
	}
	applyEnv(&next, w.opts.Getenv)
	change(&next)
	w.cfg = next
	w.budget.Max = next.MaxRequests
	return w.cfg, nil
}

// judgeFor is the judge for the configured backend, or nil for offline operation (no backend, no consent, or a
// backend that cannot start: the reason is noted once).
func (w *warden) judgeFor(ctx sdk.Context, cfg Config) Judge {
	if !cfg.Enabled || cfg.Backend == BackendNone {
		return nil
	}
	if cfg.Consent != cfg.Backend {
		w.noteOnce(ctx, "consent", "warden: the "+cfg.Backend+" backend was not agreed to; running offline. Run /warden enable to review what it sends and turn it on.")
		return nil
	}
	build := w.opts.NewJudge
	if build == nil {
		build = defaultJudge
	}
	j, err := build(ctx, cfg, w.budget, w.opts.Getenv)
	if err != nil {
		w.noteOnce(ctx, "judge:"+err.Error(), "warden: "+err.Error()+" Running offline patterns only.")
		return nil
	}
	return j
}

func defaultJudge(ctx sdk.Context, cfg Config, budget *Budget, getenv func(string) string) (Judge, error) {
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	switch cfg.Backend {
	case BackendTypeSafe:
		j, err := NewTypeSafeJudge(timeout, budget, getenv)
		if err != nil {
			return nil, err
		}
		return j, nil
	case BackendOwnModel:
		info, err := ctx.GetModelInfo()
		if err != nil {
			return nil, &IntegrationError{Code: "configuration", Message: "The session model could not be read: " + err.Error()}
		}
		if info == nil {
			return nil, &IntegrationError{Code: "configuration", Message: "No session model is selected."}
		}
		j, err := NewOwnModelJudge(ctx.ModelRegistry(), info.Provider, info.ID, budget)
		if err != nil {
			return nil, err
		}
		return j, nil
	}
	return nil, nil
}

func (w *warden) noteOnce(ctx sdk.Context, key, text string) {
	w.mu.Lock()
	seen := w.noted[key]
	w.noted[key] = true
	w.mu.Unlock()
	if seen {
		return
	}
	w.say(ctx, text, "warning")
}

// say shows the user a notice: a notification in a UI, a visible message otherwise.
func (w *warden) say(ctx sdk.Context, text, level string) {
	if ctx.HasUI() {
		ctx.Notify(text, level)
		return
	}
	no := false
	_ = ctx.SendMessage(statusType, text, true, sdk.SendMessageOptions{TriggerTurn: &no})
}

func (w *warden) timeout(cfg Config) time.Duration {
	return time.Duration(cfg.TimeoutMs) * time.Millisecond
}

func (w *warden) mode(cfg Config, ctx sdk.Context) string {
	if cfg.Mode == "confirm" && !ctx.HasUI() {
		return "steer"
	}
	return cfg.Mode
}

// ---------------------------------------------------------------------------
// Session and run lifecycle.

func (w *warden) onSessionStart(ctx sdk.Context, _ map[string]any) (any, error) {
	w.mu.Lock()
	w.load(ctx)
	w.window = NewAttemptWindow(w.cfg.Stuck.Window)
	w.evidence = EmptyEvidence()
	w.stats = stats{}
	w.trace = nil
	w.noted = map[string]bool{}
	w.standing = nil
	w.doneNudged, w.continuation, w.lastPrompt = false, false, ""
	w.repeats.Reset()
	w.budget.Reset()
	loadErr, enabled := w.loadErr, w.cfg.Enabled
	warnings := append([]string{}, w.cfg.Warnings...)
	w.mu.Unlock()
	w.guard.Reset()
	if loadErr != "" {
		w.say(ctx, loadErr, "warning")
	}
	if len(warnings) > 0 {
		w.say(ctx, "warden: config warnings: "+strings.Join(warnings, "; "), "warning")
	}
	if enabled && !ctx.HasUI() {
		w.disclose(ctx)
	}
	w.refresh(ctx)
	return nil, nil
}

// disclose prints the data flow once for a run that has no dialog to consent in.
func (w *warden) disclose(ctx sdk.Context) {
	cfg := w.config(ctx)
	target := w.targetOf(ctx, cfg.Backend)
	w.say(ctx, "warden is on ("+describeBackend(cfg.Backend, target)+", "+cfg.Mode+" mode).\n\n"+Disclosure(cfg.Backend, target), "info")
}

func (w *warden) onBeforeAgentStart(ctx sdk.Context, data map[string]any) (any, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p, ok := data["prompt"].(string); ok && strings.TrimSpace(p) != "" {
		w.lastPrompt = p
	}
	// Standing text the agent must follow rides this run's system prompt once (v2.0 notice channel).
	if sp, ok := data["systemPromptOptions"].(map[string]any); ok {
		if text := w.takeStandingLocked(); text != "" {
			existing, _ := sp["appendSystemPrompt"].(string)
			switch {
			case existing == "":
				sp["appendSystemPrompt"] = text
			case !strings.Contains(existing, text):
				sp["appendSystemPrompt"] = existing + "\n\n" + text
			}
		}
	}
	if w.continuation {
		return nil, nil
	}
	// A new user prompt: the loop window, the notice repeats and the done nudge start over.
	if w.window != nil {
		w.window.Reset()
	}
	w.repeats.Reset()
	w.doneNudged = false
	return nil, nil
}

func (w *warden) onAgentStart(ctx sdk.Context, _ map[string]any) (any, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// The change-and-check ledger lives for the session: a passing check in an earlier turn still covers a
	// change no later one touched. session_start resets it.
	w.continuation = false
	w.doneNudged = false
	return nil, nil
}

// ---------------------------------------------------------------------------
// The branch: what the session says about a call.

func branchText(e sdk.BranchEntry) string { return strings.TrimSpace(e.Content) }

func toolArgs(raw string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// conversationOf reads the branch: the latest user prompt (approval evidence), the earlier messages (scope
// context), the spine, the tool calls of the assistant message that made this one, and its words (the plan).
func conversationOf(branch []sdk.BranchEntry, callID, fallbackTask string, call ToolCallRef) Conversation {
	var msgs []BranchMessage
	for _, e := range branch {
		if e.Type == "message" {
			msgs = append(msgs, BranchMessage{Type: "message", Role: e.Role, Text: e.Content})
		}
	}
	task := ""
	latestUser := -1
	for i := len(branch) - 1; i >= 0; i-- {
		if branch[i].Type == "message" && branch[i].Role == "user" && branchText(branch[i]) != "" {
			task, latestUser = branchText(branch[i]), i
			break
		}
	}
	if task == "" {
		task = strings.TrimSpace(fallbackTask)
	}
	conv := Conversation{Task: task, Spine: TaskSpineOf(msgs, task)}
	for i := latestUser - 1; i >= 0 && len(conv.Context) < 8; i-- {
		e := branch[i]
		if e.Type != "message" || (e.Role != "user" && e.Role != "assistant") || branchText(e) == "" {
			continue
		}
		conv.Context = append([]TaskMessage{{Role: e.Role, Text: e.Content}}, conv.Context...)
	}
	conv.Siblings = []ToolCallRef{call}
	for i := len(branch) - 1; i >= 0; i-- {
		e := branch[i]
		if e.Type != "message" || e.Role != "assistant" {
			continue
		}
		found := false
		for _, tc := range e.ToolCalls {
			if tc.ID == callID {
				found = true
			}
		}
		if !found {
			continue
		}
		conv.Plan = e.Content
		conv.Siblings = nil
		for _, tc := range e.ToolCalls {
			if tc.ID == callID {
				conv.Siblings = append(conv.Siblings, call)
			} else {
				conv.Siblings = append(conv.Siblings, ToolCallRef{ID: tc.ID, Tool: tc.Name, Input: toolArgs(tc.Args)})
			}
		}
		break
	}
	return conv
}

func newContext() context.Context { return context.Background() }
