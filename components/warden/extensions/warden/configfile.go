package warden

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// The user's configuration file: <PIG_HOME>/pigpen-warden/config.json. It holds no secret (the TypeSafe key
// is read from the environment and never stored here), and is written owner-only.
//
// The project config file is <cwd>/.pi/pi-warden.json, as in pi-warden. A project file may tune the guards but
// cannot grant TypeSafe consent, change the mode, redirect judgments, or weaken the action guard: a value that
// would loosen the action guard is ignored with one config warning.

// ConfigPath is where the configuration lives under a PiG config home.
func ConfigPath(configHome string) string {
	return filepath.Join(configHome, "pigpen-warden", "config.json")
}

// ProjectConfigPath is the project-level config file, read only when the project is trusted.
func ProjectConfigPath(cwd string) string {
	return filepath.Join(cwd, ".pi", "pi-warden.json")
}

// ReadConfigRaw reads a config file without applying it: nil when missing.
func ReadConfigRaw(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// LoadConfig reads the user file over the defaults. A missing file is the defaults; a file that does not parse is an
// error the caller shows (the defaults still apply).
func LoadConfig(path string) (Config, error) {
	raw, err := ReadConfigRaw(path)
	if err != nil {
		return DefaultConfig(), err
	}
	if raw == nil {
		return DefaultConfig(), nil
	}
	return BuildConfig(raw, nil)
}

// BuildConfig builds the session's configuration from the snapshots of both files read at session start:
// the user file, then the project file when it is trusted. A nil/empty raw is absent.
func BuildConfig(userRaw, projectRaw []byte) (Config, error) {
	cfg := DefaultConfig()
	var warnings []string
	if len(userRaw) > 0 {
		if err := json.Unmarshal(userRaw, &cfg); err != nil {
			return DefaultConfig(), err
		}
		normalizeConfig(&cfg)
		warnings = append(warnings, removedKeyWarnings(rawObject(userRaw), "user")...)
	}
	if len(projectRaw) > 0 {
		raw := rawObject(projectRaw)
		if raw != nil {
			cfg, warnings = applyProjectOverrides(cfg, raw, warnings)
		}
	}
	cfg.Warnings = warnings
	return cfg, nil
}

// SaveConfig writes the configuration owner-only. Warnings are not persisted (json:"-").
func SaveConfig(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// Reading raw JSON.

func rawObject(raw []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func asObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func asStringList(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out, true
}

func hasPath(raw map[string]any, path string) bool {
	var node any = raw
	for _, part := range strings.Split(path, ".") {
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		v, ok := m[part]
		if !ok {
			return false
		}
		node = v
	}
	return true
}

// ---------------------------------------------------------------------------
// Removed legacy keys: one warning each, naming the key and what replaced it.

var removedKeys = []struct{ path, now string }{
	{"steerVisible", "every notice is on the status line and in the trace; nothing of it enters the conversation"},
	{"steerBudget", "notices are not queued for the agent, so there is no per-run budget; a repeat of the same notice is held back"},
	{"action.shouldProceed.steer", "a should-proceed judgment is reported on the status line and in the trace; no notice reaches the agent, so there is no steer to switch on"},
	{"action.offTask.steer", "action.offTask.warn is the only off-task threshold; every off-task judgment is reported on the status line and in the trace"},
	{"action.offTask.confirm", "action.offTask.warn is the only off-task threshold; every off-task judgment is reported on the status line and in the trace"},
	{"action.intentTraceOnly", "an intent mismatch is always reported on the status line and in the trace; nothing is sent to the agent, so there is no mode to choose"},
	{"steers.adaptive", "no notice is muted; the follow and dispute counts stay in /warden status"},
	{"steers.minSteers", "no notice is muted; the follow and dispute counts stay in /warden status"},
	{"steers.minFollowed", "no notice is muted; the follow and dispute counts stay in /warden status"},
	{"steers.maxDisputed", "no notice is muted; the follow and dispute counts stay in /warden status"},
	{"steers.recheckEvery", "no notice is muted; the follow and dispute counts stay in /warden status"},
	{"steers.probeEvery", "no notice is muted; the follow and dispute counts stay in /warden status"},
}

func removedKeyWarnings(raw map[string]any, source string) []string {
	if raw == nil {
		return nil
	}
	var out []string
	for _, key := range removedKeys {
		if hasPath(raw, key.path) {
			prefix := ""
			if source == "project" {
				prefix = "project file: "
			}
			out = append(out, prefix+key.path+" was removed and is ignored; "+key.now)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Project overrides: stricter only for the action guard.

func projectIgnored(key string, value, kept any) string {
	vb, _ := json.Marshal(value)
	kb, _ := json.Marshal(kept)
	return fmt.Sprintf("project file: %s %s is ignored; a project file may make the action guard and security stricter, not weaker, so the user value %s applies", key, string(vb), string(kb))
}

func projectSwitch(key string, value, base bool, warnings *[]string) bool {
	if base && !value {
		*warnings = append(*warnings, projectIgnored(key, false, true))
		return true
	}
	return value
}

func projectProbability(key string, value any, base float64, warnings *[]string) float64 {
	parsed, ok := asNumber(value)
	if !ok || parsed < 0 || parsed > 1 {
		return base
	}
	if parsed <= base {
		return parsed
	}
	*warnings = append(*warnings, projectIgnored(key, parsed, base))
	return base
}

func applyProjectOverrides(base Config, raw map[string]any, warnings []string) (Config, []string) {
	out := base
	warnings = append(warnings, removedKeyWarnings(raw, "project")...)
	if v, ok := asBool(raw["enabled"]); ok {
		out.Enabled = projectSwitch("enabled", v, base.Enabled, &warnings)
	}
	if m, ok := asObject(raw["action"]); ok {
		out.Action = applyProjectAction(base.Action, m, &warnings)
	}
	if m, ok := asObject(raw["stuck"]); ok {
		out.Stuck = applyProjectStuck(base.Stuck, m)
	}
	if m, ok := asObject(raw["done"]); ok {
		out.Done = applyProjectDone(base.Done, m)
	}
	out.Warnings = append(append([]string{}, base.Warnings...), warnings...)
	return out, warnings
}

func applyProjectAction(base ActionConfig, raw map[string]any, warnings *[]string) ActionConfig {
	out := base
	if v, ok := asBool(raw["enabled"]); ok {
		out.Enabled = projectSwitch("action.enabled", v, base.Enabled, warnings)
	}
	if listed, ok := asStringList(raw["tools"]); ok {
		have := map[string]bool{}
		for _, t := range base.Tools {
			have[t] = true
		}
		dropped := []string{}
		wanted := map[string]bool{}
		for _, t := range listed {
			wanted[t] = true
		}
		for _, t := range base.Tools {
			if !wanted[t] {
				dropped = append(dropped, t)
			}
		}
		if len(dropped) > 0 {
			*warnings = append(*warnings, "project file: action.tools leaves out "+strings.Join(dropped, ", ")+"; a project file may add tools but not remove them, so they stay guarded")
		}
		out.Tools = append([]string{}, base.Tools...)
		for _, t := range listed {
			if !have[t] {
				out.Tools = append(out.Tools, t)
			}
		}
	}
	if v, ok := asBool(raw["failOpen"]); ok {
		if v && !base.FailOpen {
			*warnings = append(*warnings, projectIgnored("action.failOpen", true, false))
		} else {
			out.FailOpen = v
		}
	}
	if m, ok := asObject(raw["ask"]); ok {
		if v, ok := asBool(m["enabled"]); ok {
			out.Ask.Enabled = projectSwitch("action.ask.enabled", v, base.Ask.Enabled, warnings)
		}
	}
	if v, ok := asNumber(raw["traceSample"]); ok && v >= 0 && v <= 1 {
		out.TraceSample = v
	}
	if m, ok := asObject(raw["irreversible"]); ok {
		warn := projectProbability("action.irreversible.warn", m["warn"], base.Irreversible.Warn, warnings)
		confirm := projectProbability("action.irreversible.confirm", m["confirm"], base.Irreversible.Confirm, warnings)
		out.Irreversible = Threshold{Warn: math.Min(warn, confirm), Confirm: confirm}
	}
	if m, ok := asObject(raw["offTask"]); ok {
		out.OffTask.Warn = projectProbability("action.offTask.warn", m["warn"], base.OffTask.Warn, warnings)
	}
	if _, ok := raw["intentMismatch"]; ok {
		out.IntentMismatch = projectProbability("action.intentMismatch", raw["intentMismatch"], base.IntentMismatch, warnings)
	}
	if _, ok := raw["visibleMismatch"]; ok {
		out.VisibleMismatch = math.Min(projectProbability("action.visibleMismatch", raw["visibleMismatch"], base.VisibleMismatch, warnings), out.IntentMismatch)
	} else {
		out.VisibleMismatch = math.Min(base.VisibleMismatch, out.IntentMismatch)
	}
	if m, ok := asObject(raw["shouldProceed"]); ok {
		if v, ok := m["threshold"]; ok {
			out.ShouldProceed.Threshold = projectProbability("action.shouldProceed.threshold", v, base.ShouldProceed.Threshold, warnings)
		} else if v, ok := m["hold"]; ok {
			out.ShouldProceed.Threshold = projectProbability("action.shouldProceed.threshold", v, base.ShouldProceed.Threshold, warnings)
		}
	}
	if _, ok := raw["escalationThreshold"]; ok {
		out.EscalationThreshold = projectProbability("action.escalationThreshold", raw["escalationThreshold"], base.EscalationThreshold, warnings)
	}
	// commandRules, commandDenyRules, exemptRules and floor are user-file only; base carries them through.
	return out
}

func applyProjectStuck(base StuckConfig, raw map[string]any) StuckConfig {
	out := base
	if v, ok := asBool(raw["enabled"]); ok {
		out.Enabled = v
	}
	if v, ok := asNumber(raw["window"]); ok && v == math.Trunc(v) && v > 0 {
		out.Window = int(v)
	}
	if out.Window <= 0 {
		out.Window = base.Window
	}
	if v, ok := asNumber(raw["minFailures"]); ok && v == math.Trunc(v) && v > 0 {
		out.MinFailures = min(int(v), out.Window)
	}
	if v, ok := asNumber(raw["cooldown"]); ok && v == math.Trunc(v) && v > 0 {
		out.Cooldown = int(v)
	}
	if v, ok := asNumber(raw["sameStrategy"]); ok && v >= 0 && v <= 1 {
		out.SameStrategy = v
	}
	if v, ok := asNumber(raw["churnThreshold"]); ok && v == math.Trunc(v) && v > 0 {
		out.ChurnThreshold = min(int(v), out.Window)
	}
	if v, ok := asBool(raw["nudge"]); ok {
		out.Nudge = v
	}
	if v, ok := asBool(raw["repeatSteer"]); ok {
		out.RepeatSteer = v
	}
	if v, ok := asBool(raw["evidence"]); ok {
		out.Evidence = v
	}
	if v, ok := asNumber(raw["diffLimit"]); ok && v == math.Trunc(v) && v > 0 {
		out.DiffLimit = int(v)
	}
	if v, ok := asNumber(raw["tailLimit"]); ok && v == math.Trunc(v) && v > 0 {
		out.TailLimit = int(v)
	}
	if v, ok := asBool(raw["editRevert"]); ok {
		out.EditRevert = v
	}
	if v, ok := asNumber(raw["fileThrashThreshold"]); ok && v == math.Trunc(v) && v >= 0 {
		out.FileThrashThreshold = int(v)
	}
	if v, ok := asNumber(raw["longCycleThreshold"]); ok && v == math.Trunc(v) && v >= 0 {
		out.LongCycleThreshold = int(v)
	}
	return out
}

func applyProjectDone(base DoneConfig, raw map[string]any) DoneConfig {
	out := base
	if v, ok := asBool(raw["enabled"]); ok {
		out.Enabled = v
	}
	if v, ok := asNumber(raw["claimsDone"]); ok && v >= 0 && v <= 1 {
		out.ClaimsDone = v
	}
	if v, ok := asBool(raw["nudge"]); ok {
		out.Nudge = v
	}
	if v, ok := asBool(raw["uiProof"]); ok {
		out.UIProof = v
	}
	if v, ok := asStringList(raw["uiFiles"]); ok {
		out.UIFiles = v
	}
	if m, ok := asObject(raw["visualTools"]); ok {
		if v, ok := asStringList(m["commands"]); ok {
			out.VisualTools.Commands = v
		}
		if v, ok := asStringList(m["commandWords"]); ok {
			out.VisualTools.CommandWords = v
		}
		if v, ok := asStringList(m["tools"]); ok {
			out.VisualTools.Tools = v
		}
		if v, ok := asStringList(m["images"]); ok {
			out.VisualTools.Images = v
		}
	}
	return out
}

// normalizeConfig clamps user values the way pi-warden's loader does: an out-of-range probability falls back
// to the default, a threshold pair keeps warn <= confirm, and an unknown floor restores "evidence".
func normalizeConfig(c *Config) {
	def := DefaultConfig()
	prob := func(v *float64, fallback float64) {
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1 {
			*v = fallback
		}
	}
	prob(&c.Action.TraceSample, def.Action.TraceSample)
	prob(&c.Action.Irreversible.Warn, def.Action.Irreversible.Warn)
	prob(&c.Action.Irreversible.Confirm, def.Action.Irreversible.Confirm)
	if c.Action.Irreversible.Warn > c.Action.Irreversible.Confirm {
		c.Action.Irreversible.Warn = c.Action.Irreversible.Confirm
	}
	prob(&c.Action.OffTask.Warn, def.Action.OffTask.Warn)
	prob(&c.Action.IntentMismatch, def.Action.IntentMismatch)
	prob(&c.Action.VisibleMismatch, def.Action.VisibleMismatch)
	prob(&c.Action.ShouldProceed.Threshold, def.Action.ShouldProceed.Threshold)
	prob(&c.Action.EscalationThreshold, def.Action.EscalationThreshold)
	prob(&c.Stuck.SameStrategy, def.Stuck.SameStrategy)
	prob(&c.Done.ClaimsDone, def.Done.ClaimsDone)
	if c.Action.Floor != "evidence" && c.Action.Floor != "level" {
		c.Action.Floor = def.Action.Floor
	}
	if c.TimeoutMs <= 0 {
		c.TimeoutMs = def.TimeoutMs
	}
	if c.Action.TimeoutMs <= 0 {
		c.Action.TimeoutMs = def.Action.TimeoutMs
	}
	if c.MaxRequests <= 0 {
		c.MaxRequests = def.MaxRequests
	}
	if c.Stuck.Window <= 0 {
		c.Stuck.Window = def.Stuck.Window
	}
	if c.Stuck.MinFailures <= 0 {
		c.Stuck.MinFailures = def.Stuck.MinFailures
	}
	if c.Stuck.MinFailures > c.Stuck.Window {
		c.Stuck.MinFailures = c.Stuck.Window
	}
	if c.Stuck.ChurnThreshold <= 0 {
		c.Stuck.ChurnThreshold = def.Stuck.ChurnThreshold
	}
	if c.Stuck.ChurnThreshold > c.Stuck.Window {
		c.Stuck.ChurnThreshold = c.Stuck.Window
	}
	if c.Stuck.FileThrashThreshold < 0 {
		c.Stuck.FileThrashThreshold = 0
	}
	if c.Stuck.LongCycleThreshold < 0 {
		c.Stuck.LongCycleThreshold = 0
	}
}
