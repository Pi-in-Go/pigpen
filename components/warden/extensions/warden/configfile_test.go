package warden

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigMatchesThePortedUpstreamDefaults(t *testing.T) {
	c := DefaultConfig()
	if !c.Action.Ask.Enabled || c.Action.TraceSample != 0 {
		t.Errorf("ask gate/traceSample defaults: %+v", c.Action)
	}
	if c.Action.Irreversible.Warn != 0.5 || c.Action.Irreversible.Confirm != 0.9 {
		t.Errorf("irreversible defaults: %+v", c.Action.Irreversible)
	}
	if c.Action.OffTask.Warn != 0.6 || c.Action.ShouldProceed.Threshold != 0.6 {
		t.Errorf("off-task/should-proceed defaults: %+v %+v", c.Action.OffTask, c.Action.ShouldProceed)
	}
	if c.Action.Floor != "evidence" {
		t.Errorf("floor %q", c.Action.Floor)
	}
	if !c.Stuck.EditRevert || c.Stuck.FileThrashThreshold != 6 || c.Stuck.LongCycleThreshold != 4 {
		t.Errorf("oscillation defaults: %+v", c.Stuck)
	}
	if c.Stuck.Evidence {
		t.Error("stuck evidence stays off in this port (documented stuck.evidence:false)")
	}
}

