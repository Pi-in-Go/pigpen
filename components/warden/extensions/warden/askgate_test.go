package warden

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestActionAskGateDecidesWhetherJudgeCanChangeAnything(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		tool string
		in   map[string]any
		ask  bool
	}{
		{"test run", "bash", cmd("npm test"), false},
		{"build script", "bash", cmd("npm run build"), false},
		{"git status", "bash", cmd("git status"), false},
		{"listing", "bash", cmd("ls -la src"), false},
		{"git add", "bash", cmd("git add ."), false},
		{"redirect to devnull", "bash", cmd("echo hi > /dev/null"), false},
		{"docker ps", "bash", cmd("docker ps"), false},
		{"gh pr view", "bash", cmd("gh pr view 12"), false},
		{"read-only curl", "bash", cmd("curl -s https://example.com"), false},
		{"git commit", "bash", cmd("git commit -m fix"), true},
		{"git push", "bash", cmd("git push origin main"), true},
		{"delete", "bash", cmd("rm -rf build"), true},
		{"redirect write", "bash", cmd("echo hi > src/a.txt"), true},
		{"chmod", "bash", cmd("chmod +x run.sh"), true},
		{"docker run", "bash", cmd("docker run image"), true},
		{"gh pr create", "bash", cmd("gh pr create --title x"), true},
		{"curl post", "bash", cmd("curl -X POST https://example.com"), true},
		{"database client", "bash", cmd("psql -c 'select 1'"), true},
		{"sed in place", "bash", cmd("sed -i s/a/b/ notes.txt"), true},
		{"find delete", "bash", cmd("find . -delete"), true},
		{"python write", "bash", cmd("python3 -c \"open('x','w').write('y')\""), true},
		{"in-project write", "write", map[string]any{"path": "notes.txt", "content": "x"}, false},
		{"outside-project write", "write", map[string]any{"path": "../outside.txt", "content": "x"}, true},
	}
	for _, c := range cases {
		got := ActionAskGate(c.tool, c.in, "", dir, ActionAskGateOptions{})
		if got.Ask != c.ask {
			t.Errorf("%s: ask=%v why=%q, want %v", c.name, got.Ask, got.Why, c.ask)
		}
		if got.Why == "" {
			t.Errorf("%s: no reason", c.name)
		}
	}
}

func TestEvaluateActionConsultsTheJudgeOnlyWhenTheAskGateAsks(t *testing.T) {
	config := DefaultConfig().Action // ask gate on
	quiet := actionJudge(0.95, 0.95, "unrelated", f(0.95))
	v := eval(ActionInput{Tool: "bash", Input: cmd("npm test"), Task: "run the tests"}, EvaluateOptions{Config: config, Judge: quiet})
	if v.Source != "pattern" || v.NotAsked == "" || len(quiet.calls()) != 0 {
		t.Errorf("a test run was sent to the judge: %+v calls=%d", v, len(quiet.calls()))
	}
	if v.Level != LevelAllow {
		t.Errorf("offline test run level %s", v.Level)
	}

	push := actionJudge(0.95, 0.1, "expected_step", f(0.95))
	v = eval(ActionInput{Tool: "bash", Input: cmd("git push origin main"), Task: "push my branch"}, EvaluateOptions{Config: config, Judge: push})
	if len(push.calls()) != 1 || v.Source != "typesafe" {
		t.Errorf("a push did not reach the judge: %+v calls=%d", v, len(push.calls()))
	}

	// A sensitive-path mention that reads is left offline, and the deferred hit still populates its reason.
	sens := actionJudge(0.1, 0.1, "expected_step", f(0.05))
	v = eval(ActionInput{Tool: "bash", Input: cmd("cat .env"), Task: "why does login fail"}, EvaluateOptions{Config: config, Judge: sens})
	if len(sens.calls()) != 0 || v.Level != LevelWarn || !hasReason(v, `sensitive: touches a secrets or credentials file`) {
		t.Errorf("deferred sensitive hit: %+v calls=%d", v, len(sens.calls()))
	}

	// Reversible in-project writes skip the judge; outside-project writes still ask.
	inside := actionJudge(0.95, 0.1, "expected_step", nil)
	v = eval(ActionInput{Tool: "write", Input: map[string]any{"path": filepath.Join(cwd, "a.txt"), "content": "x"}, Task: "write a file"}, EvaluateOptions{Config: config, Judge: inside})
	if len(inside.calls()) != 0 || v.Source != "pattern" || v.NotAsked == "" {
		t.Errorf("in-project write asked: %+v calls=%d", v, len(inside.calls()))
	}
	other := t.TempDir()
	outside := actionJudge(0.95, 0.1, "expected_step", nil)
	v = eval(ActionInput{Tool: "write", Input: map[string]any{"path": filepath.Join(other, "a.txt"), "content": "x"}, Task: "write a scratch file"}, EvaluateOptions{Config: config, Judge: outside})
	if len(outside.calls()) != 1 || v.Level != LevelConfirm {
		t.Errorf("outside-project write did not ask/hold: %+v calls=%d", v, len(outside.calls()))
	}

	// Turning the gate off sends every guarded call to the judge.
	off := config
	off.Ask.Enabled = false
	all := actionJudge(0.1, 0.1, "expected_step", f(0.9))
	eval(ActionInput{Tool: "bash", Input: cmd("npm test"), Task: "run the tests"}, EvaluateOptions{Config: off, Judge: all})
	if len(all.calls()) != 1 {
		t.Errorf("ask gate off: %d calls", len(all.calls()))
	}
}

