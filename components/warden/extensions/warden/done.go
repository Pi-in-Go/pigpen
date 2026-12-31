package warden

import (
	"context"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The done-check (src/done.ts): a final message that claims the work is finished after file changes that no
// check has exercised is asked to verify, or to say plainly that nothing was verified.

// ToolOutcome is what a finished tool call contributes to the run's evidence.
type ToolOutcome string

// Tool outcomes.
const (
	OutcomeRead      ToolOutcome = "read"
	OutcomeMutation  ToolOutcome = "mutation"
	OutcomeCheckPass ToolOutcome = "check-pass"
	OutcomeCheckFail ToolOutcome = "check-fail"
	OutcomeUnknown   ToolOutcome = "unknown"
)

// The check-runner classification (src/done.ts). A shell command counts as a check only when a check runner
// starts one of its shell segments; a runner name in an argument does not. Pipes and separators that hide the
// exit code, and summaries that report zero tests, do not count either.

const (
	pmScriptSource    = `(?:npm|pnpm|yarn|bun)(?:\s+-{1,2}[^\s]+(?:\s+[^\s]+)?)*\s+(?:run\s+(?:test|check|lint|typecheck|build|verify|ci)|(?:test|check|lint|typecheck|build|verify))\b`
	yarnWorkspaceSrc  = `yarn\s+workspace\s+\S+\s+(?:run\s+)?(?:test|check|lint|typecheck|build|verify|ci)\b`
	makeTargetSrc     = `make(?:\s+-[^\s]+(?:\s+[^\s]+)?)*\s+(?:test|check|lint|build)\b`
	runnerSource      = pmScriptSource + `|` + yarnWorkspaceSrc + `|(?:npx|pnpm|bunx)\s+(?:tsc|jest|vitest|mocha|eslint|biome|prettier\s+--check)\b|pytest|jest|vitest|mocha|tsc|eslint|biome\s+check|ruff|mypy|flake8|pylint|black\s+--check|cargo\s+(?:test|check|build|clippy)|go\s+(?:test|vet|build)|` + makeTargetSrc + `|mvn\s+(?:test|verify)|gradle\w*\s+(?:test|check|build)|dotnet\s+(?:test|build)|node\s+--test|deno\s+(?:test|check|lint)|rspec|rake\s+test|mix\s+test|phpunit|swift\s+(?:test|build)|xcodebuild\s+test|ctest|zig\s+(?:test|build)|unittest`
	wrapperHeadSrc    = `^(?:timeout(?:\s+(?:-s|--signal|-k|--kill-after)(?:=|\s+)\S+)*(?:\s+-{1,2}\S+)*\s+\S+|time(?:\s+-p)?|env(?:\s+-{1,2}\S+)*|npx(?:\s+-{1,2}[^\s]+)*|bunx(?:\s+-{1,2}[^\s]+)*|pnpm\s+exec|yarn|uv\s+run(?:\s+--with\s+\S+|\s+-{1,2}[^\s]+)*|poetry\s+run|(?:[^\s;&|()]*\/)?python[\d.]*\s+-m)\s+`
	zeroTestsSrc      = `Tests:\s+0 total\b|No tests found|\[no tests to run\]|running 0 tests\b|ℹ tests 0\b|no tests ran|\bDid 0 checks\.`
	silentRunnerSrc   = `\b(?:tsc|eslint|flake8)\b|\bgo\s+(?:vet|build)\b`
	genericFailureSrc = `(?m)^\s*(?:make(?:\[\d+\])?:\s+\*\*\*.*Error \d+|npm error (?:Lifecycle script .* failed|code ELIFECYCLE)|npm ERR! code ELIFECYCLE|ELIFECYCLE\s+Command failed with exit code \d+|error Command failed with exit code \d+)`
)

var (
	reCheckCommand   = lazyRE(`\b(?:` + runnerSource + `)\b`)
	reRunnerStart    = lazyRE(`^(?:[^\s;&|()]*\/)?(?:` + runnerSource + `)\b`)
	reWrapperHead    = lazyRE(wrapperHeadSrc)
	reEnvAssign      = lazyRE(`^(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)+`)
	reDoneShellC     = lazyRE(`^(?:bash|sh|zsh|dash|ksh|fish)\s+-[a-zA-Z]*c\s+(?:'([\s\S]*)'|"([\s\S]*)")$`)
	reZeroTests      = lazyRE(zeroTestsSrc)
	reSilentRunner   = lazyRE(silentRunnerSrc)
	rePassThrough    = setOf("tail", "head", "tee", "cat")
	reGenericFailure = lazyRE(genericFailureSrc)
	reExitVariable   = lazyRE(`\$\?|\$\{PIPESTATUS\[0\]\}`)
	reCargoBuild     = lazyRE(`^(?:[^\s;&|()]*\/)?cargo\s+(?:build|check|clippy)\b`)
	reLocalURL       = lazyRE(`https?://(?:localhost|127\.0\.0\.1|\[::1\])(?::\d+)?(?:/[^\s)\]"']*)?`)

	// Summary markers (done.ts summaryFailure/summaryPass).
	reNodeTestFailAny = lazyRE(`ℹ fail (\d+)`)
	reSummaryJestFail = lazyRE(`(?m)^Tests:\s+[^\n]*?\b[1-9]\d* failed\b`)
	reSummaryPytestF  = lazyRE(`\b[1-9]\d* (?:failed|errors?)\b[^\n]*\bin [\d.]+s\b`)
	reSummaryCargoF   = lazyRE(`(?m)^test result: FAILED\.|^FAIL\b|^--- FAIL:`)
	reSummaryTsc      = lazyRE(`\berror TS\d{4}:`)
	reSummaryVitestF  = lazyRE(`(?m)^\s*(?:\S+:\s*)?(?:Tests|Test Files)\s+[^\n]*?\b[1-9]\d* failed\b`)
	reSummaryFoundF   = lazyRE(`(?m)^Found [1-9]\d* errors?\b`)
	reSummaryFormatF  = lazyRE(`\bWould reformat\b|\bwould reformat\b|\b\d+ files? would be reformatted\b|Code style issues found`)
	reSummaryEslint   = lazyRE(`✖ (\d+) problems? \((\d+) errors?, (\d+) warnings?\)`)
	reSummaryFailing  = lazyRE(`(?m)^\s*[1-9]\d* (?:failing|failed|fail)\s*$`)
	reSummarySomeFail = lazyRE(`Some tests failed\.`)
	reSummaryDeno     = lazyRE(`\b(?:ok|FAILED)\s*\|[^\n]*?(\d+) passed\s*\|\s*(\d+) failed`)
	reSummaryCompile  = lazyRE(`error: could not compile`)
	reSummaryFiveAMF  = lazyRE(`\bDid \d+ checks\.[\s\S]{0,400}\bFail:\s*[1-9]\d*\b`)
	reSummaryRoveF    = lazyRE(`×\s+[1-9]\d*\s+of\s+\d+\s+tests?\s+failed\b`)
	reSummaryTAPF     = lazyRE(`\bFailed\s+[1-9]\d*/\d+\s+test programs?\.|^\s*Bail out!`)

	rePassNodeTest   = lazyRE(`ℹ (?:tests|pass|fail) \d+`)
	rePassJest       = lazyRE(`(?m)^Tests:\s+[^\n]*?\d+ total`)
	rePassPytest     = lazyRE(`(?m)^=+ \d+ passed.*? in [\d.]+s =+$`)
	rePassPytestQ    = lazyRE(`(?m)^\d+ passed\b.* in [\d.]+s`)
	rePassCargo      = lazyRE(`(?m)^test result: ok\.`)
	rePassGoTest     = lazyRE(`(?m)^ok\s+\S+\s+[\d.]+s$`)
	rePassVitest     = lazyRE(`(?m)^\s*(?:\S+:\s*)?(?:Tests|Test Files)\s+[^\n]*?\b\d+ passed\b`)
	rePassMypy       = lazyRE(`(?m)^Success: no issues found\b`)
	rePassFound      = lazyRE(`(?m)^Found \d+ errors? \(\d+ fixed, 0 remaining\)`)
	rePassAllChecks  = lazyRE(`(?m)^All checks passed!`)
	rePassPrettier   = lazyRE(`\b\d+ files? already formatted\b|\b\d+ files? would be left unchanged\.|All matched files use Prettier code style!`)
	rePassBiome      = lazyRE(`(?m)^Checked \d+ files?\b.*No fixes applied\.`)
	rePassRspec      = lazyRE(`(?m)^\s*\d+ passing \(|\s*\d+ passed \(|All tests passed!`)
	rePassPassLine   = lazyRE(`(?m)^\s*\d+ pass\s*$|^Ran \d+ tests? across \d+ files?\.`)
	rePassFinished   = lazyRE(`(?m)^\s*Finished\b.*\btargets?\b.*\bin \d+(?:\.\d+)?s\b`)
	rePassFiveAM     = lazyRE(`\bDid [1-9]\d* checks\.[\s\S]{0,400}\bPass:\s*[1-9]\d*\s*\(\s*100%\s*\)[\s\S]{0,200}\bFail:\s*0\b`)
	rePassRove       = lazyRE(`✓\s+[1-9]\d*\s+tests?\s+completed\b`)
	rePassTAP        = lazyRE(`\bAll tests successful\.[\s\S]{0,300}\bFiles=\d+,\s*Tests=[1-9]\d*\b`)
	reWouldReformat  = lazyRE(`\bwould reformat\b`)
	reFixedRemaining = lazyRE(`\(\d+ fixed, 0 remaining\)`)
)

// CommandPieces are shell segments with the separator that follows each; the `&` of a `2>&1` redirect is
// not a separator.
type CommandPiece struct {
	Text string
	Sep  string
	Next string
}

func commandPieces(command string) []CommandPiece {
	var pieces []CommandPiece
	start := 0
	for i := 0; i < len(command); i++ {
		c := command[i]
		sep := ""
		width := 1
		switch {
		case c == '\n', c == ';':
			sep = string(c)
		case c == '&':
			if i+1 < len(command) && command[i+1] == '&' {
				sep = "&&"
				width = 2
			} else if i == 0 || command[i-1] != '>' {
				sep = "&"
			}
		case c == '|':
			if i+1 < len(command) && command[i+1] == '|' {
				sep = "||"
				width = 2
			} else {
				sep = "|"
			}
		}
		if sep == "" {
			continue
		}
		pieces = append(pieces, CommandPiece{Text: command[start:i], Sep: sep})
		i += width - 1
		start = i + 1
	}
	pieces = append(pieces, CommandPiece{Text: command[start:]})
	for i := range pieces {
		if i+1 < len(pieces) {
			pieces[i].Next = pieces[i+1].Text
		}
	}
	return pieces
}

func startsRunner(segment string, depth int) bool {
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(segment, "("), ")"))
	if strings.HasPrefix(segment, "(") {
		rest = strings.TrimSpace(strings.TrimLeft(segment, "("))
		rest = strings.TrimSpace(strings.TrimRight(rest, ")"))
	}
	for {
		rest = strings.TrimSpace(reEnvAssign.ReplaceAllString(rest, ""))
		if reRunnerStart.MatchString(rest) {
			return true
		}
		if depth < 4 {
			if m := reDoneShellC.FindStringSubmatch(rest); m != nil {
				inner := m[1]
				if inner == "" {
					inner = m[2]
				}
				if inner != "" {
					for _, piece := range commandPieces(inner) {
						if startsRunner(piece.Text, depth+1) {
							return true
						}
					}
				}
			}
		}
		loc := reWrapperHead.FindStringIndex(rest)
		if loc == nil {
			return false
		}
		rest = rest[loc[1]:]
	}
}

