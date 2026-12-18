// Package porter wires fleet verification and patch-hygiene gates.
// Gate status (pass|fail|degraded) and --strict escalation are adapted from
// boracomet/ohmyGO (github.com/boracomet/ohmyGO, MIT, internal/gate/gate.go).
package porter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/cache"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/drift"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/planner"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/runner"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/selftest"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

// Exit codes for the porter CLI.
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
	ExitDrift = 3
	ExitGaps  = 4
)

// Exported aliases for fleet, drift, planner, and selftest types.
type (
	Fleet            = fleet.Fleet
	FleetAuditReport = fleet.FleetAuditReport
	GapReport        = fleet.GapReport
	DriftReport      = drift.DriftReport
	WorkOrderPlan    = planner.Plan
	SelfTestReport   = selftest.Report
	PatchCheckOptions = gates.PatchCheckOptions
	PatchCheckReport  = gates.PatchCheckReport
)

// FleetOptions configures fleet subcommands.
type FleetOptions struct {
	Roots       []string
	Repos       []string
	PortsFile   string
	UpstreamMap string
	GroupBy     string // repo | status | host-api
	Format      string // md | json
	OutFile     string
	Strict      bool
	RepairJSONL bool
	CacheDir    string
	Fetch       bool
	BaselineDir string
	ExecTests   bool
	ExecSuites  bool
	ExcludeDirs []string
}

// FleetCommandResult holds the rendered output and recommended exit code for a fleet subcommand.
type FleetCommandResult struct {
	ExitCode int
	Output   string
}

// GoModuleTestResult records one `go test -shuffle=on -race ./...` execution inside `fleet verify --exec-tests`.
type GoModuleTestResult struct {
	ModuleDir      string `json:"moduleDir"`
	Status         string `json:"status"` // pass | fail | degraded
	OK             bool   `json:"ok"`
	Skipped        bool   `json:"skipped,omitempty"`
	SkipReason     string `json:"skipReason,omitempty"`
	DegradedReason string `json:"degradedReason,omitempty"`
	DurationMs     int64  `json:"durationMs"`
	Output         string `json:"output,omitempty"`
}

// SuiteVerifySummary records one declarative `porter verify` suite execution inside `fleet verify --exec-suites`.
type SuiteVerifySummary struct {
	SuiteFile      string `json:"suiteFile"`
	Status         string `json:"status"` // pass | fail | degraded
	OK             bool   `json:"ok"`
	Skipped        bool   `json:"skipped,omitempty"`
	SkipReason     string `json:"skipReason,omitempty"`
	DegradedReason string `json:"degradedReason,omitempty"`
	Passed         int    `json:"passed"`
	Failed         int    `json:"failed"`
	SkippedCases   int    `json:"skippedCases"`
	Error          string `json:"error,omitempty"`
}

// RepoVerifyResult summarizes all verification gates executed for one repository.
type RepoVerifyResult struct {
	Repo            string                  `json:"repo"`
	Path            string                  `json:"path"`
	Status          string                  `json:"status"` // pass | fail | degraded
	OK              bool                    `json:"ok"`
	AuditOK         bool                    `json:"auditOk"`
	StaticGate      *gates.StaticGateReport `json:"staticGate,omitempty"`
	StaticGateOK    bool                    `json:"staticGateOk"`
	GoMod           *gates.GoModReport      `json:"goMod,omitempty"`
	GoModOK         bool                    `json:"goModOk"`
	Baseline        *gates.BaselineReport   `json:"baseline,omitempty"`
	BaselinePath    string                  `json:"baselinePath,omitempty"`
	BaselineOK      bool                    `json:"baselineOk"`
	GoTests         []GoModuleTestResult    `json:"goTests,omitempty"`
	GoTestsOK       bool                    `json:"goTestsOk"`
	Suites          []SuiteVerifySummary    `json:"suites,omitempty"`
	SuitesOK        bool                    `json:"suitesOk"`
	DegradedReasons []string                `json:"degradedReasons,omitempty"`
	Errors          []string                `json:"errors,omitempty"`
}

// FleetVerifyReport summarizes multi-gate verification across the entire fleet.
type FleetVerifyReport struct {
	Status     string                  `json:"status"` // pass | fail | degraded
	Strict     bool                    `json:"strict,omitempty"`
	Audit      *fleet.FleetAuditReport `json:"audit"`
	Repos      []RepoVerifyResult      `json:"repos"`
	TotalRepos int                     `json:"totalRepos"`
	Passed     int                     `json:"passed"`
	Failed     int                     `json:"failed"`
	Degraded   int                     `json:"degraded,omitempty"`
}

// OK reports whether every repo passed all enabled verification gates (treating
// degraded gates as failing when Strict is true).
func (r *FleetVerifyReport) OK() bool {
	if r == nil || r.Failed != 0 || (r.Audit != nil && !r.Audit.OK()) {
		return false
	}
	if r.Strict && r.Degraded > 0 {
		return false
	}
	return true
}

