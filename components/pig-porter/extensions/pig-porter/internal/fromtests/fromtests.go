package fromtests

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

// Options configures offline static test extraction from an upstream repository.
type Options struct {
	Root     string `json:"root"`
	Seed     int64  `json:"seed"`
	MaxCases int    `json:"maxCases"`
	Agent    string `json:"agent,omitempty"`
}

// ExtractedCase represents one statically discovered upstream test case.
type ExtractedCase struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Suite    string `json:"suite,omitempty"`
	Language string `json:"language"` // ts | js | python | rust | go
	File     string `json:"file"`
	Line     int    `json:"line"`
	Kind     string `json:"kind"` // unit | suite
}

// Report holds extracted upstream test cases, sampling statistics, and a valid
// pig-porter declarative suite ready for downstream porting/verification.
type Report struct {
	Version      int             `json:"version"`
	Name         string          `json:"name"`
	Agent        string          `json:"agent"`
	Root         string          `json:"root"`
	Seed         int64           `json:"seed"`
	MaxCases     int             `json:"maxCases"`
	FilesScanned int             `json:"filesScanned"`
	TotalFound   int             `json:"totalFound"`
	SampledCount int             `json:"sampledCount"`
	ByLanguage   map[string]int  `json:"byLanguage"`
	Suites       []string        `json:"suites,omitempty"`
	Cases        []ExtractedCase `json:"cases"`
	Scenarios    []spec.Scenario `json:"scenarios"`
}

var skipDirs = map[string]bool{
	".git":          true,
	"node_modules":  true,
	"target":        true,
	"dist":          true,
	"build":         true,
	"__pycache__":   true,
	".venv":         true,
	"venv":          true,
	"vendor":        true,
	".next":         true,
	".turbo":        true,
	".pytest_cache": true,
	"testdata":      true,
}

// Extract walks opts.Root read-only, statically parses test declarations from
// TS/JS, Python, Rust, and Go files, deterministically samples up to
// opts.MaxCases cases using opts.Seed, and returns a structured Report.
func Extract(opts Options) (*Report, error) {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		return nil, errors.New("fromtests: root directory is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("fromtests: resolve root %q: %w", root, err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, fmt.Errorf("fromtests: stat root %q: %w", absRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("fromtests: root %q is not a directory", absRoot)
	}

	var allCases []ExtractedCase
	suiteSet := make(map[string]bool)
	filesScanned := 0

	err = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != absRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		lang := detectTestFileLang(absRoot, path)
		if lang == "" {
			return nil
		}

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("fromtests: read %q: %w", path, readErr)
		}
		filesScanned++

		rel, relErr := filepath.Rel(absRoot, path)
		if relErr != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)

		var extracted []ExtractedCase
		var suites []string
		switch lang {
		case "go":
			extracted = parseGoTests(rel, raw)
		case "python":
			extracted, suites = parsePythonTests(rel, string(raw))
		case "rust":
			extracted, suites = parseRustTests(rel, string(raw))
		case "ts", "js":
			extracted, suites = parseJSTests(rel, lang, string(raw))
		}
		for _, s := range suites {
			suiteSet[s] = true
		}
		allCases = append(allCases, extracted...)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(allCases, func(i, j int) bool {
		if allCases[i].File != allCases[j].File {
			return allCases[i].File < allCases[j].File
		}
		if allCases[i].Line != allCases[j].Line {
			return allCases[i].Line < allCases[j].Line
		}
		if allCases[i].Language != allCases[j].Language {
			return allCases[i].Language < allCases[j].Language
		}
		return allCases[i].Name < allCases[j].Name
	})

	sampled := ReservoirSample(allCases, opts.MaxCases, opts.Seed)

	byLang := make(map[string]int)
	for _, c := range sampled {
		byLang[c.Language]++
	}

	suites := make([]string, 0, len(suiteSet))
	for s := range suiteSet {
		suites = append(suites, s)
	}
	sort.Strings(suites)

	agent := strings.TrimSpace(opts.Agent)
	if agent == "" {
		agent = sanitizeID(filepath.Base(absRoot), "upstream")
	}

	scenarios := buildScenarios(sampled)

	return &Report{
		Version:      1,
		Name:         "from-tests-" + sanitizeID(filepath.Base(absRoot), "suite"),
		Agent:        agent,
		Root:         absRoot,
		Seed:         opts.Seed,
		MaxCases:     opts.MaxCases,
		FilesScanned: filesScanned,
		TotalFound:   len(allCases),
		SampledCount: len(sampled),
		ByLanguage:   byLang,
		Suites:       suites,
		Cases:        sampled,
		Scenarios:    scenarios,
	}, nil
}