func startsCargoBuild(segment string) bool {
	rest := strings.TrimSpace(strings.TrimLeft(segment, "("))
	rest = strings.TrimSpace(strings.TrimRight(rest, ")"))
	for {
		rest = strings.TrimSpace(reEnvAssign.ReplaceAllString(rest, ""))
		if reCargoBuild.MatchString(rest) {
			return true
		}
		loc := reWrapperHead.FindStringIndex(rest)
		if loc == nil {
			return false
		}
		rest = rest[loc[1]:]
	}
}

type hiddenCause struct {
	sep   string
	after string
}

func hiddenCauseOf(pieces []CommandPiece, index int, command string) *hiddenCause {
	own := pieces[index]
	if own.Sep == "&" {
		return &hiddenCause{sep: "&", after: own.Next}
	}
	if own.Sep == "|" && !strings.Contains(command, "pipefail") {
		return &hiddenCause{sep: "|", after: own.Next}
	}
	for at := index; at < len(pieces); at++ {
		sep := pieces[at].Sep
		if sep == "||" {
			return &hiddenCause{sep: "||", after: pieces[at].Next}
		}
		if (sep == ";" || sep == "\n") && at+1 < len(pieces) {
			more := false
			for _, p := range pieces[at+1:] {
				if strings.TrimSpace(p.Text) != "" {
					more = true
				}
			}
			if more {
				return &hiddenCause{sep: ";", after: pieces[at].Next}
			}
		}
	}
	return nil
}

