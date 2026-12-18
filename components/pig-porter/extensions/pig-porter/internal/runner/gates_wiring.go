package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/cache"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/diff"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/drift"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

func sandboxSafeName(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "case"
	}
	return b.String()
}

func diffScenarioToRecordingOpts(ds spec.DiffScenario) gates.RecordingCompareOptions {
	cmpFiles := true
	if ds.CompareFiles != nil {
		cmpFiles = *ds.CompareFiles
	}
	zeroNet := true
	if ds.RequirePortZeroNet != nil {
		zeroNet = *ds.RequirePortZeroNet
	}
	return gates.RecordingCompareOptions{
		CompareSchemas:          ds.CompareSchemas,
		CompareFiles:            cmpFiles,
		RequireSameTurnCount:    ds.RequireSameTurnCount,
		RequirePortZeroNet:      zeroNet,
		IgnoreUpstreamOnlyTools: sortedCopy(ds.IgnoreUpstreamOnlyTools),
		IgnorePortOnlyTools:     sortedCopy(ds.IgnorePortOnlyTools),
		IgnoreSchemaTools:       sortedCopy(ds.IgnoreSchemaTools),
		IgnoreFilePaths:         sortedCopy(ds.IgnoreFilePaths),
	}
}

func sortedCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	cp := append([]string(nil), in...)
	sort.Strings(cp)
	return cp
}

// perturbDiffScenario deterministically derives a held-out variant `<id>:heldout`
// from ds using gates.PerturbArgs on scripted tool-call arguments (or JSON workspace
// files when no tool-call arguments are present), keeping all JSON payloads valid.
func perturbDiffScenario(seed int64, ds spec.DiffScenario) (spec.DiffScenario, bool) {
	hasToolArgs := false
	for _, t := range ds.Turns {
		for _, tc := range t.ToolCalls {
			if len(tc.Arguments) > 0 {
				hasToolArgs = true
				break
			}
		}
		if hasToolArgs {
			break
		}
	}
	if !hasToolArgs && len(ds.WorkspaceFiles) == 0 {
		return spec.DiffScenario{}, false
	}

	out := ds
	out.ID = ds.ID + ":heldout"
	if out.Description != "" {
		out.Description = fmt.Sprintf("%s [held-out seed=%d]", out.Description, seed)
	} else {
		out.Description = fmt.Sprintf("Held-out perturbed variant of %s (seed=%d)", ds.ID, seed)
	}
	// Held-out parity oracle is upstream-vs-port equality on the mutated inputs;
	// clear hardcoded substring checks tied to unperturbed fixture arguments.
	out.PortToolResultContains = nil
	out.UpstreamToolResultContains = nil

	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x517cc1b727220a95))
	mutated := false

	if len(ds.Turns) > 0 {
		turns := make([]spec.TurnSpec, len(ds.Turns))
		for ti, t := range ds.Turns {
			tCopy := t
			if len(t.ToolCalls) > 0 {
				tcs := make([]spec.ToolCallSpec, len(t.ToolCalls))
				for ci, tc := range t.ToolCalls {
					tcCopy := tc
					if len(tc.Arguments) > 0 {
						variants := gates.PerturbArgs(seed+int64(ti*31+ci+1), nil, tc.Arguments)
						if len(variants) > 0 {
							chosen := variants[rng.IntN(len(variants))]
							if raw, err := json.Marshal(chosen.Args); err == nil {
								var validArgs map[string]any
								if json.Unmarshal(raw, &validArgs) == nil {
									tcCopy.Arguments = validArgs
									mutated = true
								}
							}
						}
					}
					tcs[ci] = tcCopy
				}
				tCopy.ToolCalls = tcs
			}
			turns[ti] = tCopy
		}
		out.Turns = turns
	}

	// If no tool calls had mutable arguments, deterministically perturb a JSON workspace file.
	if !mutated && len(ds.WorkspaceFiles) > 0 {
		ws := make(map[string]string, len(ds.WorkspaceFiles))
		keys := make([]string, 0, len(ds.WorkspaceFiles))
		for k, v := range ds.WorkspaceFiles {
			ws[k] = v
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			var obj map[string]any
			if err := json.Unmarshal([]byte(ws[k]), &obj); err == nil && len(obj) > 0 {
				variants := gates.PerturbArgs(seed, nil, obj)
				if len(variants) > 0 {
					chosen := variants[rng.IntN(len(variants))]
					if raw, err := json.MarshalIndent(chosen.Args, "", "  "); err == nil {
						ws[k] = string(raw) + "\n"
						mutated = true
						break
					}
				}
			}
		}
		out.WorkspaceFiles = ws
	}

	if !mutated {
		return spec.DiffScenario{}, false
	}
	return out, true
}

