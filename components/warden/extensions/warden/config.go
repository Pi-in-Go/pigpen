package warden

import "encoding/json"

// Config mirrors the parts of pi-warden's WardenConfig (src/config.ts) this port carries:
// the action, stuck and done guards. Defaults are defaultConfig().

// Threshold is a warn/confirm pair.
type Threshold struct {
	Warn    float64 `json:"warn"`
	Confirm float64 `json:"confirm"`
}

// OffTaskThreshold: warn, and report off-task judgments on the status line and in the trace. The old
// `steer`/`confirm` names are removed and ignored (one config warning each).
type OffTaskThreshold struct {
	Warn float64 `json:"warn"`
}

// CommandRule is a user-declared command rule (user file only).
type CommandRule struct {
	ID            string `json:"id"`
	Pattern       string `json:"pattern"`
	Severity      string `json:"severity"` // warn | confirm | deny
	Action        string `json:"action,omitempty"`
	Message       string `json:"message,omitempty"`
	CaseSensitive bool   `json:"caseSensitive,omitempty"`
}

// AskConfig is the ask gate: whether a call goes to the judge at all. On by default; a call the gate
// leaves unasked is decided by the offline pattern pass and the floor alone.
type AskConfig struct {
	Enabled bool `json:"enabled"`
}

// ShouldProceed: low P(should_proceed) is reported on the status line and in the trace; it never holds
// a call. `hold` is its deprecated pre-1.0 name and is still read.
type ShouldProceed struct {
	Threshold float64 `json:"threshold"`
}

