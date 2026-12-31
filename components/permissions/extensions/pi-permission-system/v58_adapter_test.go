package pi_permission_system_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdapterAutoApproveFlagAndCommand(t *testing.T) {
	r := rigWith(t, `{"permission":{"*":"allow","bash":{"*":"ask"}}}`, "bash")
	r.flags = map[string]any{"auto-approve": true}
	r.h.Fire("session_start", map[string]any{})
	st := r.uiCalls("ui.setStatus")
	eq(t, st[0]["text"], "auto-approve", "the launch flag shows the auto-approve indicator")
	blocked, _ := r.toolCall("bash", map[string]any{"command": "git push"})
	eq(t, blocked, false, "an asking command is auto-approved without a prompt")
	eq(t, len(selects(r)), 0, "no dialog under auto-approve")

	// The command turns it off and recalls the dialog; it also turns it back on.
	eq(t, r.h.Command("permission-system:auto-approve", "off"), "", "auto-approve off")
	st = r.uiCalls("ui.setStatus")
	eq(t, st[len(st)-1]["text"], "", "the status clears")
	r.selectAnswer = nil
	blocked, _ = r.toolCall("bash", map[string]any{"command": "git push"})
	eq(t, blocked, true, "without auto-approve the ask reaches the dismissed dialog")
	eq(t, len(selects(r)), 1, "one dialog")
	eq(t, r.h.Command("permission-system:auto-approve", "on"), "", "auto-approve on")
	st = r.uiCalls("ui.setStatus")
	eq(t, st[len(st)-1]["text"], "auto-approve", "the status returns")
	blocked, _ = r.toolCall("bash", map[string]any{"command": "git push"})
	eq(t, blocked, false, "auto-approve answers again")

	// A deny still denies under auto-approve.
	d := rigWith(t, `{"permission":{"*":"allow","bash":{"*":"ask","rm *":"deny"}}}`, "bash")
	d.flags = map[string]any{"auto-approve": true}
	d.h.Fire("session_start", map[string]any{})
	blocked, reason := d.toolCall("bash", map[string]any{"command": "rm x"})
	eq(t, blocked, true, "a deny stands")
	eq(t, reason, "[pi-permission-system] Denied by policy: 'bash' (rule 'rm *').", "deny text")

	// The bare command and status/help arguments use the upstream messages.
	eq(t, r.h.Command("permission-system:auto-approve", "status"), "", "status command")
	n := r.uiCalls("ui.notify")
	found := false
	for _, c := range n {
		if strings.Contains(c["message"].(string), "auto-approve: ") && strings.Contains(c["message"].(string), "own (command)") {
			found = true
		}
	}
	eq(t, found, true, "the command reports its active scopes")
}

func TestAdapterPromptTimeout(t *testing.T) {
	r := rigWith(t, `{"permission":{"*":"allow","demo":"ask"},"promptTimeoutMs":20}`, "bash")
	r.selectDelay = 40 * time.Millisecond
	r.h.Fire("session_start", map[string]any{})
	started := time.Now()
	blocked, reason := r.toolCall("demo", nil)
	eq(t, blocked, true, "an unanswered prompt denies")
	if time.Since(started) < 20*time.Millisecond {
		t.Errorf("the dialog did not wait for its timeout: %v", time.Since(started))
	}
	eq(t, reason, "[pi-permission-system] Nobody answered the approval prompt for this 'demo' call (rule '*') within 0.02s.", "unanswered denial names the window")
	calls := selects(r)
	if len(calls) != 1 {
		t.Fatalf("want one dialog, got %d", len(calls))
	}
	opts, _ := calls[0]["opts"].(map[string]any)
	eq(t, opts["timeout"], float64(20), "the dialog carries the configured timeout")

	// Without promptTimeoutMs the dialog is untimed.
	q := rigWith(t, `{"permission":{"*":"allow","demo":"ask"}}`, "bash")
	q.h.Fire("session_start", map[string]any{})
	q.toolCall("demo", nil)
	qc := selects(q)
	if len(qc) != 1 {
		t.Fatalf("want one dialog, got %d", len(qc))
	}
	if opts, ok := qc[0]["opts"].(map[string]any); ok {
		if _, has := opts["timeout"]; has {
			t.Errorf("an unconfigured timeout must not arm the dialog: %#v", opts)
		}
	}
}

