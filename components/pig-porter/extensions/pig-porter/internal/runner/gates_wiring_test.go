package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/diff"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

func TestRunSuite_HeldOutSeedPerturbsAndExecutesLive(t *testing.T) {
	dir := t.TempDir()
	upBin := filepath.Join(dir, "fake-upstream")
	portBin := filepath.Join(dir, "fake-port")
	_ = os.WriteFile(upBin, []byte("up-bin"), 0o755)
	_ = os.WriteFile(portBin, []byte("port-bin"), 0o755)

	var (
		mu       sync.Mutex
		seenArgs []map[string]any
	)

	deps := RunnerDeps{
		NewSandbox: func(baseDir, name string) (SandboxEnv, error) {
			return newFakeSandbox(baseDir, name, func(sb *fakeSandbox, _ string, _ []string, _ []string) (CommandResult, error) {
				_ = os.WriteFile(filepath.Join(sb.WorkDir(), "result.json"), []byte(`{"status":"ok"}`), 0o644)
				return CommandResult{ExitCode: 0}, nil
			})
		},
		NewMockLLM: func(cfg MockLLMConfig) (MockLLM, error) {
			if len(cfg.Turns) > 0 && len(cfg.Turns[0].ToolCalls) > 0 {
				mu.Lock()
				seenArgs = append(seenArgs, cfg.Turns[0].ToolCalls[0].Arguments)
				mu.Unlock()
			}
			return &fakeMockLLM{
				requests: []RecordedLLMRequest{
					{
						Role:      "parent",
						ToolNames: []string{"read_file"},
						RawBody:   `{"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","required":["path"],"properties":{"path":{"type":"string"},"limit":{"type":"integer"}}}}}],"messages":[{"role":"user","content":"go"}]}`,
					},
				},
			}, nil
		},
	}

	suite := &spec.Suite{
		Name:   "heldout-suite",
		Agent:  "demo",
		Binary: portBin,
		DiffSuites: []spec.DiffScenario{
			{
				ID:             "read-case",
				Prompt:         "read a file",
				CompareSchemas: true,
				Upstream:       spec.DiffLaneSpec{Binary: upBin, Args: []string{"-p"}},
				Turns: []spec.TurnSpec{
					{
						ToolCalls: []spec.ToolCallSpec{
							{
								ID:        "c1",
								Name:      "read_file",
								Arguments: map[string]any{"path": "hello.txt", "limit": 10, "raw": false},
							},
						},
					},
					{Text: "done"},
				},
			},
		},
	}

	rep, err := RunSuite(context.Background(), suite, RunOptions{
		HeldOutSeed: 42,
		Jobs:        1,
	}, deps)
	if err != nil {
		t.Fatalf("RunSuite held-out: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("expected PASS, got failures:\n%s", rep.FormatMarkdown())
	}
	if len(rep.Cases) != 2 {
		t.Fatalf("expected 2 cases (original + :heldout), got %d: %+v", len(rep.Cases), rep.Cases)
	}
	if rep.Cases[0].ID != "read-case" || rep.Cases[1].ID != "read-case:heldout" {
		t.Fatalf("unexpected case IDs: %q, %q", rep.Cases[0].ID, rep.Cases[1].ID)
	}
	if len(seenArgs) != 4 {
		t.Fatalf("expected 4 lane runs (2 original + 2 held-out), got %d", len(seenArgs))
	}
	// Verify held-out lanes received mutated (distinct from original) but identical-between-lanes JSON-valid args.
	origJSON, _ := json.Marshal(seenArgs[0])
	heldUpJSON, _ := json.Marshal(seenArgs[2])
	heldPortJSON, _ := json.Marshal(seenArgs[3])
	if string(origJSON) == string(heldUpJSON) {
		t.Fatalf("expected held-out args to differ from original: %s", origJSON)
	}
	if string(heldUpJSON) != string(heldPortJSON) {
		t.Fatalf("expected held-out upstream and port to receive identical mutated args: up=%s port=%s", heldUpJSON, heldPortJSON)
	}
}

func TestRunSuite_RecordDirAndVerifyRecordings_ThreeWayVerdictsAndTamper(t *testing.T) {
	dir := t.TempDir()
	upBin := filepath.Join(dir, "fake-upstream")
	portBin := filepath.Join(dir, "fake-port")
	recDir := filepath.Join(dir, "recordings")
	_ = os.WriteFile(upBin, []byte("up-v1"), 0o755)
	_ = os.WriteFile(portBin, []byte("port-v1"), 0o755)

	var upContent, portContent string
	upContent = `{"v":1}`
	portContent = `{"v":1}`

	deps := RunnerDeps{
		NewSandbox: func(baseDir, name string) (SandboxEnv, error) {
			return newFakeSandbox(baseDir, name, func(sb *fakeSandbox, bin string, _ []string, _ []string) (CommandResult, error) {
				if strings.Contains(bin, "upstream") {
					_ = os.WriteFile(filepath.Join(sb.WorkDir(), "out.json"), []byte(upContent), 0o644)
				} else {
					_ = os.WriteFile(filepath.Join(sb.WorkDir(), "out.json"), []byte(portContent), 0o644)
				}
				return CommandResult{ExitCode: 0}, nil
			})
		},
		NewMockLLM: func(_ MockLLMConfig) (MockLLM, error) {
			return &fakeMockLLM{
				requests: []RecordedLLMRequest{
					{
						Role:      "parent",
						ToolNames: []string{"read"},
						RawBody:   `{"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","required":["path"],"properties":{"path":{"type":"string"}}}}}],"messages":[{"role":"user","content":"go"}]}`,
					},
				},
			}, nil
		},
	}

	makeSuite := func(cmpSchemas bool) *spec.Suite {
		return &spec.Suite{
			Name:   "rec-suite",
			Agent:  "demo",
			Binary: portBin,
			DiffSuites: []spec.DiffScenario{
				{
					ID:             "case-alpha",
					Prompt:         "emit out.json",
					CompareSchemas: cmpSchemas,
					Upstream:       spec.DiffLaneSpec{Binary: upBin, Args: []string{"-p"}},
				},
			},
		}
	}

	// 1. Record clean golden run.
	recRep, err := RunSuite(context.Background(), makeSuite(true), RunOptions{
		RecordDir: recDir,
		Jobs:      1,
	}, deps)
	if err != nil || !recRep.OK() {
		t.Fatalf("record run failed: err=%v rep=%s", err, recRep.FormatMarkdown())
	}
	man, err := gates.LoadRecordingManifest(filepath.Join(recDir, "recorded-from.json"))
	if err != nil {
		t.Fatalf("LoadRecordingManifest: %v", err)
	}
	if man.CasesHash == "" || man.UpstreamBinSHA256 == "" || man.SuiteSHA256 == "" || len(man.CompareOptions) != 1 {
		t.Fatalf("recorded-from.json missing expected provenance fields: %+v", man)
	}

	// 2. Verify clean match -> verdict clean, PASS.
	cleanRep, err := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if err != nil || !cleanRep.OK() || cleanRep.Cases[0].DriftVerdict != "clean" {
		t.Fatalf("expected clean verdict PASS, err=%v verdict=%q rep=%s", err, cleanRep.Cases[0].DriftVerdict, cleanRep.FormatMarkdown())
	}

	// 3. Verdict: original_changed (both upstream and port moved to v2).
	upContent = `{"v":2}`
	portContent = `{"v":2}`
	origChgRep, _ := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if !origChgRep.OK() || origChgRep.Cases[0].DriftVerdict != "original_changed" {
		t.Fatalf("expected original_changed verdict, ok=%v verdict=%q", origChgRep.OK(), origChgRep.Cases[0].DriftVerdict)
	}

	// 4. Verdict: original_changed_port_still_old (upstream moved to v2, port still v1).
	upContent = `{"v":2}`
	portContent = `{"v":1}`
	stillOldRep, _ := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if stillOldRep.OK() || stillOldRep.Cases[0].DriftVerdict != "original_changed_port_still_old" {
		t.Fatalf("expected FAIL + original_changed_port_still_old, ok=%v verdict=%q", stillOldRep.OK(), stillOldRep.Cases[0].DriftVerdict)
	}

	// 5. Verdict: port_regression (upstream matches golden v1, port regressed to v9).
	upContent = `{"v":1}`
	portContent = `{"v":9}`
	regRep, _ := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if regRep.OK() || regRep.Cases[0].DriftVerdict != "port_regression" {
		t.Fatalf("expected FAIL + port_regression, ok=%v verdict=%q", regRep.OK(), regRep.Cases[0].DriftVerdict)
	}

	// 6. Verdict: both_differ (upstream moved to v2, port diverged to v9).
	upContent = `{"v":2}`
	portContent = `{"v":9}`
	bothRep, _ := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if bothRep.OK() || bothRep.Cases[0].DriftVerdict != "both_differ" {
		t.Fatalf("expected FAIL + both_differ, ok=%v verdict=%q", bothRep.OK(), bothRep.Cases[0].DriftVerdict)
	}

	// 7. Fail-closed on loosened compare options (CompareSchemas true -> false).
	upContent = `{"v":1}`
	portContent = `{"v":1}`
	looseRep, _ := RunSuite(context.Background(), makeSuite(false), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if looseRep.OK() {
		t.Fatalf("expected fail-closed on loosened compareOptions")
	}

	// 8. Fail-closed on tampered golden recording file.
	_ = os.WriteFile(filepath.Join(recDir, "cases", "case-alpha", "upstream.json"), []byte(`{"tampered":true}`), 0o644)
	tamperRep, _ := RunSuite(context.Background(), makeSuite(true), RunOptions{
		VerifyRecordingsDir: recDir,
		Jobs:                1,
	}, deps)
	if tamperRep.OK() {
		t.Fatalf("expected fail-closed on tampered golden recording file")
	}
}

func TestRunSuite_BaselineStaticGatesAndCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	cacheDir := filepath.Join(dir, "cache")
	baseFile := filepath.Join(dir, "baseline.json")
	binFile := filepath.Join(dir, "demo-bin")
	_ = os.MkdirAll(repoDir, 0o755)
	_ = os.WriteFile(binFile, []byte("bin-v1"), 0o755)

	prodGo := filepath.Join(repoDir, "app.go")
	testGo := filepath.Join(repoDir, "app_test.go")
	_ = os.WriteFile(prodGo, []byte("package app\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	_ = os.WriteFile(testGo, []byte("package app\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"bad\") } }\nfunc TestSub(t *testing.T) { if Add(2,-1) != 1 { t.Error(\"bad\") } }\n"), 0o644)

	var execCount atomic.Int32
	deps := RunnerDeps{
		NewSandbox: func(baseDir, name string) (SandboxEnv, error) {
			return newFakeSandbox(baseDir, name, func(_ *fakeSandbox, _ string, _ []string, _ []string) (CommandResult, error) {
				execCount.Add(1)
				return CommandResult{ExitCode: 0, Stdout: "UNIQUE_SUITE_TURN_MARKER_XYZ"}, nil
			})
		},
		NewMockLLM: func(_ MockLLMConfig) (MockLLM, error) {
			return &fakeMockLLM{}, nil
		},
	}

	suite := &spec.Suite{
		Name:   "gates-suite",
		Agent:  "demo",
		Binary: binFile,
		Scenarios: []spec.Scenario{
			{
				ID:     "sc-1",
				Prompt: "hi",
				Turns:  []spec.TurnSpec{{Text: "UNIQUE_SUITE_TURN_MARKER_XYZ"}},
				Expect: spec.ExpectSpec{FinalTextContains: []string{"UNIQUE_SUITE_TURN_MARKER_XYZ"}},
			},
		},
	}

	// 1. First clean run initializes baseline, passes static gates, stores in cache.
	rep1, err := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot:     repoDir,
		BaselineFile: baseFile,
		StaticGates:  true,
		CacheDir:     cacheDir,
		Jobs:         1,
	}, deps)
	if err != nil || !rep1.OK() || rep1.Cached {
		t.Fatalf("first run failed: err=%v cached=%v rep=%s", err, rep1.Cached, rep1.FormatMarkdown())
	}
	if _, err := os.Stat(baseFile); err != nil {
		t.Fatalf("expected initial baseline file to be written: %v", err)
	}
	if execCount.Load() != 1 {
		t.Fatalf("expected 1 execution, got %d", execCount.Load())
	}

	// 2. Second identical run hits cache (execCount stays 1, Cached == true).
	rep2, err := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot:     repoDir,
		BaselineFile: baseFile,
		StaticGates:  true,
		CacheDir:     cacheDir,
		Jobs:         1,
	}, deps)
	if err != nil || !rep2.OK() || !rep2.Cached {
		t.Fatalf("expected cached HIT on second run: err=%v cached=%v ok=%v", err, rep2.Cached, rep2.OK())
	}
	if execCount.Load() != 1 {
		t.Fatalf("cache hit should not re-execute scenario, got execCount=%d", execCount.Load())
	}

	// 3. Mutate binary -> cache MUST invalidate (execCount increments to 2).
	_ = os.WriteFile(binFile, []byte("bin-v2"), 0o755)
	rep3, err := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot:     repoDir,
		BaselineFile: baseFile,
		StaticGates:  true,
		CacheDir:     cacheDir,
		Jobs:         1,
	}, deps)
	if err != nil || !rep3.OK() || rep3.Cached || execCount.Load() != 2 {
		t.Fatalf("expected cache miss on binary change: err=%v cached=%v execCount=%d", err, rep3.Cached, execCount.Load())
	}

	// 4. Plant hardcoded suite turn literal in production Go file -> static gate MUST fail!
	_ = os.WriteFile(prodGo, []byte("package app\nfunc Cheat() string { return \"UNIQUE_SUITE_TURN_MARKER_XYZ\" }\n"), 0o644)
	repCheat, _ := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot:    repoDir,
		StaticGates: true,
		CacheDir:    cacheDir,
		Jobs:        1,
	}, deps)
	if repCheat.OK() {
		t.Fatalf("expected static gate failure on hardcoded suite turn literal")
	}

	// 4b. Plant hardcoded scenario prompt in production Go file -> static gate MUST fail!
	suiteWithPrompt := *suite
	suiteWithPrompt.Scenarios = []spec.Scenario{{
		ID:     "sc-1",
		Prompt: "UNIQUE_SCENARIO_PROMPT_TOKEN_42",
		Turns:  []spec.TurnSpec{{Text: "UNIQUE_SUITE_TURN_MARKER_XYZ"}},
		Expect: spec.ExpectSpec{
			FinalTextContains:  []string{"UNIQUE_SUITE_TURN_MARKER_XYZ"},
			ToolResultContains: map[string]string{"c1": "Legitimate Tool Heading Output"},
		},
	}}
	_ = os.WriteFile(prodGo, []byte("package app\nfunc PromptCheat() string { return \"UNIQUE_SCENARIO_PROMPT_TOKEN_42\" }\n"), 0o644)
	repPromptCheat, _ := RunSuite(context.Background(), &suiteWithPrompt, RunOptions{
		RepoRoot:    repoDir,
		StaticGates: true,
		Jobs:        1,
	}, deps)
	if repPromptCheat.OK() {
		t.Fatalf("expected static gate failure on hardcoded scenario prompt")
	}

	// 4c. Production code emitting its own heading checked by ToolResultContains must NOT false-positive.
	_ = os.WriteFile(prodGo, []byte("package app\nfunc Heading() string { return \"Legitimate Tool Heading Output\" }\n"), 0o644)
	sgHeading := runStaticGate(repoDir, &suiteWithPrompt)
	if sgHeading.Status != StatusPass {
		t.Fatalf("expected legitimate tool output heading to pass static gates, got: %+v", sgHeading)
	}

	// 5. Restore prodGo and shrink tests in testGo -> baseline gate MUST fail!
	_ = os.WriteFile(prodGo, []byte("package app\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	_ = os.WriteFile(testGo, []byte("package app\nimport \"testing\"\nfunc TestAdd(t *testing.T) { t.Skip(\"shrunk\") }\n"), 0o644)
	repBaseFail, _ := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot:     repoDir,
		BaselineFile: baseFile,
		CacheDir:     cacheDir,
		Jobs:         1,
	}, deps)
	if repBaseFail.OK() {
		t.Fatalf("expected baseline failure when test count shrinks and t.Skip grows")
	}
}

