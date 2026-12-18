package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/allowlist"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/cache"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/tern"
)

// RunOptions controls suite filtering, artifact retention, and runtime overrides.
type RunOptions struct {
	// Binary overrides Suite.Binary (and PORTER_BIN).
	Binary string
	// SuitePath optionally records the on-disk suite JSON path for hashing/caching/recordings.
	SuitePath string
	// Only filters cases to run (matches case ID, "kind/id", or substring; comma-separated allowed).
	Only []string
	// SkipTern skips all TernSuites (recording them as skipped).
	SkipTern bool
	// SkipPTY skips all PTYSuites (recording them as skipped).
	SkipPTY bool
	// SkipDiff skips all DiffSuites (recording them as skipped).
	SkipDiff bool
	// Keep preserves sandbox directories on disk after the run for debugging.
	Keep bool
	// Jobs controls parallel case concurrency (0 = auto min(NumCPU, 4); 1 = strictly sequential).
	Jobs int
	// WorkRoot optionally overrides the root directory under which per-case sandboxes are created.
	WorkRoot string
	// RepoRoot is used when verifying Suite.AllowlistFile references, baselines, and static gates (defaults to Suite.BaseDir).
	RepoRoot string
	// HeldOutSeed, when non-zero, deterministically perturbs each DiffScenario with scripted tool calls
	// using gates.PerturbArgs and runs both upstream and port lanes live as `<id>:heldout`.
	HeldOutSeed int64
	// RecordDir, when non-empty, writes canonical LaneCapture snapshots and recorded-from.json after running DiffSuites.
	RecordDir string
	// VerifyRecordingsDir, when non-empty, verifies recorded-from.json integrity and runs 3-way drift classification.
	VerifyRecordingsDir string
	// BaselineFile, when non-empty, enforces monotonic Go test/assertion/skip baselines via gates.CheckBaseline.
	BaselineFile string
	// StaticGates, when true, runs gates.CheckStaticGates on RepoRoot (failing on stubs, fixture embeds, or hardcoded suite literals).
	StaticGates bool
	// CacheDir, when non-empty, enables content-addressed SuiteReport caching keyed on binary, upstream, suite, and repo digests.
	CacheDir string
}