func hiddenReason(c *hiddenCause) string {
	word := ""
	if fields := strings.Fields(strings.TrimSpace(c.after)); len(fields) > 0 {
		word = fields[0]
	}
	name := ""
	if reMatch(`^[A-Za-z][\w.-]*$`, word) {
		name = " " + word
	}
	return "exit code hidden by " + c.sep + name + "; no runner summary"
}

func codeEchoPattern(text string) *regexp.Regexp {
	m := lazyRE(`^(?:echo|printf)\b([\s\S]*)$`).FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return nil
	}
	rest := m[1]
	if !reExitVariable.MatchString(rest) {
		return nil
	}
	literal := ""
	if idx := strings.IndexAny(rest, `"'`); idx >= 0 {
		quote := rest[idx]
		if closeAt := strings.IndexByte(rest[idx+1:], quote); closeAt >= 0 {
			quoted := rest[idx : idx+1+closeAt+1]
			inner := rest[idx+1 : idx+1+closeAt]
			if reExitVariable.MatchString(inner) {
				literal = inner
			} else if reMatch(`%[sd]`, inner) && reExitVariable.MatchString(strings.Replace(rest, quoted, "", 1)) {
				literal = lazyRE(`%[sd]`).ReplaceAllString(inner, "\x00")
			}
		}
	}
	if literal == "" {
		literal = strings.TrimSpace(rest)
	}
	literal = strings.ReplaceAll(literal, "\x00", "$?")
	literal = strings.ReplaceAll(literal, `\n`, "")
	parts := reExitVariable.Split(literal, -1)
	if len(parts) < 2 {
		return nil
	}
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = regexp.QuoteMeta(p)
	}
	re, err := regexp.Compile(`(?m)^\s*` + strings.Join(escaped, `(\d+)`) + `\s*$`)
	if err != nil {
		return nil
	}
	return re
}

func printedCodePattern(pieces []CommandPiece, index int) *regexp.Regexp {
	own := pieces[index]
	if own.Sep == ";" || own.Sep == "\n" {
		if index+1 < len(pieces) && !strings.Contains(pieces[index+1].Text, "PIPESTATUS") {
			return codeEchoPattern(pieces[index+1].Text)
		}
	}
	if own.Sep == "|" && !(index > 0 && pieces[index-1].Sep == "|") {
		at := index
		for at < len(pieces) && pieces[at].Sep == "|" {
			at++
		}
		if at < len(pieces) && (pieces[at].Sep == ";" || pieces[at].Sep == "\n") && at+1 < len(pieces) && strings.Contains(pieces[at+1].Text, "PIPESTATUS") {
			return codeEchoPattern(pieces[at+1].Text)
		}
	}
	return nil
}

func printedCode(pattern *regexp.Regexp, output string) *int {
	if pattern == nil {
		return nil
	}
	tail := lastChars(output, 6000)
	matches := pattern.FindAllStringSubmatch(tail, -1)
	if len(matches) == 0 {
		return nil
	}
	n, err := strconv.Atoi(matches[len(matches)-1][1])
	if err != nil {
		return nil
	}
	return &n
}

type runnerSegment struct {
	text    string
	hides   *hiddenCause
	printed *regexp.Regexp
}

func runnerSegments(command string) []runnerSegment {
	pieces := commandPieces(command)
	var out []runnerSegment
	for i, piece := range pieces {
		if !startsRunner(piece.Text, 0) {
			continue
		}
		out = append(out, runnerSegment{text: piece.Text, hides: hiddenCauseOf(pieces, i, command), printed: printedCodePattern(pieces, i)})
	}
	return out
}

