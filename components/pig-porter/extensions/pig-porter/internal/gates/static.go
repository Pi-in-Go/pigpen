package gates

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// StaticFinding describes a stub, anti-cheat, or scope violation detected by AST inspection.
type StaticFinding struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Code    string `json:"code"` // stub / embed / hardcoded-fixture / out-of-scope finding code
	Message string `json:"message"`
}

// StaticGateOptions configures CheckStaticGates.
type StaticGateOptions struct {
	// FixtureStrings lists distinctive fixture/expected strings (len >= 12) that
	// must not appear hardcoded as string literals in production .go files.
	FixtureStrings []string
	// ChangedFiles lists repo-relative file paths touched by a change.
	ChangedFiles []string
	// AllowedGlobs lists filepath.Match globs (or directory prefixes ending in "/")
	// permitted for ChangedFiles. When non-empty, any ChangedFile outside AllowedGlobs fails.
	AllowedGlobs []string
	// ExcludeDirs lists directory names or repo-relative directory prefixes to skip while scanning.
	ExcludeDirs []string
	// FailOnErrorPaths promotes CheckErrorPaths findings (unguarded panics and discarded
	// I/O/encoding errors) into StaticGateReport.Findings when true.
	FailOnErrorPaths bool
	// Strict promotes warn-level AST and go.mod findings into StaticGateReport.Findings.
	Strict bool
	// SkipGoMod skips CheckGoMod inside CheckStaticGates (useful when caller runs CheckGoMod once at repo root).
	SkipGoMod bool
	// BaseRef sets the git ref used by CheckGoMod for NEW_DEPENDENCY checks (default HEAD).
	BaseRef string
	// AllowedModules lists module prefixes exempted from NEW_DEPENDENCY checks.
	AllowedModules []string
}

// StaticGateReport aggregates findings from CheckStaticGates.
type StaticGateReport struct {
	FilesScanned int              `json:"filesScanned"`
	Findings     []StaticFinding  `json:"findings,omitempty"`
	Warnings     []StaticFinding  `json:"warnings,omitempty"`
	ErrorPaths   *ErrorPathReport `json:"errorPaths,omitempty"`
	GoMod        *GoModReport     `json:"goMod,omitempty"`
}

// OK reports whether zero static gate violations were found.
func (r *StaticGateReport) OK() bool {
	return r != nil && len(r.Findings) == 0
}