// RunSuite executes all selected DropIn contracts, E2E scenarios, Tern visual suites,
// and optional allowlist reference verification, returning a complete SuiteReport.
func RunSuite(ctx context.Context, suite *spec.Suite, opts RunOptions, deps RunnerDeps) (*SuiteReport, error) {
	if suite == nil {
		return nil, errors.New("runner: suite is nil")
	}
	if opts.StaticGates && strings.TrimSpace(opts.RepoRoot) == "" {
		return nil, errors.New("runner: RepoRoot (--repo) is required when StaticGates (--static-gates) is enabled")
	}

	binary, binErr := resolveBinary(suite, opts)
	if binErr != nil {
		return nil, binErr
	}

	// Optional content-addressed incremental cache lookup (disabled when recording snapshots).
	var cacheStore *cache.Store
	var cacheKey string
	if strings.TrimSpace(opts.CacheDir) != "" && strings.TrimSpace(opts.RecordDir) == "" {
		cacheStore = cache.NewStore(opts.CacheDir)
		cacheKey = computeSuiteCacheKey(binary, suite, opts)
		if entry, ok := cacheStore.Lookup(cacheKey); ok {
			var cached SuiteReport
			if err := json.Unmarshal(entry.Payload, &cached); err == nil && cached.OK() {
				cached.Cached = true
				return &cached, nil
			}
		}
	}

	start := time.Now()
	report := &SuiteReport{
		Suite:             suite.Name,
		Agent:             suite.Agent,
		Binary:            binary,
		LeakCheckNotAvail: runtime.GOOS == "windows",
		Cases:             make([]CaseResult, 0, len(suite.DropIn)+len(suite.Scenarios)+len(suite.TernSuites)+len(suite.PTYSuites)+len(suite.DiffSuites)),
	}
	rootDir := opts.WorkRoot
	ownsRoot := false
	if rootDir == "" {
		var err error
		rootDir, err = os.MkdirTemp("", "porter-suite-*")
		if err != nil {
			return nil, fmt.Errorf("create suite work root: %w", err)
		}
		ownsRoot = true
	}
	defer func() {
		if ownsRoot && !opts.Keep {
			_ = os.RemoveAll(rootDir)
		}
	}()

	filters := normalizeFilters(opts.Only)

	// Optional allowlist reference verification + hit tracker for zero-stale enforcement.
	var alTracker *allowlist.Tracker
	if strings.TrimSpace(suite.AllowlistFile) != "" {
		alPath := suite.AllowlistFile
		if !filepath.IsAbs(alPath) && suite.BaseDir != "" {
			alPath = filepath.Join(suite.BaseDir, alPath)
		}
		if al, loadErr := allowlist.Load(alPath); loadErr == nil {
			alTracker = allowlist.NewTracker(al)
		} else if deps.VerifyAllowlist == nil || !errors.Is(loadErr, os.ErrNotExist) {
			alCase := CaseResult{
				ID:       "allowlist-load",
				Kind:     "allowlist",
				Status:   StatusFail,
				Failures: []string{loadErr.Error()},
			}
			report.AllowlistErrors = append(report.AllowlistErrors, loadErr.Error())
			recordCase(report, alCase)
		}

		if deps.VerifyAllowlist != nil {
			alStart := time.Now()
			repoRoot := opts.RepoRoot
			if repoRoot == "" {
				repoRoot = suite.BaseDir
			}
			violations, err := deps.VerifyAllowlist(alPath, repoRoot)
			alCase := CaseResult{
				ID:         "allowlist-refs",
				Kind:       "allowlist",
				Status:     StatusPass,
				DurationMs: time.Since(alStart).Milliseconds(),
			}
			if err != nil {
				alCase.Status = StatusFail
				alCase.Failures = append(alCase.Failures, err.Error())
				report.AllowlistErrors = append(report.AllowlistErrors, err.Error())
			}
			if len(violations) > 0 {
				alCase.Status = StatusFail
				alCase.Failures = append(alCase.Failures, violations...)
				report.AllowlistErrors = append(report.AllowlistErrors, violations...)
			}
			recordCase(report, alCase)
		}
	}

	// Collect all scheduled cases in deterministic report order, then execute them
	// through a bounded worker pool while preserving exact output ordering.
	type scheduledCase struct {
		run func() CaseResult
	}
	var scheduled []scheduledCase

	// 1. Drop-in coexistence contracts.
	for _, c := range suite.DropIn {
		if !matchesFilter("dropin", c.ID, filters) {
			continue
		}
		contract := c
		scheduled = append(scheduled, scheduledCase{
			run: func() CaseResult {
				return runDropInWithBaseDir(ctx, rootDir, opts.Keep, binary, suite, contract, deps)
			},
		})
	}

	// 2. Headless real-binary E2E scenarios.
	for _, sc := range suite.Scenarios {
		if !matchesFilter("e2e", sc.ID, filters) {
			continue
		}
		scenario := sc
		scheduled = append(scheduled, scheduledCase{
			run: func() CaseResult {
				return runScenarioWithBaseDir(ctx, rootDir, opts.Keep, binary, suite, scenario, deps)
			},
		})
	}

	// 3. Interactive Tern visual/DOM scenarios.
	for _, ts := range suite.TernSuites {
		if !matchesFilter("tern", ts.ID, filters) {
			continue
		}
		ternScenario := ts
		if opts.SkipTern {
			scheduled = append(scheduled, scheduledCase{
				run: func() CaseResult {
					return CaseResult{
						ID:          ternScenario.ID,
						Kind:        "tern",
						Description: ternScenario.Description,
						Status:      StatusSkip,
						SkipReason:  "skipped via --skip-tern",
					}
				},
			})
			continue
		}
		scheduled = append(scheduled, scheduledCase{
			run: func() CaseResult {
				return runTernScenario(ctx, rootDir, opts.Keep, binary, suite, ternScenario, deps)
			},
		})
	}

	// 4. Interactive POSIX PTY + VT100 cell-grid scenarios.
	for _, ps := range suite.PTYSuites {
		if !matchesFilter("pty", ps.ID, filters) {
			continue
		}
		ptyScenario := ps
		if opts.SkipPTY {
			scheduled = append(scheduled, scheduledCase{
				run: func() CaseResult {
					return CaseResult{
						ID:          ptyScenario.ID,
						Kind:        "pty",
						Description: ptyScenario.Description,
						Status:      StatusSkip,
						SkipReason:  "skipped via --skip-pty",
					}
				},
			})
			continue
		}
		scheduled = append(scheduled, scheduledCase{
			run: func() CaseResult {
				return runPTYScenario(ctx, rootDir, opts.Keep, binary, suite, ptyScenario, deps)
			},
		})
	}

	// 5. Dual-lane upstream-vs-port differential scenarios (plus optional seeded held-out variants).
	var (
		diffCapMu         sync.Mutex
		diffCaptures      = make(map[string]*diffCapturePair)
		scheduledDiffOpts = make(map[string]gates.RecordingCompareOptions)
	)
	scheduleDiff := func(ds spec.DiffScenario) {
		diffScenario := ds
		scheduledDiffOpts[diffScenario.ID] = diffScenarioToRecordingOpts(diffScenario)
		scheduled = append(scheduled, scheduledCase{
			run: func() CaseResult {
				cRes, pair := runDiffScenarioWithCaptures(ctx, rootDir, opts.Keep, binary, suite, diffScenario, deps, alTracker)
				if pair != nil {
					diffCapMu.Lock()
					diffCaptures[pair.CaseID] = pair
					diffCapMu.Unlock()
				}
				return cRes
			},
		})
	}
	for _, ds := range suite.DiffSuites {
		if !matchesFilter("diff", ds.ID, filters) {
			continue
		}
		diffScenario := ds
		if opts.SkipDiff {
			scheduled = append(scheduled, scheduledCase{
				run: func() CaseResult {
					return CaseResult{
						ID:          diffScenario.ID,
						Kind:        "diff",
						Description: diffScenario.Description,
						Status:      StatusSkip,
						SkipReason:  "skipped via --skip-diff",
					}
				},
			})
			continue
		}
		scheduleDiff(diffScenario)
		if opts.HeldOutSeed != 0 {
			if heldOut, ok := perturbDiffScenario(opts.HeldOutSeed, diffScenario); ok {
				scheduleDiff(heldOut)
			}
		}
	}

	workers := opts.Jobs
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers > 4 {
			workers = 4
		}
		if workers < 1 {
			workers = 1
		}
	}
	if workers > len(scheduled) {
		workers = len(scheduled)
	}

	results := make([]CaseResult, len(scheduled))
	if workers <= 1 {
		for i, item := range scheduled {
			results[i] = item.run()
		}
	} else {
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for i, item := range scheduled {
			idx := i
			fn := item.run
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = fn()
			}()
		}
		wg.Wait()
	}

	// Optional recording snapshot write (--record-dir).
	if strings.TrimSpace(opts.RecordDir) != "" {
		recStart := time.Now()
		pairs := make([]*diffCapturePair, 0, len(diffCaptures))
		for _, p := range diffCaptures {
			pairs = append(pairs, p)
		}
		recCase := CaseResult{
			ID:         "recording-write",
			Kind:       "recording",
			Status:     StatusPass,
			DurationMs: time.Since(recStart).Milliseconds(),
		}
		if err := writeRecordings(opts.RecordDir, suite, opts.SuitePath, pairs); err != nil {
			recCase.Status = StatusFail
			recCase.Failures = append(recCase.Failures, err.Error())
		} else {
			recCase.DiffSummary = fmt.Sprintf("recorded %d diff case(s) to %s", len(pairs), opts.RecordDir)
		}
		recCase.DurationMs = time.Since(recStart).Milliseconds()
		recordCase(report, recCase)
	}

	// Optional recording integrity & 3-way behavioral drift verification (--verify-recordings).
	var verifyRecCase *CaseResult
	if strings.TrimSpace(opts.VerifyRecordingsDir) != "" {
		rc := verifyRecordingsAndDrift(opts.VerifyRecordingsDir, scheduledDiffOpts, diffCaptures, results)
		verifyRecCase = &rc
	}

	for _, res := range results {
		if alTracker != nil && res.Status == StatusFail && len(res.Failures) > 0 {
			remaining := make([]string, 0, len(res.Failures))
			for _, f := range res.Failures {
				if matchAllowlistFailure(alTracker, res.Kind, res.ID, f) {
					continue
				}
				remaining = append(remaining, f)
			}
			res.Failures = remaining
			if len(res.Failures) == 0 {
				res.Status = StatusPass
			}
		}
		recordCase(report, res)
	}
	if verifyRecCase != nil {
		recordCase(report, *verifyRecCase)
	}

	// Enforce zero-stale allowlist policy on full (unfiltered) runs.
	if alTracker != nil && len(opts.Only) == 0 {
		stale := alTracker.StaleEntries()
		if len(stale) > 0 {
			staleCase := CaseResult{
				ID:     "allowlist-stale",
				Kind:   "allowlist",
				Status: StatusFail,
			}
			for _, e := range stale {
				msg := fmt.Sprintf("stale allowlist entry %q (channel=%s class=%s): 0 hits during suite run", e.ID, e.Channel, e.Class)
				staleCase.Failures = append(staleCase.Failures, msg)
				report.AllowlistErrors = append(report.AllowlistErrors, msg)
			}
			recordCase(report, staleCase)
		}
	}

	// Optional derived completeness portmap verification.
	if strings.TrimSpace(suite.PortMapFile) != "" && deps.VerifyPortMap != nil {
		pmStart := time.Now()
		pmPath := suite.PortMapFile
		if !filepath.IsAbs(pmPath) && suite.BaseDir != "" {
			pmPath = filepath.Join(suite.BaseDir, pmPath)
		}
		repoRoot := opts.RepoRoot
		if repoRoot == "" {
			repoRoot = suite.BaseDir
		}

		declaredCases := make(map[string]string)
		addDeclared := func(kind, id string) {
			if id == "" {
				return
			}
			declaredCases[id] = kind
			declaredCases[kind+"/"+id] = kind
		}
		for _, c := range suite.DropIn {
			addDeclared("dropin", c.ID)
		}
		for _, c := range suite.Scenarios {
			addDeclared("e2e", c.ID)
		}
		for _, c := range suite.TernSuites {
			addDeclared("tern", c.ID)
		}
		for _, c := range suite.PTYSuites {
			addDeclared("pty", c.ID)
		}
		for _, c := range suite.DiffSuites {
			addDeclared("diff", c.ID)
		}

		var passedCases map[string]string
		if len(opts.Only) == 0 || opts.SkipTern || opts.SkipPTY || opts.SkipDiff {
			passedCases = make(map[string]string)
			for _, c := range report.Cases {
				if c.Status == StatusPass && c.Kind != "allowlist" && c.Kind != "portmap" && c.Kind != "gate" && c.Kind != "recording" {
					passedCases[c.ID] = c.Kind
					passedCases[c.Kind+"/"+c.ID] = c.Kind
				}
			}
		}

		summary, violations, err := deps.VerifyPortMap(pmPath, repoRoot, passedCases, declaredCases)
		pmCase := CaseResult{
			ID:          "portmap-completeness",
			Kind:        "portmap",
			Status:      StatusPass,
			DurationMs:  time.Since(pmStart).Milliseconds(),
			DiffSummary: summary,
		}
		if summary != "" {
			report.PortMapSummary = summary
		}
		if err != nil {
			pmCase.Status = StatusFail
			pmCase.Failures = append(pmCase.Failures, err.Error())
		}
		if len(violations) > 0 {
			pmCase.Status = StatusFail
			pmCase.Failures = append(pmCase.Failures, violations...)
		}
		recordCase(report, pmCase)
	}

	effectiveRepoRoot := strings.TrimSpace(opts.RepoRoot)
	if effectiveRepoRoot == "" {
		effectiveRepoRoot = suite.BaseDir
	}
	if effectiveRepoRoot == "" {
		effectiveRepoRoot = "."
	}

	// Optional static anti-cheat & stub/panic gates (--static-gates).
	if opts.StaticGates {
		recordCase(report, runStaticGate(effectiveRepoRoot, suite))
	}

	// Optional monotonic Go test/assertion/skip baseline gate (--baseline).
	if strings.TrimSpace(opts.BaselineFile) != "" {
		recordCase(report, runBaselineGate(opts.BaselineFile, effectiveRepoRoot, report.OK()))
	}

	report.DurationMs = time.Since(start).Milliseconds()

	// Store passing report in content-addressed cache when enabled.
	// Recompute cache key if BaselineFile may have been initialized during this run.
	if cacheStore != nil && cacheKey != "" && report.OK() {
		if strings.TrimSpace(opts.BaselineFile) != "" {
			cacheKey = computeSuiteCacheKey(binary, suite, opts)
		}
		_ = cacheStore.Store(cacheKey, report, map[string]string{
			"suite": suite.Name,
			"agent": suite.Agent,
		})
	}

	return report, nil
}