func detectTestFileLang(root, path string) string {
	base := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(base))
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = base
	}
	relSlash := filepath.ToSlash(rel)

	switch ext {
	case ".go":
		if strings.HasSuffix(base, "_test.go") {
			return "go"
		}
		return ""
	case ".py":
		if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || inTestDir(relSlash) {
			return "python"
		}
		return ""
	case ".rs":
		return "rust"
	case ".ts", ".tsx", ".mts", ".cts":
		if isJSTestFile(base, relSlash) {
			return "ts"
		}
		return ""
	case ".js", ".jsx", ".mjs", ".cjs":
		if isJSTestFile(base, relSlash) {
			return "js"
		}
		return ""
	default:
		return ""
	}
}

func isJSTestFile(base, relSlash string) bool {
	low := strings.ToLower(base)
	if strings.Contains(low, ".test.") || strings.Contains(low, ".spec.") {
		return true
	}
	return inTestDir(relSlash)
}

func inTestDir(relSlash string) bool {
	for _, seg := range strings.Split(strings.ToLower(relSlash), "/") {
		if seg == "test" || seg == "tests" || seg == "__tests__" {
			return true
		}
	}
	return false
}

func parseGoTests(rel string, src []byte) []ExtractedCase {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil
	}
	var cases []ExtractedCase
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name == nil {
			continue
		}
		name := fd.Name.Name
		if !strings.HasPrefix(name, "Test") {
			continue
		}
		line := fset.Position(fd.Pos()).Line
		cases = append(cases, ExtractedCase{
			ID:       makeCaseID("go", rel, line, name),
			Name:     name,
			Language: "go",
			File:     rel,
			Line:     line,
			Kind:     "unit",
		})
	}
	return cases
}

func parsePythonTests(rel, src string) ([]ExtractedCase, []string) {
	lines := strings.Split(src, "\n")
	var cases []ExtractedCase
	suiteSet := make(map[string]bool)

	type classCtx struct {
		name   string
		indent int
	}
	var classes []classCtx
	inTriple := byte(0) // '"' or '\'' when inside """ or '''

	for i, rawLine := range lines {
		lineNo := i + 1
		if inTriple != 0 {
			if closeIdx := findTripleQuote(rawLine, inTriple); closeIdx >= 0 {
				inTriple = 0
			}
			continue
		}

		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, `"""`) || strings.HasPrefix(trimmed, `'''`) {
			q := trimmed[0]
			rest := trimmed[3:]
			if findTripleQuote(rest, q) < 0 {
				inTriple = q
			}
			continue
		}

		indent := countLeadingIndent(rawLine)
		for len(classes) > 0 && indent <= classes[len(classes)-1].indent {
			classes = classes[:len(classes)-1]
		}

		if strings.HasPrefix(trimmed, "class ") {
			cname := identAfter(strings.TrimPrefix(trimmed, "class "))
			if strings.HasPrefix(cname, "Test") {
				classes = append(classes, classCtx{name: cname, indent: indent})
				suiteSet[cname] = true
			}
			continue
		}

		fnRest := ""
		switch {
		case strings.HasPrefix(trimmed, "def "):
			fnRest = strings.TrimPrefix(trimmed, "def ")
		case strings.HasPrefix(trimmed, "async def "):
			fnRest = strings.TrimPrefix(trimmed, "async def ")
		}
		if fnRest == "" {
			continue
		}
		fnName := identAfter(fnRest)
		if !strings.HasPrefix(fnName, "test_") {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(fnRest), fnName)), "(") {
			continue
		}

		suite := ""
		fullName := fnName
		if len(classes) > 0 {
			suite = classes[len(classes)-1].name
			fullName = suite + "." + fnName
		}
		cases = append(cases, ExtractedCase{
			ID:       makeCaseID("python", rel, lineNo, fullName),
			Name:     fullName,
			Suite:    suite,
			Language: "python",
			File:     rel,
			Line:     lineNo,
			Kind:     "unit",
		})
	}

	suites := make([]string, 0, len(suiteSet))
	for s := range suiteSet {
		suites = append(suites, s)
	}
	sort.Strings(suites)
	return cases, suites
}

