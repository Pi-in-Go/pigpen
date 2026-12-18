// Command porter is the standalone single-binary CLI for pig-porter.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	porter "github.com/MichaelKinsy/pigpen/pig-porter"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage()
		return 0
	}
	switch args[0] {
	case "verify":
		return cmdVerify(args[1:])
	case "allowlist-check":
		return cmdAllowlistCheck(args[1:])
	case "pin":
		return cmdPin(args[1:])
	case "refs":
		return cmdRefs(args[1:])
	case "diff-upstream":
		return cmdDiffUpstream(args[1:])
	case "portmap", "portmap-check":
		return cmdPortMap(args[1:])
	case "fleet":
		return cmdFleet(args[1:])
	case "from-tests":
		return cmdFromTests(args[1:])
	case "explore":
		return cmdExplore(args[1:])
	case "selftest":
		return cmdSelfTest(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "porter: unknown subcommand %q\n\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `porter — multi-agent Piglet porting & parity verification CLI

Usage:
  porter verify          --suite FILE [--bin EXE] [--only FILTERS] [--skip-tern] [--skip-pty] [--skip-diff] [--jobs N] [--keep] [--repo DIR] [--tern-bin EXE] [--held-out-seed N] [--record-dir DIR] [--verify-recordings DIR] [--baseline FILE] [--static-gates] [--cache-dir DIR] [--format md|json]
  porter allowlist-check --file FILE [--repo DIR] [--host-src DIR]
  porter pin             --name NAME --version VER --src EXE [--cache-dir DIR] [--version-arg ARG]
  porter refs            [--cache-dir DIR]
  porter diff-upstream   --old EXE --new EXE [--timeout 15s]
  porter portmap         --file FILE [--suite SUITE] [--repo DIR] [--format md|json|parity] [--write-parity FILE] [--update-baseline]
  porter portmap-check   (alias for portmap)
  porter fleet           <discover|status|audit|gaps|drift|plan|verify|report|patch-check> [--root DIR] [--repo DIR] [--ports FILE] [--upstream-map FILE] [--group-by repo|status|host-api] [--format md|json] [--out FILE] [--strict] [--repair-jsonl] [--cache-dir DIR] [--fetch] [--baseline-dir DIR] [--exec-tests] [--exec-suites] [--exclude-dir DIR] [--patch FILE] [--patch-dir DIR]
  porter from-tests      --root DIR [--seed N] [--max-cases N] [--agent NAME] [--out FILE] [--format md|json]
  porter explore         --spec FILE [--states N] [--depth N] [--seed N] [--format md|json]
  porter selftest        [--format md|json]`)
}

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	suitePath := fs.String("suite", "", "path to pig-porter JSON suite")
	binPath := fs.String("bin", "", "path to compiled Piglet binary (default $PORTER_BIN or suite.binary)")
	only := fs.String("only", "", "comma-separated case filter (id or kind/id)")
	skipTern := fs.Bool("skip-tern", false, "skip interactive Tern visual/DOM suites")
	skipPTY := fs.Bool("skip-pty", false, "skip interactive PTY+VT100 cell-grid suites")
	skipDiff := fs.Bool("skip-diff", false, "skip dual-lane upstream-vs-port diff suites")
	keep := fs.Bool("keep", false, "preserve temporary sandbox directories on disk")
	jobs := fs.Int("jobs", 0, "parallel case concurrency (0 = auto, 1 = sequential)")
	repoRoot := fs.String("repo", "", "repository root for allowlist ref checks, static gates, and test baselines")
	ternBin := fs.String("tern-bin", "", "optional path to tern executable")
	heldOutSeed := fs.Int64("held-out-seed", 0, "deterministic seed for perturbed held-out diff variants (0 disables)")
	recordDir := fs.String("record-dir", "", "directory to write canonical LaneCapture snapshots and recorded-from.json")
	verifyRecordings := fs.String("verify-recordings", "", "directory containing recorded-from.json for integrity + 3-way drift verification")
	baselineFile := fs.String("baseline", "", "path to monotonic Go test/assertion/skip baseline JSON file")
	staticGates := fs.Bool("static-gates", false, "run AST anti-cheat and stub/panic static gates on --repo")
	cacheDir := fs.String("cache-dir", "", "content-addressed incremental SuiteReport cache directory")
	format := fs.String("format", "md", "output format: md or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*suitePath) == "" {
		fmt.Fprintln(os.Stderr, "porter verify: --suite is required")
		return 2
	}
	var onlyList []string
	if strings.TrimSpace(*only) != "" {
		for _, part := range strings.Split(*only, ",") {
			if s := strings.TrimSpace(part); s != "" {
				onlyList = append(onlyList, s)
			}
		}
	}
	rep, err := porter.VerifySuite(context.Background(), *suitePath, porter.RunOptions{
		Binary:              *binPath,
		Only:                onlyList,
		SkipTern:            *skipTern,
		SkipPTY:             *skipPTY,
		SkipDiff:            *skipDiff,
		Keep:                *keep,
		Jobs:                *jobs,
		RepoRoot:            *repoRoot,
		HeldOutSeed:         *heldOutSeed,
		RecordDir:           *recordDir,
		VerifyRecordingsDir: *verifyRecordings,
		BaselineFile:        *baselineFile,
		StaticGates:         *staticGates,
		CacheDir:            *cacheDir,
	}, *ternBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter verify: %v\n", err)
		return 1
	}
	if *format == "json" {
		raw, err := rep.FormatJSON()
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter verify: marshal report: %v\n", err)
			return 1
		}
		fmt.Println(string(raw))
	} else {
		fmt.Print(rep.FormatMarkdown())
	}
	if !rep.OK() {
		return 1
	}
	return 0
}

func cmdAllowlistCheck(args []string) int {
	fs := flag.NewFlagSet("allowlist-check", flag.ContinueOnError)
	file := fs.String("file", "", "path to allowlist JSON file")
	repo := fs.String("repo", ".", "repository root for refFile resolution")
	hostSrc := fs.String("host-src", "", "optional PiG host checkout for 'PiG <path>' citations")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*file) == "" {
		fmt.Fprintln(os.Stderr, "porter allowlist-check: --file is required")
		return 2
	}
	count, viols, err := porter.CheckAllowlist(*file, *repo, *hostSrc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter allowlist-check: %v\n", err)
		return 1
	}
	if len(viols) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d citation violation(s):\n", len(viols))
		for _, v := range viols {
			fmt.Fprintf(os.Stderr, "  - %s\n", v.String())
		}
		return 1
	}
	fmt.Printf("PASS: %d allowlist entries valid, 0 citation violations (%s)\n", count, *file)
	return 0
}

func cmdPin(args []string) int {
	fs := flag.NewFlagSet("pin", flag.ContinueOnError)
	name := fs.String("name", "", "upstream binary name")
	version := fs.String("version", "", "upstream version string")
	src := fs.String("src", "", "path to source executable")
	cacheDir := fs.String("cache-dir", "", "optional pin cache root")
	verArg := fs.String("version-arg", "--version", "arg to verify binary version output (empty disables check)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var verCmd []string
	if strings.TrimSpace(*verArg) != "" {
		verCmd = strings.Fields(*verArg)
	}
	m, err := porter.PinRef(porter.PinOptions{
		CacheDir:   *cacheDir,
		Name:       *name,
		Version:    *version,
		SourcePath: *src,
		VersionCmd: verCmd,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter pin: %v\n", err)
		return 1
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter pin: marshal manifest: %v\n", err)
		return 1
	}
	fmt.Println(string(raw))
	return 0
}

func cmdRefs(args []string) int {
	fs := flag.NewFlagSet("refs", flag.ContinueOnError)
	cacheDir := fs.String("cache-dir", "", "optional pin cache root")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	list, err := porter.ListRefs(*cacheDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter refs: %v\n", err)
		return 1
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter refs: marshal list: %v\n", err)
		return 1
	}
	fmt.Println(string(raw))
	return 0
}

func cmdDiffUpstream(args []string) int {
	fs := flag.NewFlagSet("diff-upstream", flag.ContinueOnError)
	oldBin := fs.String("old", "", "older upstream binary")
	newBin := fs.String("new", "", "newer upstream binary")
	timeout := fs.Duration("timeout", 15*time.Second, "per-probe timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *oldBin == "" || *newBin == "" {
		fmt.Fprintln(os.Stderr, "porter diff-upstream: --old and --new are required")
		return 2
	}
	diff, err := porter.DiffUpstream(*oldBin, *newBin, nil, *timeout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter diff-upstream: %v\n", err)
		return 1
	}
	fmt.Print(diff.Summary())
	return 0
}

func cmdPortMap(args []string) int {
	fs := flag.NewFlagSet("portmap", flag.ContinueOnError)
	filePath := fs.String("file", "", "path to portmap.json")
	suitePath := fs.String("suite", "", "optional path to pig-porter suite JSON for declared proof-case checks")
	repoRoot := fs.String("repo", "", "repository root for Go AST symbol/test verification")
	format := fs.String("format", "md", "output format: md, json, or parity")
	writeParity := fs.String("write-parity", "", "optional path to write generated PARITY.md")
	updateBaseline := fs.Bool("update-baseline", false, "write current GAP IDs to portmap's gapBaselineFile")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(os.Stderr, "porter portmap: --file is required")
		return 2
	}
	rep, err := porter.CheckPortMap(*filePath, *suitePath, *repoRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter portmap: %v\n", err)
		return 1
	}
	if *updateBaseline {
		basePath, err := porter.UpdatePortMapGapBaseline(*filePath, rep.Gaps)
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter portmap --update-baseline: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "porter portmap: updated gap baseline %s (%d gap(s))\n", basePath, len(rep.Gaps))
		rep, err = porter.CheckPortMap(*filePath, *suitePath, *repoRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter portmap: %v\n", err)
			return 1
		}
	}
	if strings.TrimSpace(*writeParity) != "" {
		if err := os.WriteFile(*writeParity, []byte(rep.FormatParityDoc()), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "porter portmap --write-parity: %v\n", err)
			return 1
		}
	}
	switch strings.ToLower(*format) {
	case "json":
		js, err := rep.FormatJSON()
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter portmap: %v\n", err)
			return 1
		}
		fmt.Print(js)
	case "parity":
		fmt.Print(rep.FormatParityDoc())
	default:
		fmt.Print(rep.FormatMarkdown())
	}
	if !rep.OK() {
		return 1
	}
	return 0
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func cmdFleet(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, "Usage: porter fleet <discover|status|audit|gaps|drift|plan|verify|report|patch-check> [--root DIR] [--repo DIR] [--ports FILE] [--upstream-map FILE] [--group-by repo|status|host-api] [--format md|json] [--out FILE] [--strict] [--repair-jsonl] [--cache-dir DIR] [--fetch] [--baseline-dir DIR] [--exec-tests] [--exec-suites] [--exclude-dir DIR] [--patch FILE] [--patch-dir DIR]")
		return 2
	}
	subcmd := args[0]
	if subcmd == "patch-check" {
		return cmdFleetPatchCheck(args[1:])
	}
	switch subcmd {
	case "discover", "status", "audit", "gaps", "drift", "plan", "verify", "report":
	default:
		fmt.Fprintf(os.Stderr, "porter fleet: unknown subcommand %q\n", subcmd)
		return 2
	}

	fs := flag.NewFlagSet("fleet "+subcmd, flag.ContinueOnError)
	var roots, repos, excludeDirs stringSliceFlag
	fs.Var(&roots, "root", "fleet root directory containing repositories (repeatable or comma-separated)")
	fs.Var(&repos, "repo", "single repository path (repeatable or comma-separated)")
	fs.Var(&excludeDirs, "exclude-dir", "directory name or relative path prefix to exclude during fleet verify (repeatable or comma-separated)")
	portsFile := fs.String("ports", "", "optional path to ports/ports.json registry")
	upstreamMap := fs.String("upstream-map", "", "optional path to JSON upstream target revision map")
	groupBy := fs.String("group-by", "repo", "gap grouping: repo, status, or host-api")
	format := fs.String("format", "md", "output format: md or json")
	outFile := fs.String("out", "", "optional file path to write output")
	strict := fs.Bool("strict", false, "treat open gaps as non-zero exit code (4) in status/report")
	repairJSONL := fs.Bool("repair-jsonl", false, "deterministically repair malformed STATUS.jsonl files in place during audit/verify")
	cacheDir := fs.String("cache-dir", "", "optional content-addressed incremental cache directory")
	fetch := fs.Bool("fetch", false, "fetch remote upstream HEAD via git ls-remote during drift")
	baselineDir := fs.String("baseline-dir", "", "optional directory containing per-repo (<repo>.json) or shared baseline.json files for fleet verify")
	execTests := fs.Bool("exec-tests", false, "run real `go test -race ./...` across discovered Go modules during fleet verify")
	execSuites := fs.Bool("exec-suites", false, "run discovered declarative `porter verify` suites during fleet verify")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if len(roots) == 0 && len(repos) == 0 {
		fmt.Fprintf(os.Stderr, "porter fleet %s: at least one --root or --repo is required\n", subcmd)
		return 2
	}

	res, err := porter.RunFleet(context.Background(), subcmd, porter.FleetOptions{
		Roots:       roots,
		Repos:       repos,
		PortsFile:   *portsFile,
		UpstreamMap: *upstreamMap,
		GroupBy:     *groupBy,
		Format:      *format,
		OutFile:     *outFile,
		Strict:      *strict,
		RepairJSONL: *repairJSONL,
		CacheDir:    *cacheDir,
		Fetch:       *fetch,
		BaselineDir: *baselineDir,
		ExecTests:   *execTests,
		ExecSuites:  *execSuites,
		ExcludeDirs: excludeDirs,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter fleet %s: %v\n", subcmd, err)
		return 1
	}
	fmt.Print(res.Output)
	return res.ExitCode
}

func cmdFleetPatchCheck(args []string) int {
	fs := flag.NewFlagSet("fleet patch-check", flag.ContinueOnError)
	var patches stringSliceFlag
	fs.Var(&patches, "patch", "path to .patch/.diff file (repeatable)")
	patchDir := fs.String("patch-dir", "", "directory containing .patch/.diff files")
	format := fs.String("format", "md", "output format: md or json")
	outFile := fs.String("out", "", "optional file path to write output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(patches) == 0 && strings.TrimSpace(*patchDir) == "" {
		fmt.Fprintln(os.Stderr, "porter fleet patch-check: --patch or --patch-dir is required")
		return 2
	}
	res, err := porter.RunFleetPatchCheck(porter.PatchCheckOptions{
		PatchFiles: patches,
		PatchDir:   *patchDir,
	}, *format, *outFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter fleet patch-check: %v\n", err)
		return 1
	}
	fmt.Print(res.Output)
	return res.ExitCode
}

func cmdSelfTest(args []string) int {
	fs := flag.NewFlagSet("selftest", flag.ContinueOnError)
	format := fs.String("format", "md", "output format: md or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rep := porter.RunSelfTest()
	if strings.ToLower(*format) == "json" {
		js, err := rep.FormatJSON()
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter selftest: %v\n", err)
			return 1
		}
		fmt.Print(js)
	} else {
		fmt.Print(rep.FormatMarkdown())
	}
	if !rep.OK() {
		return 1
	}
	return 0
}

func cmdFromTests(args []string) int {
	fs := flag.NewFlagSet("from-tests", flag.ContinueOnError)
	root := fs.String("root", "", "upstream repository root to scan read-only")
	seed := fs.Int64("seed", 0, "deterministic reservoir sampling seed")
	maxCases := fs.Int("max-cases", 0, "maximum test cases to sample (0 keeps all)")
	agent := fs.String("agent", "", "optional target agent name for emitted suite")
	outFile := fs.String("out", "", "optional file path to write structured porter suite JSON")
	format := fs.String("format", "md", "output format: md or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*root) == "" {
		fmt.Fprintln(os.Stderr, "porter from-tests: --root is required")
		return 2
	}

	rep, err := porter.ExtractFromTests(porter.FromTestsOptions{
		Root:     *root,
		Seed:     *seed,
		MaxCases: *maxCases,
		Agent:    *agent,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter from-tests: %v\n", err)
		return 1
	}

	js, err := rep.FormatJSON()
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter from-tests: %v\n", err)
		return 1
	}
	if strings.TrimSpace(*outFile) != "" {
		if err := os.WriteFile(*outFile, []byte(js), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "porter from-tests: write %s: %v\n", *outFile, err)
			return 1
		}
	}

	if strings.ToLower(*format) == "json" {
		fmt.Print(js)
	} else {
		fmt.Print(rep.FormatMarkdown())
	}
	return 0
}

func cmdExplore(args []string) int {
	fs := flag.NewFlagSet("explore", flag.ContinueOnError)
	specPath := fs.String("spec", "", "path to JSON state-machine spec file")
	states := fs.Int("states", 100, "maximum states to explore")
	depth := fs.Int("depth", 8, "maximum BFS transition depth")
	seed := fs.Int64("seed", 0, "deterministic exploration seed")
	format := fs.String("format", "md", "output format: md or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*specPath) == "" {
		fmt.Fprintln(os.Stderr, "porter explore: --spec is required")
		return 2
	}

	rep, err := porter.ExploreSpec(context.Background(), *specPath, porter.ExploreBounds{
		States: *states,
		Depth:  *depth,
	}, *seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "porter explore: %v\n", err)
		return 1
	}

	if strings.ToLower(*format) == "json" {
		js, err := rep.FormatJSON()
		if err != nil {
			fmt.Fprintf(os.Stderr, "porter explore: %v\n", err)
			return 1
		}
		fmt.Print(js)
	} else {
		fmt.Print(rep.FormatMarkdown())
	}
	if !rep.OK() {
		return 1
	}
	return 0
}