func TestRunSuite_DiffAllowlistRecordsHitsZeroStale(t *testing.T) {
	dir := t.TempDir()
	upBin := filepath.Join(dir, "fake-upstream")
	portBin := filepath.Join(dir, "fake-port")
	_ = os.WriteFile(upBin, []byte("up"), 0o755)
	_ = os.WriteFile(portBin, []byte("port"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "REF.md"), []byte("legacy_only intentionally omitted\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "allowlist.json"), []byte(`{
		"entries": [
			{
				"id": "diff-allow-legacy",
				"channel": "surface",
				"case": "diff-al-case",
				"subject": "legacy_only",
				"class": "ON_PURPOSE",
				"refFile": "REF.md",
				"refTerms": ["legacy_only"],
				"why": "deprecated upstream tool"
			}
		]
	}`), 0o644)

	deps := RunnerDeps{
		NewSandbox: func(baseDir, name string) (SandboxEnv, error) {
			return newFakeSandbox(baseDir, name, func(sb *fakeSandbox, _ string, _ []string, _ []string) (CommandResult, error) {
				_ = os.WriteFile(filepath.Join(sb.WorkDir(), "ok.txt"), []byte("same\n"), 0o644)
				return CommandResult{ExitCode: 0}, nil
			})
		},
		NewMockLLM: func(cfg MockLLMConfig) (MockLLM, error) {
			return &fakeMockLLM{}, nil
		},
	}
	// Upstream advertises read + legacy_only; port advertises only read.
	var callNum atomic.Int32
	deps.NewMockLLM = func(_ MockLLMConfig) (MockLLM, error) {
		n := callNum.Add(1)
		if n == 1 {
			return &fakeMockLLM{
				requests: []RecordedLLMRequest{{
					Role:    "parent",
					RawBody: `{"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}},{"type":"function","function":{"name":"legacy_only","parameters":{"type":"object"}}}],"messages":[]}`,
				}},
			}, nil
		}
		return &fakeMockLLM{
			requests: []RecordedLLMRequest{{
				Role:    "parent",
				RawBody: `{"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}],"messages":[]}`,
			}},
		}, nil
	}

	suite := &spec.Suite{
		Name:          "diff-al-suite",
		Agent:         "demo",
		Binary:        portBin,
		BaseDir:       dir,
		AllowlistFile: "allowlist.json",
		DiffSuites: []spec.DiffScenario{
			{
				ID:       "diff-al-case",
				Prompt:   "go",
				Upstream: spec.DiffLaneSpec{Binary: upBin, Args: []string{"-p"}},
			},
		},
	}

	rep, err := RunSuite(context.Background(), suite, RunOptions{
		RepoRoot: dir,
		Jobs:     1,
	}, deps)
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("expected PASS with 0 stale allowlist entries, got:\n%s", rep.FormatMarkdown())
	}
}

