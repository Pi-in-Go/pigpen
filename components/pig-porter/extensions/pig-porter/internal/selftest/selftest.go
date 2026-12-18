// Package selftest implements pig-porter's planted-bug self-test harness.
// It plants representative defects in isolated temporary directories and proves
// every gate catches its exact intended defect while a clean control passes 100%.
package selftest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/cache"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/delivery"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/drift"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/explore"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fromtests"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/runner"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

// CheckResult records the outcome of one planted-bug or clean-control self-test.
type CheckResult struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // planted-defect | clean-control
	Passed     bool   `json:"passed"`
	Expected   string `json:"expected"`
	Observed   string `json:"observed"`
	DurationMs int64  `json:"durationMs"`
}

// Report summarizes the full selftest run.
type Report struct {
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	DurationMs int64         `json:"durationMs"`
	Checks     []CheckResult `json:"checks"`
}

// OK reports whether every self-test check passed.
func (r *Report) OK() bool {
	return r != nil && r.Failed == 0 && r.Passed > 0
}

// RunSelfTest executes all planted-defect checks and the clean-control fixture
// in isolated temporary directories.
func RunSelfTest() *Report {
	start := time.Now()
	rep := &Report{}

	checks := []func() CheckResult{
		checkMalformedStatusEscapedPipe,
		checkBrokenEvidenceRef,
		checkDenominatorMismatch,
		checkShrunkTestBaseline,
		checkPlantedPanicTodoStub,
		checkLoosenedRecordingManifest,
		checkStaleAllowlistEntry,
		checkCacheInvalidationOnMutation,
		checkHeldOutPerturbDeterminism,
		checkUnguardedPanicAndErrorPath,
		checkFlowCaptureAndSubstitution,
		checkDeliveryBudgetTruncationAndSlice,
		checkZeroGoFilesScanned,
		checkOhmyGOASTRules,
		checkGoModLocalReplace,
		checkDegradedStrictEscalation,
		checkFromTestsEmptyExtraction,
		checkFromTestsReservoirDeterminism,
		checkExploreHiddenDistinguishingSuffix,
		checkRepositoryRepoProvenanceDrift,
		checkCleanControlFixture,
	}

	for _, fn := range checks {
		res := fn()
		rep.Checks = append(rep.Checks, res)
		if res.Passed {
			rep.Passed++
		} else {
			rep.Failed++
		}
	}
	rep.DurationMs = time.Since(start).Milliseconds()
	return rep
}