func findTripleQuote(s string, q byte) int {
	needle := string([]byte{q, q, q})
	for i := 0; i+3 <= len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i:i+3] == needle {
			return i
		}
	}
	return -1
}

func countLeadingIndent(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

func identAfter(s string) string {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) {
		c := rune(s[end])
		if c == '_' || unicode.IsLetter(c) || (end > 0 && unicode.IsDigit(c)) {
			end++
			continue
		}
		break
	}
	return s[:end]
}

type braceMod struct {
	name  string
	depth int
}

func parseRustTests(rel, src string) ([]ExtractedCase, []string) {
	cleaned := stripCStyleCommentsAndStrings(src)
	lines := strings.Split(cleaned, "\n")

	var cases []ExtractedCase
	suiteSet := make(map[string]bool)
	var mods []braceMod
	depth := 0
	pendingTestAttr := false

	for i, rawLine := range lines {
		lineNo := i + 1
		trimmed := strings.TrimSpace(rawLine)

		if isRustTestAttr(trimmed) {
			pendingTestAttr = true
		} else if pendingTestAttr && !strings.HasPrefix(trimmed, "#[") && trimmed != "" {
			if fnName, ok := parseRustFnName(trimmed); ok {
				suite := joinMods(mods)
				fullName := fnName
				if suite != "" {
					fullName = suite + "::" + fnName
				}
				cases = append(cases, ExtractedCase{
					ID:       makeCaseID("rust", rel, lineNo, fullName),
					Name:     fullName,
					Suite:    suite,
					Language: "rust",
					File:     rel,
					Line:     lineNo,
					Kind:     "unit",
				})
			}
			pendingTestAttr = false
		}

		if modName, opens := parseRustModHeader(trimmed); modName != "" && opens {
			mods = append(mods, braceMod{name: modName, depth: depth + 1})
			suiteSet[joinMods(mods)] = true
		}

		for j := 0; j < len(rawLine); j++ {
			switch rawLine[j] {
			case '{':
				depth++
			case '}':
				if depth > 0 {
					depth--
				}
				for len(mods) > 0 && depth < mods[len(mods)-1].depth {
					mods = mods[:len(mods)-1]
				}
			}
		}
	}

	suites := make([]string, 0, len(suiteSet))
	for s := range suiteSet {
		suites = append(suites, s)
	}
	sort.Strings(suites)
	return cases, suites
}

func isRustTestAttr(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#[") {
		return false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "#["), "]"))
	if inner == "test" || strings.HasSuffix(inner, "::test") {
		return true
	}
	if strings.HasPrefix(inner, "test_case(") || strings.Contains(inner, "::test(") {
		return true
	}
	return false
}

func parseRustFnName(trimmed string) (string, bool) {
	rest := trimmed
	for _, kw := range []string{"pub(crate)", "pub(super)", "pub", "async", "unsafe", "const", "extern"} {
		if strings.HasPrefix(rest, kw+" ") || strings.HasPrefix(rest, kw+"\t") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, kw))
		}
	}
	if !strings.HasPrefix(rest, "fn ") && !strings.HasPrefix(rest, "fn\t") {
		return "", false
	}
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "fn"))
	name := identAfter(rest)
	if name == "" {
		return "", false
	}
	after := strings.TrimSpace(strings.TrimPrefix(rest, name))
	if !strings.HasPrefix(after, "(") && !strings.HasPrefix(after, "<") {
		return "", false
	}
	return name, true
}

func parseRustModHeader(trimmed string) (string, bool) {
	rest := trimmed
	for _, kw := range []string{"pub(crate)", "pub(super)", "pub"} {
		if strings.HasPrefix(rest, kw+" ") {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, kw))
		}
	}
	if !strings.HasPrefix(rest, "mod ") {
		return "", false
	}
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "mod "))
	name := identAfter(rest)
	if name == "" {
		return "", false
	}
	return name, strings.Contains(rest, "{")
}