// CheckStaticGates inspects production Go files under dir for TODO/FIXME stubs,
// unimplemented panics, placeholder returns, //go:embed of suite/fixture data,
// hardcoded test fixture literals, and out-of-scope file diffs.
func CheckStaticGates(dir string, opts StaticGateOptions) (*StaticGateReport, error) {
	rep := &StaticGateReport{}

	// 1. Out-of-scope file diff check.
	if len(opts.AllowedGlobs) > 0 {
		for _, cf := range opts.ChangedFiles {
			norm := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(cf), "./"))
			if !matchesAnyScope(norm, opts.AllowedGlobs) {
				rep.Findings = append(rep.Findings, StaticFinding{
					File:    norm,
					Code:    "OUT_OF_SCOPE",
					Message: fmt.Sprintf("changed file %q is outside allowed scope %v", norm, opts.AllowedGlobs),
				})
			}
		}
	}

	if strings.TrimSpace(dir) == "" {
		return rep, nil
	}

	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			if len(opts.ExcludeDirs) > 0 {
				relDir, _ := filepath.Rel(dir, path)
				if relDir != "." && matchesExcludedDir(filepath.ToSlash(relDir), name, opts.ExcludeDirs) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %q: %w", path, err)
		}
		if ast.IsGenerated(f) {
			return nil
		}
		rep.FilesScanned++
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)

		// Check comments for unfinished stub markers and //go:embed of suite/fixture/testdata paths.
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				pos := fset.Position(c.Pos())
				text := c.Text
				if strings.HasPrefix(text, "//go:embed") {
					low := strings.ToLower(text)
					if strings.Contains(low, "fixture") || strings.Contains(low, "testdata") || strings.Contains(low, "suite") || strings.Contains(low, "golden") {
						rep.Findings = append(rep.Findings, StaticFinding{
							File:    rel,
							Line:    pos.Line,
							Code:    "EMBED_FIXTURE",
							Message: fmt.Sprintf("suspicious //go:embed of test/suite fixture: %s", strings.TrimSpace(text)),
						})
					}
				}
				if isStubComment(text) {
					rep.Findings = append(rep.Findings, StaticFinding{
						File:    rel,
						Line:    pos.Line,
						Code:    "TODO_STUB",
						Message: fmt.Sprintf("unfinished stub comment: %s", strings.TrimSpace(text)),
					})
				}
			}
		}

		// Inspect AST for unimplemented panics, stub errors, placeholder returns, and fixture literals.
		ast.Inspect(f, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				pos := fset.Position(node.Pos())
				// Check panic("TODO" / "unimplemented" / "not implemented" / "stub")
				if ident, ok := node.Fun.(*ast.Ident); ok && ident.Name == "panic" && len(node.Args) > 0 {
					if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if val, uerr := strconv.Unquote(lit.Value); uerr == nil && isStubString(val) {
							rep.Findings = append(rep.Findings, StaticFinding{
								File:    rel,
								Line:    pos.Line,
								Code:    "PANIC_STUB",
								Message: fmt.Sprintf("unimplemented panic stub: panic(%s)", lit.Value),
							})
						}
					}
				}
				// Check errors.New("TODO...") / fmt.Errorf("not implemented...")
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok && len(node.Args) > 0 {
					pkgIdent, hasPkg := sel.X.(*ast.Ident)
					isErrCall := hasPkg && ((pkgIdent.Name == "errors" && sel.Sel.Name == "New") || (pkgIdent.Name == "fmt" && sel.Sel.Name == "Errorf"))
					if isErrCall {
						if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if val, uerr := strconv.Unquote(lit.Value); uerr == nil && isStubString(val) {
								rep.Findings = append(rep.Findings, StaticFinding{
									File:    rel,
									Line:    pos.Line,
									Code:    "PLACEHOLDER_RETURN",
									Message: fmt.Sprintf("placeholder stub error: %s.%s(%s)", pkgIdent.Name, sel.Sel.Name, lit.Value),
								})
							}
						}
					}
				}

			case *ast.FuncDecl:
				// Detect single-statement placeholder return returning a stub string literal.
				if node.Body != nil && len(node.Body.List) == 1 {
					if ret, ok := node.Body.List[0].(*ast.ReturnStmt); ok {
						for _, expr := range ret.Results {
							if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if val, uerr := strconv.Unquote(lit.Value); uerr == nil && isStubString(val) {
									pos := fset.Position(ret.Pos())
									rep.Findings = append(rep.Findings, StaticFinding{
										File:    rel,
										Line:    pos.Line,
										Code:    "PLACEHOLDER_RETURN",
										Message: fmt.Sprintf("function %s returns placeholder stub string %s", node.Name.Name, lit.Value),
									})
								}
							}
						}
					}
				}

			case *ast.BasicLit:
				if node.Kind == token.STRING && len(opts.FixtureStrings) > 0 {
					val, err := strconv.Unquote(node.Value)
					if err != nil {
						return true
					}
					for _, fix := range opts.FixtureStrings {
						if len(fix) >= 12 && strings.Contains(val, fix) {
							pos := fset.Position(node.Pos())
							rep.Findings = append(rep.Findings, StaticFinding{
								File:    rel,
								Line:    pos.Line,
								Code:    "HARDCODED_FIXTURE",
								Message: fmt.Sprintf("production literal matches test fixture string %q", fix),
							})
						}
					}
				}
			}
			return true
		})

		return nil
	})
	if err != nil {
		return nil, err
	}

	if rep.FilesScanned == 0 {
		rep.Findings = append(rep.Findings, StaticFinding{
			File:    ".",
			Code:    "NO_GO_FILES_SCANNED",
			Message: fmt.Sprintf("no production Go files scanned under %q", dir),
		})
	}

	errRep, err := CheckErrorPaths(dir, ErrorPathGateOptions{
		ExcludeDirs:      opts.ExcludeDirs,
		IgnoreBestEffort: true,
		Strict:           opts.Strict,
	})
	if err != nil {
		return nil, err
	}
	rep.ErrorPaths = errRep
	if errRep != nil {
		for _, f := range errRep.Findings {
			sf := StaticFinding{
				File:    f.File,
				Line:    f.Line,
				Code:    f.Code,
				Message: f.Message,
			}
			switch f.Code {
			case "UNGUARDED_PANIC", "DISCARDED_ERROR":
				if opts.FailOnErrorPaths {
					rep.Findings = append(rep.Findings, sf)
				}
			default:
				if f.EffectiveSeverity() == "warn" {
					rep.Warnings = append(rep.Warnings, sf)
					if opts.Strict {
						rep.Findings = append(rep.Findings, sf)
					}
				} else {
					rep.Findings = append(rep.Findings, sf)
				}
			}
		}
	}

	if !opts.SkipGoMod {
		gmRep, err := CheckGoMod(dir, GoModGateOptions{
			ExcludeDirs:    opts.ExcludeDirs,
			BaseRef:        opts.BaseRef,
			AllowedModules: opts.AllowedModules,
			Strict:         opts.Strict,
		})
		if err != nil {
			return nil, err
		}
		rep.GoMod = gmRep
		if gmRep != nil {
			for _, f := range gmRep.Findings {
				sf := StaticFinding{
					File:    f.File,
					Line:    f.Line,
					Code:    f.Code,
					Message: f.Message,
				}
				if f.Severity == "warn" {
					rep.Warnings = append(rep.Warnings, sf)
					if opts.Strict {
						rep.Findings = append(rep.Findings, sf)
					}
				} else {
					rep.Findings = append(rep.Findings, sf)
				}
			}
		}
	}
	return rep, nil
}