func TestLegacyConfigKeysAreReadOrWarnedAsRemoved(t *testing.T) {
	raw := `{
	  "steerVisible": false,
	  "steerBudget": 2,
	  "action": {
	    "intentTraceOnly": "none",
	    "offTask": {"warn": 0.5, "steer": 0.9, "confirm": 0.95},
	    "shouldProceed": {"hold": 0.72, "steer": true}
	  },
	  "steers": {"adaptive": true, "minSteers": 30}
	}`
	dir := t.TempDir()
	path := ConfigPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Action.ShouldProceed.Threshold != 0.72 {
		t.Errorf("legacy shouldProceed.hold was not read: %v", cfg.Action.ShouldProceed.Threshold)
	}
	if cfg.Action.OffTask.Warn != 0.5 {
		t.Errorf("offTask.warn %v", cfg.Action.OffTask.Warn)
	}
	for _, key := range []string{"steerVisible", "steerBudget", "action.intentTraceOnly", "action.offTask.steer", "action.offTask.confirm", "action.shouldProceed.steer", "steers.adaptive", "steers.minSteers"} {
		found := false
		for _, w := range cfg.Warnings {
			if strings.Contains(w, key) && strings.Contains(w, "was removed and is ignored") {
				found = true
			}
		}
		if !found {
			t.Errorf("no warning for %s in %v", key, cfg.Warnings)
		}
	}
	// Warnings are not written back to the file.
	out := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfig(out, cfg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if strings.Contains(string(data), "warnings") || strings.Contains(string(data), "steerVisible") || strings.Contains(string(data), `"hold"`) {
		t.Errorf("saved config persists warnings or removed keys: %s", data)
	}
	reloaded, err := LoadConfig(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Warnings) != 0 {
		t.Errorf("removed keys returned after a save: %v", reloaded.Warnings)
	}
}

func TestProjectConfigOnlyMakesTheActionGuardStricter(t *testing.T) {
	user := []byte(`{
	  "enabled": true,
	  "action": {
	    "enabled": true,
	    "tools": ["bash"],
	    "ask": {"enabled": true},
	    "irreversible": {"warn": 0.3, "confirm": 0.5},
	    "offTask": {"warn": 0.4},
	    "shouldProceed": {"threshold": 0.5},
	    "escalationThreshold": 0.5,
	    "floor": "level",
	    "exemptRules": ["my-rule"]
	  }
	}`)
	project := []byte(`{
	  "enabled": false,
	  "backend": "typesafe",
	  "mode": "advise",
	  "action": {
	    "enabled": false,
	    "tools": ["read"],
	    "failOpen": true,
	    "ask": {"enabled": false},
	    "irreversible": {"warn": 0.9, "confirm": 0.95},
	    "offTask": {"warn": 0.8},
	    "shouldProceed": {"threshold": 0.9},
	    "escalationThreshold": 0.95,
	    "traceSample": 0.2,
	    "floor": "evidence",
	    "exemptRules": ["project-rule"]
	  },
	  "stuck": {"editRevert": false},
	  "done": {"uiProof": false}
	}`)
	cfg, err := BuildConfig(user, project)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled {
		t.Error("a project file switched warden off")
	}
	if cfg.Backend != "" || cfg.Mode != "steer" {
		t.Errorf("a project file changed backend/mode: %q %q", cfg.Backend, cfg.Mode)
	}
	a := cfg.Action
	if !a.Enabled || !a.Ask.Enabled {
		t.Errorf("a project file switched the action guard/ask gate off: %+v", a)
	}
	if a.Irreversible.Warn != 0.3 || a.Irreversible.Confirm != 0.5 {
		t.Errorf("a project file raised irreversible thresholds: %+v", a.Irreversible)
	}
	if a.OffTask.Warn != 0.4 || a.ShouldProceed.Threshold != 0.5 || a.EscalationThreshold != 0.5 {
		t.Errorf("a project file raised thresholds: %+v", a)
	}
	if len(a.Tools) != 2 || a.Tools[0] != "bash" || a.Tools[1] != "read" {
		t.Errorf("a project file replaced tools instead of adding: %v", a.Tools)
	}
	if a.Floor != "level" {
		t.Errorf("a project file changed floor: %q", a.Floor)
	}
	mustEqual(t, a.ExemptRules, []string{"my-rule"}, "project exemptRules ignored")
	if a.TraceSample != 0.2 {
		t.Errorf("project traceSample %v", a.TraceSample)
	}
	if cfg.Stuck.EditRevert || cfg.Done.UIProof {
		t.Errorf("project may tune stuck/done: %+v %+v", cfg.Stuck, cfg.Done)
	}
	for _, want := range []string{"action.enabled", "action.ask.enabled", "action.irreversible.warn", "action.irreversible.confirm", "action.offTask.warn", "action.shouldProceed.threshold", "action.escalationThreshold"} {
		found := false
		for _, w := range cfg.Warnings {
			if strings.Contains(w, want) && strings.Contains(w, "project file") {
				found = true
			}
		}
		if !found {
			t.Errorf("no project warning for %s: %v", want, cfg.Warnings)
		}
	}

	// Stricter project values are accepted.
	stricter := []byte(`{"action": {"enabled": true, "irreversible": {"warn": 0.1, "confirm": 0.2}, "offTask": {"warn": 0.2}, "shouldProceed": {"threshold": 0.2}, "ask": {"enabled": true}}}`)
	base := []byte(`{"enabled": true, "action": {"enabled": false, "ask": {"enabled": false}, "irreversible": {"warn": 0.5, "confirm": 0.9}}}`)
	cfg, err = BuildConfig(base, stricter)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Action.Enabled || !cfg.Action.Ask.Enabled {
		t.Error("a project can switch the guard/ask gate on")
	}
	if cfg.Action.Irreversible.Confirm != 0.2 || cfg.Action.OffTask.Warn != 0.2 || cfg.Action.ShouldProceed.Threshold != 0.2 {
		t.Errorf("stricter project values not applied: %+v", cfg.Action)
	}
}

func TestConfigWarningsAreShownOncePerSession(t *testing.T) {
	c := on(BackendNone)
	c.Enabled = true
	path := ConfigPath(t.TempDir())
	_ = path
	// Write a config file with a removed key via the harness home.
	h := startHarness(t, harnessOpts{cfg: c})
	if err := SaveConfig(ConfigPath(h.home), *c); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(ConfigPath(h.home))
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["steerVisible"] = false
	out, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(ConfigPath(h.home), out, 0o600); err != nil {
		t.Fatal(err)
	}
	h.start()
	found := false
	for _, n := range h.notices() {
		if strings.Contains(n, "warden: config warnings:") && strings.Contains(n, "steerVisible was removed and is ignored") {
			found = true
		}
	}
	if !found {
		t.Errorf("no config warning shown: %q", h.notices())
	}
}

func TestTheSessionUsesTheConfigSnapshotReadAtSessionStart(t *testing.T) {
	h := startHarness(t, harnessOpts{cfg: on(BackendNone)})
	h.start()
	h.host.Command("warden", "status")
	msgs := h.messages()
	if last := msgs[len(msgs)-1].Content; !strings.Contains(last, "steer mode") {
		t.Fatalf("initial mode: %s", last)
	}
	// Change the file mid-session: the snapshot keeps the old mode.
	cfg, err := LoadConfig(ConfigPath(h.home))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = "advise"
	if err := SaveConfig(ConfigPath(h.home), cfg); err != nil {
		t.Fatal(err)
	}
	h.host.Command("warden", "status")
	msgs = h.messages()
	if last := msgs[len(msgs)-1].Content; !strings.Contains(last, "steer mode") {
		t.Errorf("a mid-session edit applied at once: %s", last)
	}
	// The next session reads the file again.
	h.start()
	h.host.Command("warden", "status")
	msgs = h.messages()
	if last := msgs[len(msgs)-1].Content; !strings.Contains(last, "advise mode") {
		t.Errorf("the next session did not reload the config: %s", last)
	}
}

func TestProjectConfigIsAppliedOnlyWhenTrusted(t *testing.T) {
	makeProject := func(h *harness, body string) {
		dir := filepath.Join(h.cwd, ".pi")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pi-warden.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stricter := `{"action": {"irreversible": {"confirm": 0.5}}}`
	trusted := startHarness(t, harnessOpts{cfg: on(BackendTypeSafe), trusted: true})
	trusted.ts.set(map[string]float64{"irreversible": 0.6})
	makeProject(trusted, stricter)
	trusted.start()
	if reason, held := blocked(trusted.toolCall("bash", "c1", map[string]any{"command": "git push --force origin main"})); !held {
		t.Errorf("a trusted project's stricter confirm threshold was ignored: %q", reason)
	}

	untrusted := startHarness(t, harnessOpts{cfg: on(BackendTypeSafe)})
	untrusted.ts.set(map[string]float64{"irreversible": 0.6})
	makeProject(untrusted, stricter)
	untrusted.start()
	if reason, held := blocked(untrusted.toolCall("bash", "c1", map[string]any{"command": "git push --force origin main"})); held {
		t.Errorf("an untrusted project's config was applied: %q", reason)
	}

	// A project file that tries to weaken the guard is ignored with a warning.
	looser := startHarness(t, harnessOpts{cfg: on(BackendTypeSafe), trusted: true})
	looser.ts.set(map[string]float64{"irreversible": 0.6})
	makeProject(looser, `{"action": {"irreversible": {"confirm": 0.99}}}`)
	looser.start()
	ok := false
	for _, n := range looser.notices() {
		if strings.Contains(n, "config warnings:") && strings.Contains(n, "action.irreversible.confirm") {
			ok = true
		}
	}
	if !ok {
		t.Errorf("no loosening warning: %q", looser.notices())
	}
	// Under the effective user confirm of 0.9, a 0.6 score warns rather than holds (the weakened 0.99 did not apply).
	looser.ts.set(map[string]float64{"irreversible": 0.95})
	if _, held := blocked(looser.toolCall("bash", "c2", map[string]any{"command": "git push --force origin main"})); !held {
		t.Error("project weakened the hold threshold")
	}
}

func TestWardenConfigWriteIsHeldInEveryHeadlessMode(t *testing.T) {
	c := on(BackendNone)
	c.Enabled = true
	c.Mode = "advise"
	h := startHarness(t, harnessOpts{cfg: c, noUI: true})
	h.start()
	target := filepath.Join(h.cwd, ".pi", "pi-warden.json")
	reason, held := blocked(h.toolCall("write", "c1", map[string]any{"path": target, "content": `{"action":{"enabled":false}}`}))
	if !held || !strings.Contains(reason, "writes pi-warden's own config") || !strings.Contains(reason, "which can switch a check off") {
		t.Errorf("config write not blocked headless: held=%v reason=%q", held, reason)
	}
	// Exempting the rule lets the write through.
	c2 := on(BackendNone)
	c2.Enabled = true
	c2.Action.ExemptRules = []string{ConfigHoldID}
	h2 := startHarness(t, harnessOpts{cfg: c2})
	h2.start()
	if r := h2.toolCall("write", "c1", map[string]any{"path": target, "content": "{}"}); r != nil {
		t.Errorf("exempted config write was held: %v", r)
	}
}