func runTernScenario(ctx context.Context, rootDir string, keep bool, binary string, suite *spec.Suite, ts spec.TernScenario, deps RunnerDeps) CaseResult {
	start := time.Now()
	res := CaseResult{
		ID:          ts.ID,
		Kind:        "tern",
		Description: ts.Description,
		Status:      StatusPass,
	}

	fail := func(msg string) CaseResult {
		res.Status = StatusFail
		res.Failures = append(res.Failures, msg)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	if deps.NewSandbox == nil || deps.NewMockLLM == nil {
		return fail("runner deps incomplete: NewSandbox and NewMockLLM are required")
	}

	if err := spec.ValidateCaseID("ternSuite", ts.ID); err != nil {
		return fail(err.Error())
	}
	sb, err := deps.NewSandbox(rootDir, "tern-"+ts.ID)
	if err != nil {
		return fail(fmt.Sprintf("create sandbox: %v", err))
	}
	res.SandboxDir = sb.WorkDir()
	defer func() {
		_ = sb.Close()
		if !keep {
			_ = os.RemoveAll(filepath.Dir(sb.WorkDir()))
		}
	}()

	protocol := suite.Protocol
	if protocol == "" {
		protocol = "openai"
	}
	model := suite.Model.Defaults()

	llm, err := deps.NewMockLLM(MockLLMConfig{
		Protocol:        protocol,
		Model:           model,
		Turns:           ts.Turns,
		ChildTurns:      ts.ChildTurns,
		PredictionReply: ts.PredictionReply,
	})
	if err != nil {
		return fail(fmt.Sprintf("start mock LLM: %v", err))
	}
	defer func() { _ = llm.Close() }()

	if err := sb.WriteModelsAndConfig(llm.BaseURL(protocol), protocol, model, true); err != nil {
		return fail(fmt.Sprintf("write models/config: %v", err))
	}
	if len(ts.HomeFiles) > 0 {
		if err := sb.SeedFiles(sb.HomeDir(), expandTemplateMap(ts.HomeFiles, sb)); err != nil {
			return fail(fmt.Sprintf("seed homeFiles: %v", err))
		}
	}
	if len(ts.AgentFiles) > 0 {
		if err := sb.SeedFiles(sb.AgentDir(), expandTemplateMap(ts.AgentFiles, sb)); err != nil {
			return fail(fmt.Sprintf("seed agentFiles: %v", err))
		}
	}
	if len(ts.WorkspaceFiles) > 0 {
		if err := sb.SeedFiles(sb.WorkDir(), expandTemplateMap(ts.WorkspaceFiles, sb)); err != nil {
			return fail(fmt.Sprintf("seed workspaceFiles: %v", err))
		}
	}

	ternRoot := filepath.Join(sb.TmpDir(), "tern-runtime")
	outDir := filepath.Join(ternRoot, "out")
	tspPath := filepath.Join(outDir, "tsp.jsonl")

	drvCfg := tern.DriverConfig{
		TernBin: deps.TernBin,
		RootDir: ternRoot,
		OutDir:  outDir,
		TSPPath: tspPath,
		Theme:   ts.Theme,
		Width:   ts.Width,
		Height:  ts.Height,
		BaseEnv: sb.CleanEnv(nil),
		WaitTurnsFn: func(_ context.Context, target int, timeout time.Duration) error {
			return llm.WaitForTurns(target, timeout)
		},
	}
	newDriver := deps.NewTernDriver
	if newDriver == nil {
		newDriver = tern.NewDriver
	}
	drv, err := newDriver(drvCfg)
	if err != nil {
		if errors.Is(err, tern.ErrTernNotFound) {
			res.Status = StatusSkip
			res.SkipReason = err.Error()
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		return fail(fmt.Sprintf("init tern driver: %v", err))
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if ts.TimeoutSec > 0 {
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(ts.TimeoutSec)*time.Second)
		defer cancel()
	}

	if err := drv.Start(runCtx); err != nil {
		return fail(fmt.Sprintf("start tern serve: %v", err))
	}
	defer func() { _ = drv.Close() }()

	launchPath, err := writeTernLaunchScript(ternRoot, binary, model, ts.ExtraArgs, ts.Env, tspPath, sb)
	if err != nil {
		return fail(fmt.Sprintf("write launch script: %v", err))
	}

	if err := drv.LaunchScript(runCtx, launchPath, ts.WaitReadyNeedle); err != nil {
		res.NetAttempts = append([]NetAttempt(nil), sb.NetAttempts()...)
		return fail(fmt.Sprintf("launch in tern: %v", err))
	}

	stepRun := drv.ExecuteSteps(runCtx, ts.Steps)
	_ = drv.Close()
	for _, s := range stepRun.Shots {
		res.Shots = append(res.Shots, s.PNGPath)
	}
	res.NetAttempts = append([]NetAttempt(nil), sb.NetAttempts()...)
	if len(res.NetAttempts) > 0 {
		res.Failures = append(res.Failures, fmt.Sprintf("expected 0 external network attempts, observed %d", len(res.NetAttempts)))
	}
	if deps.ReapTagged != nil && sb.RunTag() != "" {
		leaked := deps.ReapTagged(sb.RunTag())
		if len(leaked) > 0 {
			res.LeakedPIDs = append(res.LeakedPIDs, leaked...)
			res.Failures = append(res.Failures, fmt.Sprintf("leaked %d tagged process(es): %v", len(leaked), leaked))
		}
	}
	if !stepRun.Passed {
		res.Failures = append(res.Failures, stepRun.Failures...)
	}
	if len(res.Failures) > 0 {
		res.Status = StatusFail
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func writeTernLaunchScript(
	ternRoot string,
	binary string,
	model spec.ModelSpec,
	extraArgs []string,
	extraEnv map[string]string,
	tspPath string,
	sb SandboxEnv,
) (string, error) {
	if runtime.GOOS == "windows" {
		return writeTernLaunchScriptWindows(ternRoot, binary, model, extraArgs, extraEnv, tspPath, sb)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n")
	merged := make(map[string]string, len(extraEnv)+1)
	for k, v := range extraEnv {
		merged[k] = v
	}
	merged["TERN_TSP_RECORD"] = tspPath
	for _, kv := range sb.CleanEnv(merged) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !isValidShellIdent(k) {
			continue
		}
		// Keep Tern's pane/terminal routing variables from the headless pane if present.
		if strings.HasPrefix(k, "TERN_") && k != "TERN_TSP_RECORD" {
			continue
		}
		if k == "TERM" && extraEnv["TERM"] == "" && (v == "" || v == "dumb") {
			continue
		}
		fmt.Fprintf(&b, "export %s=%s\n", k, shellSingleQuote(v))
	}
	fmt.Fprintf(&b, "cd %s\n", shellSingleQuote(sb.WorkDir()))
	args := []string{
		binary,
		"--model", fmt.Sprintf("%s/%s", model.Provider, model.ID),
		"--no-session",
		"--approve",
	}
	args = append(args, extraArgs...)
	quotedArgs := make([]string, len(args))
	for i, a := range args {
		quotedArgs[i] = shellSingleQuote(a)
	}
	fmt.Fprintf(&b, "exec %s\n", strings.Join(quotedArgs, " "))

	scriptPath := filepath.Join(ternRoot, "launch.sh")
	if err := os.WriteFile(scriptPath, []byte(b.String()), 0o755); err != nil {
		return "", err
	}
	return scriptPath, nil
}

func writeTernLaunchScriptWindows(
	ternRoot string,
	binary string,
	model spec.ModelSpec,
	extraArgs []string,
	extraEnv map[string]string,
	tspPath string,
	sb SandboxEnv,
) (string, error) {
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	merged := make(map[string]string, len(extraEnv)+1)
	for k, v := range extraEnv {
		merged[k] = v
	}
	merged["TERN_TSP_RECORD"] = tspPath
	for _, kv := range sb.CleanEnv(merged) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !isValidShellIdent(k) {
			continue
		}
		fmt.Fprintf(&b, "set \"%s=%s\"\r\n", k, strings.ReplaceAll(v, "\"", ""))
	}
	fmt.Fprintf(&b, "cd /d \"%s\"\r\n", sb.WorkDir())
	args := []string{
		fmt.Sprintf("\"%s\"", binary),
		"--model", fmt.Sprintf("%s/%s", model.Provider, model.ID),
		"--no-session",
		"--approve",
	}
	for _, a := range extraArgs {
		args = append(args, fmt.Sprintf("\"%s\"", a))
	}
	b.WriteString(strings.Join(args, " ") + "\r\n")

	scriptPath := filepath.Join(ternRoot, "launch.cmd")
	if err := os.WriteFile(scriptPath, []byte(b.String()), 0o755); err != nil {
		return "", err
	}
	return scriptPath, nil
}

func resolveBinary(suite *spec.Suite, opts RunOptions) (string, error) {
	if strings.TrimSpace(opts.Binary) != "" {
		return strings.TrimSpace(opts.Binary), nil
	}
	if env := strings.TrimSpace(os.Getenv("PORTER_BIN")); env != "" {
		return env, nil
	}
	if suite == nil || strings.TrimSpace(suite.Binary) == "" {
		return "", nil
	}
	candidate := strings.TrimSpace(suite.Binary)
	if filepath.IsAbs(candidate) {
		return candidate, nil
	}
	// Relative path containing a path separator resolves from suite.BaseDir (or cwd).
	if strings.ContainsAny(candidate, `/\`) {
		if suite.BaseDir != "" {
			return filepath.Join(suite.BaseDir, candidate), nil
		}
		return candidate, nil
	}
	// Bare executable name: resolve via PATH (or ~/.local/bin/<name> fallback).
	if found, err := exec.LookPath(candidate); err == nil {
		return found, nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		localBin := filepath.Join(home, ".local", "bin", candidate)
		if _, err := os.Stat(localBin); err == nil {
			return localBin, nil
		}
	}
	return "", fmt.Errorf("binary %q not found on PATH (pass --bin <path> or set PORTER_BIN)", candidate)
}

func normalizeFilters(only []string) []string {
	var out []string
	for _, raw := range only {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func matchesFilter(kind, id string, filters []string) bool {
	if len(filters) == 0 {
		return true
	}
	full := kind + "/" + id
	for _, f := range filters {
		if f == id || f == full || f == kind || strings.Contains(id, f) || strings.Contains(full, f) {
			return true
		}
	}
	return false
}

func recordCase(report *SuiteReport, c CaseResult) {
	report.Cases = append(report.Cases, c)
	switch c.Status {
	case StatusPass:
		report.Passed++
	case StatusFail:
		report.Failed++
	case StatusSkip:
		report.Skipped++
	}
	report.NetAttempts = append(report.NetAttempts, c.NetAttempts...)
	report.LeakedPIDs = append(report.LeakedPIDs, c.LeakedPIDs...)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isValidShellIdent(k string) bool {
	if k == "" {
		return false
	}
	for i := range len(k) {
		c := k[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func matchAllowlistFailure(tr *allowlist.Tracker, kind, caseID, failure string) bool {
	if tr == nil {
		return false
	}
	channels := []string{kind}
	if kind == "diff" {
		channels = []string{"surface", "tool", "e2e"}
	}
	for _, ch := range channels {
		if _, ok := tr.Match(ch, caseID, "", failure); ok {
			return true
		}
	}
	return false
}
