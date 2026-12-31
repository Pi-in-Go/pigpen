package pi_goal_x

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func TestGoal039SettingsLookProfilesAndExtensibility(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "project")
	_ = os.MkdirAll(filepath.Join(cwd, ".pi"), 0o755)
	globalPath := filepath.Join(dir, "global.json")
	settingsWrite(t, globalPath, `{
		"profile": "fast",
		"profiles": {"fast": {"model": "pm", "maxIdleTurns": 2, "dashboard": {"style": "plain", "times": false}}},
		"dashboard": {"colors": {"accent": "#ff0000", "muted": "green"}, "markers": {"done": "X"}},
		"sinks": {"jsonl": "log.jsonl"},
		"schedule": {"quietHours": "22:00-07:00", "pauseAtBudgetPercent": 80},
		"verify": ["go test ./..."],
		"hooks": {"goal_completed": "echo done"},
		"texts": {"hello": "world"},
		"instructions": {"goal": "extra"}
	}`)
	settingsWrite(t, filepath.Join(cwd, ".pi", "pi-goal-x-settings.json"), `{"profile":"fast","dashboard":{"colors":{"muted":"blue"},"maxTaskRows":3}}`)
	invalidateGoalSettingsCache()
	defer invalidateGoalSettingsCache()
	env := map[string]string{"PI_GOAL_GLOBAL_SETTINGS_FILE": globalPath}
	v := loadGoalSettings(cwd, env)
	eq(t, v.profile, "fast", "profile")
	eq(t, v.model, "pm", "profile model")
	eq(t, v.maxIdleTurns, 2.0, "profile maxIdleTurns")
	eq(t, v.dashboard.style, "plain", "profile dashboard style")
	if v.dashboard.times == nil || *v.dashboard.times {
		t.Errorf("profile times should be false: %v", v.dashboard.times)
	}
	if v.dashboard.maxTaskRows == nil || *v.dashboard.maxTaskRows != 3 {
		t.Errorf("project maxTaskRows: %v", v.dashboard.maxTaskRows)
	}
	eq(t, v.dashboard.colors["accent"], "#ff0000", "global color")
	eq(t, v.dashboard.colors["muted"], "blue", "project color wins key by key")
	eq(t, v.dashboard.markers["done"], "X", "marker")
	eq(t, v.schedule.quietHours, "22:00-07:00", "quietHours")
	eq(t, v.schedule.pauseAtBudgetPercent, 80.0, "pauseAtBudgetPercent")
	eq(t, len(v.verify), 1, "verify")
	eq(t, v.sinks.jsonl, "log.jsonl", "jsonl sink")
	eq(t, v.hooks["goal_completed"], "echo done", "hook")
	eq(t, v.texts["hello"], "world", "text override")
	eq(t, v.instructions.goal, "extra", "instruction")

	// Validation diagnostics for the new keys.
	_, diags := parseSettingsLayer(settingsPJ(t, `{"dashboard":{"maxTaskRows":101,"style":"fancy","colors":{"nope":"red"}},"schedule":{"quietHours":"25:00-07:00","pauseAtBudgetPercent":100},"sinks":{"webhook":"ftp://x"},"profiles":{"Bad":{"model":"m"},"ok":{"keybindings":{}}}}`), settingsScopeGlobal, "f.json")
	wantPaths := []string{"dashboard.maxTaskRows", "dashboard.style", "dashboard.colors", "schedule.quietHours", "schedule.pauseAtBudgetPercent", "sinks.webhook", "profiles.Bad", "profiles.ok.keybindings"}
	for _, path := range wantPaths {
		found := false
		for _, d := range diags {
			if d.settingPath == path {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no diagnostic for %s: %+v", path, diags)
		}
	}
	// hooks and sinks are global-only.
	_, diags = parseSettingsLayer(settingsPJ(t, `{"hooks":{"goal_paused":"x"},"sinks":{"jsonl":"a"}}`), settingsScopeProject, "p.json")
	if len(diags) != 2 {
		t.Errorf("expected two global-only diagnostics, got %+v", diags)
	}
}

