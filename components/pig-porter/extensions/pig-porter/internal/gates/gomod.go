// Package gates implements static, error-path, baseline, recording, mismatch, and go.mod gates.
// gomod.go is adapted from boracomet/ohmyGO (github.com/boracomet/ohmyGO, MIT).
package gates

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// GoModFinding describes a local replace leak or unapproved new dependency in go.mod.
type GoModFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Code     string `json:"code"`     // LOCAL_REPLACE | NEW_DEPENDENCY
	Severity string `json:"severity"` // error | warn
	Module   string `json:"module,omitempty"`
	Target   string `json:"target,omitempty"`
	Message  string `json:"message"`
}

// GoModGateOptions configures CheckGoMod.
type GoModGateOptions struct {
	// ExcludeDirs lists directory names or repo-relative directory prefixes to skip.
	ExcludeDirs []string
	// BaseRef specifies the git ref to diff direct requires against (default "HEAD").
	BaseRef string
	// AllowedModules lists module path prefixes exempted from NEW_DEPENDENCY warnings.
	AllowedModules []string
	// Strict causes NEW_DEPENDENCY warnings to fail GoModReport.OK().
	Strict bool
}

// GoModReport aggregates findings from CheckGoMod.
type GoModReport struct {
	FilesScanned int            `json:"filesScanned"`
	Findings     []GoModFinding `json:"findings,omitempty"`
	Strict       bool           `json:"strict,omitempty"`
}

// OK reports whether zero blocking go.mod violations were found.
func (r *GoModReport) OK() bool {
	if r == nil {
		return false
	}
	for _, f := range r.Findings {
		if f.Severity == "error" || (r.Strict && f.Severity == "warn") {
			return false
		}
	}
	return true
}

// CheckGoMod inspects go.mod files under repoRoot for local replace directives
// pointing outside repoRoot (or using absolute paths) and new direct dependencies
// compared to git BaseRef (default HEAD).
func CheckGoMod(repoRoot string, opts GoModGateOptions) (*GoModReport, error) {
	rep := &GoModReport{Strict: opts.Strict}
	if strings.TrimSpace(repoRoot) == "" {
		return rep, nil
	}

	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repoRoot %q: %w", repoRoot, err)
	}
	absRoot = filepath.Clean(absRoot)

	baseRef := strings.TrimSpace(opts.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}

	var goModPaths []string
	err = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			if len(opts.ExcludeDirs) > 0 {
				relDir, _ := filepath.Rel(absRoot, path)
				if relDir != "." && matchesExcludedDir(filepath.ToSlash(relDir), name, opts.ExcludeDirs) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() == "go.mod" {
			goModPaths = append(goModPaths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(goModPaths)

	gitRoot := findGitRoot(absRoot)

	for _, gmPath := range goModPaths {
		raw, err := os.ReadFile(gmPath)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", gmPath, err)
		}
		rep.FilesScanned++
		rel, _ := filepath.Rel(absRoot, gmPath)
		rel = filepath.ToSlash(rel)

		parsed := parseGoMod(string(raw))

		// 1. LOCAL_REPLACE checks.
		gmDir := filepath.Dir(gmPath)
		for _, repDir := range parsed.replaces {
			if !isLocalReplaceTarget(repDir.target) {
				continue
			}
			if isAbsLocalPath(repDir.target) {
				rep.Findings = append(rep.Findings, GoModFinding{
					File:     rel,
					Line:     repDir.line,
					Code:     "LOCAL_REPLACE",
					Severity: "error",
					Module:   repDir.oldMod,
					Target:   repDir.target,
					Message:  fmt.Sprintf("local absolute replace %s => %s", repDir.oldMod, repDir.target),
				})
				continue
			}
			absTarget := filepath.Clean(filepath.Join(gmDir, filepath.FromSlash(repDir.target)))
			relToRoot, rerr := filepath.Rel(absRoot, absTarget)
			if rerr != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
				rep.Findings = append(rep.Findings, GoModFinding{
					File:     rel,
					Line:     repDir.line,
					Code:     "LOCAL_REPLACE",
					Severity: "error",
					Module:   repDir.oldMod,
					Target:   repDir.target,
					Message:  fmt.Sprintf("local replace %s => %s resolves outside repository root", repDir.oldMod, repDir.target),
				})
			}
		}

		// 2. NEW_DEPENDENCY checks against git BaseRef (silent if no git baseline).
		if gitRoot != "" {
			if baseContent, ok := gitShowFile(gitRoot, baseRef, gmPath); ok {
				baseParsed := parseGoMod(baseContent)
				baseSet := make(map[string]bool, len(baseParsed.directRequires))
				for _, req := range baseParsed.directRequires {
					baseSet[req.module] = true
				}
				for _, req := range parsed.directRequires {
					if baseSet[req.module] || isAllowedModule(req.module, opts.AllowedModules) {
						continue
					}
					rep.Findings = append(rep.Findings, GoModFinding{
						File:     rel,
						Line:     req.line,
						Code:     "NEW_DEPENDENCY",
						Severity: "warn",
						Module:   req.module,
						Message:  fmt.Sprintf("new direct dependency %q not present in %s", req.module, baseRef),
					})
				}
			}
		}
	}

	sort.Slice(rep.Findings, func(i, j int) bool {
		if rep.Findings[i].File != rep.Findings[j].File {
			return rep.Findings[i].File < rep.Findings[j].File
		}
		if rep.Findings[i].Line != rep.Findings[j].Line {
			return rep.Findings[i].Line < rep.Findings[j].Line
		}
		if rep.Findings[i].Code != rep.Findings[j].Code {
			return rep.Findings[i].Code < rep.Findings[j].Code
		}
		return rep.Findings[i].Module < rep.Findings[j].Module
	})
	return rep, nil
}