func joinMods(mods []braceMod) string {
	if len(mods) == 0 {
		return ""
	}
	parts := make([]string, len(mods))
	for i, m := range mods {
		parts[i] = m.name
	}
	return strings.Join(parts, "::")
}

// stripCStyleCommentsAndStrings blanks out comments and string literals while
// preserving line numbers (\n) so brace depth and line tracking stay exact.
func stripCStyleCommentsAndStrings(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inLine := false
	inBlock := false
	inQuote := byte(0)

	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\n' {
			inLine = false
			b.WriteByte('\n')
			continue
		}
		if inLine {
			b.WriteByte(' ')
			continue
		}
		if inBlock {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlock = false
				b.WriteString("  ")
				i++
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if inQuote != 0 {
			if c == '\\' && i+1 < len(src) {
				b.WriteString("  ")
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			b.WriteByte(' ')
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				inLine = true
				b.WriteString("  ")
				i++
				continue
			}
			if src[i+1] == '*' {
				inBlock = true
				b.WriteString("  ")
				i++
				continue
			}
		}
		if c == '"' {
			inQuote = c
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

type jsDescribeFrame struct {
	name        string
	depth       int
	hasChildren bool
	line        int
}

func parseJSTests(rel, lang, src string) ([]ExtractedCase, []string) {
	var cases []ExtractedCase
	suiteSet := make(map[string]bool)
	var frames []jsDescribeFrame
	depth := 0
	line := 1
	stmtStart := true
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\n' {
			line++
			inLineComment = false
			stmtStart = true
			continue
		}
		if inLineComment {
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				inLineComment = true
				i++
				continue
			}
			if src[i+1] == '*' {
				inBlockComment = true
				i++
				continue
			}
		}
		if c == '\'' || c == '"' || c == '`' {
			end, linesCrossed := scanJSString(src, i)
			line += linesCrossed
			i = end
			stmtStart = false
			continue
		}
		if c == '{' {
			depth++
			stmtStart = true
			continue
		}
		if c == '}' {
			if depth > 0 {
				depth--
			}
			for len(frames) > 0 && depth < frames[len(frames)-1].depth {
				top := frames[len(frames)-1]
				frames = frames[:len(frames)-1]
				if !top.hasChildren {
					suiteName := joinDescribeStack(frames)
					fullName := top.name
					if suiteName != "" {
						fullName = suiteName + " > " + top.name
					}
					cases = append(cases, ExtractedCase{
						ID:       makeCaseID(lang, rel, top.line, fullName),
						Name:     fullName,
						Suite:    suiteName,
						Language: lang,
						File:     rel,
						Line:     top.line,
						Kind:     "suite",
					})
				}
			}
			stmtStart = true
			continue
		}
		if c == ';' {
			stmtStart = true
			continue
		}
		if unicode.IsSpace(rune(c)) {
			continue
		}

		if stmtStart && isIdentStart(c) {
			kind, title, openBraceLine, nextIdx, ok := matchJSTestCall(src, i, line)
			if ok {
				if kind == "describe" {
					suiteSet[title] = true
					if openBraceLine {
						for idx := range frames {
							frames[idx].hasChildren = true
						}
						frames = append(frames, jsDescribeFrame{
							name:  title,
							depth: depth + 1,
							line:  line,
						})
					} else {
						suiteName := joinDescribeStack(frames)
						fullName := title
						if suiteName != "" {
							fullName = suiteName + " > " + title
						}
						cases = append(cases, ExtractedCase{
							ID:       makeCaseID(lang, rel, line, fullName),
							Name:     fullName,
							Suite:    suiteName,
							Language: lang,
							File:     rel,
							Line:     line,
							Kind:     "suite",
						})
					}
				} else {
					for idx := range frames {
						frames[idx].hasChildren = true
					}
					suiteName := joinDescribeStack(frames)
					fullName := title
					if suiteName != "" {
						fullName = suiteName + " > " + title
					}
					cases = append(cases, ExtractedCase{
						ID:       makeCaseID(lang, rel, line, fullName),
						Name:     fullName,
						Suite:    suiteName,
						Language: lang,
						File:     rel,
						Line:     line,
						Kind:     "unit",
					})
				}
				// Advance past the call header up to '(' so body braces update depth normally.
				i = nextIdx - 1
				stmtStart = false
				continue
			}
		}

		if isIdentStart(c) || unicode.IsDigit(rune(c)) {
			for i+1 < len(src) && isIdentPart(src[i+1]) {
				i++
			}
			stmtStart = false
			continue
		}
		stmtStart = false
	}

	suites := make([]string, 0, len(suiteSet))
	for s := range suiteSet {
		suites = append(suites, s)
	}
	sort.Strings(suites)
	return cases, suites
}