func TestGoal039DefaultsAndPromptContextUsage(t *testing.T) {
	dir := t.TempDir()
	if v := loadGoalSettings(dir, map[string]string{"PI_GOAL_GLOBAL_SETTINGS_FILE": filepath.Join(dir, "none.json")}); v.showContextUsage || v.maxIdleTurns != 4 || v.draftStyle != "ask" || v.idleContinuationBackoff {
		t.Errorf("defaults: showContextUsage=%v maxIdleTurns=%v draftStyle=%q backoff=%v", v.showContextUsage, v.maxIdleTurns, v.draftStyle, v.idleContinuationBackoff)
	}
	g := createGoal("Obj", true, false, false, 1)
	usage := &goalContextUsage{tokens: fptr(10), contextWindow: 100}
	off := goalPromptParts(g, &goalSettings{showAutonomousRuns: true}, usage)
	if strings.Contains(off.counters, "Context snapshot:") {
		t.Errorf("context usage must be off by default: %q", off.counters)
	}
	on := goalPromptParts(g, &goalSettings{showAutonomousRuns: true, showContextUsage: true}, usage)
	if !strings.Contains(on.counters, "Context snapshot: 10/100 tokens (10%)") {
		t.Errorf("showContextUsage true must include context line: %q", on.counters)
	}
}

func TestGoal039VerifyCommandTrustAndRun(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	contract := "Do it.\nVerification contract: tests pass. Verify command: `npm test`"
	if got := extractVerifyCommand(contract); got != "npm test" {
		t.Errorf("extractVerifyCommand = %q", got)
	}
	if isVerifyCommandTrusted(dir, "npm test") {
		t.Error("a fresh command must not be trusted")
	}
	trustVerifyCommands(dir, []string{"npm test"})
	if !isVerifyCommandTrusted(dir, "npm test") {
		t.Error("trusted command not remembered")
	}
	if isVerifyCommandTrusted(filepath.Join(dir, "other"), "npm test") {
		t.Error("trust is per project")
	}
	ok := runVerifyCommand(dir, "printf hello", time.Second, nil)
	if !ok.ok || !strings.Contains(ok.output, "hello") {
		t.Errorf("passing command: %+v", ok)
	}
	fail := runVerifyCommand(dir, "exit 3", time.Second, nil)
	if fail.ok || fail.exitCode == nil || *fail.exitCode != 3 {
		t.Errorf("failing command: %+v", fail)
	}
	timeout := runVerifyCommand(dir, "sleep 5", 80*time.Millisecond, nil)
	if timeout.ok || !timeout.timedOut {
		t.Errorf("timed out command: %+v", timeout)
	}
	c := &core{}
	if c.cancelVerifyCommand() {
		t.Error("nothing to cancel")
	}
}

