package powerline_footer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests the port adds: behavior the original's tests do not pin and the render states cannot reach.

func TestMightChangeGitBranch(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git checkout main": true, "git switch -c x": true, "git branch -d old": true, "git branch -M new": true, "git merge dev": true,
		"git rebase main": true, "git pull": true, "git reset --hard": true, "git worktree add x": true, "git stash pop": true, "git stash apply": true,
		"git status": false, "git branch": false, "git stash": false, "echo git checkout": true, "ls": false, "gitcheckout": false,
	} {
		eq(t, mightChangeGitBranch(cmd), want, cmd)
	}
}

func TestParseGitStatusOutput(t *testing.T) {
	st, un, ut := parseGitStatusOutput(" M a\nM  b\nMM c\n?? d\n?? e\nA  f\n D g\nUU h\n\n")
	eq(t, [3]int{st, un, ut}, [3]int{4, 4, 2}, "staged, unstaged, untracked")
	st, un, ut = parseGitStatusOutput("")
	eq(t, [3]int{st, un, ut}, [3]int{0, 0, 0}, "empty")
}

func TestAgentDirEdges(t *testing.T) {
	home, _ := pathEnv(t)
	eq(t, normalizeAgentDirPath("~x"), "~x", "a tilde that is not the home directory stays")
	eq(t, normalizeAgentDirPath("  /abs/path  "), "/abs/path", "trimmed")
	// The primary sessions dir may itself be the legacy one: it is then listed once.
	setenv(t, "PI_CODING_AGENT_DIR", s(filepath.Join(home, ".pi")))
	os.MkdirAll(filepath.Join(home, ".pi", "sessions"), 0o755)
	eq(t, getAgentSessionDirs(), []string{filepath.Join(home, ".pi", "sessions")}, "no duplicate")
}

func TestJSONOrderAndText(t *testing.T) {
	v := js(t, `{"b":1,"2":"x","a":[],"1":{},"c":"q\"\\\n\u0001é\u2028"}`)
	want := "{\n  \"1\": {},\n  \"2\": \"x\",\n  \"b\": 1,\n  \"a\": [],\n  \"c\": \"q\\\"\\\\\\n\\u0001é\u2028\"\n}"
	eq(t, marshalJSON(v, "  "), want, "pretty, index keys first, JSON.stringify escapes")
	eq(t, marshalJSON(js(t, `{"a":[1,2.5,{"b":null}],"c":true}`), ""), `{"a":[1,2.5,{"b":null}],"c":true}`, "compact")
	eq(t, marshalJSON(js(t, `[]`), "  "), "[]", "empty array")
	eq(t, marshalJSON(js(t, `{}`), "  "), "{}", "empty object")
	// A repeated key keeps its first position and takes the last value.
	eq(t, marshalJSON(js(t, `{"a":1,"b":2,"a":3}`), ""), `{"a":3,"b":2}`, "duplicate key")
	_, err := parseJSON([]byte(`{"a":1} x`))
	eq(t, err != nil, true, "trailing data")
}

func TestDetachedProviderFallsBackToGit(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, jo(t, `{"branch":"topic"}`))
	invalidateGitBranch()
	eq(t, sv(getCurrentBranch(s("detached"), dir)), "topic", "a provider that says detached is not trusted")
	invalidateGitBranch()
	eq(t, sv(getCurrentBranch(s("external"), dir)), "external", "a provider branch is used as is")
}

// A git that answers `symbolic-ref` after 400 ms, which is what a host under load does to the original's 200 ms limit. With the
// tests' raised limit the branch is still found; with the original's (set here) it falls back to a short SHA marked detached.
func TestSlowSymbolicRefStillFindsTheBranchWithinTheTestTimeout(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = symbolic-ref ]; then sleep 0.4; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	makeRepo(t, dir, jo(t, `{"branch":"topic"}`))

	invalidateGitBranch()
	eq(t, sv(getCurrentBranch(nil, dir)), "topic", "a slow git within the test limit")

	t.Cleanup(func() { gitBranchTimeout = time.Minute })
	gitBranchTimeout = originalGitTimeouts[0]
	invalidateGitBranch()
	got := sv(getCurrentBranch(nil, dir))
	if !strings.HasSuffix(got, " (detached)") {
		t.Fatalf("with the original's 200 ms limit a 400 ms symbolic-ref must fall back to a detached short SHA, got %q", got)
	}
}