func TestAdapterSelfProtection(t *testing.T) {
	r := rigWith(t, `{"permission":{"*":"allow"}}`, "read", "bash", "edit", "write")
	r.h.Fire("session_start", map[string]any{})
	cwd := r.h.opts.Cwd
	globalConfig := filepath.Join(agentDirForTest, "extensions", "pi-permission-system", "config.json")
	projectConfig := filepath.Join(cwd, ".pi", "extensions", "pi-permission-system", "config.json")
	projectAgents := filepath.Join(cwd, ".pi", "agents", "reviewer.md")
	for _, path := range []string{globalConfig, projectConfig, projectAgents} {
		blocked, _ := r.toolCall("edit", map[string]any{"path": path})
		eq(t, blocked, true, "editing a policy file asks (and the dismissed dialog denies): "+path)
	}
	// No "for this session" option is offered on a self-protected ask.
	calls := selects(r)
	eq(t, len(calls), 3, "three self-protected dialogs")
	eq(t, len(calls[0]["options"].([]any)), 3, "approve, deny, deny with a reason — no session grant")
	// An ordinary edit is allowed.
	blocked, _ := r.toolCall("edit", map[string]any{"path": filepath.Join(cwd, "src", "x.ts")})
	eq(t, blocked, false, "an ordinary edit runs")
	// A read of the policy file is not a protected write.
	blocked, _ = r.toolCall("read", map[string]any{"path": globalConfig})
	eq(t, blocked, false, "reading a policy file is allowed")
	// Approving once lets that call through, but the next protected call asks again.
	r.selectAnswer = "Approve"
	blocked, _ = r.toolCall("edit", map[string]any{"path": globalConfig})
	eq(t, blocked, false, "a human approval allows the protected edit")
	before := len(selects(r))
	blocked, _ = r.toolCall("edit", map[string]any{"path": globalConfig})
	eq(t, blocked, false, "approved again")
	eq(t, len(selects(r)), before+1, "every protected edit asks")

	// Launches of pi with a relaxing or extension-disabling flag require confirmation.
	r.selectAnswer = nil
	for _, cmd := range []string{"pi --auto-approve -p hi", "pi --unrestricted -p hi", "pi --no-extensions -p hi", "sudo pi --auto-approve -p hi"} {
		blocked, _ = r.toolCall("bash", map[string]any{"command": cmd})
		eq(t, blocked, true, "relaxed launch asks: "+cmd)
	}
	blocked, _ = r.toolCall("bash", map[string]any{"command": "pi -p hi"})
	eq(t, blocked, false, "an ordinary pi launch runs")
	// Writing a policy file through bash asks; reading it does not.
	blocked, _ = r.toolCall("bash", map[string]any{"command": "echo hi > " + globalConfig})
	eq(t, blocked, true, "a bash write to a policy file asks")
	blocked, _ = r.toolCall("bash", map[string]any{"command": "cat " + globalConfig})
	eq(t, blocked, false, "a bash read of a policy file is allowed")

	// Auto-approve never answers a self-protected ask, while it answers an ordinary ask.
	a := rigWith(t, `{"permission":{"*":"allow","bash":{"*":"ask"}}}`, "bash", "edit")
	a.flags = map[string]any{"auto-approve": true}
	a.h.Fire("session_start", map[string]any{})
	blocked, _ = a.toolCall("bash", map[string]any{"command": "git push"})
	eq(t, blocked, false, "auto-approve answers an ordinary ask")
	aGlobal := filepath.Join(agentDirForTest, "extensions", "pi-permission-system", "config.json")
	blocked, _ = a.toolCall("edit", map[string]any{"path": aGlobal})
	eq(t, blocked, true, "auto-approve does not answer a self-protected ask")
}

func TestAdapterSkillRuleEditedMidRun(t *testing.T) {
	r := rigWith(t, `{"permission":{"*":"allow","path":"allow","external_directory":"allow","read":"allow","skill":{"*":"allow"}}}`, "read")
	cwd := r.h.opts.Cwd
	skillFile := filepath.Join(cwd, "skills", "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.h.Fire("session_start", map[string]any{})
	prompt := "<available_skills><skill><name>demo</name><description>d</description><location>" + skillFile + "</location></skill></available_skills>"
	r.h.Fire("before_agent_start", map[string]any{"systemPrompt": prompt, "systemPromptOptions": map[string]any{}})
	blocked, _ := r.toolCall("read", map[string]any{"path": skillFile})
	eq(t, blocked, false, "allowed by the initial skill rule")
	if err := os.WriteFile(configPath(), []byte(`{"permission":{"*":"allow","path":"allow","external_directory":"allow","read":"allow","skill":{"*":"allow","demo":"deny"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	blocked, reason := r.toolCall("read", map[string]any{"path": skillFile})
	eq(t, blocked, true, "the edited skill rule decides the next read")
	eq(t, strings.Contains(reason, "Denied by policy: 'skill' (rule 'demo')"), true, "deny names the skill rule: "+reason)
}