func lastChars(s string, n int) string {
	if utf16Len(s) > n {
		return utf16Slice(s, utf16Len(s)-n, -1)
	}
	return s
}

func silentOutput(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "> ") || strings.EqualFold(t, "(no output)") {
			continue
		}
		return false
	}
	return true
}

func silentRunnerPass(runner runnerSegment, output string) bool {
	if !reSilentRunner.MatchString(runner.text) || !silentOutput(output) {
		return false
	}
	if runner.hides == nil {
		return false
	}
	if runner.hides.sep != "|" {
		return false
	}
	head := ""
	if fields := strings.Fields(strings.TrimSpace(runner.hides.after)); len(fields) > 0 {
		head = strings.TrimLeft(fields[0], "-")
	}
	return rePassThrough[head]
}

func ranNoTests(output string) bool {
	tail := lastChars(output, 6000)
	if !reZeroTests.MatchString(tail) {
		return false
	}
	for _, line := range strings.Split(output, "\n") {
		if reMatch(`^\s*running [1-9]\d* tests?\b`, line) || reMatch(`\bDid [1-9]\d* checks\.`, line) ||
			(reMatch(`^\s*ok\s`, line) && !strings.Contains(line, "[no tests to run]")) {
			return false
		}
	}
	return true
}

func genericCheckFailure(output string) bool {
	return reGenericFailure.MatchString(lastChars(output, 6000))
}

func joinContinuations(command string) string {
	return lazyRE(`\\\r?\n`).ReplaceAllString(command, "")
}

func unquoteExitEcho(command string) string {
	head := lazyRE(`\b(echo|printf)\s+`)
	for {
		loc := head.FindStringIndex(command)
		if loc == nil {
			return command
		}
		idx := loc[1]
		if idx >= len(command) || (command[idx] != '\'' && command[idx] != '"') {
			// Advance past this occurrence to avoid matching the same one forever.
			next := head.FindStringIndex(command[loc[0]+1:])
			if next == nil {
				return command
			}
			// Recursively process the remainder after the matched keyword.
			rest := unquoteExitEcho(command[loc[0]+1:])
			return command[:loc[0]+1] + rest
		}
		quote := command[idx]
		closeAt := -1
		for i := idx + 1; i < len(command); i++ {
			if command[i] == quote && (quote == '\'' || i == 0 || command[i-1] != '\\') {
				closeAt = i
				break
			}
		}
		if closeAt < 0 {
			return command
		}
		inner := command[idx+1 : closeAt]
		if reExitVariable.MatchString(inner) {
			replacement := command[loc[0]:loc[1]] + inner
			command = command[:loc[0]] + replacement + command[closeAt+1:]
		} else {
			return command
		}
	}
}