// RunSelfTest runs the planted-bug self-test suite.
func RunSelfTest() *SelfTestReport {
	return selftest.RunSelfTest()
}

// RunFleet executes a fleet subcommand (discover|status|audit|gaps|drift|plan|verify|report).
func RunFleet(ctx context.Context, subcmd string, opts FleetOptions) (*FleetCommandResult, error) {
	roots := collectRoots(opts.Roots, opts.Repos)
	if len(roots) == 0 {
		return nil, fmt.Errorf("fleet %s: at least one --root or --repo is required", subcmd)
	}
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "md"
	}

	// Optional content-addressed cache lookup for read-only fleet reports & verify.
	var store *cache.Store
	var cacheKey string
	if strings.TrimSpace(opts.CacheDir) != "" && !opts.RepairJSONL && !opts.Fetch {
		store = cache.NewStore(opts.CacheDir)
		digests := make(map[string]string)
		cacheAbs, _ := filepath.Abs(opts.CacheDir)
		exts := []string{".json", ".jsonl", ".md", ".txt"}
		if strings.EqualFold(strings.TrimSpace(subcmd), "verify") {
			exts = []string{".go", ".mod", ".json", ".jsonl", ".md", ".txt"}
		}
		for _, r := range roots {
			if m, err := hashFleetDir(r, exts, cacheAbs); err == nil {
				for k, v := range m {
					digests[r+"/"+k] = v
				}
			}
		}
		suiteDigests := make(map[string]string)
		if strings.TrimSpace(opts.BaselineDir) != "" {
			if m, err := hashFleetDir(opts.BaselineDir, []string{".json"}, cacheAbs); err == nil {
				for k, v := range m {
					suiteDigests["baseline:"+k] = v
				}
			}
		}
		excludes := collectRoots(opts.ExcludeDirs, nil)
		sort.Strings(excludes)
		cacheKey = cache.CacheKey(cache.KeyInputs{
			UpstreamRev: fmt.Sprintf("%s|%s|%s|%s|strict=%v|base=%s|tests=%v|suites=%v|excl=%s",
				subcmd, opts.GroupBy, format, opts.UpstreamMap, opts.Strict,
				opts.BaselineDir, opts.ExecTests, opts.ExecSuites, strings.Join(excludes, ",")),
			SourceDigests: digests,
			SuiteDigests:  suiteDigests,
		})
		if entry, ok := store.Lookup(cacheKey); ok {
			var cached FleetCommandResult
			if err := json.Unmarshal(entry.Payload, &cached); err == nil {
				if !strings.EqualFold(strings.TrimSpace(subcmd), "verify") || cached.ExitCode == ExitOK {
					if opts.OutFile != "" {
						if err := writeOutFile(opts.OutFile, cached.Output); err != nil {
							return nil, err
						}
					}
					return &cached, nil
				}
			}
		}
	}

	fl, err := fleet.Discover(roots, opts.PortsFile)
	if err != nil {
		return nil, err
	}

	var res FleetCommandResult

	switch strings.ToLower(strings.TrimSpace(subcmd)) {
	case "discover":
		out, err := renderOutput(format, fl, fl.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		res = FleetCommandResult{ExitCode: ExitOK, Output: out}

	case "status":
		audit := fleet.AuditFleet(fl)
		gaps := fleet.AggregateGaps(fl, "repo")
		type statusPayload struct {
			Fleet *fleet.Fleet            `json:"fleet"`
			Audit *fleet.FleetAuditReport `json:"audit"`
			Gaps  *fleet.GapReport        `json:"gaps"`
		}
		md := fl.FormatMarkdown() + "\n" + audit.FormatMarkdown()
		out, err := renderOutput(format, statusPayload{Fleet: fl, Audit: audit, Gaps: gaps}, md)
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if !audit.OK() {
			code = ExitFail
		} else if opts.Strict && gaps.TotalGaps > 0 {
			code = ExitGaps
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	case "audit":
		if opts.RepairJSONL {
			if err := repairFleetStatusJSONL(fl); err != nil {
				return nil, err
			}
			// Re-discover after repair so audit reflects repaired files.
			fl, err = fleet.Discover(roots, opts.PortsFile)
			if err != nil {
				return nil, err
			}
		}
		audit := fleet.AuditFleet(fl)
		out, err := renderOutput(format, audit, audit.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if !audit.OK() {
			code = ExitFail
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	case "verify":
		if opts.RepairJSONL {
			if err := repairFleetStatusJSONL(fl); err != nil {
				return nil, err
			}
			fl, err = fleet.Discover(roots, opts.PortsFile)
			if err != nil {
				return nil, err
			}
		}
		vrep := runFleetVerify(ctx, fl, opts)
		out, err := renderOutput(format, vrep, vrep.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if !vrep.OK() {
			code = ExitFail
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	case "gaps":
		groupBy := opts.GroupBy
		if groupBy == "" {
			groupBy = "repo"
		}
		gaps := fleet.AggregateGaps(fl, groupBy)
		out, err := renderOutput(format, gaps, gaps.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if gaps.TotalGaps > 0 {
			code = ExitGaps
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	case "drift":
		var upMap map[string]drift.TargetSpec
		if strings.TrimSpace(opts.UpstreamMap) != "" {
			upMap, err = drift.LoadUpstreamMap(opts.UpstreamMap)
			if err != nil {
				return nil, err
			}
		}
		dr, err := drift.CompareDrift(ctx, fl, drift.Options{
			Fetch:       opts.Fetch,
			UpstreamMap: upMap,
		})
		if err != nil {
			return nil, err
		}
		out, err := renderOutput(format, dr, dr.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if dr.HasDrift() {
			code = ExitDrift
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	case "plan":
		plan, err := BuildFleetPlan(ctx, opts)
		if err != nil {
			return nil, err
		}
		out, err := renderOutput(format, plan, plan.FormatMarkdown())
		if err != nil {
			return nil, err
		}
		res = FleetCommandResult{ExitCode: ExitOK, Output: out}

	case "report":
		audit := fleet.AuditFleet(fl)
		groupBy := opts.GroupBy
		if groupBy == "" {
			groupBy = "repo"
		}
		gaps := fleet.AggregateGaps(fl, groupBy)
		var upMap map[string]drift.TargetSpec
		if strings.TrimSpace(opts.UpstreamMap) != "" {
			upMap, err = drift.LoadUpstreamMap(opts.UpstreamMap)
			if err != nil {
				return nil, err
			}
		}
		dr, err := drift.CompareDrift(ctx, fl, drift.Options{
			Fetch:       opts.Fetch,
			UpstreamMap: upMap,
			Audit:       audit,
		})
		if err != nil {
			return nil, err
		}
		plan := planner.BuildWorkOrders(fl, audit, gaps, dr)
		type fullReport struct {
			Fleet *fleet.Fleet            `json:"fleet"`
			Audit *fleet.FleetAuditReport `json:"audit"`
			Gaps  *fleet.GapReport        `json:"gaps"`
			Drift *drift.DriftReport      `json:"drift"`
			Plan  *planner.Plan           `json:"plan"`
		}
		md := fl.FormatMarkdown() + "\n" + audit.FormatMarkdown() + "\n" + gaps.FormatMarkdown() + "\n" + dr.FormatMarkdown() + "\n" + plan.FormatMarkdown()
		out, err := renderOutput(format, fullReport{Fleet: fl, Audit: audit, Gaps: gaps, Drift: dr, Plan: plan}, md)
		if err != nil {
			return nil, err
		}
		code := ExitOK
		if !audit.OK() {
			code = ExitFail
		} else if dr.HasDrift() {
			code = ExitDrift
		} else if opts.Strict && gaps.TotalGaps > 0 {
			code = ExitGaps
		}
		res = FleetCommandResult{ExitCode: code, Output: out}

	default:
		return nil, fmt.Errorf("unknown fleet subcommand %q (want discover|status|audit|gaps|drift|plan|verify|report)", subcmd)
	}

	if store != nil && cacheKey != "" {
		if !strings.EqualFold(strings.TrimSpace(subcmd), "verify") || res.ExitCode == ExitOK {
			_ = store.Store(cacheKey, res, map[string]string{"subcmd": subcmd})
		}
	}
	if opts.OutFile != "" {
		if err := writeOutFile(opts.OutFile, res.Output); err != nil {
			return nil, err
		}
	}
	return &res, nil
}

func runFleetVerify(ctx context.Context, fl *fleet.Fleet, opts FleetOptions) *FleetVerifyReport {
	audit := fleet.AuditFleet(fl)
	auditByRepo := make(map[string]fleet.RepoAudit, len(audit.Repos))
	for _, ra := range audit.Repos {
		auditByRepo[ra.Repo] = ra
	}

	excludes := collectRoots(opts.ExcludeDirs, nil)
	rep := &FleetVerifyReport{
		Status:     gates.GateStatusPass,
		Strict:     opts.Strict,
		Audit:      audit,
		TotalRepos: len(fl.Repos),
	}

	for _, repo := range fl.Repos {
		ra, hasAudit := auditByRepo[repo.Name]
		auditOK := !hasAudit || ra.OK
		rv := RepoVerifyResult{
			Repo:         repo.Name,
			Path:         repo.Path,
			Status:       gates.GateStatusPass,
			OK:           auditOK,
			AuditOK:      auditOK,
			StaticGateOK: true,
			GoModOK:      true,
			BaselineOK:   true,
			GoTestsOK:    true,
			SuitesOK:     true,
		}
		var gateStatuses []string
		if !auditOK {
			gateStatuses = append(gateStatuses, gates.GateStatusFail)
			for _, iss := range ra.Issues {
				if iss.Severity == "error" {
					rv.Errors = append(rv.Errors, fmt.Sprintf("audit [%s] %s: %s", iss.Code, iss.File, iss.Message))
				}
			}
		} else {
			gateStatuses = append(gateStatuses, gates.GateStatusPass)
		}

		// b. Static anti-cheat & stub/panic gate on Go production packages under components/ and piglets/ (or repo root if neither exists).
		staticTargets := resolveStaticTargets(repo.Path)
		mergedStatic := &gates.StaticGateReport{}
		mods := discoverGoModules(repo.Path)
		for _, tgt := range staticTargets {
			sr, err := gates.CheckStaticGates(tgt, gates.StaticGateOptions{
				ExcludeDirs: excludes,
				Strict:      opts.Strict,
				SkipGoMod:   true,
			})
			if err != nil {
				rv.StaticGateOK = false
				rv.Errors = append(rv.Errors, fmt.Sprintf("static gate scan %s: %v", tgt, err))
				continue
			}
			mergedStatic.FilesScanned += sr.FilesScanned
			if sr.ErrorPaths != nil {
				if mergedStatic.ErrorPaths == nil {
					mergedStatic.ErrorPaths = &gates.ErrorPathReport{Strict: opts.Strict}
				}
				mergedStatic.ErrorPaths.FilesScanned += sr.ErrorPaths.FilesScanned
				mergedStatic.ErrorPaths.Excused += sr.ErrorPaths.Excused
				for _, ef := range sr.ErrorPaths.Findings {
					if relPrefix, rerr := filepath.Rel(repo.Path, tgt); rerr == nil && relPrefix != "." {
						ef.File = filepath.ToSlash(filepath.Join(relPrefix, filepath.FromSlash(ef.File)))
					}
					mergedStatic.ErrorPaths.Findings = append(mergedStatic.ErrorPaths.Findings, ef)
				}
			}
			for _, w := range sr.Warnings {
				if relPrefix, rerr := filepath.Rel(repo.Path, tgt); rerr == nil && relPrefix != "." {
					w.File = filepath.ToSlash(filepath.Join(relPrefix, filepath.FromSlash(w.File)))
				}
				mergedStatic.Warnings = append(mergedStatic.Warnings, w)
			}
			for _, f := range sr.Findings {
				if f.Code == "NO_GO_FILES_SCANNED" {
					continue
				}
				if relPrefix, rerr := filepath.Rel(repo.Path, tgt); rerr == nil && relPrefix != "." {
					f.File = filepath.ToSlash(filepath.Join(relPrefix, filepath.FromSlash(f.File)))
				}
				mergedStatic.Findings = append(mergedStatic.Findings, f)
			}
		}
		if rv.StaticGateOK && mergedStatic.FilesScanned == 0 && len(mods) > 0 {
			mergedStatic.Findings = append(mergedStatic.Findings, gates.StaticFinding{
				File:    ".",
				Code:    "NO_GO_FILES_SCANNED",
				Message: fmt.Sprintf("no production Go files scanned in repo with %d go.mod module(s)", len(mods)),
			})
		}
		rv.StaticGate = mergedStatic
		if !mergedStatic.OK() {
			rv.StaticGateOK = false
			gateStatuses = append(gateStatuses, gates.GateStatusFail)
			for _, f := range mergedStatic.Findings {
				rv.Errors = append(rv.Errors, fmt.Sprintf("static [%s] %s:%d: %s", f.Code, f.File, f.Line, f.Message))
			}
		} else if rv.StaticGateOK {
			gateStatuses = append(gateStatuses, gates.GateStatusPass)
		} else {
			gateStatuses = append(gateStatuses, gates.GateStatusFail)
		}

		// b2. go.mod local replace + new dependency gate at repo root.
		gmRep, gmErr := gates.CheckGoMod(repo.Path, gates.GoModGateOptions{
			ExcludeDirs: excludes,
			Strict:      opts.Strict,
		})
		if gmErr != nil {
			rv.GoModOK = false
			gateStatuses = append(gateStatuses, gates.GateStatusFail)
			rv.Errors = append(rv.Errors, fmt.Sprintf("gomod check: %v", gmErr))
		} else {
			rv.GoMod = gmRep
			mergedStatic.GoMod = gmRep
			for _, f := range gmRep.Findings {
				if f.Severity == "warn" {
					mergedStatic.Warnings = append(mergedStatic.Warnings, gates.StaticFinding{
						File:    f.File,
						Line:    f.Line,
						Code:    f.Code,
						Message: f.Message,
					})
				}
			}
			if !gmRep.OK() {
				rv.GoModOK = false
				gateStatuses = append(gateStatuses, gates.GateStatusFail)
				for _, f := range gmRep.Findings {
					if f.Severity == "error" || opts.Strict {
						rv.Errors = append(rv.Errors, fmt.Sprintf("gomod [%s] %s:%d: %s", f.Code, f.File, f.Line, f.Message))
					}
				}
			} else {
				gateStatuses = append(gateStatuses, gates.GateStatusPass)
			}
		}

		// c. Monotonic test baseline check if --baseline-dir or .pig-porter/baseline.json exists.
		if bPath := resolveFleetBaseline(repo.Name, repo.Path, opts.BaselineDir); bPath != "" {
			rv.BaselinePath = bPath
			prev, loadErr := gates.LoadBaseline(bPath)
			if loadErr != nil {
				rv.BaselineOK = false
				gateStatuses = append(gateStatuses, gates.GateStatusFail)
				rv.Errors = append(rv.Errors, fmt.Sprintf("load baseline %s: %v", bPath, loadErr))
			} else if cur, scanErr := gates.ScanTestBaseline(repo.Path); scanErr != nil {
				rv.BaselineOK = false
				gateStatuses = append(gateStatuses, gates.GateStatusFail)
				rv.Errors = append(rv.Errors, fmt.Sprintf("scan test baseline: %v", scanErr))
			} else {
				br := gates.CheckBaseline(prev, cur)
				rv.Baseline = br
				if !br.OK() {
					rv.BaselineOK = false
					gateStatuses = append(gateStatuses, gates.GateStatusFail)
					for _, v := range br.Violations {
						rv.Errors = append(rv.Errors, "baseline: "+v)
					}
				} else {
					gateStatuses = append(gateStatuses, gates.GateStatusPass)
				}
			}
		}

		// d. Optional real `go test -shuffle=on -race ./...` across discovered Go modules.
		if opts.ExecTests {
			cgoDisabled := strings.TrimSpace(os.Getenv("CGO_ENABLED")) == "0"
			for _, relMod := range mods {
				if matchesExcludeDir(relMod, excludes) {
					rv.GoTests = append(rv.GoTests, GoModuleTestResult{
						ModuleDir:  relMod,
						Status:     gates.GateStatusPass,
						OK:         true,
						Skipped:    true,
						SkipReason: "excluded via --exclude-dir",
					})
					continue
				}
				modDir := repo.Path
				if relMod != "." {
					modDir = filepath.Join(repo.Path, filepath.FromSlash(relMod))
				}
				resMod := runGoModuleTests(ctx, modDir, relMod, cgoDisabled, opts.Strict)
				switch resMod.Status {
				case gates.GateStatusFail:
					rv.GoTestsOK = false
					gateStatuses = append(gateStatuses, gates.GateStatusFail)
					rv.Errors = append(rv.Errors, fmt.Sprintf("go test failed in %s", relMod))
				case gates.GateStatusDegraded:
					rv.DegradedReasons = append(rv.DegradedReasons, fmt.Sprintf("go test %s: %s", relMod, resMod.DegradedReason))
					gateStatuses = append(gateStatuses, gates.GateStatusDegraded)
					if opts.Strict {
						rv.GoTestsOK = false
					}
				default:
					gateStatuses = append(gateStatuses, gates.GateStatusPass)
				}
				rv.GoTests = append(rv.GoTests, resMod)
			}
		}

		// e. Optional declarative `porter verify` suite execution.
		if opts.ExecSuites {
			suiteFiles := discoverSuiteFiles(repo.Path, excludes)
			for _, sf := range suiteFiles {
				relSuite, _ := filepath.Rel(repo.Path, sf)
				relSuite = filepath.ToSlash(relSuite)
				s, loadErr := spec.LoadSuite(sf)
				if loadErr != nil {
					continue
				}
				totalCases := len(s.DropIn) + len(s.Scenarios) + len(s.TernSuites) + len(s.PTYSuites) + len(s.DiffSuites)
				if totalCases == 0 {
					continue
				}
				if strings.TrimSpace(s.Binary) == "" && strings.TrimSpace(os.Getenv("PORTER_BIN")) == "" {
					reason := "no binary configured (set suite.binary or PORTER_BIN)"
					rv.DegradedReasons = append(rv.DegradedReasons, fmt.Sprintf("suite %s: %s", relSuite, reason))
					gateStatuses = append(gateStatuses, gates.GateStatusDegraded)
					if opts.Strict {
						rv.SuitesOK = false
					}
					rv.Suites = append(rv.Suites, SuiteVerifySummary{
						SuiteFile:      relSuite,
						Status:         gates.GateStatusDegraded,
						OK:             !opts.Strict,
						Skipped:        true,
						SkipReason:     reason,
						DegradedReason: reason,
					})
					continue
				}
				sRep, vErr := VerifySuite(ctx, sf, runner.RunOptions{
					RepoRoot: repo.Path,
					CacheDir: opts.CacheDir,
				}, "")
				if vErr != nil {
					rv.Suites = append(rv.Suites, SuiteVerifySummary{
						SuiteFile: relSuite,
						Status:    gates.GateStatusFail,
						OK:        false,
						Error:     vErr.Error(),
					})
					rv.SuitesOK = false
					gateStatuses = append(gateStatuses, gates.GateStatusFail)
					rv.Errors = append(rv.Errors, fmt.Sprintf("suite %s: %v", relSuite, vErr))
					continue
				}
				sum := SuiteVerifySummary{
					SuiteFile:    relSuite,
					Status:       gates.GateStatusPass,
					OK:           sRep.OK(),
					Passed:       sRep.Passed,
					Failed:       sRep.Failed,
					SkippedCases: sRep.Skipped,
				}
				if !sRep.OK() {
					sum.Status = gates.GateStatusFail
					rv.SuitesOK = false
					gateStatuses = append(gateStatuses, gates.GateStatusFail)
					rv.Errors = append(rv.Errors, fmt.Sprintf("suite %s failed (%d passed, %d failed)", relSuite, sRep.Passed, sRep.Failed))
				} else if sRep.Skipped > 0 {
					sum.Status = gates.GateStatusDegraded
					sum.DegradedReason = fmt.Sprintf("%d suite case(s) skipped (missing optional tool/binary)", sRep.Skipped)
					sum.OK = !opts.Strict
					rv.DegradedReasons = append(rv.DegradedReasons, fmt.Sprintf("suite %s: %s", relSuite, sum.DegradedReason))
					gateStatuses = append(gateStatuses, gates.GateStatusDegraded)
					if opts.Strict {
						rv.SuitesOK = false
					}
				} else {
					gateStatuses = append(gateStatuses, gates.GateStatusPass)
				}
				rv.Suites = append(rv.Suites, sum)
			}
		}

		rv.Status, rv.OK = gates.AggregateGateStatus(opts.Strict, gateStatuses...)
		if rv.Status == gates.GateStatusDegraded && opts.Strict {
			for _, dr := range rv.DegradedReasons {
				rv.Errors = append(rv.Errors, "degraded (--strict): "+dr)
			}
		}

		switch rv.Status {
		case gates.GateStatusFail:
			rep.Failed++
		case gates.GateStatusDegraded:
			rep.Degraded++
			if opts.Strict {
				rep.Failed++
			} else {
				rep.Passed++
			}
		default:
			rep.Passed++
		}
		rep.Repos = append(rep.Repos, rv)
	}

	if rep.Failed > 0 || (rep.Audit != nil && !rep.Audit.OK()) {
		rep.Status = gates.GateStatusFail
	} else if rep.Degraded > 0 {
		rep.Status = gates.GateStatusDegraded
	} else {
		rep.Status = gates.GateStatusPass
	}

	return rep
}

func runGoModuleTests(ctx context.Context, modDir, relMod string, cgoDisabled, strict bool) GoModuleTestResult {
	tStart := time.Now()
	if !cgoDisabled {
		cmd := exec.CommandContext(ctx, "go", "test", "-shuffle=on", "-race", "./...")
		cmd.Dir = modDir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return GoModuleTestResult{
				ModuleDir:  relMod,
				Status:     gates.GateStatusPass,
				OK:         true,
				DurationMs: time.Since(tStart).Milliseconds(),
			}
		}
		outStr := string(out)
		if !strings.Contains(outStr, "requires cgo") && !strings.Contains(outStr, "CGO_ENABLED=0") {
			snippet := strings.TrimSpace(outStr)
			if len(snippet) > 600 {
				snippet = snippet[len(snippet)-600:]
			}
			return GoModuleTestResult{
				ModuleDir:  relMod,
				Status:     gates.GateStatusFail,
				OK:         false,
				DurationMs: time.Since(tStart).Milliseconds(),
				Output:     snippet,
			}
		}
	}

	// Fallback: CGO_ENABLED=0 or cgo unavailable -> run without -race and mark degraded.
	cmd := exec.CommandContext(ctx, "go", "test", "-shuffle=on", "./...")
	cmd.Dir = modDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	reason := "CGO_ENABLED=0: ran go test -shuffle=on without -race"
	if err != nil {
		snippet := strings.TrimSpace(string(out))
		if len(snippet) > 600 {
			snippet = snippet[len(snippet)-600:]
		}
		return GoModuleTestResult{
			ModuleDir:      relMod,
			Status:         gates.GateStatusFail,
			OK:             false,
			DegradedReason: reason,
			DurationMs:     time.Since(tStart).Milliseconds(),
			Output:         snippet,
		}
	}
	return GoModuleTestResult{
		ModuleDir:      relMod,
		Status:         gates.GateStatusDegraded,
		OK:             !strict,
		DegradedReason: reason,
		DurationMs:     time.Since(tStart).Milliseconds(),
	}
}

// RunFleetPatchCheck runs patch-hygiene verification on patch files or a patch directory.
func RunFleetPatchCheck(opts gates.PatchCheckOptions, format, outFile string) (*FleetCommandResult, error) {
	rep, err := gates.CheckPatchHygiene(opts)
	if err != nil {
		return nil, err
	}
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		f = "md"
	}
	out, err := renderOutput(f, rep, rep.FormatMarkdown())
	if err != nil {
		return nil, err
	}
	if outFile != "" {
		if err := writeOutFile(outFile, out); err != nil {
			return nil, err
		}
	}
	code := ExitOK
	if !rep.OK() {
		code = ExitFail
	}
	return &FleetCommandResult{ExitCode: code, Output: out}, nil
}

// FormatMarkdown renders FleetVerifyReport as a structured Markdown summary.
func (r *FleetVerifyReport) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Fleet Verification Report\n\n")
	verdict := "PASS"
	if !r.OK() {
		verdict = "FAIL"
	} else if r.Status == gates.GateStatusDegraded {
		verdict = "DEGRADED"
	}
	fmt.Fprintf(&b, "- **Verdict:** **%s** (%d/%d repo(s) passed, %d failed, %d degraded)\n\n", verdict, r.Passed, r.TotalRepos, r.Failed, r.Degraded)
	b.WriteString("| Repo | Verdict | Audit | Static Gate | GoMod | Baseline | Go Tests | Suites |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, rv := range r.Repos {
		v := "PASS"
		if !rv.OK {
			v = "FAIL"
		} else if rv.Status == gates.GateStatusDegraded {
			v = "DEGRADED"
		}
		auditStr := "PASS"
		if !rv.AuditOK {
			auditStr = "FAIL"
		}
		staticStr := "PASS"
		if rv.StaticGate != nil {
			if rv.StaticGateOK {
				staticStr = fmt.Sprintf("PASS (%d files)", rv.StaticGate.FilesScanned)
			} else {
				staticStr = fmt.Sprintf("FAIL (%d findings)", len(rv.StaticGate.Findings))
			}
		}
		goModStr := "-"
		if rv.GoMod != nil {
			if rv.GoModOK {
				goModStr = fmt.Sprintf("PASS (%d)", rv.GoMod.FilesScanned)
			} else {
				goModStr = fmt.Sprintf("FAIL (%d)", len(rv.GoMod.Findings))
			}
		}
		baseStr := "-"
		if rv.BaselinePath != "" {
			if rv.BaselineOK {
				baseStr = "PASS"
			} else {
				baseStr = "FAIL"
			}
		}
		testStr := "-"
		if len(rv.GoTests) > 0 {
			passedMods, skippedMods, degradedMods := 0, 0, 0
			for _, m := range rv.GoTests {
				if m.Skipped {
					skippedMods++
				} else if m.Status == gates.GateStatusDegraded {
					degradedMods++
				} else if m.OK {
					passedMods++
				}
			}
			if !rv.GoTestsOK {
				testStr = fmt.Sprintf("FAIL (%d/%d)", passedMods, len(rv.GoTests))
			} else if degradedMods > 0 {
				testStr = fmt.Sprintf("DEGRADED (%d pass, %d degraded)", passedMods, degradedMods)
			} else {
				testStr = fmt.Sprintf("PASS (%d/%d, %d skip)", passedMods, len(rv.GoTests), skippedMods)
			}
		}
		suiteStr := "-"
		if len(rv.Suites) > 0 {
			passedS, skippedS, degradedS := 0, 0, 0
			for _, s := range rv.Suites {
				if s.Status == gates.GateStatusDegraded {
					degradedS++
				} else if s.Skipped {
					skippedS++
				} else if s.OK {
					passedS++
				}
			}
			if !rv.SuitesOK {
				suiteStr = fmt.Sprintf("FAIL (%d/%d)", passedS, len(rv.Suites))
			} else if degradedS > 0 {
				suiteStr = fmt.Sprintf("DEGRADED (%d pass, %d degraded)", passedS, degradedS)
			} else {
				suiteStr = fmt.Sprintf("PASS (%d/%d, %d skip)", passedS, len(rv.Suites), skippedS)
			}
		}
		fmt.Fprintf(&b, "| `%s` | **%s** | %s | %s | %s | %s | %s | %s |\n",
			rv.Repo, v, auditStr, staticStr, goModStr, baseStr, testStr, suiteStr)
	}

	hasDegraded := false
	for _, rv := range r.Repos {
		if len(rv.DegradedReasons) > 0 {
			if !hasDegraded {
				b.WriteString("\n## Degraded Gates\n\n")
				hasDegraded = true
			}
			fmt.Fprintf(&b, "### `%s`\n\n", rv.Repo)
			for _, dr := range rv.DegradedReasons {
				fmt.Fprintf(&b, "- %s\n", dr)
			}
			b.WriteByte('\n')
		}
	}

	hasErrors := false
	for _, rv := range r.Repos {
		if len(rv.Errors) > 0 {
			if !hasErrors {
				b.WriteString("\n## Verification Failures\n\n")
				hasErrors = true
			}
			fmt.Fprintf(&b, "### `%s`\n\n", rv.Repo)
			for _, e := range rv.Errors {
				fmt.Fprintf(&b, "- %s\n", e)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func resolveStaticTargets(repoPath string) []string {
	var targets []string
	for _, sub := range []string{"components", "piglets"} {
		cand := filepath.Join(repoPath, sub)
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			targets = append(targets, cand)
		}
	}
	if len(targets) == 0 {
		return []string{repoPath}
	}
	return targets
}

func resolveFleetBaseline(repoName, repoPath, baselineDir string) string {
	if strings.TrimSpace(baselineDir) != "" {
		for _, cand := range []string{
			filepath.Join(baselineDir, repoName+".json"),
			filepath.Join(baselineDir, "baseline.json"),
		} {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	cand := filepath.Join(repoPath, ".pig-porter", "baseline.json")
	if info, err := os.Stat(cand); err == nil && !info.IsDir() {
		return cand
	}
	return ""
}

func discoverGoModules(repoPath string) []string {
	var mods []string
	_ = filepath.WalkDir(repoPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == ".devenv" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			rel, rerr := filepath.Rel(repoPath, filepath.Dir(path))
			if rerr == nil {
				mods = append(mods, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	sort.Strings(mods)
	return mods
}

func discoverSuiteFiles(repoPath string, excludes []string) []string {
	patterns := []string{
		filepath.Join(repoPath, "suites", "*.json"),
		filepath.Join(repoPath, "components", "*", "suites", "*.json"),
		filepath.Join(repoPath, "piglets", "*", "suites", "*.json"),
	}
	seen := make(map[string]bool)
	var out []string
	for _, pat := range patterns {
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			if seen[m] {
				continue
			}
			rel, err := filepath.Rel(repoPath, m)
			if err == nil && matchesExcludeDir(filepath.ToSlash(filepath.Dir(rel)), excludes) {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

func matchesExcludeDir(rel string, excludes []string) bool {
	if len(excludes) == 0 {
		return false
	}
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	segs := strings.Split(rel, "/")
	for _, raw := range excludes {
		ex := strings.Trim(filepath.ToSlash(strings.TrimSpace(raw)), "/")
		if ex == "" {
			continue
		}
		if rel == ex || strings.HasPrefix(rel, ex+"/") {
			return true
		}
		for _, s := range segs {
			if s == ex {
				return true
			}
		}
		if ok, _ := filepath.Match(ex, rel); ok {
			return true
		}
	}
	return false
}

func hashFleetDir(dir string, exts []string, excludeAbs string) (map[string]string, error) {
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
			if excludeAbs != "" && (path == excludeAbs || strings.HasPrefix(path, excludeAbs+string(filepath.Separator))) {
				return filepath.SkipDir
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

// BuildFleetPlan generates deterministic agent work orders for the fleet.
func BuildFleetPlan(ctx context.Context, opts FleetOptions) (*WorkOrderPlan, error) {
	roots := collectRoots(opts.Roots, opts.Repos)
	if len(roots) == 0 {
		return nil, fmt.Errorf("fleet plan: at least one --root or --repo is required")
	}
	fl, err := fleet.Discover(roots, opts.PortsFile)
	if err != nil {
		return nil, err
	}
	audit := fleet.AuditFleet(fl)
	gaps := fleet.AggregateGaps(fl, "repo")
	var upMap map[string]drift.TargetSpec
	if strings.TrimSpace(opts.UpstreamMap) != "" {
		upMap, err = drift.LoadUpstreamMap(opts.UpstreamMap)
		if err != nil {
			return nil, err
		}
	}
	dr, err := drift.CompareDrift(ctx, fl, drift.Options{
		Fetch:       opts.Fetch,
		UpstreamMap: upMap,
		Audit:       audit,
	})
	if err != nil {
		return nil, err
	}
	return planner.BuildWorkOrders(fl, audit, gaps, dr), nil
}

func repairFleetStatusJSONL(fl *fleet.Fleet) error {
	for _, repo := range fl.Repos {
		for _, p := range repo.Piglets {
			if p.StatusJSONLFile == "" {
				continue
			}
			rep, err := fleet.RepairStatusJSONL(repo.Path, p.StatusJSONLFile, p.ParityMDFile)
			if err != nil {
				return fmt.Errorf("repair %s: %w", p.StatusJSONLFile, err)
			}
			if rep.FixedRows > 0 || rep.DroppedDups > 0 {
				if err := os.WriteFile(p.StatusJSONLFile, []byte(rep.Content), 0o644); err != nil {
					return fmt.Errorf("write repaired %s: %w", p.StatusJSONLFile, err)
				}
			}
		}
	}
	return nil
}

func collectRoots(roots, repos []string) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(list []string) {
		for _, raw := range list {
			for _, part := range strings.Split(raw, ",") {
				p := strings.TrimSpace(part)
				if p != "" && !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	add(roots)
	add(repos)
	return out
}

func renderOutput(format string, payload any, md string) (string, error) {
	if format == "json" {
		raw, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return "", err
		}
		return string(raw) + "\n", nil
	}
	return md, nil
}

func writeOutFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