func writeRecordings(recordDir string, suite *spec.Suite, suitePath string, captures []*diffCapturePair) error {
	if err := os.MkdirAll(filepath.Join(recordDir, "cases"), 0o755); err != nil {
		return fmt.Errorf("create record dir: %w", err)
	}

	sorted := append([]*diffCapturePair(nil), captures...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].CaseID < sorted[j].CaseID
	})

	manifest := gates.RecordingManifest{
		SchemaVersion:  1,
		Strict:         true,
		CasesCount:     len(sorted),
		CompareOptions: make(map[string]gates.RecordingCompareOptions, len(sorted)),
		Files:          make(map[string]string, len(sorted)*2),
	}
	if suite != nil && suite.UpstreamRef != nil {
		manifest.UpstreamName = suite.UpstreamRef.Name
		manifest.UpstreamRev = suite.UpstreamRef.Version
	}
	if suitePath != "" {
		if h, err := cache.HashFile(suitePath); err == nil {
			manifest.SuiteSHA256 = h
		}
	} else if suite != nil {
		if raw, err := json.Marshal(suite); err == nil {
			sum := sha256.Sum256(raw)
			manifest.SuiteSHA256 = hex.EncodeToString(sum[:])
		}
	}

	var caseIDs []string
	for _, pair := range sorted {
		caseIDs = append(caseIDs, pair.CaseID)
		manifest.CompareOptions[pair.CaseID] = pair.CompareOpts
		if !pair.CompareOpts.CompareFiles || !pair.CompareOpts.RequirePortZeroNet {
			manifest.Strict = false
		}
		if manifest.UpstreamBinSHA256 == "" && pair.UpstreamBin != "" {
			if h, err := cache.HashFile(pair.UpstreamBin); err == nil {
				manifest.UpstreamBinSHA256 = h
			}
		}

		safe := sandboxSafeName(pair.CaseID)
		caseDir := filepath.Join(recordDir, "cases", safe)
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			return fmt.Errorf("create recording case dir %s: %w", safe, err)
		}

		upRel := filepath.ToSlash(filepath.Join("cases", safe, "upstream.json"))
		upSum, err := writeCanonicalJSON(filepath.Join(recordDir, filepath.FromSlash(upRel)), pair.Upstream)
		if err != nil {
			return fmt.Errorf("write %s: %w", upRel, err)
		}
		manifest.Files[upRel] = upSum

		portRel := filepath.ToSlash(filepath.Join("cases", safe, "port.json"))
		portSum, err := writeCanonicalJSON(filepath.Join(recordDir, filepath.FromSlash(portRel)), pair.Port)
		if err != nil {
			return fmt.Errorf("write %s: %w", portRel, err)
		}
		manifest.Files[portRel] = portSum
	}

	manifest.CasesHash = gates.ComputeCasesHash(caseIDs)
	mPath := filepath.Join(recordDir, "recorded-from.json")
	if _, err := writeCanonicalJSON(mPath, manifest); err != nil {
		return fmt.Errorf("write recorded-from.json: %w", err)
	}
	return nil
}