func checkMalformedStatusEscapedPipe() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-malformed-status-escaped-pipe",
		Kind:     "planted-defect",
		Expected: "SHIFTED_COLUMNS caught by fleet.AuditRepo and escaped pipe parsed by ParseMarkdownTable",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-pipe-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	pDir := filepath.Join(dir, "piglets", "demo", "proof")
	if err := os.MkdirAll(pDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	parityMD := "| Capability | Ref | Status | Impl |\n|---|---|---|---|\n| Plan Mode (`/plan [off\\|<msg>]`) | `plan.ts` | PORTED | `plan.go` |\n"
	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "piglets", "demo", "PARITY.md"): []byte(parityMD),
		filepath.Join(pDir, "STATUS.jsonl"):                []byte(`{"id":"cmd:plan","status":"off\\","piglet":"PORTED","evidence":"piglets/demo/PARITY.md"}` + "\n"),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	audit := fleet.AuditFleet(fl)
	caughtShift := hasIssueCode(audit, "SHIFTED_COLUMNS")
	tbl := fleet.ParseMarkdownTable(parityMD)
	parsedOK := tbl != nil && len(tbl.Rows) == 1 && len(tbl.Rows[0]) == 4 && tbl.Rows[0][2] == "PORTED"

	res.Passed = caughtShift && parsedOK
	res.Observed = fmt.Sprintf("caughtShift=%v parsedTableOK=%v", caughtShift, parsedOK)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkBrokenEvidenceRef() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-broken-evidence-ref",
		Kind:     "planted-defect",
		Expected: "BROKEN_EVIDENCE_REF caught by fleet.AuditRepo",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-evref-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	pDir := filepath.Join(dir, "piglets", "demo", "proof")
	if err := os.MkdirAll(pDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := os.WriteFile(filepath.Join(pDir, "STATUS.jsonl"), []byte(`{"id":"tool:read","status":"ported","piglet":"read.go","evidence":"does/not/exist_test.go:TestRead"}`+"\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	audit := fleet.AuditFleet(fl)
	caught := hasIssueCode(audit, "BROKEN_EVIDENCE_REF")
	res.Passed = caught
	res.Observed = fmt.Sprintf("caughtBrokenEvidence=%v issues=%d", caught, len(audit.Issues))
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkDenominatorMismatch() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-denominator-mismatch",
		Kind:     "planted-defect",
		Expected: "DENOMINATOR_MISMATCH caught by fleet.AuditRepo",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-denom-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	pDir := filepath.Join(dir, "piglets", "demo", "proof")
	if err := os.MkdirAll(pDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := writeFiles(map[string][]byte{
		filepath.Join(pDir, "STATUS.jsonl"):   []byte(`{"id":"tool:a","status":"ported","piglet":"a.go"}` + "\n"),
		filepath.Join(pDir, "inventory.json"): []byte(`{"schemaVersion":1,"items":[{"id":"tool:a"},{"id":"tool:b"}]}`),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	audit := fleet.AuditFleet(fl)
	caught := hasIssueCode(audit, "DENOMINATOR_MISMATCH")
	res.Passed = caught
	res.Observed = fmt.Sprintf("caughtDenominatorMismatch=%v", caught)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkShrunkTestBaseline() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-shrunk-test-baseline",
		Kind:     "planted-defect",
		Expected: "gates.CheckBaseline catches dropped test/assertion and added skip",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-base-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	origTest := `package sample
import "testing"
func TestOne(t *testing.T) { t.Run("a", func(t *testing.T) { if false { t.Fatal("x") } }) }
func TestTwo(t *testing.T) { if false { t.Error("y") } }
`
	shrunkTest := `package sample
import "testing"
func TestOne(t *testing.T) { t.Skip("skipped") }
`
	testFile := filepath.Join(dir, "sample_test.go")
	if err := os.WriteFile(testFile, []byte(origTest), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	prev, err := gates.ScanTestBaseline(dir)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := os.WriteFile(testFile, []byte(shrunkTest), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	cur, err := gates.ScanTestBaseline(dir)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep := gates.CheckBaseline(prev, cur)
	res.Passed = !rep.OK() && len(rep.Violations) >= 3
	res.Observed = fmt.Sprintf("ok=%v violations=%d", rep.OK(), len(rep.Violations))
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkPlantedPanicTodoStub() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-planted-panic-todo-stub",
		Kind:     "planted-defect",
		Expected: "gates.CheckStaticGates catches PANIC_STUB",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-stub-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	src := `package sample
func DoWork() { panic("TODO: implement me") }
`
	if err := os.WriteFile(filepath.Join(dir, "work.go"), []byte(src), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep, err := gates.CheckStaticGates(dir, gates.StaticGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caught := false
	for _, f := range rep.Findings {
		if f.Code == "PANIC_STUB" {
			caught = true
			break
		}
	}
	res.Passed = !rep.OK() && caught
	res.Observed = fmt.Sprintf("ok=%v caughtPanicStub=%v", rep.OK(), caught)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkLoosenedRecordingManifest() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-loosened-recording-manifest",
		Kind:     "planted-defect",
		Expected: "gates.VerifyRecordingManifest catches anti-loosening and SHA-256 tamper",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-rec-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := os.WriteFile(filepath.Join(dir, "rec.jsonl"), []byte("tampered-payload\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	prev := &gates.RecordingManifest{
		SchemaVersion: 1,
		Strict:        true,
		CasesCount:    5,
		CasesHash:     gates.ComputeCasesHash([]string{"c1", "c2", "c3", "c4", "c5"}),
		Files:         map[string]string{"rec.jsonl": "0000000000000000000000000000000000000000000000000000000000000000"},
	}
	cur := gates.RecordingManifest{
		SchemaVersion: 1,
		Strict:        false, // loosened!
		CasesCount:    2,     // shrunk!
		CasesHash:     gates.ComputeCasesHash([]string{"c1", "c2"}),
		Files:         map[string]string{"rec.jsonl": "deadbeef"},
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	mPath := filepath.Join(dir, "recorded-from.json")
	if err := os.WriteFile(mPath, raw, 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	rep, err := gates.VerifyRecordingManifest(mPath, dir, []string{"c1", "c2"}, prev)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.Passed = !rep.OK() && len(rep.Violations) >= 3
	res.Observed = fmt.Sprintf("ok=%v violations=%d", rep.OK(), len(rep.Violations))
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkStaleAllowlistEntry() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-stale-allowlist-entry",
		Kind:     "planted-defect",
		Expected: "runner.RunSuite fails on non-optional zero-hit allowlist entry",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-stale-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	alJSON := `{"entries":[{"id":"stale-rule-1","channel":"e2e","case":"*","subject":"*","class":"ON_PURPOSE","exact":"never-seen","refFile":"REF.md","refTerms":["documented"],"why":"planted stale entry"}]}`
	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "REF.md"):         []byte("documented divergence\n"),
		filepath.Join(dir, "allowlist.json"): []byte(alJSON),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	suite := &spec.Suite{
		Name:          "selftest-stale",
		Binary:        "/bin/true",
		BaseDir:       dir,
		AllowlistFile: "allowlist.json",
	}
	rep, err := runner.RunSuite(context.Background(), suite, runner.RunOptions{RepoRoot: dir}, runner.RunnerDeps{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caughtStale := false
	for _, e := range rep.AllowlistErrors {
		if strings.Contains(e, "stale allowlist entry") && strings.Contains(e, "stale-rule-1") {
			caughtStale = true
			break
		}
	}
	res.Passed = !rep.OK() && caughtStale
	res.Observed = fmt.Sprintf("suiteOK=%v caughtStale=%v", rep.OK(), caughtStale)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkCacheInvalidationOnMutation() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-cache-invalidation-on-mutation",
		Kind:     "planted-defect",
		Expected: "cache.CacheKey + cache.Store invalidates immediately when binary or source digest mutates",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-cache-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	binPath := filepath.Join(dir, "fake-bin")
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	srcPath := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(binPath, []byte("binary-v1"), 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := os.WriteFile(srcPath, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	binH1, _ := cache.HashFile(binPath)
	srcH1, _ := cache.HashDir(srcDir, []string{".go"})
	k1 := cache.CacheKey(cache.KeyInputs{
		BinaryDigest:  binH1,
		SourceDigests: srcH1,
	})
	store := cache.NewStore(filepath.Join(dir, "cache"))
	if err := store.Store(k1, map[string]any{"ok": true}, nil); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	_, hit1 := store.Lookup(k1)

	// Mutate binary -> key MUST change and miss cache.
	if err := os.WriteFile(binPath, []byte("binary-v2-mutated"), 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	binH2, _ := cache.HashFile(binPath)
	k2 := cache.CacheKey(cache.KeyInputs{
		BinaryDigest:  binH2,
		SourceDigests: srcH1,
	})
	_, hitAfterBin := store.Lookup(k2)

	// Restore binary and mutate source file -> key MUST change and miss cache.
	if err := os.WriteFile(binPath, []byte("binary-v1"), 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := os.WriteFile(srcPath, []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	srcH2, _ := cache.HashDir(srcDir, []string{".go"})
	k3 := cache.CacheKey(cache.KeyInputs{
		BinaryDigest:  binH1,
		SourceDigests: srcH2,
	})
	_, hitAfterSrc := store.Lookup(k3)

	res.Passed = hit1 && !hitAfterBin && !hitAfterSrc && k1 != k2 && k1 != k3 && k2 != k3
	res.Observed = fmt.Sprintf("initialHit=%v binMutHit=%v srcMutHit=%v distinctKeys=%v",
		hit1, hitAfterBin, hitAfterSrc, k1 != k2 && k1 != k3 && k2 != k3)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkHeldOutPerturbDeterminism() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-heldout-perturb-determinism",
		Kind:     "planted-defect",
		Expected: "gates.PerturbArgs deterministically generates distinct, JSON-valid held-out perturbations",
	}
	schema := map[string]any{
		"properties": map[string]any{
			"path":    map[string]any{"type": "string"},
			"limit":   map[string]any{"type": "integer"},
			"verbose": map[string]any{"type": "boolean"},
			"tags":    map[string]any{"type": "array"},
		},
	}
	args := map[string]any{
		"path":    "notes.txt",
		"limit":   5,
		"verbose": true,
		"tags":    []any{"alpha", "beta", "gamma"},
	}

	p1 := gates.PerturbArgs(1337, schema, args)
	p2 := gates.PerturbArgs(1337, schema, args)
	p3 := gates.PerturbArgs(9001, schema, args)

	deterministic := reflect.DeepEqual(p1, p2)
	distinctAcrossSeeds := !reflect.DeepEqual(p1, p3)
	allValidAndMutated := len(p1) >= 6
	for _, v := range p1 {
		if reflect.DeepEqual(v.Args, args) {
			allValidAndMutated = false
			break
		}
		if raw, err := json.Marshal(v.Args); err != nil || !json.Valid(raw) {
			allValidAndMutated = false
			break
		}
	}

	res.Passed = deterministic && distinctAcrossSeeds && allValidAndMutated
	res.Observed = fmt.Sprintf("variants=%d deterministic=%v distinctSeeds=%v validMutated=%v",
		len(p1), deterministic, distinctAcrossSeeds, allValidAndMutated)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkUnguardedPanicAndErrorPath() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-unguarded-panic-errorpath",
		Kind:     "planted-defect",
		Expected: "gates.CheckErrorPaths rejects unguarded panic(...) and _ = os.WriteFile(...) while allowing // INFALLIBLE:",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-errpath-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	badSrc := `package sample
import "os"
func Bad() {
	_ = os.WriteFile("x.txt", []byte("hi"), 0o644)
	panic("unguarded failure")
}
func Excused() {
	// INFALLIBLE: compile-time constant invariant
	panic("excused invariant")
}
`
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte(badSrc), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep, err := gates.CheckErrorPaths(dir, gates.ErrorPathGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	var gotPanic, gotDiscard bool
	for _, f := range rep.Findings {
		if f.Code == "UNGUARDED_PANIC" && f.Func == "Bad" {
			gotPanic = true
		}
		if f.Code == "DISCARDED_ERROR" && f.Func == "Bad" {
			gotDiscard = true
		}
	}
	excusedOnly := rep.Excused == 1 && len(rep.Findings) == 2
	res.Passed = !rep.OK() && gotPanic && gotDiscard && excusedOnly
	res.Observed = fmt.Sprintf("ok=%v panic=%v discard=%v excused=%d findings=%d", rep.OK(), gotPanic, gotDiscard, rep.Excused, len(rep.Findings))
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkFlowCaptureAndSubstitution() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-flow-capture-and-substitution",
		Kind:     "planted-defect",
		Expected: "CaptureFlowVars extracts RFC 6901 pointer, ExpandFlowVars substitutes {{var}}, and rejects .. traversal",
	}
	vars := make(map[string]string)
	err := runner.CaptureFlowVars(
		map[string]string{"itemId": "/data/items/0/id"},
		[]string{`{"data":{"items":[{"id":"item-42"}]}}`},
		vars,
	)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	expanded, err := runner.ExpandFlowVars(map[string]any{"path": "items/{{itemId}}.json"}, vars)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	subOK := expanded["path"] == "items/item-42.json"

	_, travErr := runner.ExpandFlowVars(
		map[string]any{"path": "items/{{evil}}"},
		map[string]string{"evil": "../etc/passwd"},
	)
	_, dotdotErr := runner.ExpandFlowVars(
		map[string]any{"path": "items/{{evil}}/cfg"},
		map[string]string{"evil": ".."},
	)
	rejectedTraversal := travErr != nil && dotdotErr != nil

	res.Passed = subOK && rejectedTraversal
	res.Observed = fmt.Sprintf("captured=%q subOK=%v rejectedTraversal=%v", vars["itemId"], subOK, rejectedTraversal)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkDeliveryBudgetTruncationAndSlice() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-delivery-budget-truncation-and-slice",
		Kind:     "planted-defect",
		Expected: "BudgetManager truncates >32 KiB payload and Query supports RFC 6901 JSON Pointer + offset/limit",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-delivery-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	type row struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	items := make([]row, 0, 200)
	pad := strings.Repeat("x", 220)
	for i := 0; i < 200; i++ {
		items = append(items, row{ID: fmt.Sprintf("r-%03d", i), Body: pad})
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	mgr := delivery.NewBudgetManager(dir, delivery.DefaultMaxBytes)
	bRes := mgr.Budget("selftest-big", string(raw))
	ptrOut, qErr := mgr.Query(bRes.ResultID, "/items", "", 5, 2)
	idOut, idErr := mgr.Query(bRes.ResultID, "/items/7/id", "", 0, 0)

	sliceOK := qErr == nil && strings.Contains(ptrOut, "r-005") && strings.Contains(ptrOut, "r-006") && !strings.Contains(ptrOut, "r-007")
	ptrOK := idErr == nil && strings.Contains(idOut, "r-007")
	res.Passed = bRes.Truncated && bRes.TotalBytes > delivery.DefaultMaxBytes && sliceOK && ptrOK
	res.Observed = fmt.Sprintf("truncated=%v totalBytes=%d sliceOK=%v ptrOK=%v", bRes.Truncated, bRes.TotalBytes, sliceOK, ptrOK)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkZeroGoFilesScanned() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-zero-go-files-scanned",
		Kind:     "planted-defect",
		Expected: "CheckStaticGates emits NO_GO_FILES_SCANNED and RunSuite rejects empty RepoRoot or 0-Go-file dir",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-zerogo-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("no production go files\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep, err := gates.CheckStaticGates(dir, gates.StaticGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caughtStatic := !rep.OK() && len(rep.Findings) == 1 && rep.Findings[0].Code == "NO_GO_FILES_SCANNED"

	suite := &spec.Suite{
		Name:   "selftest-zero-go",
		Agent:  "demo",
		Binary: "/bin/true",
	}
	_, emptyRootErr := runner.RunSuite(context.Background(), suite, runner.RunOptions{StaticGates: true}, runner.RunnerDeps{})
	suiteRep, sErr := runner.RunSuite(context.Background(), suite, runner.RunOptions{
		StaticGates: true,
		RepoRoot:    dir,
	}, runner.RunnerDeps{})
	caughtRunner := emptyRootErr != nil && sErr == nil && suiteRep != nil && !suiteRep.OK()

	res.Passed = caughtStatic && caughtRunner
	res.Observed = fmt.Sprintf("caughtStatic=%v caughtRunner=%v emptyRootErr=%v", caughtStatic, caughtRunner, emptyRootErr != nil)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkOhmyGOASTRules() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-ohmygo-ast-rules",
		Kind:     "planted-defect",
		Expected: "CheckErrorPaths catches DEFER_IN_LOOP, MUTEX_COPY, CTX_BACKGROUND, ERRORF_NO_WRAP",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-ast-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	src := `package sample

import (
	"context"
	"fmt"
	"os"
	"sync"
)

func Bad(ctx context.Context, mu sync.Mutex, files []string, err error) error {
	_ = ctx
	mu.Lock()
	mu.Unlock()
	for _, p := range files {
		f, oerr := os.Open(p)
		if oerr == nil {
			defer f.Close()
		}
	}
	_ = context.Background()
	return fmt.Errorf("failed: %v", err)
}
`
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte(src), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep, err := gates.CheckErrorPaths(dir, gates.ErrorPathGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	seen := make(map[string]bool)
	for _, f := range rep.Findings {
		seen[f.Code] = true
	}
	allCaught := seen["DEFER_IN_LOOP"] && seen["MUTEX_COPY"] && seen["CTX_BACKGROUND"] && seen["ERRORF_NO_WRAP"]
	sg, sgErr := gates.CheckStaticGates(dir, gates.StaticGateOptions{})
	staticBlocked := sgErr == nil && sg != nil && !sg.OK()

	res.Passed = !rep.OK() && allCaught && staticBlocked
	res.Observed = fmt.Sprintf("defer=%v mutex=%v ctxBg=%v errorf=%v staticBlocked=%v",
		seen["DEFER_IN_LOOP"], seen["MUTEX_COPY"], seen["CTX_BACKGROUND"], seen["ERRORF_NO_WRAP"], staticBlocked)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkGoModLocalReplace() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-gomod-local-replace",
		Kind:     "planted-defect",
		Expected: "CheckGoMod and CheckStaticGates catch LOCAL_REPLACE pointing outside repoRoot",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-gomod-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "go.mod"):  []byte("module example.com/selftest\n\ngo 1.24\n\nreplace example.com/ext => ../outside-dep\n"),
		filepath.Join(dir, "main.go"): []byte("package main\nfunc main() {}\n"),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	gmRep, err := gates.CheckGoMod(dir, gates.GoModGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caughtGoMod := !gmRep.OK() && len(gmRep.Findings) == 1 && gmRep.Findings[0].Code == "LOCAL_REPLACE"

	sgRep, err := gates.CheckStaticGates(dir, gates.StaticGateOptions{})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caughtStatic := !sgRep.OK() && len(sgRep.Findings) == 1 && sgRep.Findings[0].Code == "LOCAL_REPLACE"

	res.Passed = caughtGoMod && caughtStatic
	res.Observed = fmt.Sprintf("caughtGoMod=%v caughtStatic=%v", caughtGoMod, caughtStatic)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkDegradedStrictEscalation() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-degraded-strict-escalation",
		Kind:     "planted-defect",
		Expected: "degraded gate status passes non-strict but fails under --strict escalation",
	}

	stNonStrict, okNonStrict := gates.AggregateGateStatus(false, gates.GateStatusPass, gates.GateStatusDegraded)
	stStrict, okStrict := gates.AggregateGateStatus(true, gates.GateStatusPass, gates.GateStatusDegraded)

	dir, err := os.MkdirTemp("", "porter-selftest-strict-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := os.WriteFile(filepath.Join(dir, "warn.go"), []byte("package w\nimport \"context\"\nfunc F(ctx context.Context) { _ = ctx; _ = context.Background() }\n"), 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	sgNonStrict, _ := gates.CheckStaticGates(dir, gates.StaticGateOptions{Strict: false})
	sgStrict, _ := gates.CheckStaticGates(dir, gates.StaticGateOptions{Strict: true})

	aggOK := stNonStrict == gates.GateStatusDegraded && okNonStrict && stStrict == gates.GateStatusDegraded && !okStrict
	strictOK := sgNonStrict != nil && sgNonStrict.OK() && sgStrict != nil && !sgStrict.OK()

	res.Passed = aggOK && strictOK
	res.Observed = fmt.Sprintf("nonStrict=%s(%v) strict=%s(%v) staticStrictFailed=%v",
		stNonStrict, okNonStrict, stStrict, okStrict, sgStrict != nil && !sgStrict.OK())
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkFromTestsEmptyExtraction() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-fromtests-empty-extraction",
		Kind:     "planted-defect",
		Expected: "fromtests.Extract detects empty/missing test extraction and ignores commented/regex.test code",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-fromtests-empty-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "tests", "fake.test.ts"): []byte("// test(\"fake\", () => {})\nconst ok = /abc/.test(\"abc\");\n"),
		filepath.Join(dir, "tests", "test_none.py"): []byte("# def test_commented(): pass\ndef helper(): return 1\n"),
		filepath.Join(dir, "main_test.go"):          []byte("package m\nfunc helper() {}\n"),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	rep, err := fromtests.Extract(fromtests.Options{Root: dir, Seed: 7, MaxCases: 10})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	emptyDetected := rep.TotalFound == 0 && rep.SampledCount == 0 && len(rep.Scenarios) == 0
	res.Passed = emptyDetected
	res.Observed = fmt.Sprintf("files=%d totalFound=%d sampled=%d", rep.FilesScanned, rep.TotalFound, rep.SampledCount)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkFromTestsReservoirDeterminism() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-fromtests-reservoir-determinism",
		Kind:     "planted-defect",
		Expected: "fromtests.Extract parses TS/Python/Rust/Go and yields deterministic seed-bound reservoir samples",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-fromtests-det-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	var goBuf, pyBuf, rsBuf, tsBuf strings.Builder
	goBuf.WriteString("package p\nimport \"testing\"\n")
	tsBuf.WriteString("describe(\"suite\", () => {\n")
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&goBuf, "func TestGo%02d(t *testing.T) {}\n", i)
		fmt.Fprintf(&pyBuf, "def test_py_%02d():\n    assert True\n", i)
		fmt.Fprintf(&rsBuf, "#[test]\nfn test_rs_%02d() {}\n", i)
		fmt.Fprintf(&tsBuf, "  it(\"ts case %02d\", () => {});\n", i)
	}
	tsBuf.WriteString("});\n")

	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "p_test.go"):            []byte(goBuf.String()),
		filepath.Join(dir, "tests", "test_app.py"): []byte(pyBuf.String()),
		filepath.Join(dir, "lib.rs"):               []byte(rsBuf.String()),
		filepath.Join(dir, "tests", "app.test.ts"): []byte(tsBuf.String()),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	r1a, err := fromtests.Extract(fromtests.Options{Root: dir, Seed: 1337, MaxCases: 8})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	r1b, err := fromtests.Extract(fromtests.Options{Root: dir, Seed: 1337, MaxCases: 8})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	r2, err := fromtests.Extract(fromtests.Options{Root: dir, Seed: 7331, MaxCases: 8})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	j1a, _ := json.Marshal(r1a.Cases)
	j1b, _ := json.Marshal(r1b.Cases)
	j2, _ := json.Marshal(r2.Cases)
	sameSeedOK := string(j1a) == string(j1b)
	diffSeedOK := string(j1a) != string(j2)
	countsOK := r1a.TotalFound == 24 && r1a.SampledCount == 8 && len(r1a.Scenarios) == 8

	res.Passed = countsOK && sameSeedOK && diffSeedOK
	res.Observed = fmt.Sprintf("total=%d sampled=%d sameSeed=%v diffSeed=%v", r1a.TotalFound, r1a.SampledCount, sameSeedOK, diffSeedOK)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkExploreHiddenDistinguishingSuffix() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-explore-hidden-suffix-bug",
		Kind:     "planted-defect",
		Expected: "explore.Verify catches hidden state bug sharing immediate outputs via W-method suffix and shrinks counterexample",
	}

	makeRunner := func(buggy bool) explore.Runner {
		return explore.RunnerFunc(func(_ context.Context, actions []explore.Action) (explore.RunResult, error) {
			phase := 0
			steps := make([]explore.StepResult, 0, len(actions))
			for _, a := range actions {
				switch a.Name {
				case "step":
					if buggy {
						if phase > 0 && phase < 2 {
							phase++
						}
					} else if phase < 2 {
						phase++
					}
					steps = append(steps, explore.StepResult{Output: "ok"})
				case "probe":
					if phase == 2 {
						steps = append(steps, explore.StepResult{Output: "1"})
					} else {
						steps = append(steps, explore.StepResult{Output: "0"})
					}
				}
			}
			return explore.RunResult{
				Steps:      steps,
				FinalState: map[string]any{"phase": phase},
			}, nil
		})
	}

	ctx := context.Background()
	ref := makeRunner(false)
	g, err := explore.Explore(ctx, explore.Config{
		Name:    "hidden-suffix-selftest",
		Bounds:  explore.Bounds{States: 20, Depth: 5},
		Seed:    42,
		Actions: []explore.Action{{Name: "step"}, {Name: "probe"}},
	}, ref)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	ver, err := explore.Verify(ctx, g, ref, makeRunner(true))
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caught := !ver.OK() && len(ver.Failures) > 0
	minSeq := ""
	if len(ver.Failures) > 0 {
		minSeq = strings.Join(ver.Failures[0].MinimalSequence, " -> ")
	}
	shrunkOK := minSeq == "step -> step -> probe"
	res.Passed = len(g.States) == 3 && caught && shrunkOK
	res.Observed = fmt.Sprintf("states=%d caught=%v minimal=%q", len(g.States), caught, minSeq)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkRepositoryRepoProvenanceDrift() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "defect-provenance-repository-repo-drift",
		Kind:     "planted-defect",
		Expected: "drift.CompareDrift catches upstream drift via repository/repo/version+sha provenance keys",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-prov-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	fhDir := filepath.Join(dir, "pig-freehand", "components", "freehand")
	pgDir := filepath.Join(dir, "piggy")
	if err := os.MkdirAll(fhDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := os.MkdirAll(pgDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := writeFiles(map[string][]byte{
		filepath.Join(fhDir, "provenance.json"): []byte(`{"upstreams":[{"name":"FreeHand","repository":"microsoft/FreeHand","revision":"a60d2bf0c0f1d26d81b2767942be0ee86b394fa9","path":"src/freehand/prompt.md"}]}`),
		filepath.Join(pgDir, "provenance.json"): []byte(`{"upstreams":[{"name":"earendil-works/pi (apps/p4)","repo":"https://github.com/earendil-works/pi","version":"1.8.0+41ab8bc45d","path":"apps/p4"}]}`),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	rep, err := drift.CompareDrift(context.Background(), fl, drift.Options{
		UpstreamMap: map[string]drift.TargetSpec{
			"https://github.com/microsoft/FreeHand": {
				URL:       "https://github.com/microsoft/FreeHand",
				TargetRev: "50ffa8842478ff61982d1b2b543fe8486412566c",
			},
			"https://github.com/earendil-works/pi": {
				URL:       "https://github.com/earendil-works/pi",
				TargetRev: "4952f7374a992341b5afb37b4488e7ea59524251",
			},
		},
	})
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	caught := rep.HasDrift() && rep.Counts[drift.ClassOriginalChangedPortStillOld] == 2 && rep.Counts[drift.ClassUnpinned] == 0
	res.Passed = caught
	res.Observed = fmt.Sprintf("hasDrift=%v old=%d unpinned=%d", rep.HasDrift(), rep.Counts[drift.ClassOriginalChangedPortStillOld], rep.Counts[drift.ClassUnpinned])
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func checkCleanControlFixture() CheckResult {
	start := time.Now()
	res := CheckResult{
		ID:       "clean-control-fixture",
		Kind:     "clean-control",
		Expected: "Clean fixture passes fleet audit, AST baseline, static gates, and recording integrity 100%",
	}
	dir, err := os.MkdirTemp("", "porter-selftest-clean-*")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(dir)

	// 1. Clean piglet parity files
	pDir := filepath.Join(dir, "piglets", "clean", "proof")
	if err := os.MkdirAll(pDir, 0o755); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "piglets", "clean", "PARITY.md"): []byte("| Cap | Status |\n|---|---|\n| Read | PORTED |\n"),
		filepath.Join(pDir, "STATUS.jsonl"):                 []byte(`{"id":"tool:read","status":"ported","piglet":"clean.go","evidence":"piglets/clean/PARITY.md"}` + "\n"),
		filepath.Join(pDir, "inventory.json"):               []byte(`{"schemaVersion":1,"items":[{"id":"tool:read"}]}`),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	auditOK := fleet.AuditFleet(fl).OK()

	// 2. Clean Go code + test baseline
	if err := writeFiles(map[string][]byte{
		filepath.Join(dir, "clean.go"):      []byte("package clean\nfunc Add(a, b int) int { return a + b }\n"),
		filepath.Join(dir, "clean_test.go"): []byte("package clean\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"bad\") } }\n"),
	}); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	base, _ := gates.ScanTestBaseline(dir)
	baseOK := gates.CheckBaseline(base, base).OK()
	staticRep, _ := gates.CheckStaticGates(dir, gates.StaticGateOptions{FailOnErrorPaths: true})
	staticOK := staticRep != nil && staticRep.OK()

	// 3. Clean recording manifest
	recPayload := []byte("ok-recording\n")
	if err := os.WriteFile(filepath.Join(dir, "rec.jsonl"), recPayload, 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	sum := sha256.Sum256(recPayload)
	cases := []string{"case-1"}
	man := gates.RecordingManifest{
		SchemaVersion: 1,
		Strict:        true,
		CasesCount:    1,
		CasesHash:     gates.ComputeCasesHash(cases),
		Files:         map[string]string{"rec.jsonl": hex.EncodeToString(sum[:])},
	}
	raw, err := json.Marshal(man)
	if err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	mPath := filepath.Join(dir, "recorded-from.json")
	if err := os.WriteFile(mPath, raw, 0o644); err != nil {
		res.Observed = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	recRep, _ := gates.VerifyRecordingManifest(mPath, dir, cases, &man)
	recOK := recRep != nil && recRep.OK()

	res.Passed = auditOK && baseOK && staticOK && recOK
	res.Observed = fmt.Sprintf("audit=%v baseline=%v static=%v recording=%v", auditOK, baseOK, staticOK, recOK)
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func writeFiles(files map[string][]byte) error {
	for path, content := range files {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func hasIssueCode(rep *fleet.FleetAuditReport, code string) bool {
	if rep == nil {
		return false
	}
	for _, iss := range rep.Issues {
		if iss.Code == code {
			return true
		}
	}
	return false
}

// FormatJSON renders Report as indented JSON.
func (r *Report) FormatJSON() (string, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

// FormatMarkdown renders Report as a Markdown summary table.
func (r *Report) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Porter Planted-Bug Self-Test Report\n\n")
	verdict := "PASS"
	if !r.OK() {
		verdict = "FAIL"
	}
	fmt.Fprintf(&b, "- **Verdict:** **%s** (%d passed, %d failed in %dms)\n\n", verdict, r.Passed, r.Failed, r.DurationMs)
	b.WriteString("| ID | Kind | Status | Duration | Observed |\n")
	b.WriteString("| --- | --- | --- | ---: | --- |\n")
	for _, c := range r.Checks {
		st := "PASS"
		if !c.Passed {
			st = "FAIL"
		}
		obs := strings.ReplaceAll(c.Observed, "|", `\|`)
		fmt.Fprintf(&b, "| `%s` | `%s` | **%s** | %dms | %s |\n", c.ID, c.Kind, st, c.DurationMs, obs)
	}
	return b.String()
}