func TestGitPollingModes(t *testing.T) {
	dir := t.TempDir()
	makeRepo(t, dir, jo(t, `{"branch":"main","staged":1,"unstaged":1,"untracked":1}`))
	invalidateGitStatus()
	invalidateGitBranch()
	full := getGitStatus(nil, "full", dir, nil)
	eq(t, [3]int{full.Staged, full.Unstaged, full.Untracked}, [3]int{1, 1, 1}, "full")
	branchOnly := getGitStatus(nil, "branch", dir, nil)
	eq(t, [3]int{branchOnly.Staged, branchOnly.Unstaged, branchOnly.Untracked}, [3]int{0, 0, 0}, "branch mode has no counts")
	eq(t, sv(branchOnly.Branch), "main", "branch mode reads the branch")
	off := getGitStatus(s("given"), "off", dir, nil)
	eq(t, sv(off.Branch), "given", "off mode uses the provider only")
}

func TestStatusHostNameStrip(t *testing.T) {
	// A host named www.github.com or ssh.github.com is github (the sub-domain rule covers both).
	for remote, want := range map[string]string{"https://www.github.com/o/r": "github", "git@ssh.github.com:o/r.git": "github", "https://notgithub.com/o/r": "other", "https://github.com.evil.example/o/r": "other"} {
		got := detectGitHost(&remote)
		eq(t, sv(got), want, remote)
	}
}

func TestMergeSettingsKeepsBaseKeys(t *testing.T) {
	merged := mergeSettings(jo(t, `{"a":{"x":1,"y":2},"b":1}`), jo(t, `{"a":{"y":3},"c":2}`))
	eq(t, marshalJSON(merged, ""), `{"a":{"x":1,"y":3},"b":1,"c":2}`, "deep merge, project wins")
	merged = mergeSettings(jo(t, `{"a":{"x":1}}`), jo(t, `{"a":5}`))
	eq(t, marshalJSON(merged, ""), `{"a":5}`, "a scalar replaces an object")
}

func TestKRWHasNoDecimals(t *testing.T) {
	setCurrencyRatesForTest(map[string]float64{"KRW": 1300, "JPY": 150})
	t.Cleanup(resetCurrencyRatesForTest)
	eq(t, formatUsdCost(1.234, "KRW"), "₩1604", "krw")
	eq(t, formatUsdCost(1, "JPY"), "¥150", "jpy")
	eq(t, formatUsdCost(1, "GBP"), "-- GBP", "no rate")
	eq(t, formatUsdCost(1, ""), "$1.00", "default usd")
}

func TestJSToFixedTies(t *testing.T) {
	for _, c := range []struct {
		x    float64
		d    int
		want string
	}{{2.5, 0, "3"}, {0.5, 0, "1"}, {1.45, 1, "1.4"}, {1.005, 2, "1.00"}, {123.456, 1, "123.5"}, {0, 2, "0.00"}, {999.95, 1, "1000.0"}, {0.0004, 3, "0.000"}} {
		eq(t, jsToFixed(c.x, c.d), c.want, jsNumber(c.x))
	}
	eq(t, jsRound(2.5), 3.0, "round half up")
	eq(t, jsRound(-2.5), -2.0, "round half toward +inf")
}

func TestGitSegmentWithoutABranch(t *testing.T) {
	withNerdFonts(t, "0")
	c := newCtx(segmentOptions{}, func(c *segmentContext) { c.Git = gitStatus{Staged: 1, Untracked: 2} })
	eq(t, stripAnsi(renderSegment("git", c).Content), "+1 ?2", "indicators alone")
	eq(t, renderSegment("git", newCtx(segmentOptions{})), renderedSegment{}, "nothing to show")
}