func joinDescribeStack(frames []jsDescribeFrame) string {
	if len(frames) == 0 {
		return ""
	}
	parts := make([]string, len(frames))
	for i, f := range frames {
		parts[i] = f.name
	}
	return strings.Join(parts, " > ")
}

func matchJSTestCall(src string, start int, _ int) (kind string, title string, hasBodyBrace bool, advanceTo int, ok bool) {
	j := start
	for j < len(src) && isIdentPart(src[j]) {
		j++
	}
	ident := src[start:j]

	// Skip export/async prefixes transparently at statement start.
	if ident == "export" || ident == "async" || ident == "await" {
		return "", "", false, 0, false
	}

	switch ident {
	case "describe", "it", "test":
		kind = ident
	case "Deno", "Bun":
		if j < len(src) && src[j] == '.' {
			k := j + 1
			for k < len(src) && isIdentPart(src[k]) {
				k++
			}
			if src[j+1:k] == "test" {
				kind = "test"
				j = k
			}
		}
	}
	if kind == "" {
		return "", "", false, 0, false
	}

	// Consume optional modifiers: .only, .skip, .todo, .concurrent, .fixme, .fail, .describe
	for j < len(src) && src[j] == '.' {
		k := j + 1
		for k < len(src) && isIdentPart(src[k]) {
			k++
		}
		mod := src[j+1 : k]
		switch mod {
		case "only", "skip", "todo", "concurrent", "fixme", "fail":
			j = k
		case "describe":
			kind = "describe"
			j = k
		default:
			return "", "", false, 0, false
		}
	}

	for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
		j++
	}
	if j >= len(src) || src[j] != '(' {
		return "", "", false, 0, false
	}
	openParen := j
	argPos := skipWSAndComments(src, openParen+1)
	if argPos >= len(src) {
		return "", "", false, 0, false
	}

	if src[argPos] == '\'' || src[argPos] == '"' || src[argPos] == '`' {
		end, _ := scanJSString(src, argPos)
		title = unquoteJSString(src[argPos : end+1])
		if strings.TrimSpace(title) == "" {
			return "", "", false, 0, false
		}
		if kind == "describe" {
			hasBodyBrace = peekHasBodyBrace(src, openParen)
		}
		return kind, title, hasBodyBrace, openParen + 1, true
	}

	// Support Deno.test({ name: "...", ... }) or test({ name: "..." })
	if src[argPos] == '{' {
		if objTitle := extractNameFieldFromObject(src[argPos:min(len(src), argPos+512)]); objTitle != "" {
			return kind, objTitle, false, openParen + 1, true
		}
	}
	return "", "", false, 0, false
}