var (
	stubCommentFixmeRe = regexp.MustCompile(`^\s*(?://+|/\*+|\*+)\s*FIXME(?:\b|$)`)
	stubCommentTodoRe  = regexp.MustCompile(`^\s*(?://+|/\*+|\*+)\s*TODO\s*(?:$|[:(\[-]|(?:implement|finish|fix|add|remove|replace|handle|support|wire|complete|refactor|port|update|verify|test|check|clean|delete)\b)`)
	stubInlineRe       = regexp.MustCompile(`(?:^|[\s(])(?:TODO|FIXME)\s*[:(\[]`)
	stubWordRe         = regexp.MustCompile(`(?:^|[\s:(\[])(?:TODO|FIXME)(?:$|[\s:)!.,\]])`)
	stubTokenRe        = regexp.MustCompile(`(?i)(?:^|[\s:(\[])stub(?:$|[\s:)!.,\]])`)
)

func isStubComment(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if stubCommentFixmeRe.MatchString(line) || stubCommentTodoRe.MatchString(line) || stubInlineRe.MatchString(line) {
			return true
		}
	}
	return false
}

func matchesExcludedDir(rel, base string, excludes []string) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	for _, raw := range excludes {
		ex := strings.Trim(filepath.ToSlash(strings.TrimSpace(raw)), "/")
		if ex == "" {
			continue
		}
		if base == ex || rel == ex || strings.HasPrefix(rel, ex+"/") {
			return true
		}
		for _, seg := range strings.Split(rel, "/") {
			if seg == ex {
				return true
			}
		}
		if ok, _ := filepath.Match(ex, rel); ok {
			return true
		}
	}
	return false
}

func isStubString(s string) bool {
	if stubWordRe.MatchString(s) || stubTokenRe.MatchString(s) {
		return true
	}
	low := strings.ToLower(s)
	for _, kw := range []string{"not implemented", "unimplemented", "stub only"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	trimmed := strings.TrimSpace(low)
	if trimmed == "placeholder" ||
		strings.HasPrefix(trimmed, "placeholder:") ||
		strings.HasPrefix(trimmed, "placeholder -") ||
		strings.HasPrefix(trimmed, "placeholder for") {
		return true
	}
	for _, phrase := range []string{
		"placeholder stub",
		"placeholder implementation",
		"placeholder only",
		"placeholder return",
		"placeholder response",
		"placeholder value",
		"is a placeholder",
		"return placeholder",
		"placeholder error",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	return false
}

func matchesAnyScope(rel string, allowed []string) bool {
	for _, pat := range allowed {
		pat = filepath.ToSlash(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		if strings.HasSuffix(pat, "/") {
			if strings.HasPrefix(rel, pat) {
				return true
			}
			continue
		}
		if strings.HasSuffix(pat, "/**") {
			prefix := strings.TrimSuffix(pat, "**")
			if strings.HasPrefix(rel, prefix) {
				return true
			}
			continue
		}
		if ok, _ := filepath.Match(pat, rel); ok {
			return true
		}
	}
	return false
}