// A host that asks git only when the git segment is on the bar: no other layout may spawn it.
func TestGitIsNotRunWhenTheSegmentIsAbsent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	setenv(t, "PATH", s(bin+":"+os.Getenv("PATH")))
	home, agent := pathEnv(t)
	_ = home
	setenv(t, "PI_CODING_AGENT_DIR", &agent)
	os.MkdirAll(agent, 0o755)
	os.WriteFile(filepath.Join(agent, "settings.json"), []byte(`{"powerline":{"layout":{"left":["model","path"]}}}`), 0o644)
	st := jo(t, `{"model":{"id":"m","name":"M"}}`)
	h := &scriptedHost{st: st, cwd: dir, model: &modelInfo{ID: "m", Name: "M"}, thinking: "off", theme: plainTheme{}, branch: &fakeBranch{}}
	p := newPowerline(h)
	p.sessionStart("startup")
	p.renderTop(100)
	if _, err := os.Stat(log); err == nil {
		t.Errorf("git was spawned although no git segment is on the bar")
	}
}

func layoutRig(t *testing.T, settings string, statuses []statusEntry) (*powerline, *scriptedHost) {
	t.Helper()
	home, cwd := t.TempDir(), t.TempDir()
	agent := filepath.Join(home, "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	setenv(t, "HOME", &home)
	setenv(t, "USERPROFILE", nil)
	setenv(t, "PI_CODING_AGENT_DIR", &agent)
	setenv(t, "POWERLINE_NERD_FONTS", s("0"))
	oldClock := clock
	clock = func() int64 { return 1767000000000 }
	t.Cleanup(func() { clock = oldClock })
	h := &scriptedHost{
		st: jo(t, `{}`), cwd: cwd, thinking: "off", theme: plainTheme{}, statuses: statuses,
		model:  &modelInfo{ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", Provider: "anthropic", Reasoning: true, ContextWindow: 200000},
		branch: &fakeBranch{},
	}
	p := newPowerline(h)
	p.sessionStart("startup")
	return p, h
}

func plainLines(rows []string) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = stripAnsi(row)
	}
	return out
}

func TestSecondaryOverflowWrapAndDrop(t *testing.T) {
	statuses := []statusEntry{{"alpha", "alpha-one"}, {"wide", "this-status-is-far-too-wide"}, {"bravo", "bravo-two"}, {"charlie", "charlie-3"}}
	settings := `{"powerline":{"welcome":false,"layout":{"left":["model"],"right":[],"secondary":["custom:alpha","custom:wide","custom:bravo","custom:charlie"]},"customItems":[{"id":"alpha"},{"id":"wide"},{"id":"bravo"},{"id":"charlie"}]}}`
	visible := func(rows []string) []string {
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = strings.TrimSpace(stripAnsi(row))
		}
		return out
	}
	p, _ := layoutRig(t, settings, statuses)
	eq(t, visible(p.renderFooter(16)), []string{"alpha-one"}, "drop default")
	p2, _ := layoutRig(t, strings.Replace(settings, `"welcome":false`, `"welcome":false,"secondaryOverflow":"drop"`, 1), statuses)
	eq(t, visible(p2.renderFooter(16)), []string{"alpha-one"}, "explicit drop")
	p3, _ := layoutRig(t, strings.Replace(settings, `"welcome":false`, `"welcome":false,"secondaryOverflow":"wrap"`, 1), statuses)
	eq(t, visible(p3.renderFooter(16)), []string{"alpha-one", "bravo-two", "charlie-3"}, "wrap skips the too-wide segment")
	eq(t, len(p3.renderFooter(200)), 0, "no overflow renders no footer rows")
}