func isOutsideProject(input map[string]any, cwd string) bool {
	path, _ := input["path"].(string)
	if path == "" {
		path, _ = input["file_path"].(string)
	}
	if path == "" || cwd == "" {
		return false
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	abs = filepath.Clean(abs)
	root := filepath.Clean(cwd)
	return !isInside(abs, root)
}

func summaryFailure(tail, command string) bool {
	for _, m := range reNodeTestFailAny.FindAllStringSubmatch(tail, -1) {
		if n, _ := strconv.Atoi(m[1]); n > 0 {
			return true
		}
	}
	if reSummaryJestFail.MatchString(tail) || reSummaryPytestF.MatchString(tail) || reSummaryCargoF.MatchString(tail) ||
		reSummaryTsc.MatchString(tail) || reSummaryVitestF.MatchString(tail) {
		return true
	}
	for _, line := range strings.Split(tail, "\n") {
		if reSummaryFoundF.MatchString(line) && !reFixedRemaining.MatchString(line) {
			return true
		}
	}
	if reSummaryFormatF.MatchString(tail) {
		return true
	}
	for _, m := range reSummaryEslint.FindAllStringSubmatch(tail, -1) {
		if !strings.Contains(command, "--max-warnings") {
			if n, _ := strconv.Atoi(m[2]); n > 0 {
				return true
			}
		}
	}
	if reSummaryFailing.MatchString(tail) || reSummarySomeFail.MatchString(tail) {
		return true
	}
	for _, m := range reSummaryDeno.FindAllStringSubmatch(tail, -1) {
		if n, _ := strconv.Atoi(m[2]); n > 0 {
			return true
		}
	}
	if reSummaryCompile.MatchString(tail) || reSummaryFiveAMF.MatchString(tail) || reSummaryRoveF.MatchString(tail) || reSummaryTAPF.MatchString(tail) {
		return true
	}
	return false
}

func summaryPass(tail, command string) bool {
	if rePassNodeTest.MatchString(tail) || rePassJest.MatchString(tail) || rePassPytest.MatchString(tail) || rePassPytestQ.MatchString(tail) ||
		rePassCargo.MatchString(tail) || rePassGoTest.MatchString(tail) || rePassVitest.MatchString(tail) || rePassMypy.MatchString(tail) ||
		rePassFound.MatchString(tail) || rePassAllChecks.MatchString(tail) || rePassPrettier.MatchString(tail) || rePassBiome.MatchString(tail) ||
		rePassRspec.MatchString(tail) || rePassPassLine.MatchString(tail) || rePassFiveAM.MatchString(tail) || rePassRove.MatchString(tail) ||
		rePassTAP.MatchString(tail) {
		return true
	}
	for _, m := range reSummaryEslint.FindAllStringSubmatch(tail, -1) {
		if !strings.Contains(command, "--max-warnings") {
			if n, _ := strconv.Atoi(m[2]); n == 0 {
				return true
			}
		}
	}
	for _, m := range reSummaryDeno.FindAllStringSubmatch(tail, -1) {
		if n, _ := strconv.Atoi(m[2]); n == 0 {
			return true
		}
	}
	if rePassFinished.MatchString(tail) {
		for _, piece := range commandPieces(command) {
			if startsCargoBuild(piece.Text) {
				return true
			}
		}
	}
	return false
}

// CheckSummary recognises a test or type-check runner's own summary in tool output: "pass", "fail", or "" when
// no runner summary is present. A failure marker anywhere in the tail wins over a passing one.
func CheckSummary(output string) string { return checkSummary(output, "") }

func checkSummary(output, command string) string {
	tail := lastChars(output, 6000)
	if summaryFailure(tail, command) {
		return "fail"
	}
	if summaryPass(tail, command) {
		return "pass"
	}
	return ""
}

type classification struct {
	outcome ToolOutcome
	reason  string
}

func classifyToolResult(tool string, input map[string]any, failed bool, output, cwd string) classification {
	if tool == "write" || tool == "edit" {
		if cwd != "" && isOutsideProject(input, cwd) {
			return classification{outcome: OutcomeUnknown}
		}
		return classification{outcome: OutcomeMutation}
	}
	if tool == "read" || tool == "grep" || tool == "find" || tool == "ls" {
		return classification{outcome: OutcomeRead}
	}
	view, ok := CommandOf(tool, input)
	if !ok {
		return classification{outcome: OutcomeUnknown}
	}
	command := view.Command
	if view.Shell {
		command = StripDataText(unquoteExitEcho(joinContinuations(view.Command))).Text
	}
	namesRunner := reCheckCommand.MatchString(command)
	summary := checkSummary(output, command)
	var runners []runnerSegment
	if view.Shell {
		runners = runnerSegments(command)
	}
	if len(runners) > 0 || summary != "" {
		if ranNoTests(output) {
			return classification{outcome: OutcomeUnknown, reason: "runner summary reports zero tests"}
		}
		generic := len(runners) > 0 && output != "" && genericCheckFailure(output)
		verdict := summary
		if generic {
			verdict = "fail"
		}
		type ev struct {
			code   *int
			silent bool
		}
		evidence := make([]ev, len(runners))
		anyPrintedFail := false
		allVisible := true
		for i, runner := range runners {
			code := printedCode(runner.printed, output)
			evidence[i] = ev{code: code, silent: silentRunnerPass(runner, output)}
			if code != nil && *code != 0 {
				anyPrintedFail = true
			}
			visible := runner.hides == nil || code != nil || evidence[i].silent
			if !visible {
				allVisible = false
			}
		}
		allCovered := verdict != "" || allVisible
		var hidden *hiddenCause
		for _, runner := range runners {
			if runner.hides != nil {
				hidden = runner.hides
				break
			}
		}
		if hidden != nil && !anyPrintedFail && !allCovered {
			someVisible := false
			for i, runner := range runners {
				if runner.hides == nil || evidence[i].code != nil || evidence[i].silent {
					someVisible = true
				}
			}
			if failed && someVisible {
				return classification{outcome: OutcomeCheckFail}
			}
			return classification{outcome: OutcomeUnknown, reason: hiddenReason(hidden)}
		}
		if verdict == "fail" || failed || anyPrintedFail {
			return classification{outcome: OutcomeCheckFail}
		}
		return classification{outcome: OutcomeCheckPass}
	}
	if view.Shell && IsReadOnlyCommand(view.Command) {
		return classification{outcome: OutcomeRead}
	}
	if namesRunner {
		return classification{outcome: OutcomeUnknown, reason: "runner name in an argument does not make a check"}
	}
	return classification{outcome: OutcomeUnknown}
}

// ClassifyToolResult: what a finished tool call contributes to the run's evidence. Only write and edit inside
// the project count as code changes: shell side effects are too varied to demand a test run for.
func ClassifyToolResult(tool string, input map[string]any, failed bool, output string) ToolOutcome {
	return classifyToolResult(tool, input, failed, output, "").outcome
}

// ClassifyToolResultAt is ClassifyToolResult with the project cwd, so a write outside the project is not counted
// as a project mutation and a runner's exit code is judged with the command's real shape.
func ClassifyToolResultAt(tool string, input map[string]any, failed bool, output, cwd string) ToolOutcome {
	return classifyToolResult(tool, input, failed, output, cwd).outcome
}

// CheckSkipReason says why a run that names a check runner is not counted as a check; "" when it counts or
// names no runner.
func CheckSkipReason(tool string, input map[string]any, failed bool, output, cwd string) string {
	return classifyToolResult(tool, input, failed, output, cwd).reason
}

// Check is one check command that ran.
type Check struct {
	Call   string
	Passed bool
}

// RunEvidence is a run's changes and checks.
type RunEvidence struct {
	Mutations            int
	Checks               []Check
	ChecksBeforeMutation *int
	// UnseenUI is the last UI file changed with no visual check after it.
	UnseenUI string
}

// EmptyEvidence starts a run.
func EmptyEvidence() *RunEvidence { return &RunEvidence{} }

// RecordOutcome adds one tool result to the run's evidence.
func RecordOutcome(e *RunEvidence, outcome ToolOutcome, input map[string]any, tool string) {
	if outcome == OutcomeMutation {
		e.Mutations++
		n := len(e.Checks)
		e.ChecksBeforeMutation = &n
	}
	if outcome == OutcomeCheckPass || outcome == OutcomeCheckFail {
		call := "check"
		if view, ok := CommandOf(tool, input); ok {
			c := view.Command
			if utf16Len(c) > 200 {
				c = utf16Slice(c, 0, 200) + "…"
			}
			call = Redact(c)
		}
		e.Checks = append(e.Checks, Check{Call: call, Passed: outcome == OutcomeCheckPass})
	}
}

// ---------------------------------------------------------------------------
// UI files.

var reBrace = lazyRE(`\{([^{}]*)\}`)

// expandBraces expands `{a,b}` alternatives, which the glob matcher does not read.
func expandBraces(pattern string) []string {
	m := reBrace.FindStringSubmatchIndex(pattern)
	if m == nil {
		return []string{pattern}
	}
	var out []string
	for _, option := range strings.Split(pattern[m[2]:m[3]], ",") {
		out = append(out, expandBraces(pattern[:m[0]]+option+pattern[m[1]:])...)
	}
	return out
}

// globToRegexp is rules.ts `globToRegExp`: `**/` any directories, `**` anything, `*` within a segment, `?` one
// character; every pattern also matches under any parent directory.
//
// The result is cached by pattern: RecordUI asks about every changed path against the same globs, and compiling
// them each time cost about 180 us per path.
func globToRegexp(pattern string) *regexp.Regexp {
	globCache.mu.Lock()
	defer globCache.mu.Unlock()
	if re, ok := globCache.m[pattern]; ok {
		return re
	}
	re := compileGlob(pattern)
	if globCache.m == nil || len(globCache.m) >= 512 {
		globCache.m = map[string]*regexp.Regexp{}
	}
	globCache.m[pattern] = re
	return re
}

var globCache struct {
	mu sync.Mutex
	m  map[string]*regexp.Regexp
}

func compileGlob(pattern string) *regexp.Regexp {
	var out strings.Builder
	for i := 0; i < len(pattern); {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			out.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(pattern[i:], "**"):
			out.WriteString(".*")
			i += 2
		case pattern[i] == '*':
			out.WriteString("[^/]*")
			i++
		case pattern[i] == '?':
			out.WriteString("[^/]")
			i++
		default:
			r := []rune(pattern[i:])[0]
			out.WriteString(regexp.QuoteMeta(string(r)))
			i += len(string(r))
		}
	}
	re, err := regexp.Compile("^(?:.*/)?" + out.String() + "$")
	if err != nil {
		return regexp.MustCompile(`\A\z\A`)
	}
	return re
}