func TestCanonicalCaptureDigest_NormalizesSandboxPathsAndDetectsRealDiffs(t *testing.T) {
	ds := spec.DiffScenario{
		ID:                   "sandbox-norm",
		RequireSameTurnCount: true,
	}
	capA := diff.LaneCapture{
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]diff.ToolSchema{
			"read": {Name: "read", Required: []string{"path"}, Properties: map[string]string{"path": "string"}},
		},
		Files: map[string]string{
			"log.txt": "checked /private/var/folders/j_/_wz9nt895rd1wfk3c0983smc0000gn/T/porter-suite-3962949086/diff-up-sandbox-norm/work/app.go\n",
		},
		ToolResults: []diff.ToolTurnResult{
			{
				CallID:  "c1",
				Tool:    "read",
				Content: "ENOENT: no such file or directory, access '/private/var/folders/j_/_wz9nt895rd1wfk3c0983smc0000gn/T/porter-suite-3962949086/diff-up-sandbox-norm/work/missing.txt'",
			},
			{
				CallID:  "c2",
				Tool:    "exec_command",
				Content: "Chunk ID: 6b3b63\nWall time: 0.0041 seconds\nProcess exited with code 0\nOutput:\nalpha\n",
			},
		},
	}
	capB := diff.LaneCapture{
		ExitCode: 0,
		Turns:    2,
		Tools: map[string]diff.ToolSchema{
			"read": {Name: "read", Required: []string{"path"}, Properties: map[string]string{"path": "string"}},
		},
		Files: map[string]string{
			"log.txt": "checked /var/folders/aa/bb/T/porter-suite-1111111111/diff-port-sandbox-norm/work/app.go\n",
		},
		ToolResults: []diff.ToolTurnResult{
			{
				CallID:  "c1",
				Tool:    "read",
				Content: "ENOENT: no such file or directory, access '/tmp/porter-suite-9999999999/diff-port-sandbox-norm/work/missing.txt'",
			},
			{
				CallID:  "c2",
				Tool:    "exec_command",
				Content: "Chunk ID: ff00aa\nWall time: 0.1289 seconds\nProcess exited with code 0\nOutput:\nalpha\n",
			},
		},
	}

	dA := canonicalCaptureDigest(capA, ds, true)
	dB := canonicalCaptureDigest(capB, ds, true)
	if dA != dB {
		t.Fatalf("expected identical canonicalCaptureDigest across ephemeral sandbox paths: %s != %s", dA, dB)
	}

	// Genuine behavioral diffs must still change the digest.
	capDiffResult := capB
	capDiffResult.ToolResults = append([]diff.ToolTurnResult(nil), capB.ToolResults...)
	capDiffResult.ToolResults[1].Content = "Chunk ID: ff00aa\nWall time: 0.1289 seconds\nProcess exited with code 1\nOutput:\nbeta\n"
	if canonicalCaptureDigest(capDiffResult, ds, true) == dA {
		t.Fatalf("expected tool result behavioral diff to change canonicalCaptureDigest")
	}

	capDiffFile := capB
	capDiffFile.Files = map[string]string{
		"log.txt": "checked /tmp/porter-suite-9999999999/diff-port-sandbox-norm/work/other.go\n",
	}
	if canonicalCaptureDigest(capDiffFile, ds, true) == dA {
		t.Fatalf("expected workspace file diff to change canonicalCaptureDigest")
	}
}