func TestOuterPaddingAppliesToPrimaryAndWrappedRows(t *testing.T) {
	statuses := []statusEntry{{"a", "\x1b[31m界e\u0301\x1b[0m"}, {"b", "bbb"}, {"c", "ccc"}}
	template := func(padding string) string {
		pad := ""
		if padding != "" {
			pad = `"padding":` + padding + `,`
		}
		return `{"powerline":{"welcome":false,` + pad + `"secondaryOverflow":"wrap","separator":"pipe","layout":{"left":["custom:a"],"right":["custom:b"],"secondary":["custom:c"]},"customItems":[{"id":"a","selfColorize":true},{"id":"b","selfColorize":true},{"id":"c","selfColorize":true}]}}`
	}
	render := func(t *testing.T, padding string) (primary, secondary [][]string) {
		p, _ := layoutRig(t, template(padding), statuses)
		for width := 0; width <= 40; width++ {
			primary = append(primary, plainLines(p.renderTop(width)))
			secondary = append(secondary, plainLines(p.renderFooter(width)))
		}
		return
	}
	defaultsPrimary, _ := render(t, "")
	explicitPrimary, _ := render(t, "1")
	eq(t, explicitPrimary, defaultsPrimary, "explicit one preserves default bytes and layout")
	eq(t, defaultsPrimary[40], []string{" 界e\u0301 | bbb | ccc "}, "default primary at full width")
	for _, padding := range []int{0, 2, 8} {
		primary, secondary := render(t, fmt.Sprintf("%d", padding))
		pad := strings.Repeat(" ", padding)
		for width := range primary {
			for _, row := range append(append([]string{}, primary[width]...), secondary[width]...) {
				if visibleWidth(row) > width {
					t.Errorf("padding %d width %d: row %q exceeds the width", padding, width, row)
				}
				text := row
				if len(text)-len(strings.TrimLeft(text, " ")) != padding || len(text)-len(strings.TrimRight(text, " ")) != padding {
					t.Errorf("padding %d width %d: row %q has the wrong outer padding", padding, width, row)
				}
			}
		}
		exact := 3 + 2*padding
		eq(t, primary[exact], []string{pad + "界e\u0301" + pad}, "exact primary")
		eq(t, secondary[exact], []string{pad + "bbb" + pad, pad + "ccc" + pad}, "exact secondary")
		eq(t, len(primary[2+2*padding])+len(secondary[2+2*padding]), 0, "nothing fits")
		if padding == 0 {
			eq(t, primary[9], []string{"界e\u0301 | bbb"}, "zero padding recovers both edge cells")
			eq(t, defaultsPrimary[9], []string{" 界e\u0301 "}, "default at width 9")
		}
	}
}

func TestInvalidLayoutSettingsWarnInOrder(t *testing.T) {
	settings := `{"powerline":{"welcome":false,"placement":"sideways","secondaryOverflow":"scroll","workingIndicatorPlacement":"below"}}`
	_, h := layoutRig(t, settings, nil)
	eq(t, h.notes, [][2]string{
		{"warning", "Ignoring invalid powerline placement: \"sideways\""},
		{"warning", "Ignoring invalid powerline secondaryOverflow: \"scroll\""},
		{"warning", "Ignoring invalid powerline workingIndicatorPlacement: \"below\""},
	}, "warnings")
}

func TestSessionStartCleansPreviousState(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	agent := filepath.Join(home, "agent")
	os.MkdirAll(agent, 0o755)
	os.WriteFile(filepath.Join(agent, "settings.json"), []byte(`{"powerline":{"welcome":false}}`), 0o644)
	setenv(t, "HOME", &home)
	setenv(t, "USERPROFILE", nil)
	setenv(t, "PI_CODING_AGENT_DIR", &agent)
	setenv(t, "POWERLINE_NERD_FONTS", s("0"))
	fb := &fakeBranch{leaf: "same", branch: []map[string]any{assistantEvent(makeUsage(10, 5), "stop")}}
	h := &scriptedHost{st: jo(t, `{}`), cwd: cwd, thinking: "off", theme: plainTheme{}, branch: fb}
	p := newPowerline(h)
	p.sessionStart("startup")
	p.refresh()
	eq(t, p.base.Usage.Input, 10.0, "first session")
	// Same leaf and same provider, new branch contents: only clearing session state picks the new session up.
	fb.branch = []map[string]any{assistantEvent(makeUsage(20, 7), "stop")}
	p.isStreaming, p.liveUsage, p.compacting, p.currentThinking = true, map[string]any{"input": 1.0}, true, "high"
	p.sessionStart("new")
	eq(t, p.isStreaming || p.liveUsage != nil || p.compacting, false, "streaming state cleared")
	eq(t, p.currentThinking, "off", "thinking re-read for the new session")
	eq(t, p.frame.Load() == nil, true, "published frame cleared")
	p.refresh()
	eq(t, p.base.Usage.Input, 20.0, "new session totals")
	p.cleanSessionState()
	eq(t, p.base == nil && p.frame.Load() == nil && p.currentThinking == nil, true, "frame, snapshot and thinking cleared")
}