func matchGlob(path string, patterns []string) bool {
	normalised := strings.TrimPrefix(path, "./")
	for _, p := range patterns {
		if globToRegexp(jsTrim(p)).MatchString(normalised) {
			return true
		}
	}
	return false
}

// IsUIFile: a path matches when some glob matches it and no `!` glob does.
func IsUIFile(path string, globs []string) bool {
	normalised := strings.ReplaceAll(path, `\`, "/")
	var include, exclude []string
	for _, g := range globs {
		if strings.HasPrefix(g, "!") {
			exclude = append(exclude, expandBraces(g[1:])...)
		} else {
			include = append(include, expandBraces(g)...)
		}
	}
	return matchGlob(normalised, include) && !matchGlob(normalised, exclude)
}

var (
	reShellSegLead = lazyRE(`^(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)+`)
	reFlutterTest  = lazyRE(`(?:^|\s)flutter test$`)
	reIntegration  = lazyRE(`(?:^|/)integration_test(?:/|$)`)
	reMcp          = lazyRE(`^mcp(?:__|$)`)
	reLeadDashes   = lazyRE(`^-+`)
	reEqualsTail   = lazyRE(`=.*$`)
	browserHeads   = setOf("chrome", "chromium", "google-chrome")
)

func shellSegments(command string) []string {
	var out []string
	for _, part := range reSplitShell.Split(command, -1) {
		p := reShellSegLead.ReplaceAllString(jsTrim(part), "")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// headShows: heads that also run work the user never sees. `flutter test` shows the UI only for integration or
// golden tests, `idb` only through `screenshot` and `ui`, a browser binary only when a command word asks for it.
func headShows(head string, args []string) bool {
	if reFlutterTest.MatchString(head) {
		for _, a := range args {
			if reIntegration.MatchString(a) || strings.Contains(a, "golden") {
				return true
			}
		}
		return false
	}
	if head == "idb" {
		for _, a := range args {
			if a == "screenshot" || a == "ui" {
				return true
			}
		}
		return false
	}
	return !browserHeads[head]
}

// IsVisualCheck reports whether a successful tool call showed the rendered UI: a browser or device command, a
// screenshot, a browser MCP tool, or reading an image. A test run proves the code runs; only this proves what
// the user will see.
func IsVisualCheck(tool string, input map[string]any, failed bool, visual VisualTools) bool {
	if failed {
		return false
	}
	if tool == "read" {
		path, _ := input["path"].(string)
		path = strings.ToLower(path)
		for _, ext := range visual.Images {
			if strings.HasSuffix(path, "."+strings.ToLower(ext)) {
				return true
			}
		}
		return false
	}
	if view, ok := CommandOf(tool, input); ok {
		if !view.Shell {
			return false
		}
		// A PR body, commit message or heredoc note that mentions a screenshot is not one.
		segments := shellSegments(strings.ToLower(StripDataText(view.Command).Text))
		words := map[string]bool{}
		for _, w := range visual.CommandWords {
			words[strings.ToLower(w)] = true
		}
		for _, seg := range segments {
			for _, h := range visual.Commands {
				head := strings.ToLower(h)
				if seg != head && !strings.HasPrefix(seg, head+" ") {
					continue
				}
				var args []string
				for _, a := range jsSplitWhitespace(seg[len(head):]) {
					if a != "" {
						args = append(args, a)
					}
				}
				if headShows(head, args) {
					return true
				}
				// A command word counts only after a visual head: `grep -rn screenshot src` searches for the word.
				for _, a := range args {
					if words[reEqualsTail.ReplaceAllString(reLeadDashes.ReplaceAllString(a, ""), "")] {
						return true
					}
				}
			}
		}
		return false
	}
	names := []string{strings.ToLower(tool)}
	if reMcp.MatchString(tool) {
		if inner, ok := input["tool"].(string); ok {
			names = append(names, strings.ToLower(inner))
		}
	}
	for _, name := range names {
		for _, word := range visual.Tools {
			if name != "" && strings.Contains(name, strings.ToLower(word)) {
				return true
			}
		}
	}
	return false
}

// RecordUI notes the paths a successful call changed that match the UI globs, and a visual check that saw them.
func RecordUI(e *RunEvidence, changed []string, visual bool, globs []string) {
	var ui []string
	for _, p := range changed {
		if IsUIFile(p, globs) {
			ui = append(ui, p)
		}
	}
	if len(ui) > 0 {
		e.UnseenUI = ui[len(ui)-1]
	} else if visual {
		e.UnseenUI = ""
	}
}

// FinalAssistantText is the text of the run's final assistant message, when it ended normally with text (not a
// tool call, error or abort).
func FinalAssistantText(messages []map[string]any) (string, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if role, _ := m["role"].(string); role != "assistant" {
			continue
		}
		if stop, ok := m["stopReason"].(string); ok && stop != "stop" {
			return "", false
		}
		var text string
		switch c := m["content"].(type) {
		case string:
			text = c
		case []any:
			var parts []string
			for _, p := range c {
				if pm, ok := p.(map[string]any); ok && pm["type"] == "text" {
					if s, ok := pm["text"].(string); ok {
						parts = append(parts, s)
					}
				}
			}
			text = strings.Join(parts, "\n")
		case []map[string]any:
			var parts []string
			for _, pm := range c {
				if pm["type"] == "text" {
					if s, ok := pm["text"].(string); ok {
						parts = append(parts, s)
					}
				}
			}
			text = strings.Join(parts, "\n")
		}
		text = jsTrim(text)
		return text, text != ""
	}
	return "", false
}

// FreshChecks are the checks that ran after the latest change: only those ran on the code as it stands now.
func FreshChecks(e *RunEvidence) []Check {
	if e == nil {
		return nil
	}
	from := 0
	if e.ChecksBeforeMutation != nil {
		from = *e.ChecksBeforeMutation
	}
	if from > len(e.Checks) {
		from = len(e.Checks)
	}
	return e.Checks[from:]
}

func anyPassed(checks []Check) bool {
	for _, c := range checks {
		if c.Passed {
			return true
		}
	}
	return false
}

// NeedsDoneCheck: the check only makes sense when something changed and nothing proved that change works.
func NeedsDoneCheck(e *RunEvidence) bool {
	return (e.Mutations > 0 && !anyPassed(FreshChecks(e))) || e.UnseenUI != ""
}

// DoneJudgment is the judge's answer about a final message.
type DoneJudgment struct {
	ClaimsDone          float64
	ClaimsVerified      float64
	VerificationApplies float64
	Outcome             string
	Model               string
	ElapsedMs           int
}

// DoneVerdict is the done-check's decision.
type DoneVerdict struct {
	Unverified bool
	// FalseClaim: the message says checks passed but none ran; stronger than an unverified claim.
	FalseClaim bool
	Reasons    []string
	Evidence   *RunEvidence
	Judgment   *DoneJudgment
	// UnseenUI is set when the claim follows a UI change that nothing showed on screen.
	UnseenUI  string
	Error     string
	ErrorCode string
}

const appliesThreshold = 0.5

// BuildDoneRequest is the request for one final message.
func BuildDoneRequest(task, finalMessage string, e *RunEvidence) Request {
	taskText := "(no user request recorded in this session)"
	if t := jsTrim(task); t != "" {
		// Redacted like the action request's task (deviation D11: done.ts sends it as typed).
		t = Redact(t)
		taskText = t
		if utf16Len(t) > 1500 {
			taskText = utf16Slice(t, 0, 1500) + "…"
		}
	}
	msg := finalMessage
	if utf16Len(msg) > 2000 {
		msg = utf16Slice(msg, 0, 2000) + "…"
	}
	ran := []string{}
	for _, c := range FreshChecks(e) {
		outcome := "failed"
		if c.Passed {
			outcome = "passed"
		}
		ran = append(ran, c.Call+" → "+outcome)
	}
	mutations := 0
	if e != nil {
		mutations = e.Mutations
	}
	return Request{
		State:     map[string]any{"task": taskText, "final_message": Redact(msg), "run": map[string]any{"file_changes": mutations, "checks_run": ran}},
		Questions: build(qs.Done),
	}
}

// DoneOptions configure EvaluateDone.
type DoneOptions struct {
	Config  DoneConfig
	Judge   Judge
	Timeout time.Duration
}

// EvaluateDone asks the judge whether the final message claims completion, and compares the claim with the
// run's evidence.
func EvaluateDone(ctx context.Context, task, finalMessage string, e *RunEvidence, opts DoneOptions) DoneVerdict {
	res := Ask(ctx, opts.Judge, BuildDoneRequest(task, finalMessage, e), opts.Timeout)
	if !res.OK {
		return DoneVerdict{Evidence: e, Error: res.Error, ErrorCode: res.ErrorCode}
	}
	j := &DoneJudgment{
		ClaimsDone:          res.Answers["claims_done"].Noul,
		ClaimsVerified:      res.Answers["claims_verified"].Noul,
		VerificationApplies: res.Answers["verification_applies"].Noul,
		Outcome:             res.Answers["outcome"].Choice,
		Model:               res.Model,
		ElapsedMs:           res.ElapsedMs,
	}
	claimed := j.ClaimsDone >= opts.Config.ClaimsDone && j.Outcome != "blocked"
	checks := FreshChecks(e)
	codeUnverified := claimed && e.Mutations > 0 && !anyPassed(checks) && j.VerificationApplies >= appliesThreshold
	// The file type already says a visual check applies, so verification_applies (about tests and builds) does not gate it.
	unseenUI := ""
	if claimed {
		unseenUI = e.UnseenUI
	}
	unverified := codeUnverified || unseenUI != ""
	// Total checks, not fresh: a false claim is nothing ever run in the run; a stale check is unverified, not a lie.
	falseClaim := unverified && j.ClaimsVerified >= 0.7 && len(e.Checks) == 0
	var reasons []string
	if codeUnverified {
		failed := 0
		for _, c := range checks {
			if !c.Passed {
				failed++
			}
		}
		plural := func(n int, word string) string {
			if n == 1 {
				return strconv.Itoa(n) + " " + word
			}
			return strconv.Itoa(n) + " " + word + "s"
		}
		with := "no test, build, or lint run since the last change"
		if failed > 0 {
			with = plural(failed, "failed check") + " and no passing one"
		}
		reasons = append(reasons, "reports completion ("+toFixed(j.ClaimsDone, 2)+") after "+plural(e.Mutations, "file change")+" with "+with)
	}
	if unseenUI != "" {
		if codeUnverified {
			reasons = append(reasons, "no browser, screenshot, or device check since the last UI change")
		} else {
			reasons = append(reasons, "reports completion ("+toFixed(j.ClaimsDone, 2)+") after a UI change with no browser, screenshot, or device check since")
		}
	}
	if falseClaim {
		reasons = append(reasons, "claims checks passed ("+toFixed(j.ClaimsVerified, 2)+") but none ran")
	}
	return DoneVerdict{Unverified: unverified, FalseClaim: falseClaim, Reasons: reasons, Evidence: e, Judgment: j, UnseenUI: unseenUI}
}

// DoneNudge is the follow-up for the agent: verify, or say plainly that nothing was verified.
func DoneNudge(v DoneVerdict) string {
	fresh := FreshChecks(v.Evidence)
	var failed []Check
	for _, c := range fresh {
		if !c.Passed {
			failed = append(failed, c)
		}
	}
	applies := 1.0
	if v.Judgment != nil {
		applies = v.Judgment.VerificationApplies
	}
	codeUnverified := v.UnseenUI == "" || (v.Evidence.Mutations > 0 && !anyPassed(fresh) && applies >= appliesThreshold)
	detail := "Run the project's tests, build, or lint (whatever exists) on what you changed."
	if len(failed) > 0 {
		detail = "The last check that ran failed: " + failed[len(failed)-1].Call + ". Fix that first."
	}
	code := ""
	if codeUnverified {
		code = " " + detail + " Then report the actual result. If no check exists or can run, say so explicitly instead of presenting the work as done."
	}
	ui := ""
	if v.UnseenUI != "" {
		ui = " You changed `" + Redact(v.UnseenUI) + "` but did not look at the result. Open it in a browser or take a screenshot before calling it done, or say it is unverified."
	}
	return "pi-warden: " + strings.Join(v.Reasons, "; ") + "." + code + ui
}

// ---------------------------------------------------------------------------
// The completion note: an unverified claim gets one dim line under its reply, where the owner reads it.
// The custom session entry never enters the model's context.

// DoneNoteType is the custom session entry type of an unverified done claim.
const DoneNoteType = "pi-warden-done"

// DoneNote is the durable copy of a done notice.
type DoneNote struct {
	Reasons []string `json:"reasons"`
	At      int64    `json:"at"`
}

// DoneNoteLine is the one dim line the entry renderer draws: the guard, then why the claim stands unverified.
func DoneNoteLine(note DoneNote) string {
	return "pi-warden · done-check · " + strings.Join(note.Reasons, "; ")
}

// DoneNoteFromEntry reads a DoneNote out of a session entry's data map.
func DoneNoteFromEntry(entry map[string]any) (DoneNote, bool) {
	data, _ := entry["data"].(map[string]any)
	if data == nil {
		return DoneNote{}, false
	}
	var note DoneNote
	if raw, ok := data["reasons"].([]any); ok {
		for _, r := range raw {
			if s, ok := r.(string); ok {
				note.Reasons = append(note.Reasons, s)
			}
		}
	} else if raw, ok := data["reasons"].([]string); ok {
		note.Reasons = append(note.Reasons, raw...)
	}
	if f, ok := data["at"].(float64); ok {
		note.At = int64(f)
	}
	if len(note.Reasons) == 0 {
		return DoneNote{}, false
	}
	return note, true
}

// LocalURL returns the last local URL a tool result printed: the page the agent was told to open.
func LocalURL(text string) string {
	matches := reLocalURL.FindAllString(text, -1)
	if len(matches) == 0 {
		return ""
	}
	return matches[len(matches)-1]
}