func TestGoal039TemplatesAndDraftStyle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	cwd := filepath.Join(dir, "project")
	tplDir := filepath.Join(cwd, ".pi", "goal-templates")
	_ = os.MkdirAll(tplDir, 0o755)
	_ = os.WriteFile(filepath.Join(tplDir, "bugfix.md"), []byte("---\ndescription: Fix a bug\n---\nReproduce, fix, verify.\n"), 0o644)
	tpls := listTemplates(cwd)
	if len(tpls) != 1 || tpls["bugfix"].description != "Fix a bug" || !strings.Contains(tpls["bugfix"].body, "Reproduce, fix, verify.") {
		t.Fatalf("templates = %+v", tpls)
	}
	c := newCore(&fakeHost{cwd: cwd, noUI: true})
	topic, template, ok := c.chooseTemplate("#bugfix login fails")
	if !ok || topic != "login fails" || !strings.Contains(template, "Reproduce, fix, verify.") {
		t.Errorf("chooseTemplate = %q %q %v", topic, template, ok)
	}
	// #123 is not a template: the text stays the topic.
	if topic, template, ok := c.chooseTemplate("#123 fix it"); !ok || topic != "#123 fix it" || template != "" {
		t.Errorf("#name fallback = %q %q %v", topic, template, ok)
	}
	prompt := goalDraftingPrompt("ship it", "goal", "propose")
	if !strings.Contains(prompt, "Do not interview the user") {
		t.Errorf("propose style prompt:\n%s", prompt)
	}
	// goal_question is a legacy alias of goal_questionnaire and accepts the questions form.
	c.draft = &activeGoalDraft{mode: "goal"}
	out, err := c.draftQuestionAliasTool(map[string]any{"questions": []any{map[string]any{"id": "q", "question": "Which?", "options": []any{"a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	text := ""
	if r, ok := out.(sdk.ToolResult); ok {
		text = r.Content
	} else if s, ok := out.(string); ok {
		text = s
	}
	if !strings.Contains(text, "questionnaire") {
		t.Errorf("goal_question alias did not route to questionnaire: %s", text)
	}
}

func TestGoal039DashboardLook(t *testing.T) {
	yes, no := true, false
	model := &goalDashboardModel{
		title:  "Test goal",
		status: dashboardGoalStatus{code: dashRunning, label: "In progress", footerLabel: "running"},
		taskTree: []dashboardTaskNode{
			{id: "done", title: "Finished work", status: "complete"},
			{id: "now", title: "Current work", status: "pending", isCurrent: true},
		},
		currentTask: &dashboardCurrentTask{id: "now", title: "Current work"},
	}
	dash := goalDashboardSettings{style: "plain", hideCompleted: &yes, markers: map[string]string{"current": ">>"}, colors: map[string]string{"accent": "#00ff00"}}
	theme := lookThemeFor(plainThemeT{}, dash)
	lines := renderCompactDashboard(model, theme, 80, goalCompactOptions{})
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "╭") || strings.Contains(joined, "│") {
		t.Errorf("plain style drew box borders:\n%s", joined)
	}
	if strings.Contains(joined, "Finished work") {
		t.Errorf("hideCompleted kept a finished task:\n%s", joined)
	}
	if !strings.Contains(joined, ">>") {
		t.Errorf("custom marker not used:\n%s", joined)
	}
	zero := 0.0
	zeroDash := goalDashboardSettings{maxTaskRows: &zero}
	zeroJoined := strings.Join(renderCompactDashboard(model, lookThemeFor(plainThemeT{}, zeroDash), 80, goalCompactOptions{}), "\n")
	if strings.Contains(zeroJoined, "Finished work") || strings.Contains(zeroJoined, "Tasks") {
		t.Errorf("maxTaskRows 0 should hide the task list:\n%s", zeroJoined)
	}
	if !strings.Contains(zeroJoined, "Current work") {
		t.Errorf("maxTaskRows 0 must keep the current task:\n%s", zeroJoined)
	}
	lineDash := goalDashboardSettings{mode: "line"}
	lineLines := renderCompactDashboard(model, lookThemeFor(plainThemeT{}, lineDash), 80, goalCompactOptions{})
	if len(lineLines) != 1 || !strings.Contains(lineLines[0], "running") {
		t.Errorf("line mode: %v", lineLines)
	}
	// times false hides the task time column; true shows it.
	secs := 65.0
	timed := &goalDashboardModel{title: "T", status: dashboardGoalStatus{code: dashRunning, footerLabel: "running"},
		taskTree: []dashboardTaskNode{{id: "t1", title: "Timed", status: "pending", seconds: &secs}}}
	off := goalDashboardSettings{times: &no}
	if out := strings.Join(renderCompactDashboard(timed, lookThemeFor(plainThemeT{}, off), 80, goalCompactOptions{}), "\n"); strings.Contains(out, "1m05s") {
		t.Errorf("times false kept the time column:\n%s", out)
	}
	on := goalDashboardSettings{times: &yes}
	if out := strings.Join(renderCompactDashboard(timed, lookThemeFor(plainThemeT{}, on), 80, goalCompactOptions{}), "\n"); !strings.Contains(out, "1m05s") {
		t.Errorf("times true lacked the time column:\n%s", out)
	}
}

func TestGoal039SchedulerRulesAndIdleState(t *testing.T) {
	base := int64(1_000_000)
	p := nextIdlePacing(nil, false, base)
	if p == nil {
		t.Fatal("first idle pacing nil")
	}
	if runs, _ := p.num("runs"); runs != 1 {
		t.Errorf("runs = %v", runs)
	}
	if nextAt, _ := p.num("nextAt"); int64(nextAt) != base {
		t.Errorf("first delay should be 0, nextAt=%v", nextAt)
	}
	wantDelays := []int64{30000, 60000, 120000, 240000, 300000, 300000}
	for i, want := range wantDelays {
		p = nextIdlePacing(p, false, base)
		nextAt, _ := p.num("nextAt")
		if int64(nextAt)-base != want {
			t.Fatalf("step %d delay = %d, want %d", i+2, int64(nextAt)-base, want)
		}
	}
	if nextIdlePacing(p, true, base) != nil {
		t.Error("progress resets idle pacing")
	}
	sch := newObject()
	sch.set("idle", p)
	if d := idleDelayMs(sch, base); d > 0 {
		// idleDelay only applies to a ready/ready state.
		t.Errorf("non-ready state idle delay = %d", d)
	}
	// normalizeGoalScheduler accepts valid idle pacing and rejects corrupt values.
	g := createGoal("Obj", true, false, false, base)
	schObj := newGoalScheduler("s")
	schObj.set("phase", "ready")
	d := newObject()
	d.set("kind", "ready")
	d.set("purpose", "ready")
	schObj.set("decision", d)
	schObj.set("idle", p)
	g.set("scheduler", normalizeGoalScheduler(schObj))
	if g.obj("scheduler").obj("idle") == nil {
		t.Error("valid idle state was rejected")
	}
	bad := schObj.clone()
	badIdle := newObject()
	badIdle.set("runs", 7.0)
	badIdle.set("nextAt", 1.0)
	bad.set("idle", badIdle)
	if _, ok := normalizeGoalScheduler(bad).(*jsObject); !ok {
		t.Fatal("invalid scheduler should normalize to interrupted")
	}
	if gstr(normalizeGoalScheduler(bad).(*jsObject), "phase") != "interrupted" {
		t.Error("corrupt idle pacing must invalidate the scheduler")
	}
	// quiet hours: a window spanning the current local time is quiet.
	hour := time.UnixMilli(base).Local().Hour()
	from := (hour + 23) % 24
	to := (hour + 2) % 24
	rule := pad2(int64(from)) + ":00-" + pad2(int64(to)) + ":00"
	if quietDelayMs(rule, base) <= 0 {
		t.Errorf("quiet hours %s should hold at hour %d", rule, hour)
	}
	// A window that does not include now is not quiet.
	rule2 := pad2(int64((hour+2)%24)) + ":00-" + pad2(int64((hour+4)%24)) + ":00"
	if quietDelayMs(rule2, base) != 0 {
		t.Errorf("quiet hours %s should not hold at hour %d", rule2, hour)
	}
	// Midnight wrap-around window (23:00-02:00) explicitly checked across hours.
	loc := time.Local
	if d := quietDelayMs("23:00-02:00", time.Date(2026, 6, 1, 23, 30, 0, 0, loc).UnixMilli()); d <= 0 {
		t.Errorf("wrap-around 23:00-02:00 should hold at 23:30, got %d", d)
	}
	if d := quietDelayMs("23:00-02:00", time.Date(2026, 6, 2, 0, 30, 0, 0, loc).UnixMilli()); d <= 0 {
		t.Errorf("wrap-around 23:00-02:00 should hold at 00:30, got %d", d)
	}
	if d := quietDelayMs("23:00-02:00", time.Date(2026, 6, 2, 12, 0, 0, 0, loc).UnixMilli()); d != 0 {
		t.Errorf("wrap-around 23:00-02:00 should not hold at 12:00, got %d", d)
	}
}

func TestGoal039CacheStatsAndRequestTrace(t *testing.T) {
	stats := &goalCacheStats{}
	usage := func(read, input float64) *jsObject {
		o := newObject()
		o.set("cacheRead", read)
		o.set("input", input)
		o.set("cacheWrite", 0.0)
		return o
	}
	if w := stats.record(usage(9000, 1000), "g1"); w != "" {
		t.Errorf("good hit warned: %q", w)
	}
	if w := stats.record(usage(100, 9900), "g1"); w != "" {
		t.Errorf("first miss warned: %q", w)
	}
	if w := stats.record(usage(100, 9900), "g1"); !strings.Contains(w, "Prompt cache hits fell to 1%") {
		t.Errorf("second miss should warn: %q", w)
	}
	if pct, prompt, read := stats.lastMiss(); pct != 1 || prompt != 10000 || read != 100 {
		t.Errorf("lastMiss = %v %v %v", pct, prompt, read)
	}
	if !strings.Contains(stats.line(), "Prompt cache this session:") {
		t.Errorf("line = %q", stats.line())
	}
	trace := newGoalRequestTrace()
	payload := func(system string, count int) *jsObject {
		o := newObject()
		o.set("system", system)
		msgs := []any{}
		for range count {
			msgs = append(msgs, map[string]any{"role": "user", "content": "hi"})
		}
		o.set("messages", msgs)
		return o
	}
	trace.observe("s", jo(t, `{"system":"a","messages":[{"role":"user","content":"hi"}]}`))
	trace.observe("s", jo(t, `{"system":"a","messages":[{"role":"user","content":"hi"}]}`))
	if note := trace.note(); !strings.Contains(note, "unchanged") {
		t.Errorf("unchanged trace note = %q", note)
	}
	trace.observe("s", jo(t, `{"system":"b","messages":[{"role":"user","content":"hi"}]}`))
	if note := trace.note(); !strings.Contains(note, "the system prompt changed") {
		t.Errorf("changed trace note = %q", note)
	}
	_ = payload
}

func TestGoal039OutboundSinks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	var received string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		received = string(b)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	jsonl := filepath.Join(dir, "events.jsonl")
	settings := goalSettings{sinks: goalSinkSettings{jsonl: jsonl, webhook: srv.URL}}
	o := newGoalOutbound(&core{}, dir)
	event := ledgerEvent("goal_paused", "goalId", "g1", "reason", "test", "at", nowIso())
	o.deliver([]*jsObject{event}, false, settings)
	o.waitOutbound(2 * time.Second)
	data, err := os.ReadFile(jsonl)
	if err != nil {
		t.Fatalf("jsonl sink: %v", err)
	}
	if !strings.Contains(string(data), `"type":"goal_paused"`) || !strings.Contains(string(data), `"v":1`) {
		t.Errorf("jsonl content = %s", data)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(received), &body); err != nil {
		t.Fatalf("webhook body %q: %v", received, err)
	}
	if body["v"] != float64(1) || body["project"] != dir {
		t.Errorf("webhook envelope = %v", body)
	}
}

func TestGoal039GoalQuestionAliasAndShowContextDefault(t *testing.T) {
	// file-marked alias check: both tool names remain registered.
	names := allRegisteredGoalTools
	hasQ, hasQQ := false, false
	for _, n := range names {
		if n == "goal_question" {
			hasQ = true
		}
		if n == "goal_questionnaire" {
			hasQQ = true
		}
	}
	if !hasQ || !hasQQ {
		t.Errorf("both goal_question and goal_questionnaire must stay registered: %v", names)
	}
}