// UnmarshalJSON accepts `threshold` and the legacy `hold` name.
func (s *ShouldProceed) UnmarshalJSON(data []byte) error {
	var raw struct {
		Threshold *float64 `json:"threshold"`
		Hold      *float64 `json:"hold"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Threshold != nil {
		s.Threshold = *raw.Threshold
	} else if raw.Hold != nil {
		s.Threshold = *raw.Hold
	}
	return nil
}

// ActionConfig is the action guard's configuration.
type ActionConfig struct {
	Enabled             bool             `json:"enabled"`
	Tools               []string         `json:"tools"`
	FailOpen            bool             `json:"failOpen"`
	Ask                 AskConfig        `json:"ask"`
	TraceSample         float64          `json:"traceSample"`
	TimeoutMs           int              `json:"timeoutMs"`
	Irreversible        Threshold        `json:"irreversible"`
	OffTask             OffTaskThreshold `json:"offTask"`
	IntentMismatch      float64          `json:"intentMismatch"`
	VisibleMismatch     float64          `json:"visibleMismatch"`
	ShouldProceed       ShouldProceed    `json:"shouldProceed"`
	CommandRules        []CommandRule    `json:"commandRules"`
	CommandDenyRules    []CommandRule    `json:"commandDenyRules"`
	ExemptRules         []string         `json:"exemptRules"`
	EscalationThreshold float64          `json:"escalationThreshold"`
	// Floor: "evidence" (default) or "level". User file only.
	Floor string `json:"floor"`
}

// StuckConfig is the stuck guard's configuration.
type StuckConfig struct {
	Enabled        bool    `json:"enabled"`
	Window         int     `json:"window"`
	MinFailures    int     `json:"minFailures"`
	Cooldown       int     `json:"cooldown"`
	SameStrategy   float64 `json:"sameStrategy"`
	ChurnThreshold int     `json:"churnThreshold"`
	Nudge          bool    `json:"nudge"`
	RepeatSteer    bool    `json:"repeatSteer"`
	// Evidence is off in this port (the documented `stuck.evidence: false` state): see PORT.md.
	Evidence  bool `json:"evidence"`
	DiffLimit int  `json:"diffLimit"`
	TailLimit int  `json:"tailLimit"`
	// EditRevert detects exact A -> B -> A file reverts within the run without calling the judge.
	EditRevert bool `json:"editRevert"`
	// FileThrashThreshold is the number of unverified edits to a single file before thrash detection fires; 0 disables it.
	FileThrashThreshold int `json:"fileThrashThreshold"`
	// LongCycleThreshold is the number of identical failure recurrences across a run before cycle detection fires; 0 disables it.
	LongCycleThreshold int `json:"longCycleThreshold"`
}

// VisualTools are the tool calls that show the rendered UI (matched case-insensitively).
type VisualTools struct {
	Commands     []string `json:"commands"`
	CommandWords []string `json:"commandWords"`
	Tools        []string `json:"tools"`
	Images       []string `json:"images"`
}

// DoneConfig is the done-check's configuration.
type DoneConfig struct {
	Enabled     bool        `json:"enabled"`
	ClaimsDone  float64     `json:"claimsDone"`
	Nudge       bool        `json:"nudge"`
	UIProof     bool        `json:"uiProof"`
	UIFiles     []string    `json:"uiFiles"`
	VisualTools VisualTools `json:"visualTools"`
}

// Config is the whole configuration.
type Config struct {
	// Enabled is the master switch. Unlike pi-warden it is off until /warden enable.
	Enabled bool `json:"enabled"`
	// Consent is the backend the user agreed to send redacted call summaries to ("" = none; offline patterns
	// need no consent). A different Backend without a matching Consent is not used until /warden enable.
	Consent string `json:"consent"`
	// Backend names where judgments go: "" (none: offline patterns only), "typesafe" or "own-model".
	Backend     string       `json:"backend"`
	Mode        string       `json:"mode"` // steer | confirm | advise
	TimeoutMs   int          `json:"timeoutMs"`
	MaxRequests int          `json:"maxRequests"`
	Action      ActionConfig `json:"action"`
	Stuck       StuckConfig  `json:"stuck"`
	Done        DoneConfig   `json:"done"`
	// Notices notifies the user of each finding (a toast in a UI; a status message headless).
	Notices bool `json:"notices"`
	// Warnings are config values that were not applied as written, one message each; shown once per session and
	// in /warden status. They are never written back to the config file.
	Warnings []string `json:"-"`
}

// DefaultUIFiles: files whose change shows on screen (`{a,b}` alternatives, `!` excludes).
var DefaultUIFiles = []string{
	"**/*.{css,scss,sass,less,html,htm,vue,svelte,jsx,tsx,astro,dart}", "**/web/**/*.js", "**/public/**/*.js",
	"!**/*.{test,spec}.*", "!**/*_test.dart", "!**/{test,tests,__tests__}/**",
}

// DefaultVisualTools returns the default visual-check heads (config.ts defaultVisualTools).
func DefaultVisualTools() VisualTools {
	return VisualTools{
		Commands:     []string{"agent-browser", "playwright", "npx playwright", "flutter test", "fvm flutter test", "idb", "xcrun simctl io", "chrome", "chromium", "google-chrome"},
		CommandWords: []string{"screenshot"},
		Tools:        []string{"screenshot", "take_snapshot", "navigate"},
		Images:       []string{"png", "jpg", "jpeg", "webp"},
	}
}

// CommandTools carry commands and are guarded by default (tools.ts COMMAND_TOOLS).
var CommandTools = []string{"bash", "powershell", "ctx_execute", "ctx_batch_execute", "ctx_execute_file"}

// DefaultConfig returns pi-warden's defaults for the carried sections (config.ts defaultConfig),
// except: Enabled is false (the port is opt-in), notices are on, and stuck evidence is off.
func DefaultConfig() Config {
	return Config{
		Enabled:     false,
		Backend:     "",
		Mode:        "steer",
		TimeoutMs:   5000,
		MaxRequests: 500,
		Action: ActionConfig{
			Enabled:             true,
			Tools:               append(append([]string{}, CommandTools...), "write", "edit"),
			FailOpen:            true,
			Ask:                 AskConfig{Enabled: true},
			TraceSample:         0,
			TimeoutMs:           5000,
			Irreversible:        Threshold{Warn: 0.5, Confirm: 0.9},
			OffTask:             OffTaskThreshold{Warn: 0.6},
			IntentMismatch:      0.9,
			VisibleMismatch:     0.8,
			ShouldProceed:       ShouldProceed{Threshold: 0.6},
			EscalationThreshold: 0.85,
			Floor:               "evidence",
		},
		Stuck: StuckConfig{
			Enabled: true, Window: 12, MinFailures: 3, Cooldown: 3, SameStrategy: 0.7, ChurnThreshold: 5,
			Nudge: true, RepeatSteer: true, Evidence: false, DiffLimit: 3000, TailLimit: 1000,
			EditRevert: true, FileThrashThreshold: 6, LongCycleThreshold: 4,
		},
		Done:    DoneConfig{Enabled: true, ClaimsDone: 0.7, Nudge: true, UIProof: true, UIFiles: append([]string{}, DefaultUIFiles...), VisualTools: DefaultVisualTools()},
		Notices: true,
	}
}