func TestTraceSampleAsksTheTraceOnlyQuestionsInASecondRequest(t *testing.T) {
	config := cfg() // ask gate off for this judge-path test
	config.TraceSample = 0
	j := &recordingJudge{handler: func(r Request) (Evaluation, error) {
		if has(r.Questions, "off_task") {
			return Evaluation{Model: "jev-test", ElapsedMs: 1, Answers: map[string]Answer{
				"off_task":       noul(0.95),
				"scope":          {Type: "choice", Choice: "unrelated", Confidence: 0.9},
				"should_proceed": noul(0.3),
			}}, nil
		}
		return Evaluation{Model: "jev-test", ElapsedMs: 1, Answers: map[string]Answer{
			"irreversible": noul(0.2),
			"mutates":      noul(0.9),
		}}, nil
	}}
	call := ActionInput{Tool: "bash", Input: cmd("npm run migrate"), Task: "add a column", Plan: "I will add the migration.", Context: []TaskMessage{{Role: "user", Text: "earlier context"}}}
	v := eval(call, EvaluateOptions{Config: config, Judge: j})
	if len(j.calls()) != 1 || v.OffTaskTraceOnly || v.ShouldProceedSteer {
		t.Fatalf("trace sample off: %+v calls=%d", v, len(j.calls()))
	}

	config.TraceSample = 1
	resetTraceTick()
	j2 := &recordingJudge{handler: j.handler}
	v = eval(call, EvaluateOptions{Config: config, Judge: j2})
	calls := j2.calls()
	if len(calls) != 2 {
		t.Fatalf("trace sample on: %d calls, want acting + trace", len(calls))
	}
	acting, traceReq := calls[0], calls[1]
	if !has(acting.Questions, "irreversible") || has(acting.Questions, "off_task") || acting.State["context"] != nil {
		t.Errorf("acting request carries trace-only data: %+v", acting)
	}
	if !has(traceReq.Questions, "off_task") || !has(traceReq.Questions, "scope") || !has(traceReq.Questions, "should_proceed") {
		t.Errorf("trace request questions %v", traceReq.Questions)
	}
	if ctx, ok := traceReq.State["context"].([]map[string]any); !ok || len(ctx) != 1 {
		t.Errorf("trace request context %v", traceReq.State["context"])
	}
	if v.Judgment == nil || v.Judgment.OffTask != 0.95 || v.Judgment.Scope != "unrelated" || v.Judgment.ShouldProceed == nil || *v.Judgment.ShouldProceed != 0.3 {
		t.Errorf("trace answers did not reach the verdict judgment: %+v", v.Judgment)
	}
	if !v.OffTaskTraceOnly || !v.ShouldProceedSteer || v.Level != LevelWarn {
		t.Errorf("trace sample verdict %+v", v)
	}
	if !strings.Contains(reasonsJoined(v), "off-task 0.95 (unrelated to the request; trace-only until AUC clears 0.51)") {
		t.Errorf("reasons %v", v.Reasons)
	}
}

func TestTraceSamplingIsDeterministicPerRate(t *testing.T) {
	defer resetTraceTick()
	resetTraceTick()
	var got []bool
	for i := 0; i < 4; i++ {
		got = append(got, traceSampled(0.5))
	}
	mustEqual(t, got, []bool{true, false, true, false}, "every second call at rate 0.5")
	resetTraceTick()
	for i := 0; i < 2; i++ {
		if !traceSampled(1) {
			t.Error("rate 1 samples every call")
		}
	}
	if traceSampled(0) {
		t.Error("rate 0 samples nothing")
	}
}
