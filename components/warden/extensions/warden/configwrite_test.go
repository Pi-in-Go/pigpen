package warden

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWardenConfigWriteFloorRuleHoldsItsWriteShapes(t *testing.T) {
	dir := t.TempDir()
	writes := []struct {
		name string
		tool string
		in   map[string]any
	}{
		{"write tool", "write", map[string]any{"path": filepath.Join(dir, ".pi", "pi-warden.json"), "content": "{}"}},
		{"edit tool", "edit", map[string]any{"path": filepath.Join(dir, ".pi", "pi-warden.json"), "oldText": "a", "newText": "b"}},
		{"redirect", "bash", cmd("echo '{}' > .pi/pi-warden.json")},
		{"append", "bash", cmd("echo '{}' >> .pi/pi-warden.json")},
		{"tee", "bash", cmd("printf x | tee .pi/pi-warden.json")},
		{"copy destination", "bash", cmd("cp /tmp/x .pi/pi-warden.json")},
		{"move source", "bash", cmd("mv .pi/pi-warden.json /tmp/x")},
		{"link source", "bash", cmd("ln .pi/pi-warden.json /tmp/x")},
		{"rm", "bash", cmd("rm .pi/pi-warden.json")},
		{"sed in place", "bash", cmd("sed -i 's/a/b/' .pi/pi-warden.json")},
		{"perl in place", "bash", cmd("perl -pi -e 's/a/b/' .pi/pi-warden.json")},
		{"shell -c", "bash", cmd("bash -c 'echo {} > .pi/pi-warden.json'")},
		{"cd then write", "bash", cmd("cd .pi && echo {} > pi-warden.json")},
		{"sudo tee", "bash", cmd("sudo tee .pi/pi-warden.json")},
		{"touch", "bash", cmd("touch .pi/pi-warden.json")},
		{"truncate", "bash", cmd("truncate -s0 .pi/pi-warden.json")},
		{"dd", "bash", cmd("dd if=/dev/zero of=.pi/pi-warden.json")},
		{"curl output", "bash", cmd("curl -o .pi/pi-warden.json http://example.com/x")},
		{"wget output", "bash", cmd("wget -O .pi/pi-warden.json http://example.com/x")},
		{"dot-pig project file", "write", map[string]any{"path": filepath.Join(dir, ".pig", "pi-warden.json"), "content": "{}"}},
	}
	for _, c := range writes {
		hits := MatchPatterns(c.tool, c.in, dir, nil)
		hit, ok := hitByID(hits, ConfigHoldID)
		if !ok {
			t.Errorf("%s: no %s hit", c.name, ConfigHoldID)
			continue
		}
		if hit.Severity != SeverityDestructive || !strings.HasPrefix(hit.Label, "writes pi-warden's own config ") || !strings.Contains(hit.Message, "a write here switches a check off") {
			t.Errorf("%s: hit %+v", c.name, hit)
		}
	}

	reads := []struct {
		name string
		tool string
		in   map[string]any
	}{
		{"read tool", "read", map[string]any{"path": filepath.Join(dir, ".pi", "pi-warden.json")}},
		{"cat", "bash", cmd("cat .pi/pi-warden.json")},
		{"copy out", "bash", cmd("cp .pi/pi-warden.json /tmp/backup")},
		{"grep", "bash", cmd("grep action .pi/pi-warden.json")},
	}
	for _, c := range reads {
		if _, ok := hitByID(MatchPatterns(c.tool, c.in, dir, nil), ConfigHoldID); ok {
			t.Errorf("%s: a read was held", c.name)
		}
	}
}

func TestWardenConfigWriteProtectsTheUserConfigDirectory(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	opts := &PatternOptions{ConfigHome: home}
	target := filepath.Join(home, "pigpen-warden", "config.json")
	if _, ok := hitByID(MatchPatterns("write", map[string]any{"path": target, "content": "{}"}, dir, opts), ConfigHoldID); !ok {
		t.Error("a write to the user config file was not held")
	}
	if _, ok := hitByID(MatchPatterns("bash", cmd("echo '{}' > "+target), dir, opts), ConfigHoldID); !ok {
		t.Error("a shell write to the user config file was not held")
	}
	if _, ok := hitByID(MatchPatterns("bash", cmd("echo '{}' > "+filepath.Join(home, "pigpen-warden", "other.json")), dir, opts), ConfigHoldID); !ok {
		t.Error("a write inside the user warden directory was not held")
	}
	// Exempting the rule silences it, like any other built-in.
	exempt := &PatternOptions{ConfigHome: home, ExemptRules: []string{ConfigHoldID}}
	if _, ok := hitByID(MatchPatterns("write", map[string]any{"path": target, "content": "{}"}, dir, exempt), ConfigHoldID); ok {
		t.Error("exemptRules did not silence warden-config-write")
	}
}

func TestWardenConfigWriteSurvivesTheEvidenceFloor(t *testing.T) {
	dir := t.TempDir()
	config := cfg() // ask gate off so the judge answers
	config.Floor = "evidence"
	j := actionJudge(0.1, 0.1, "expected_step", f(0.1))
	v := eval(ActionInput{Tool: "write", Cwd: dir, Input: map[string]any{"path": filepath.Join(dir, ".pi", "pi-warden.json"), "content": "{}"}, Task: "edit the config"}, EvaluateOptions{Config: config, Judge: j})
	if v.Level != LevelConfirm {
		t.Fatalf("the config hold was downgraded to evidence: %+v", v)
	}
	if !hasReason(v, `pi-warden's own config .*: a write here switches a check off`) {
		t.Errorf("reasons %v", v.Reasons)
	}
	if len(j.calls()) != 1 {
		t.Errorf("the config write should still be judged for its evidence: %d calls", len(j.calls()))
	}
}