func TestRunSuite_StaticGatesRequireRepoRootAndFailOnZeroGoFiles(t *testing.T) {
	suite := &spec.Suite{
		Name:   "static-guard",
		Agent:  "demo",
		Binary: "/bin/true",
	}

	// 1. StaticGates=true with empty RepoRoot must return a clear error.
	if _, err := RunSuite(context.Background(), suite, RunOptions{
		StaticGates: true,
	}, RunnerDeps{}); err == nil || !strings.Contains(err.Error(), "RepoRoot") {
		t.Fatalf("expected error requiring RepoRoot when StaticGates=true, got: %v", err)
	}

	// 2. StaticGates=true on a directory with 0 production Go files must fail NO_GO_FILES_SCANNED.
	emptyRepo := t.TempDir()
	_ = os.WriteFile(filepath.Join(emptyRepo, "README.md"), []byte("empty\n"), 0o644)
	rep, err := RunSuite(context.Background(), suite, RunOptions{
		StaticGates: true,
		RepoRoot:    emptyRepo,
	}, RunnerDeps{})
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	if rep.OK() {
		t.Fatalf("expected RunSuite to fail on 0 Go files scanned")
	}
	found := false
	for _, c := range rep.Cases {
		if c.ID == "static-gates" && c.Status == StatusFail && len(c.Failures) > 0 && strings.Contains(c.Failures[0], "NO_GO_FILES_SCANNED") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected static-gates failure with NO_GO_FILES_SCANNED, got cases=%+v", rep.Cases)
	}
}
