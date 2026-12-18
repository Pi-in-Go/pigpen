package porter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/allowlist"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/delivery"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/pin"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/runner"
)

// Extension registers pig-porter's verification and upstream-pinning tools
// inside PiG (fused or standalone).
func Extension() *sdk.Extension {
	e := sdk.New("pig-porter")
	budget := delivery.DefaultManager()

	e.Tool("porter_verify",
		"Run a declarative pig-porter verification suite (read-only upstream drop-in coexistence contracts, real-binary E2E scenarios over deterministic OpenAI/Anthropic mock LLM + refusing proxy, interactive Tern visual/DOM/keystroke checks, interactive PTY+VT100 cell-grid scenarios, dual-lane upstream-vs-port differential suites, and allowlist citation verification) against a compiled Piglet binary.",
		sdk.Schema{
			"type":     "object",
			"required": []any{"suite"},
			"properties": map[string]any{
				"suite":            map[string]any{"type": "string", "description": "Path to the pig-porter JSON suite file (e.g. suites/oh-my-pig.json, suites/pig-hermes.json)"},
				"bin":              map[string]any{"type": "string", "description": "Path to the compiled Piglet binary (defaults to PORTER_BIN or suite.binary)"},
				"only":             map[string]any{"type": "string", "description": "Optional comma-separated filter matching case IDs or kind/id (e.g. dropin/,pty/,diff/,tern/)"},
				"skipTern":         map[string]any{"type": "boolean", "description": "Skip interactive Tern suites"},
				"skipPty":          map[string]any{"type": "boolean", "description": "Skip interactive PTY+VT100 suites"},
				"skipDiff":         map[string]any{"type": "boolean", "description": "Skip dual-lane upstream-vs-port diff suites"},
				"keep":             map[string]any{"type": "boolean", "description": "Keep temporary sandbox directories on disk after run"},
				"jobs":             map[string]any{"type": "integer", "description": "Parallel case concurrency (0 = auto, 1 = sequential)"},
				"repoRoot":         map[string]any{"type": "string", "description": "Repository root for resolving allowlist refFile citations, static gates, and test baselines"},
				"ternBin":          map[string]any{"type": "string", "description": "Optional path to tern executable"},
				"heldOutSeed":      map[string]any{"type": "integer", "description": "Optional deterministic seed for held-out perturbed diff variants (0 disables)"},
				"recordDir":        map[string]any{"type": "string", "description": "Optional directory to write canonical LaneCapture snapshots and recorded-from.json"},
				"verifyRecordings": map[string]any{"type": "string", "description": "Optional directory containing recorded-from.json for integrity + 3-way drift classification"},
				"baseline":         map[string]any{"type": "string", "description": "Optional monotonic Go test/assertion/skip baseline JSON path"},
				"staticGates":      map[string]any{"type": "boolean", "description": "Run AST anti-cheat and stub/panic static gates on repoRoot"},
				"cacheDir":         map[string]any{"type": "string", "description": "Optional content-addressed incremental SuiteReport cache directory"},
				"format":           map[string]any{"type": "string", "enum": []any{"markdown", "json"}, "description": "Output format (default markdown)"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			suitePath := resolvePath(ctx, strParam(params, "suite"))
			binPath := strParam(params, "bin")
			if binPath != "" {
				binPath = resolvePath(ctx, binPath)
			}
			repoRoot := strParam(params, "repoRoot")
			if repoRoot != "" {
				repoRoot = resolvePath(ctx, repoRoot)
			} else {
				repoRoot = ctx.Cwd()
			}
			var only []string
			if raw := strings.TrimSpace(strParam(params, "only")); raw != "" {
				for _, part := range strings.Split(raw, ",") {
					if s := strings.TrimSpace(part); s != "" {
						only = append(only, s)
					}
				}
			}
			opts := runner.RunOptions{
				Binary:              binPath,
				Only:                only,
				SkipTern:            boolParam(params, "skipTern"),
				SkipPTY:             boolParam(params, "skipPty"),
				SkipDiff:            boolParam(params, "skipDiff"),
				Keep:                boolParam(params, "keep"),
				Jobs:                intParam(params, "jobs"),
				RepoRoot:            repoRoot,
				HeldOutSeed:         int64(intParam(params, "heldOutSeed")),
				RecordDir:           resolvePath(ctx, strParam(params, "recordDir")),
				VerifyRecordingsDir: resolvePath(ctx, strParam(params, "verifyRecordings")),
				BaselineFile:        resolvePath(ctx, strParam(params, "baseline")),
				StaticGates:         boolParam(params, "staticGates"),
				CacheDir:            resolvePath(ctx, strParam(params, "cacheDir")),
			}
			// ctx.Signal() always returns a non-nil context (context.Background() when unattached to a run).
			rep, err := VerifySuite(ctx.Signal(), suitePath, opts, strParam(params, "ternBin"))
			if err != nil {
				return nil, err
			}
			var out string
			if strParam(params, "format") == "json" {
				raw, jerr := rep.FormatJSON()
				if jerr != nil {
					return nil, jerr
				}
				out = string(raw)
			} else {
				out = rep.FormatMarkdown()
			}
			return budget.Budget("", out).Payload, nil
		})

	e.Tool("porter_allowlist",
		"Validate a classified monotonic allowlist JSON file (strict ON_PURPOSE/HOST/LISTED/TIMING/PORT_EXTRA/UPSTREAM_ARTIFACT classes, RE2 regexes, and refFile + refTerms citations on disk).",
		sdk.Schema{
			"type":     "object",
			"required": []any{"file"},
			"properties": map[string]any{
				"file":        map[string]any{"type": "string", "description": "Path to allowlist JSON file"},
				"repoRoot":    map[string]any{"type": "string", "description": "Repository root for refFile citation checks (defaults to cwd)"},
				"hostSrcRoot": map[string]any{"type": "string", "description": "Optional PiG host source checkout for 'PiG <path>' citations"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			alPath := resolvePath(ctx, strParam(params, "file"))
			al, err := allowlist.Load(alPath)
			if err != nil {
				return nil, err
			}
			repoRoot := strParam(params, "repoRoot")
			if repoRoot != "" {
				repoRoot = resolvePath(ctx, repoRoot)
			} else {
				repoRoot = ctx.Cwd()
			}
			hostRoot := strParam(params, "hostSrcRoot")
			if hostRoot != "" {
				hostRoot = resolvePath(ctx, hostRoot)
			}
			var viols []allowlist.RefViolation
			if hostRoot != "" {
				viols = al.VerifyRefsWithRoots(repoRoot, hostRoot)
			} else {
				viols = al.VerifyRefs(repoRoot)
			}
			tr := allowlist.NewTracker(al)
			tr.SetViolations(viols)
			if len(viols) == 0 {
				return fmt.Sprintf("PASS: %d allowlist entries valid, 0 citation violations (%s)", len(al.Entries), alPath), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "FAIL: %d citation violation(s) in %s:\n", len(viols), alPath)
			for _, v := range viols {
				fmt.Fprintf(&b, "- %s\n", v.String())
			}
			return b.String(), nil
		})

	e.Tool("porter_pin",
		"Manage pinned upstream reference binaries outside auto-updating caches (pin, resolve with SHA256 check, or list).",
		sdk.Schema{
			"type":     "object",
			"required": []any{"action"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string", "enum": []any{"pin", "resolve", "list"}},
				"name":       map[string]any{"type": "string", "description": "Upstream tool name (e.g. omp, hermes, codex, claude)"},
				"version":    map[string]any{"type": "string", "description": "Pinned upstream version string"},
				"src":        map[string]any{"type": "string", "description": "Source executable path (for action=pin)"},
				"cacheDir":   map[string]any{"type": "string", "description": "Optional pin cache directory override (default $PORTER_REF_DIR or ~/.local/share/pig-porter/refs)"},
				"versionCmd": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional args passed to binary to verify version output (e.g. [\"--version\"])"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			action := strParam(params, "action")
			cacheDir := strParam(params, "cacheDir")
			if cacheDir != "" {
				cacheDir = resolvePath(ctx, cacheDir)
			}
			switch action {
			case "pin":
				src := resolvePath(ctx, strParam(params, "src"))
				m, err := pin.Pin(pin.PinOptions{
					CacheDir:   cacheDir,
					Name:       strParam(params, "name"),
					Version:    strParam(params, "version"),
					SourcePath: src,
					VersionCmd: strSliceParam(params, "versionCmd"),
					Context:    ctx.Signal(),
				})
				if err != nil {
					return nil, err
				}
				raw, merr := json.MarshalIndent(m, "", "  ")
				if merr != nil {
					return nil, merr
				}
				return string(raw), nil
			case "resolve":
				m, err := pin.Resolve(cacheDir, strParam(params, "name"), strParam(params, "version"))
				if err != nil {
					return nil, err
				}
				raw, merr := json.MarshalIndent(m, "", "  ")
				if merr != nil {
					return nil, merr
				}
				return string(raw), nil
			case "list":
				list, err := pin.List(cacheDir)
				if err != nil {
					return nil, err
				}
				raw, merr := json.MarshalIndent(list, "", "  ")
				if merr != nil {
					return nil, merr
				}
				return string(raw), nil
			default:
				return nil, fmt.Errorf("unknown action %q (want pin, resolve, or list)", action)
			}
		})

	e.Tool("porter_diff_upstream",
		"Run deterministic CLI/help probes against two upstream binary versions and return unified line diffs.",
		sdk.Schema{
			"type":     "object",
			"required": []any{"oldBin", "newBin"},
			"properties": map[string]any{
				"oldBin": map[string]any{"type": "string", "description": "Path to older upstream binary"},
				"newBin": map[string]any{"type": "string", "description": "Path to newer upstream binary"},
				"probes": map[string]any{"type": "array", "items": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "description": "Optional probe argument lists (defaults to [[\"--version\"], [\"--help\"]])"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			oldBin := resolvePath(ctx, strParam(params, "oldBin"))
			newBin := resolvePath(ctx, strParam(params, "newBin"))
			var probes [][]string
			if rawProbes, ok := params["probes"].([]any); ok && len(rawProbes) > 0 {
				for _, p := range rawProbes {
					if arr, ok := p.([]any); ok {
						var args []string
						for _, a := range arr {
							if s, ok := a.(string); ok {
								args = append(args, s)
							}
						}
						probes = append(probes, args)
					}
				}
			}
			diff, err := pin.DiffVersionsContext(ctx.Signal(), oldBin, newBin, probes, 15*time.Second)
			if err != nil {
				return nil, err
			}
			return diff.Summary(), nil
		})

	e.Tool("porter_portmap",
		"Verify a derived completeness portmap.json against its machine-extracted upstream inventory.json, Go AST symbols/tests, suite proof cases, and shrink-only gap baseline; optionally render PARITY.md or update the gap baseline.",
		sdk.Schema{
			"type":     "object",
			"required": []any{"file"},
			"properties": map[string]any{
				"file":            map[string]any{"type": "string", "description": "Path to portmap.json"},
				"suite":           map[string]any{"type": "string", "description": "Optional path to pig-porter suite JSON for declared proof-case validation"},
				"repo":            map[string]any{"type": "string", "description": "Optional repository root for Go AST symbol/test verification"},
				"format":          map[string]any{"type": "string", "enum": []any{"md", "json", "parity"}, "description": "Output format: md (default), json, or parity"},
				"write_parity":    map[string]any{"type": "string", "description": "Optional file path to write generated PARITY.md"},
				"update_baseline": map[string]any{"type": "boolean", "description": "If true, write current GAP IDs to the portmap's gapBaselineFile"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			file := resolvePath(ctx, strParam(params, "file"))
			if file == "" {
				return nil, fmt.Errorf("porter_portmap: file is required")
			}
			suitePath := resolvePath(ctx, strParam(params, "suite"))
			repoRoot := resolvePath(ctx, strParam(params, "repo"))
			if repoRoot == "" {
				repoRoot = ctx.Cwd()
			}
			rep, err := CheckPortMap(file, suitePath, repoRoot)
			if err != nil {
				return nil, err
			}
			if boolParam(params, "update_baseline") {
				if _, err := UpdatePortMapGapBaseline(file, rep.Gaps); err != nil {
					return nil, err
				}
				rep, err = CheckPortMap(file, suitePath, repoRoot)
				if err != nil {
					return nil, err
				}
			}
			if wp := resolvePath(ctx, strParam(params, "write_parity")); wp != "" {
				if err := os.WriteFile(wp, []byte(rep.FormatParityDoc()), 0o644); err != nil {
					return nil, err
				}
			}
			switch strings.ToLower(strParam(params, "format")) {
			case "json":
				return rep.FormatJSON()
			case "parity":
				return rep.FormatParityDoc(), nil
			default:
				return rep.FormatMarkdown(), nil
			}
		})

	e.Tool("porter_fleet",
		"Run multi-repo Piglet fleet operations (discover, status, audit, gaps, drift, plan, verify, report) with strict Markdown table parsing, STATUS.jsonl auditing/repair, cross-repo gap aggregation, and three-way upstream drift analysis.",
		sdk.Schema{
			"type":     "object",
			"required": []any{"action"},
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []any{"discover", "status", "audit", "gaps", "drift", "plan", "verify", "report"}},
				"root":        map[string]any{"type": "string", "description": "Fleet root directory containing repositories"},
				"repo":        map[string]any{"type": "string", "description": "Single repository path"},
				"ports":       map[string]any{"type": "string", "description": "Optional path to ports/ports.json registry"},
				"upstreamMap": map[string]any{"type": "string", "description": "Optional path to JSON upstream target map"},
				"groupBy":     map[string]any{"type": "string", "enum": []any{"repo", "status", "host-api"}, "description": "Gap grouping mode (default repo)"},
				"format":      map[string]any{"type": "string", "enum": []any{"md", "json"}, "description": "Output format (default md)"},
				"out":         map[string]any{"type": "string", "description": "Optional file path to write output"},
				"strict":      map[string]any{"type": "boolean", "description": "Treat open gaps as failure in status/report"},
				"repairJsonl": map[string]any{"type": "boolean", "description": "Deterministically repair malformed STATUS.jsonl files during audit/verify"},
				"cacheDir":    map[string]any{"type": "string", "description": "Optional content-addressed incremental cache directory"},
				"fetch":       map[string]any{"type": "boolean", "description": "Fetch upstream HEAD via git ls-remote during drift"},
				"baselineDir": map[string]any{"type": "string", "description": "Optional directory with per-repo or shared baseline.json files for verify"},
				"execTests":   map[string]any{"type": "boolean", "description": "Run go test -race ./... across discovered Go modules during verify"},
				"execSuites":  map[string]any{"type": "boolean", "description": "Run discovered declarative porter verify suites during verify"},
				"excludeDir":  map[string]any{"type": "string", "description": "Optional comma-separated directories to exclude during verify"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			action := strParam(params, "action")
			var roots, repos, excludeDirs []string
			if r := strParam(params, "root"); r != "" {
				roots = append(roots, resolvePath(ctx, r))
			}
			if r := strParam(params, "repo"); r != "" {
				repos = append(repos, resolvePath(ctx, r))
			}
			if ex := strParam(params, "excludeDir"); ex != "" {
				excludeDirs = append(excludeDirs, ex)
			}
			if len(roots) == 0 && len(repos) == 0 {
				roots = []string{ctx.Cwd()}
			}
			res, err := RunFleet(ctx.Signal(), action, FleetOptions{
				Roots:       roots,
				Repos:       repos,
				PortsFile:   resolvePath(ctx, strParam(params, "ports")),
				UpstreamMap: resolvePath(ctx, strParam(params, "upstreamMap")),
				GroupBy:     strParam(params, "groupBy"),
				Format:      strParam(params, "format"),
				OutFile:     resolvePath(ctx, strParam(params, "out")),
				Strict:      boolParam(params, "strict"),
				RepairJSONL: boolParam(params, "repairJsonl"),
				CacheDir:    resolvePath(ctx, strParam(params, "cacheDir")),
				Fetch:       boolParam(params, "fetch"),
				BaselineDir: resolvePath(ctx, strParam(params, "baselineDir")),
				ExecTests:   boolParam(params, "execTests"),
				ExecSuites:  boolParam(params, "execSuites"),
				ExcludeDirs: excludeDirs,
			})
			if err != nil {
				return nil, err
			}
			return budget.Budget("", res.Output).Payload, nil
		})

	e.Tool("porter_plan",
		"Generate deterministic, deduplicated agent work orders (JSON or Markdown) from fleet audit, gap, and upstream drift findings.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"root":        map[string]any{"type": "string", "description": "Fleet root directory containing repositories"},
				"repo":        map[string]any{"type": "string", "description": "Single repository path"},
				"ports":       map[string]any{"type": "string", "description": "Optional path to ports/ports.json registry"},
				"upstreamMap": map[string]any{"type": "string", "description": "Optional path to JSON upstream target map"},
				"format":      map[string]any{"type": "string", "enum": []any{"md", "json"}, "description": "Output format (default md)"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			var roots, repos []string
			if r := strParam(params, "root"); r != "" {
				roots = append(roots, resolvePath(ctx, r))
			}
			if r := strParam(params, "repo"); r != "" {
				repos = append(repos, resolvePath(ctx, r))
			}
			if len(roots) == 0 && len(repos) == 0 {
				roots = []string{ctx.Cwd()}
			}
			plan, err := BuildFleetPlan(ctx.Signal(), FleetOptions{
				Roots:       roots,
				Repos:       repos,
				PortsFile:   resolvePath(ctx, strParam(params, "ports")),
				UpstreamMap: resolvePath(ctx, strParam(params, "upstreamMap")),
				Format:      strParam(params, "format"),
			})
			if err != nil {
				return nil, err
			}
			var out string
			if strings.ToLower(strParam(params, "format")) == "json" {
				js, jerr := plan.FormatJSON()
				if jerr != nil {
					return nil, jerr
				}
				out = js
			} else {
				out = plan.FormatMarkdown()
			}
			return budget.Budget("", out).Payload, nil
		})

	e.Tool("porter_selftest",
		"Run pig-porter's planted-bug self-test suite in isolated temporary directories to prove every verification gate catches its intended defect while a clean control fixture passes 100%.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"format": map[string]any{"type": "string", "enum": []any{"md", "json"}, "description": "Output format (default md)"},
			},
		},
		func(_ sdk.Context, params map[string]any) (any, error) {
			rep := RunSelfTest()
			if strings.ToLower(strParam(params, "format")) == "json" {
				return rep.FormatJSON()
			}
			return rep.FormatMarkdown(), nil
		})

	e.Tool("porter_result",
		"Inspect or slice a truncated pig-porter tool response stored by the 32 KiB delivery budget using its resultId, optional RFC 6901 jsonPointer, match filter, and offset/limit.",
		sdk.Schema{
			"type":     "object",
			"required": []any{"resultId"},
			"properties": map[string]any{
				"resultId":    map[string]any{"type": "string", "description": "Result ID returned in a truncated delivery response"},
				"jsonPointer": map[string]any{"type": "string", "description": "Optional RFC 6901 JSON Pointer (e.g. /cases/0 or /repos/0/errors)"},
				"match":       map[string]any{"type": "string", "description": "Optional substring or field=value filter"},
				"offset":      map[string]any{"type": "integer", "description": "Optional starting byte offset (text) or item index (JSON array)"},
				"limit":       map[string]any{"type": "integer", "description": "Optional max bytes (text) or max items (JSON array); 0 means unbounded"},
			},
		},
		func(_ sdk.Context, params map[string]any) (any, error) {
			return budget.Query(
				strParam(params, "resultId"),
				strParam(params, "jsonPointer"),
				strParam(params, "match"),
				intParam(params, "offset"),
				intParam(params, "limit"),
			)
		})

	return e
}

func resolvePath(ctx sdk.Context, p string) string {
	p = strings.TrimSpace(p)
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	cwd := ctx.Cwd()
	if cwd == "" {
		return p
	}
	return filepath.Join(cwd, p)
}

func strParam(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func boolParam(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func intParam(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}
func strSliceParam(m map[string]any, key string) []string {
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