func peekHasBodyBrace(src string, openParen int) bool {
	parenDepth := 0
	limit := min(len(src), openParen+512)
	for i := openParen; i < limit; i++ {
		c := src[i]
		if c == '\'' || c == '"' || c == '`' {
			end, _ := scanJSString(src, i)
			i = end
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		switch c {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth <= 0 {
				return false
			}
		case '{':
			return true
		}
	}
	return false
}

func extractNameFieldFromObject(snippet string) string {
	idx := strings.Index(snippet, "name")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(snippet[idx+4:])
	if !strings.HasPrefix(rest, ":") {
		return ""
	}
	rest = strings.TrimSpace(rest[1:])
	if len(rest) == 0 || (rest[0] != '\'' && rest[0] != '"' && rest[0] != '`') {
		return ""
	}
	end, _ := scanJSString(rest, 0)
	return unquoteJSString(rest[:end+1])
}

func skipWSAndComments(src string, i int) int {
	for i < len(src) {
		if unicode.IsSpace(rune(src[i])) {
			i++
			continue
		}
		if src[i] == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if src[i] == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		break
	}
	return i
}

func scanJSString(src string, start int) (end int, lines int) {
	q := src[start]
	for i := start + 1; i < len(src); i++ {
		c := src[i]
		if c == '\n' {
			lines++
		}
		if c == '\\' && i+1 < len(src) {
			if src[i+1] == '\n' {
				lines++
			}
			i++
			continue
		}
		if c == q {
			return i, lines
		}
	}
	return len(src) - 1, lines
}

func unquoteJSString(raw string) string {
	if len(raw) < 2 {
		return raw
	}
	return raw[1 : len(raw)-1]
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func makeCaseID(lang, rel string, line int, name string) string {
	return fmt.Sprintf("%s:%s:%d:%s", lang, rel, line, name)
}

func sanitizeID(raw, fallback string) string {
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if ok {
			b.WriteByte(c)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return fallback
	}
	return out
}

func buildScenarios(cases []ExtractedCase) []spec.Scenario {
	used := make(map[string]int, len(cases))
	scenarios := make([]spec.Scenario, 0, len(cases))
	for _, c := range cases {
		base := sanitizeID(fmt.Sprintf("%s-%s-%s", c.Language, strings.TrimSuffix(filepath.Base(c.File), filepath.Ext(c.File)), c.Name), "case")
		if len(base) > 72 {
			base = strings.TrimRight(base[:72], "-.")
		}
		count := used[base]
		used[base] = count + 1
		id := base
		if count > 0 {
			id = fmt.Sprintf("%s-%d", base, count+1)
		}
		reqZero := true
		scenarios = append(scenarios, spec.Scenario{
			ID:          id,
			Description: fmt.Sprintf("Upstream %s test (%s:%d): %s", c.Language, c.File, c.Line, c.Name),
			Prompt:      fmt.Sprintf("Verify ported behavior for upstream test %q (%s:%d).", c.Name, c.File, c.Line),
			Turns: []spec.TurnSpec{
				{Text: fmt.Sprintf("PORTED_FROM_TEST:%s", id)},
			},
			Expect: spec.ExpectSpec{
				FinalTextContains: []string{fmt.Sprintf("PORTED_FROM_TEST:%s", id)},
				RequireZeroNet:    &reqZero,
			},
		})
	}
	return scenarios
}

// FormatJSON renders Report as indented JSON.
func (r *Report) FormatJSON() (string, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", fmt.Errorf("fromtests: marshal report: %w", err)
	}
	return string(raw) + "\n", nil
}

// FormatMarkdown renders Report as a concise Markdown summary table.
func (r *Report) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Porter Static Test Extraction Report\n\n")
	fmt.Fprintf(&b, "- **Root:** `%s`\n", r.Root)
	fmt.Fprintf(&b, "- **Files Scanned:** %d\n", r.FilesScanned)
	fmt.Fprintf(&b, "- **Total Found:** %d\n", r.TotalFound)
	fmt.Fprintf(&b, "- **Sampled:** %d (seed=%d, maxCases=%d)\n", r.SampledCount, r.Seed, r.MaxCases)
	if len(r.ByLanguage) > 0 {
		langs := make([]string, 0, len(r.ByLanguage))
		for k := range r.ByLanguage {
			langs = append(langs, k)
		}
		sort.Strings(langs)
		parts := make([]string, 0, len(langs))
		for _, k := range langs {
			parts = append(parts, fmt.Sprintf("%s=%d", k, r.ByLanguage[k]))
		}
		fmt.Fprintf(&b, "- **By Language:** %s\n", strings.Join(parts, ", "))
	}
	b.WriteString("\n| Language | File | Line | Kind | Name |\n")
	b.WriteString("| --- | --- | ---: | --- | --- |\n")
	for _, c := range r.Cases {
		name := strings.ReplaceAll(c.Name, "|", `\|`)
		fmt.Fprintf(&b, "| `%s` | `%s` | %d | `%s` | %s |\n", c.Language, c.File, c.Line, c.Kind, name)
	}
	return b.String()
}