func writeCanonicalJSON(path string, v any) (string, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func verifyRecordingsAndDrift(
	verifyDir string,
	scheduledDiffOpts map[string]gates.RecordingCompareOptions,
	captures map[string]*diffCapturePair,
	results []CaseResult,
) CaseResult {
	start := time.Now()
	recCase := CaseResult{
		ID:     "recording-integrity",
		Kind:   "recording",
		Status: StatusPass,
	}

	manifestPath := filepath.Join(verifyDir, "recorded-from.json")
	manifest, err := gates.LoadRecordingManifest(manifestPath)
	if err != nil {
		recCase.Status = StatusFail
		recCase.Failures = append(recCase.Failures, err.Error())
		recCase.DurationMs = time.Since(start).Milliseconds()
		return recCase
	}

	actualCaseIDs := make([]string, 0, len(scheduledDiffOpts))
	for id := range scheduledDiffOpts {
		actualCaseIDs = append(actualCaseIDs, id)
	}
	sort.Strings(actualCaseIDs)

	mRep, err := gates.VerifyRecordingManifest(manifestPath, verifyDir, actualCaseIDs, nil)
	if err != nil {
		recCase.Status = StatusFail
		recCase.Failures = append(recCase.Failures, err.Error())
		recCase.DurationMs = time.Since(start).Milliseconds()
		return recCase
	}
	if !mRep.OK() {
		recCase.Failures = append(recCase.Failures, mRep.Violations...)
	}

	// Enforce anti-loosening of per-case compare options against recorded manifest.
	if viols := gates.CheckCompareOptionsNotLoosened(manifest.CompareOptions, scheduledDiffOpts); len(viols) > 0 {
		recCase.Failures = append(recCase.Failures, viols...)
	}

	// Perform 3-way behavioral drift classification against golden upstream captures.
	verdictCounts := make(map[drift.Classification]int)
	for i := range results {
		if results[i].Kind != "diff" || results[i].Status == StatusSkip {
			continue
		}
		pair, ok := captures[results[i].ID]
		if !ok || pair == nil {
			continue
		}
		safe := sandboxSafeName(pair.CaseID)
		goldenPath := filepath.Join(verifyDir, "cases", safe, "upstream.json")
		rawGolden, readErr := os.ReadFile(goldenPath)
		if readErr != nil {
			msg := fmt.Sprintf("missing recorded golden capture %q: %v", filepath.ToSlash(filepath.Join("cases", safe, "upstream.json")), readErr)
			recCase.Failures = append(recCase.Failures, msg)
			results[i].Status = StatusFail
			results[i].Failures = append(results[i].Failures, msg)
			continue
		}
		var pinnedUp diff.LaneCapture
		if jerr := json.Unmarshal(rawGolden, &pinnedUp); jerr != nil {
			msg := fmt.Sprintf("parse recorded golden capture %q: %v", goldenPath, jerr)
			recCase.Failures = append(recCase.Failures, msg)
			results[i].Status = StatusFail
			results[i].Failures = append(results[i].Failures, msg)
			continue
		}

		pinnedDigest := canonicalCaptureDigest(pinnedUp, pair.Scenario, true)
		liveUpDigest := canonicalCaptureDigest(pair.Upstream, pair.Scenario, true)
		livePortDigest := canonicalCaptureDigest(pair.Port, pair.Scenario, false)
		verdict := classifyThreeWayCapture(verifyDir, safe, pinnedUp, pair, pinnedDigest, liveUpDigest, livePortDigest)
		verdictCounts[verdict]++

		results[i].DriftVerdict = string(verdict)
		if results[i].DiffSummary != "" {
			results[i].DiffSummary += " verdict=" + string(verdict)
		} else {
			results[i].DiffSummary = "verdict=" + string(verdict)
		}

		switch verdict {
		case drift.ClassClean:
			// All three match.
		case drift.ClassOriginalChanged:
			// Upstream changed and port already matches the new upstream.
		case drift.ClassOriginalChangedPortStillOld:
			results[i].Status = StatusFail
			results[i].Failures = append(results[i].Failures,
				"3-way drift verdict: original_changed_port_still_old (live upstream diverged from golden recording while port still matches recorded upstream)")
		case drift.ClassPortRegression:
			results[i].Status = StatusFail
			results[i].Failures = append(results[i].Failures,
				"3-way drift verdict: port_regression (live upstream matches golden recording, but port regressed)")
		case drift.ClassBothDiffer:
			results[i].Status = StatusFail
			results[i].Failures = append(results[i].Failures,
				"3-way drift verdict: both_differ (both live upstream and live port diverged from golden recording and from each other)")
		}
	}

	if len(recCase.Failures) > 0 {
		recCase.Status = StatusFail
	}
	recCase.DiffSummary = fmt.Sprintf("verified=%d clean=%d original_changed=%d port_still_old=%d port_regression=%d both_differ=%d",
		mRep.Verified,
		verdictCounts[drift.ClassClean],
		verdictCounts[drift.ClassOriginalChanged],
		verdictCounts[drift.ClassOriginalChangedPortStillOld],
		verdictCounts[drift.ClassPortRegression],
		verdictCounts[drift.ClassBothDiffer],
	)
	recCase.DurationMs = time.Since(start).Milliseconds()
	return recCase
}

var (
	// sandboxPathRe normalizes ephemeral per-run sandbox paths (macOS /private/var/folders/.../T/porter-suite-...,
	// /var/folders/.../T/porter-suite-..., Unix /tmp/porter-suite-... and /var/tmp/porter-suite-...,
	// Windows temp roots, plus optional diff-(up|port)-<case> lane segments) to <SANDBOX_DIR>.
	sandboxPathRe = regexp.MustCompile(`(?:/private/var/folders/[^\s"'` + "`" + `<>,;()]+?|/var/folders/[^\s"'` + "`" + `<>,;()]+?|/var/tmp|/tmp|[A-Za-z]:\\[^\s"'` + "`" + `<>,;()]+?)[/\\]porter-suite-[A-Za-z0-9._-]+(?:[/\\]diff-(?:up|port)-[^/\\\s"'` + "`" + `<>,;()]+)?`)
	// Ephemeral per-execution unified-exec metadata lines (e.g. codex exec_command).
	chunkIDRe  = regexp.MustCompile(`(?m)^Chunk ID: [0-9a-fA-F]+\b`)
	wallTimeRe = regexp.MustCompile(`(?m)^Wall time: [0-9]+(?:\.[0-9]+)? seconds\b`)
)

func normalizeSandboxPaths(s string) string {
	if s == "" {
		return s
	}
	s = sandboxPathRe.ReplaceAllString(s, "<SANDBOX_DIR>")
	s = chunkIDRe.ReplaceAllString(s, "Chunk ID: <CHUNK_ID>")
	s = wallTimeRe.ReplaceAllString(s, "Wall time: <WALL_TIME>")
	return s
}

func classifyThreeWayCapture(
	verifyDir, safe string,
	pinnedUp diff.LaneCapture,
	pair *diffCapturePair,
	pinnedDigest, liveUpDigest, livePortDigest string,
) drift.Classification {
	if pinnedDigest == liveUpDigest && livePortDigest == liveUpDigest {
		return drift.ClassClean
	}
	goldenPortPath := filepath.Join(verifyDir, "cases", safe, "port.json")
	var pinnedPort diff.LaneCapture
	rawPort, perr := os.ReadFile(goldenPortPath)
	if perr != nil || json.Unmarshal(rawPort, &pinnedPort) != nil {
		return drift.ClassifyThreeWay(pinnedDigest, liveUpDigest, livePortDigest)
	}

	pinnedPortDigest := canonicalCaptureDigest(pinnedPort, pair.Scenario, false)
	pinnedUpParity := parityCaptureDigest(pinnedUp, pair.Scenario, true)
	liveUpParity := parityCaptureDigest(pair.Upstream, pair.Scenario, true)
	livePortParity := parityCaptureDigest(pair.Port, pair.Scenario, false)

	origChanged := pinnedDigest != liveUpDigest
	if !origChanged {
		if livePortParity == liveUpParity && livePortDigest == pinnedPortDigest {
			return drift.ClassClean
		}
		return drift.ClassPortRegression
	}
	if livePortParity == liveUpParity && (liveUpParity != pinnedUpParity || livePortDigest == liveUpDigest) {
		return drift.ClassOriginalChanged
	}
	if livePortParity == pinnedUpParity || livePortDigest == pinnedPortDigest {
		return drift.ClassOriginalChangedPortStillOld
	}
	return drift.ClassBothDiffer
}

func canonicalCaptureDigest(cap diff.LaneCapture, ds spec.DiffScenario, isUpstream bool) string {
	return computeCaptureDigest(cap, ds, isUpstream, true)
}

func parityCaptureDigest(cap diff.LaneCapture, ds spec.DiffScenario, isUpstream bool) string {
	return computeCaptureDigest(cap, ds, isUpstream, false)
}

func computeCaptureDigest(cap diff.LaneCapture, ds spec.DiffScenario, isUpstream bool, includeToolContent bool) string {
	type canonTool struct {
		Name       string            `json:"name"`
		Required   []string          `json:"required,omitempty"`
		Properties map[string]string `json:"properties,omitempty"`
	}
	type canonResult struct {
		CallID  string `json:"callId,omitempty"`
		Tool    string `json:"tool,omitempty"`
		Content string `json:"content,omitempty"`
		IsError bool   `json:"isError,omitempty"`
	}
	type canonPayload struct {
		ExitCode    int               `json:"exitCode"`
		Turns       int               `json:"turns,omitempty"`
		Tools       map[string]any    `json:"tools"`
		Files       map[string]string `json:"files,omitempty"`
		ToolResults []canonResult     `json:"toolResults,omitempty"`
	}

	ignoreUp := make(map[string]bool, len(ds.IgnoreUpstreamOnlyTools))
	for _, t := range ds.IgnoreUpstreamOnlyTools {
		ignoreUp[t] = true
	}
	ignorePort := make(map[string]bool, len(ds.IgnorePortOnlyTools))
	for _, t := range ds.IgnorePortOnlyTools {
		ignorePort[t] = true
	}
	ignoreSchema := make(map[string]bool, len(ds.IgnoreSchemaTools))
	for _, t := range ds.IgnoreSchemaTools {
		ignoreSchema[t] = true
	}
	ignoreFiles := make(map[string]bool, len(ds.IgnoreFilePaths))
	for _, f := range ds.IgnoreFilePaths {
		ignoreFiles[f] = true
	}

	tools := make(map[string]any)
	for name, sc := range cap.Tools {
		mapped := name
		if isUpstream {
			if alias, ok := ds.ToolAliases[name]; ok && alias != "" {
				mapped = alias
			}
			if ignoreUp[mapped] {
				continue
			}
		} else {
			if ignorePort[mapped] {
				continue
			}
		}
		if ds.CompareSchemas && !ignoreSchema[mapped] {
			req := append([]string(nil), sc.Required...)
			sort.Strings(req)
			tools[mapped] = canonTool{
				Name:       mapped,
				Required:   req,
				Properties: sc.Properties,
			}
		} else {
			tools[mapped] = true
		}
	}

	compareFiles := true
	if ds.CompareFiles != nil {
		compareFiles = *ds.CompareFiles
	}
	var files map[string]string
	if compareFiles {
		files = make(map[string]string)
		for p, v := range cap.Files {
			if !ignoreFiles[p] {
				files[p] = normalizeSandboxPaths(v)
			}
		}
	}

	normCap := diff.NormalizeFlowCapture(cap, collectFlowCapturePointers(ds.Turns), ds.FlowResponseRefs)

	var results []canonResult
	for _, tr := range normCap.ToolResults {
		tName := tr.Tool
		if isUpstream {
			if alias, ok := ds.ToolAliases[tName]; ok && alias != "" {
				tName = alias
			}
		}
		content := ""
		if includeToolContent {
			content = normalizeSandboxPaths(tr.Content)
		}
		results = append(results, canonResult{
			CallID:  tr.CallID,
			Tool:    tName,
			Content: content,
			IsError: tr.IsError,
		})
	}

	payload := canonPayload{
		ExitCode:    cap.ExitCode,
		Tools:       tools,
		Files:       files,
		ToolResults: results,
	}
	if ds.RequireSameTurnCount {
		payload.Turns = cap.Turns
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func runBaselineGate(baselineFile, repoRoot string, suiteCleanSoFar bool) CaseResult {
	start := time.Now()
	c := CaseResult{
		ID:     "test-baseline",
		Kind:   "gate",
		Status: StatusPass,
	}
	cur, err := gates.ScanTestBaseline(repoRoot)
	if err != nil {
		c.Status = StatusFail
		c.Failures = append(c.Failures, fmt.Sprintf("scan test baseline in %q: %v", repoRoot, err))
		c.DurationMs = time.Since(start).Milliseconds()
		return c
	}

	prev, err := gates.LoadBaseline(baselineFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if suiteCleanSoFar {
				if saveErr := gates.SaveBaseline(baselineFile, cur); saveErr != nil {
					c.Status = StatusFail
					c.Failures = append(c.Failures, fmt.Sprintf("save initial baseline %q: %v", baselineFile, saveErr))
				} else {
					c.DiffSummary = fmt.Sprintf("initialized baseline tests=%d fuzz=%d subtests=%d assertions=%d skips=%d",
						cur.TestFuncs, cur.FuzzFuncs, cur.Subtests, cur.Assertions, cur.Skips)
				}
			} else {
				c.DiffSummary = "baseline not initialized because suite had failures"
			}
			c.DurationMs = time.Since(start).Milliseconds()
			return c
		}
		c.Status = StatusFail
		c.Failures = append(c.Failures, fmt.Sprintf("load baseline %q: %v", baselineFile, err))
		c.DurationMs = time.Since(start).Milliseconds()
		return c
	}

	rep := gates.CheckBaseline(prev, cur)
	c.DiffSummary = fmt.Sprintf("tests=%d/%d fuzz=%d/%d subtests=%d/%d assertions=%d/%d skips=%d/%d",
		cur.TestFuncs, prev.TestFuncs,
		cur.FuzzFuncs, prev.FuzzFuncs,
		cur.Subtests, prev.Subtests,
		cur.Assertions, prev.Assertions,
		cur.Skips, prev.Skips)
	if !rep.OK() {
		c.Status = StatusFail
		c.Failures = append(c.Failures, rep.Violations...)
	}
	c.DurationMs = time.Since(start).Milliseconds()
	return c
}

func runStaticGate(repoRoot string, suite *spec.Suite) CaseResult {
	start := time.Now()
	c := CaseResult{
		ID:     "static-gates",
		Kind:   "gate",
		Status: StatusPass,
	}
	fixtures := extractSuiteFixtureStrings(suite)
	rep, err := gates.CheckStaticGates(repoRoot, gates.StaticGateOptions{
		FixtureStrings: fixtures,
	})
	if err != nil {
		c.Status = StatusFail
		c.Failures = append(c.Failures, fmt.Sprintf("static gate scan %q: %v", repoRoot, err))
		c.DurationMs = time.Since(start).Milliseconds()
		return c
	}
	errPaths := 0
	if rep.ErrorPaths != nil {
		errPaths = len(rep.ErrorPaths.Findings)
	}
	c.DiffSummary = fmt.Sprintf("scanned=%d findings=%d errorPaths=%d", rep.FilesScanned, len(rep.Findings), errPaths)
	if !rep.OK() {
		c.Status = StatusFail
		for _, f := range rep.Findings {
			c.Failures = append(c.Failures, fmt.Sprintf("%s:%d [%s] %s", f.File, f.Line, f.Code, f.Message))
		}
	}
	c.DurationMs = time.Since(start).Milliseconds()
	return c
}

func extractSuiteFixtureStrings(suite *spec.Suite) []string {
	if suite == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if len(s) < 12 || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	addTurns := func(turns []spec.TurnSpec) {
		for _, t := range turns {
			add(t.Text)
		}
	}
	addExpect := func(ex spec.ExpectSpec) {
		for _, s := range ex.FinalTextContains {
			add(s)
		}
	}
	for _, c := range suite.DropIn {
		add(c.Prompt)
		addTurns(c.Turns)
		addExpect(c.Expect)
	}
	for _, sc := range suite.Scenarios {
		add(sc.Prompt)
		addTurns(sc.Turns)
		addTurns(sc.ChildTurns)
		addExpect(sc.Expect)
	}
	for _, ds := range suite.DiffSuites {
		add(ds.Prompt)
		addTurns(ds.Turns)
		addTurns(ds.ChildTurns)
	}
	sort.Strings(out)
	return out
}

func computeSuiteCacheKey(binary string, suite *spec.Suite, opts RunOptions) string {
	inputs := cache.KeyInputs{
		SuiteDigests:  make(map[string]string),
		SourceDigests: make(map[string]string),
	}

	if binary != "" {
		if h, err := cache.HashFile(binary); err == nil {
			inputs.BinaryDigest = h
		} else {
			inputs.BinaryDigest = "path:" + binary
		}
	}

	// Hash suite file (or serialized suite) and auxiliary spec files.
	if opts.SuitePath != "" {
		if h, err := cache.HashFile(opts.SuitePath); err == nil {
			inputs.SuiteDigests["suite"] = h
		}
	}
	if _, ok := inputs.SuiteDigests["suite"]; !ok && suite != nil {
		if raw, err := json.Marshal(suite); err == nil {
			sum := sha256.Sum256(raw)
			inputs.SuiteDigests["suite"] = hex.EncodeToString(sum[:])
		}
	}

	if suite != nil {
		if strings.TrimSpace(suite.AllowlistFile) != "" {
			alPath := resolveSuiteRel(suite.BaseDir, suite.AllowlistFile)
			if h, err := cache.HashFile(alPath); err == nil {
				inputs.SuiteDigests["allowlist"] = h
			}
		}
		if strings.TrimSpace(suite.PortMapFile) != "" {
			pmPath := resolveSuiteRel(suite.BaseDir, suite.PortMapFile)
			if h, err := cache.HashFile(pmPath); err == nil {
				inputs.SuiteDigests["portmap"] = h
			}
		}
	}
	if strings.TrimSpace(opts.BaselineFile) != "" {
		if h, err := cache.HashFile(opts.BaselineFile); err == nil {
			inputs.SuiteDigests["baseline"] = h
		}
	}
	if strings.TrimSpace(opts.VerifyRecordingsDir) != "" {
		if m, err := cache.HashDir(opts.VerifyRecordingsDir, []string{".json"}); err == nil {
			for k, v := range m {
				inputs.SuiteDigests["rec:"+k] = v
			}
		}
	}

	// Collect upstream binary SHA-256 digests + active flag signature into UpstreamRev.
	var upParts []string
	seenUp := make(map[string]bool)
	addUpBin := func(bin string) {
		bin = strings.TrimSpace(bin)
		if bin == "" || seenUp[bin] {
			return
		}
		seenUp[bin] = true
		resolved := bin
		if !filepath.IsAbs(resolved) && !strings.ContainsAny(resolved, `/\`) {
			if found, err := exec.LookPath(resolved); err == nil {
				resolved = found
			}
		}
		if h, err := cache.HashFile(resolved); err == nil {
			upParts = append(upParts, bin+"="+h)
		} else {
			upParts = append(upParts, bin+"=missing")
		}
	}
	if suite != nil {
		if suite.UpstreamRef != nil {
			addUpBin(suite.UpstreamRef.BinaryPath)
		}
		for _, ds := range suite.DiffSuites {
			addUpBin(ds.Upstream.Binary)
		}
	}
	sort.Strings(upParts)

	flagsSig := fmt.Sprintf("only=%s|skipTern=%v|skipPty=%v|skipDiff=%v|seed=%d|static=%v|base=%s|verifyRec=%s",
		strings.Join(normalizeFilters(opts.Only), ","),
		opts.SkipTern, opts.SkipPTY, opts.SkipDiff,
		opts.HeldOutSeed, opts.StaticGates,
		opts.BaselineFile, opts.VerifyRecordingsDir,
	)
	inputs.UpstreamRev = strings.Join(upParts, ",") + "|" + flagsSig

	// Hash repo source files (excluding cache dir / record dir / work root if nested inside repo).
	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot != "" {
		var excludeAbs []string
		for _, d := range []string{opts.CacheDir, opts.RecordDir, opts.WorkRoot} {
			if strings.TrimSpace(d) != "" {
				if abs, err := filepath.Abs(d); err == nil {
					excludeAbs = append(excludeAbs, abs)
				}
			}
		}
		if m, err := hashDirExcluding(repoRoot, []string{".go", ".mod", ".json"}, excludeAbs); err == nil {
			inputs.SourceDigests = m
		}
	}

	return cache.CacheKey(inputs)
}

func resolveSuiteRel(baseDir, p string) string {
	if filepath.IsAbs(p) || baseDir == "" {
		return p
	}
	return filepath.Join(baseDir, p)
}

func hashDirExcluding(dir string, exts []string, excludeAbs []string) (map[string]string, error) {
	absRoot, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	extSet := make(map[string]bool, len(exts))
	for _, e := range exts {
		extSet[strings.ToLower(e)] = true
	}
	out := make(map[string]string)
	err = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == ".devenv" {
				return filepath.SkipDir
			}
			for _, ex := range excludeAbs {
				if path == ex || strings.HasPrefix(path, ex+string(filepath.Separator)) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if len(extSet) > 0 && !extSet[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		sum, err := cache.HashFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			rel = path
		}
		out[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