type goModReplace struct {
	line   int
	oldMod string
	target string
}

type goModRequire struct {
	line   int
	module string
}

type parsedGoMod struct {
	replaces       []goModReplace
	directRequires []goModRequire
}

func parseGoMod(content string) parsedGoMod {
	var out parsedGoMod
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	block := "" // "" | "require" | "replace"

	for idx, rawLine := range lines {
		lineNum := idx + 1
		comment := ""
		code := rawLine
		if i := strings.Index(rawLine, "//"); i >= 0 {
			comment = rawLine[i+2:]
			code = rawLine[:i]
		}
		trimmed := strings.TrimSpace(code)
		if trimmed == "" {
			continue
		}

		if block != "" {
			if trimmed == ")" || strings.HasPrefix(trimmed, ")") {
				block = ""
				continue
			}
			switch block {
			case "replace":
				if rep, ok := parseReplaceSpec(lineNum, trimmed); ok {
					out.replaces = append(out.replaces, rep)
				}
			case "require":
				if req, ok := parseRequireSpec(lineNum, trimmed, comment); ok {
					out.directRequires = append(out.directRequires, req)
				}
			}
			continue
		}

		if strings.HasPrefix(trimmed, "replace") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "replace"))
			if rest == "(" {
				block = "replace"
				continue
			}
			if strings.HasPrefix(rest, "(") {
				inner := strings.TrimSpace(strings.TrimPrefix(rest, "("))
				if strings.HasSuffix(inner, ")") {
					inner = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
					if rep, ok := parseReplaceSpec(lineNum, inner); ok {
						out.replaces = append(out.replaces, rep)
					}
				} else {
					block = "replace"
					if inner != "" {
						if rep, ok := parseReplaceSpec(lineNum, inner); ok {
							out.replaces = append(out.replaces, rep)
						}
					}
				}
				continue
			}
			if rep, ok := parseReplaceSpec(lineNum, rest); ok {
				out.replaces = append(out.replaces, rep)
			}
			continue
		}

		if strings.HasPrefix(trimmed, "require") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "require"))
			if rest == "(" {
				block = "require"
				continue
			}
			if strings.HasPrefix(rest, "(") {
				inner := strings.TrimSpace(strings.TrimPrefix(rest, "("))
				if strings.HasSuffix(inner, ")") {
					inner = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
					if req, ok := parseRequireSpec(lineNum, inner, comment); ok {
						out.directRequires = append(out.directRequires, req)
					}
				} else {
					block = "require"
					if inner != "" {
						if req, ok := parseRequireSpec(lineNum, inner, comment); ok {
							out.directRequires = append(out.directRequires, req)
						}
					}
				}
				continue
			}
			if req, ok := parseRequireSpec(lineNum, rest, comment); ok {
				out.directRequires = append(out.directRequires, req)
			}
		}
	}
	return out
}

func parseReplaceSpec(line int, spec string) (goModReplace, bool) {
	lhs, rhs, ok := strings.Cut(spec, "=>")
	if !ok {
		return goModReplace{}, false
	}
	lhsFields := strings.Fields(lhs)
	rhsFields := strings.Fields(rhs)
	if len(lhsFields) == 0 || len(rhsFields) == 0 {
		return goModReplace{}, false
	}
	// If rhs has a version token, it's a module replacement, not a local path replacement.
	if len(rhsFields) > 1 {
		return goModReplace{}, false
	}
	return goModReplace{
		line:   line,
		oldMod: strings.Trim(lhsFields[0], `"`),
		target: strings.Trim(rhsFields[0], `"`),
	}, true
}

func parseRequireSpec(line int, spec, comment string) (goModRequire, bool) {
	for _, tok := range strings.Fields(comment) {
		if tok == "indirect" {
			return goModRequire{}, false
		}
	}
	fields := strings.Fields(spec)
	if len(fields) < 2 {
		return goModRequire{}, false
	}
	return goModRequire{
		line:   line,
		module: strings.Trim(fields[0], `"`),
	}, true
}

func isLocalReplaceTarget(target string) bool {
	if target == "" {
		return false
	}
	return isAbsLocalPath(target) ||
		strings.HasPrefix(target, "./") ||
		strings.HasPrefix(target, "../") ||
		strings.HasPrefix(target, `.\`) ||
		strings.HasPrefix(target, `..\`) ||
		target == "." ||
		target == ".."
}

func isAbsLocalPath(target string) bool {
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) || filepath.IsAbs(target) {
		return true
	}
	// Windows drive path (e.g. C:\foo or C:/foo) detected cross-platform.
	if len(target) >= 3 && ((target[0] >= 'a' && target[0] <= 'z') || (target[0] >= 'A' && target[0] <= 'Z')) && target[1] == ':' && (target[2] == '/' || target[2] == '\\') {
		return true
	}
	return false
}

func isAllowedModule(mod string, prefixes []string) bool {
	for _, raw := range prefixes {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if mod == p || strings.HasPrefix(mod, p+"/") || (strings.HasSuffix(p, "/") && strings.HasPrefix(mod, p)) {
			return true
		}
	}
	return false
}

func findGitRoot(dir string) string {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitShowFile(gitRoot, baseRef, absPath string) (string, bool) {
	realRoot, err := filepath.EvalSymlinks(gitRoot)
	if err != nil {
		realRoot = gitRoot
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		realPath = absPath
	}
	rel, err := filepath.Rel(realRoot, realPath)
	if err != nil {
		return "", false
	}
	spec := baseRef + ":" + filepath.ToSlash(rel)
	cmd := exec.Command("git", "-C", realRoot, "show", spec)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}
