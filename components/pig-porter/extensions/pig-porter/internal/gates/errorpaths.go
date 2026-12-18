// Package gates implements static, error-path, baseline, recording, and mismatch gates.
// errorpaths.go is adapted from go-anything's internal/gate/{errorpaths,panics}.go
// and boracomet/ohmyGO (github.com/boracomet/ohmyGO, MIT, internal/audit/audit.go).
package gates

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	// InfallibleMarker excuses a panic or discarded error when placed on the same
	// line or directly preceding comment lines (`// INFALLIBLE: <reason>`).
	InfallibleMarker = "INFALLIBLE:"
	// BestEffortMarker excuses a discarded error when placed on the same line or
	// directly preceding comment lines (`// best-effort`).
	BestEffortMarker = "best-effort"
)

// ErrorPathFinding describes an unguarded panic, blank-discarded error assignment,
// or Go AST bug/hazard rule detected in production Go code.
type ErrorPathFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Func     string `json:"func,omitempty"`
	Code     string `json:"code"` // UNGUARDED_PANIC | DISCARDED_ERROR | DEFER_IN_LOOP | MUTEX_COPY | TIME_AFTER_IN_LOOP | GOROUTINE_NO_STOP | CTX_BACKGROUND | ERRORF_NO_WRAP
	Severity string `json:"severity,omitempty"` // error | warn (default error)
	Call     string `json:"call,omitempty"`
	Message  string `json:"message"`
}

// EffectiveSeverity returns f.Severity ("error" when unset).
func (f ErrorPathFinding) EffectiveSeverity() string {
	if f.Severity == "" {
		return "error"
	}
	return f.Severity
}

// ErrorPathGateOptions configures CheckErrorPaths.
type ErrorPathGateOptions struct {
	// ExcludeDirs lists directory names or repo-relative directory prefixes to skip.
	ExcludeDirs []string
	// IgnoreBestEffort skips non-defer cleanup calls (os.Remove, os.RemoveAll, *.Close).
	IgnoreBestEffort bool
	// Strict causes warn-severity findings to also fail ErrorPathReport.OK().
	Strict bool
}

// ErrorPathReport aggregates findings from CheckErrorPaths.
type ErrorPathReport struct {
	FilesScanned int                `json:"filesScanned"`
	Excused      int                `json:"excused,omitempty"`
	Strict       bool               `json:"strict,omitempty"`
	Findings     []ErrorPathFinding `json:"findings,omitempty"`
}

// ErrorCount returns the number of error-severity findings.
func (r *ErrorPathReport) ErrorCount() int {
	if r == nil {
		return 0
	}
	n := 0
	for _, f := range r.Findings {
		if f.EffectiveSeverity() == "error" {
			n++
		}
	}
	return n
}

// WarnCount returns the number of warn-severity findings.
func (r *ErrorPathReport) WarnCount() int {
	if r == nil {
		return 0
	}
	n := 0
	for _, f := range r.Findings {
		if f.EffectiveSeverity() == "warn" {
			n++
		}
	}
	return n
}

// OK reports whether zero blocking error-path violations were found.
func (r *ErrorPathReport) OK() bool {
	if r == nil {
		return false
	}
	if r.ErrorCount() > 0 {
		return false
	}
	if r.Strict && r.WarnCount() > 0 {
		return false
	}
	return true
}

// CheckErrorPaths inspects non-test Go files under repoRoot for unguarded panic(...)
// calls, blank-discarded error assignments, and ohmyGO AST bug/hazard rules.
func CheckErrorPaths(repoRoot string, opts ErrorPathGateOptions) (*ErrorPathReport, error) {
	rep := &ErrorPathReport{Strict: opts.Strict}
	if strings.TrimSpace(repoRoot) == "" {
		return rep, nil
	}

	fset := token.NewFileSet()
	err := filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			if len(opts.ExcludeDirs) > 0 {
				relDir, _ := filepath.Rel(repoRoot, path)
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
		rel, _ := filepath.Rel(repoRoot, path)
		rel = filepath.ToSlash(rel)

		comments := buildLineComments(fset, f)
		inspectErrorPathsFile(fset, f, rel, comments, opts, rep)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(rep.Findings, func(i, j int) bool {
		if rep.Findings[i].File != rep.Findings[j].File {
			return rep.Findings[i].File < rep.Findings[j].File
		}
		if rep.Findings[i].Line != rep.Findings[j].Line {
			return rep.Findings[i].Line < rep.Findings[j].Line
		}
		return rep.Findings[i].Code < rep.Findings[j].Code
	})
	return rep, nil
}

type lineComments struct {
	byLine  map[int][]string
	isLineC map[int]bool
}

func buildLineComments(fset *token.FileSet, f *ast.File) lineComments {
	lc := lineComments{
		byLine:  make(map[int][]string),
		isLineC: make(map[int]bool),
	}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			startLine := fset.Position(c.Pos()).Line
			endLine := fset.Position(c.End()).Line
			for idx, lineText := range strings.Split(c.Text, "\n") {
				ln := startLine + idx
				lc.byLine[ln] = append(lc.byLine[ln], lineText)
				if strings.HasPrefix(strings.TrimSpace(c.Text), "//") && startLine == endLine {
					lc.isLineC[ln] = true
				}
			}
			if endLine > startLine {
				lc.isLineC[endLine] = true
			}
		}
	}
	return lc
}

func (lc lineComments) hasMarker(line int, markers ...string) bool {
	checkLine := func(l int) bool {
		for _, text := range lc.byLine[l] {
			low := strings.ToLower(text)
			for _, m := range markers {
				if strings.Contains(text, m) || strings.Contains(low, strings.ToLower(m)) {
					return true
				}
			}
		}
		return false
	}
	if checkLine(line) {
		return true
	}
	for l := line - 1; l > 0 && (lc.isLineC[l] || len(lc.byLine[l]) > 0); l-- {
		if checkLine(l) {
			return true
		}
	}
	return false
}

func inspectErrorPathsFile(fset *token.FileSet, f *ast.File, rel string, comments lineComments, opts ErrorPathGateOptions, rep *ErrorPathReport) {
	imports := buildImportMap(f)
	noCopyStructs := collectNoCopyStructs(f, imports)
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		funcName := fd.Name.Name
		inspectBlockForErrorPaths(fset, fd.Body, rel, funcName, comments, opts, rep)
		inspectFuncForASTRules(fset, fd, rel, funcName, imports, noCopyStructs, comments, rep)
	}
}

func inspectBlockForErrorPaths(fset *token.FileSet, node ast.Node, rel, funcName string, comments lineComments, opts ErrorPathGateOptions, rep *ErrorPathReport) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.DeferStmt, *ast.GoStmt:
			// Cleanup inside defer/go statements is idiomatically best-effort; still check panics inside defer?
			// Only skip blank-discarded calls inside defer/go; walk panics inside them if any.
			ast.Inspect(stmt, func(inner ast.Node) bool {
				call, ok := inner.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
					line := fset.Position(call.Pos()).Line
					if comments.hasMarker(line, InfallibleMarker) {
						rep.Excused++
					} else {
						rep.Findings = append(rep.Findings, ErrorPathFinding{
							File:     rel,
							Line:     line,
							Func:     funcName,
							Code:     "UNGUARDED_PANIC",
							Severity: "error",
							Call:     "panic",
							Message:  fmt.Sprintf("unguarded panic() in %s (return error or mark // %s <why>)", funcName, InfallibleMarker),
						})
					}
				}
				return true
			})
			return false

		case *ast.CallExpr:
			if id, ok := stmt.Fun.(*ast.Ident); ok && id.Name == "panic" {
				line := fset.Position(stmt.Pos()).Line
				if comments.hasMarker(line, InfallibleMarker) {
					rep.Excused++
				} else {
					rep.Findings = append(rep.Findings, ErrorPathFinding{
						File:     rel,
						Line:     line,
						Func:     funcName,
						Code:     "UNGUARDED_PANIC",
						Severity: "error",
						Call:     "panic",
						Message:  fmt.Sprintf("unguarded panic() in %s (return error or mark // %s <why>)", funcName, InfallibleMarker),
					})
				}
			}

		case *ast.AssignStmt:
			if !hasBlankDiscard(stmt.Lhs) || len(stmt.Rhs) != 1 {
				return true
			}
			call, ok := stmt.Rhs[0].(*ast.CallExpr)
			if !ok {
				return true
			}
			callName, critical, cleanup := classifyErrorCall(call)
			if !critical && (!cleanup || opts.IgnoreBestEffort) {
				return true
			}
			line := fset.Position(stmt.Pos()).Line
			if comments.hasMarker(line, InfallibleMarker, BestEffortMarker) {
				rep.Excused++
				return true
			}
			rep.Findings = append(rep.Findings, ErrorPathFinding{
				File:     rel,
				Line:     line,
				Func:     funcName,
				Code:     "DISCARDED_ERROR",
				Severity: "error",
				Call:     callName,
				Message:  fmt.Sprintf("blank-discarded error from %s in %s (handle error or mark // %s <why>)", callName, funcName, InfallibleMarker),
			})
		}
		return true
	})
}

func hasBlankDiscard(lhs []ast.Expr) bool {
	if len(lhs) == 0 {
		return false
	}
	if id, ok := lhs[len(lhs)-1].(*ast.Ident); ok && id.Name == "_" {
		return true
	}
	return false
}

func classifyErrorCall(call *ast.CallExpr) (name string, critical bool, cleanup bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false, false
	}
	method := sel.Sel.Name
	if pkg, ok := sel.X.(*ast.Ident); ok {
		full := pkg.Name + "." + method
		switch pkg.Name {
		case "os":
			switch method {
			case "WriteFile", "MkdirAll", "Mkdir", "Rename", "ReadFile", "Create", "OpenFile", "Open", "Symlink", "Chmod":
				return full, true, false
			case "Remove", "RemoveAll":
				return full, false, true
			}
		case "json":
			switch method {
			case "Unmarshal", "Marshal", "MarshalIndent":
				return full, true, false
			}
		case "io":
			switch method {
			case "ReadAll", "Copy", "WriteString":
				return full, true, false
			}
		case "strconv":
			return full, true, false
		}
	}
	if method == "Close" {
		return exprSummary(sel.X) + ".Close", false, true
	}
	return "", false, false
}

func exprSummary(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return exprSummary(v.X) + "." + v.Sel.Name
	default:
		return "expr"
	}
}

var syncLockTypes = map[string]bool{
	"Mutex":     true,
	"RWMutex":   true,
	"WaitGroup": true,
	"Once":      true,
	"Cond":      true,
}

func buildImportMap(f *ast.File) map[string]string {
	m := make(map[string]string, len(f.Imports))
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		var local string
		if imp.Name != nil {
			local = imp.Name.Name
			if local == "_" || local == "." {
				continue
			}
		} else {
			if idx := strings.LastIndex(path, "/"); idx >= 0 {
				local = path[idx+1:]
			} else {
				local = path
			}
		}
		m[local] = path
	}
	return m
}

func collectNoCopyStructs(f *ast.File, imports map[string]string) map[string]bool {
	out := make(map[string]bool)
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				continue
			}
			for _, fld := range st.Fields.List {
				if isNoCopyTypeExpr(fld.Type, imports, nil) {
					out[ts.Name.Name] = true
					break
				}
			}
		}
	}
	// Propagate transitive struct embedding/value fields in the same file.
	for changed := true; changed; {
		changed = false
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || out[ts.Name.Name] {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, fld := range st.Fields.List {
					if isNoCopyTypeExpr(fld.Type, imports, out) {
						out[ts.Name.Name] = true
						changed = true
						break
					}
				}
			}
		}
	}
	return out
}

func isNoCopyTypeExpr(e ast.Expr, imports map[string]string, noCopyStructs map[string]bool) bool {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		pkg, ok := t.X.(*ast.Ident)
		if !ok {
			return false
		}
		return imports[pkg.Name] == "sync" && syncLockTypes[t.Sel.Name]
	case *ast.Ident:
		return noCopyStructs != nil && noCopyStructs[t.Name]
	case *ast.ParenExpr:
		return isNoCopyTypeExpr(t.X, imports, noCopyStructs)
	default:
		return false
	}
}

func typeExprName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return exprSummary(t.X) + "." + t.Sel.Name
	case *ast.Ident:
		return t.Name
	default:
		return "sync.Locker"
	}
}

func hasContextParam(ft *ast.FuncType, imports map[string]string) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	for _, fld := range ft.Params.List {
		if sel, ok := fld.Type.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok {
				if imports[pkg.Name] == "context" && sel.Sel.Name == "Context" {
					return true
				}
			}
		}
	}
	return false
}

func inspectFuncForASTRules(
	fset *token.FileSet,
	fd *ast.FuncDecl,
	rel, funcName string,
	imports map[string]string,
	noCopyStructs map[string]bool,
	comments lineComments,
	rep *ErrorPathReport,
) {
	record := func(line int, code, severity, call, msg string) {
		if comments.hasMarker(line, InfallibleMarker, BestEffortMarker) {
			rep.Excused++
			return
		}
		rep.Findings = append(rep.Findings, ErrorPathFinding{
			File:     rel,
			Line:     line,
			Func:     funcName,
			Code:     code,
			Severity: severity,
			Call:     call,
			Message:  msg,
		})
	}

	// 1. MUTEX_COPY on receiver, parameters, and return values of fd.
	checkFieldListMutex := func(fl *ast.FieldList, role string) {
		if fl == nil {
			return
		}
		for _, fld := range fl.List {
			if isNoCopyTypeExpr(fld.Type, imports, noCopyStructs) {
				tname := typeExprName(fld.Type)
				line := fset.Position(fld.Pos()).Line
				record(line, "MUTEX_COPY", "error", tname,
					fmt.Sprintf("%s %s in %s copies %s by value (pass pointer instead)", role, tname, funcName, tname))
			}
		}
	}
	checkFieldListMutex(fd.Recv, "value receiver")
	if fd.Type != nil {
		checkFieldListMutex(fd.Type.Params, "value parameter")
		checkFieldListMutex(fd.Type.Results, "value return")
	}

	// Track local variables known to hold a non-copyable sync value so we also
	// catch `foo(mu)` or `mu2 := mu` inside the function body.
	localNoCopyVars := make(map[string]string)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			if isNoCopyTypeExpr(node.Type, imports, noCopyStructs) {
				tname := typeExprName(node.Type)
				for _, id := range node.Names {
					if id.Name != "_" {
						localNoCopyVars[id.Name] = tname
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE && len(node.Lhs) == len(node.Rhs) {
				for i, rhs := range node.Rhs {
					if cl, ok := rhs.(*ast.CompositeLit); ok && isNoCopyTypeExpr(cl.Type, imports, noCopyStructs) {
						if id, ok := node.Lhs[i].(*ast.Ident); ok && id.Name != "_" {
							localNoCopyVars[id.Name] = typeExprName(cl.Type)
						}
					}
				}
			}
		}
		return true
	})

	var walkBody func(node ast.Node, inLoop bool, funcHasCtx bool)
	walkBody = func(node ast.Node, inLoop bool, funcHasCtx bool) {
		if node == nil {
			return
		}
		ast.Inspect(node, func(n ast.Node) bool {
			switch stmt := n.(type) {
			case *ast.FuncLit:
				// Check FuncLit signature for MUTEX_COPY.
				if stmt.Type != nil {
					checkFieldListMutex(stmt.Type.Params, "value parameter")
					checkFieldListMutex(stmt.Type.Results, "value return")
				}
				// Closure resets loop nesting for defer/time.After; context check inherits if outer has ctx or closure has ctx.
				litHasCtx := funcHasCtx || hasContextParam(stmt.Type, imports)
				walkBody(stmt.Body, false, litHasCtx)
				return false

			case *ast.ForStmt:
				walkBody(stmt.Init, inLoop, funcHasCtx)
				walkBody(stmt.Cond, inLoop, funcHasCtx)
				walkBody(stmt.Post, inLoop, funcHasCtx)
				walkBody(stmt.Body, true, funcHasCtx)
				return false

			case *ast.RangeStmt:
				walkBody(stmt.Key, inLoop, funcHasCtx)
				walkBody(stmt.Value, inLoop, funcHasCtx)
				walkBody(stmt.X, inLoop, funcHasCtx)
				walkBody(stmt.Body, true, funcHasCtx)
				return false

			case *ast.BlockStmt:
				if inLoop {
					for i, s := range stmt.List {
						if def, ok := s.(*ast.DeferStmt); ok && deferExitsBeforeNextIter(stmt.List, i) {
							walkBody(def.Call, inLoop, funcHasCtx)
							continue
						}
						walkBody(s, inLoop, funcHasCtx)
					}
					return false
				}

			case *ast.DeferStmt:
				if inLoop {
					line := fset.Position(stmt.Pos()).Line
					record(line, "DEFER_IN_LOOP", "error", "defer",
						fmt.Sprintf("defer inside loop in %s defers until function return (extract helper or close explicitly)", funcName))
				}

			case *ast.GoStmt:
				if stmt.Call != nil {
					if fl, ok := stmt.Call.Fun.(*ast.FuncLit); ok && fl.Body != nil {
						goLine := fset.Position(stmt.Pos()).Line
						checkGoroutineInfiniteLoops(fset, fl.Body, rel, goLine, imports, comments, rep, funcName)
					}
				}

			case *ast.AssignStmt:
				if len(localNoCopyVars) > 0 && len(stmt.Lhs) == len(stmt.Rhs) {
					for _, rhs := range stmt.Rhs {
						if id, ok := rhs.(*ast.Ident); ok {
							if tname, isNC := localNoCopyVars[id.Name]; isNC {
								line := fset.Position(stmt.Pos()).Line
								record(line, "MUTEX_COPY", "error", tname,
									fmt.Sprintf("assignment copies %s variable %s by value in %s", tname, id.Name, funcName))
							}
						}
					}
				}

			case *ast.CallExpr:
				// MUTEX_COPY when passing local sync value directly as argument (not &mu).
				if len(localNoCopyVars) > 0 {
					for _, arg := range stmt.Args {
						if id, ok := arg.(*ast.Ident); ok {
							if tname, isNC := localNoCopyVars[id.Name]; isNC {
								line := fset.Position(stmt.Pos()).Line
								record(line, "MUTEX_COPY", "error", tname,
									fmt.Sprintf("passing %s variable %s by value in %s (pass &%s)", tname, id.Name, funcName, id.Name))
							}
						}
					}
				}

				if sel, ok := stmt.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok {
						pkgPath := imports[pkg.Name]
						method := sel.Sel.Name

						// TIME_AFTER_IN_LOOP
						if inLoop && pkgPath == "time" && method == "After" {
							line := fset.Position(stmt.Pos()).Line
							record(line, "TIME_AFTER_IN_LOOP", "warn", "time.After",
								fmt.Sprintf("time.After() inside loop in %s leaks timers on each iteration (use time.NewTimer)", funcName))
						}

						// CTX_BACKGROUND
						if funcHasCtx && pkgPath == "context" && (method == "Background" || method == "TODO") {
							line := fset.Position(stmt.Pos()).Line
							call := pkg.Name + "." + method
							record(line, "CTX_BACKGROUND", "warn", call,
								fmt.Sprintf("%s() called in %s despite context.Context parameter", call, funcName))
						}

						// ERRORF_NO_WRAP
						if pkgPath == "fmt" && method == "Errorf" && isErrorfNoWrap(stmt) {
							line := fset.Position(stmt.Pos()).Line
							record(line, "ERRORF_NO_WRAP", "warn", "fmt.Errorf",
								fmt.Sprintf("fmt.Errorf in %s formats error with %%v/%%s instead of %%w", funcName))
						}
					}
				}
			}
			return true
		})
	}

	walkBody(fd.Body, false, hasContextParam(fd.Type, imports))
}

func checkGoroutineInfiniteLoops(
	fset *token.FileSet,
	body *ast.BlockStmt,
	rel string,
	goLine int,
	imports map[string]string,
	comments lineComments,
	rep *ErrorPathReport,
	funcName string,
) {
	ast.Inspect(body, func(n ast.Node) bool {
		fs, ok := n.(*ast.ForStmt)
		if !ok {
			return true
		}
		if fs.Init != nil || fs.Cond != nil || fs.Post != nil || fs.Body == nil {
			return true
		}
		if !infiniteLoopHasStop(fs.Body, imports) {
			line := fset.Position(fs.Pos()).Line
			if line == 0 {
				line = goLine
			}
			if comments.hasMarker(line, InfallibleMarker, BestEffortMarker) || (goLine > 0 && comments.hasMarker(goLine, InfallibleMarker, BestEffortMarker)) {
				rep.Excused++
				return false
			}
			rep.Findings = append(rep.Findings, ErrorPathFinding{
				File:     rel,
				Line:     line,
				Func:     funcName,
				Code:     "GOROUTINE_NO_STOP",
				Severity: "warn",
				Call:     "go func",
				Message:  "goroutine infinite loop lacks return, break, goto, select, channel receive, or os.Exit",
			})
		}
		return false
	})
}

func infiniteLoopHasStop(body *ast.BlockStmt, imports map[string]string) bool {
	hasStop := false
	ast.Inspect(body, func(n ast.Node) bool {
		if hasStop {
			return false
		}
		switch node := n.(type) {
		case *ast.ReturnStmt, *ast.SelectStmt:
			hasStop = true
			return false
		case *ast.BranchStmt:
			if node.Tok == token.BREAK || node.Tok == token.GOTO {
				hasStop = true
				return false
			}
		case *ast.UnaryExpr:
			if node.Op == token.ARROW {
				hasStop = true
				return false
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok {
					if imports[pkg.Name] == "os" && sel.Sel.Name == "Exit" {
						hasStop = true
						return false
					}
				}
			}
		}
		return true
	})
	return hasStop
}

func isErrorfNoWrap(call *ast.CallExpr) bool {
	if len(call.Args) < 2 {
		return false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	fmtStr, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	if strings.Contains(fmtStr, "%w") {
		return false
	}
	if !hasFormatVerbVS(fmtStr) {
		return false
	}
	for _, arg := range call.Args[1:] {
		if id, ok := arg.(*ast.Ident); ok {
			if id.Name == "err" || strings.HasSuffix(id.Name, "Err") {
				return true
			}
		}
	}
	return false
}

func hasFormatVerbVS(fmtStr string) bool {
	for i := 0; i < len(fmtStr); i++ {
		if fmtStr[i] != '%' {
			continue
		}
		if i+1 >= len(fmtStr) {
			break
		}
		if fmtStr[i+1] == '%' {
			i++
			continue
		}
		j := i + 1
		for j < len(fmtStr) && strings.ContainsRune("+-# 0123456789.*[]", rune(fmtStr[j])) {
			j++
		}
		if j < len(fmtStr) && (fmtStr[j] == 'v' || fmtStr[j] == 's') {
			return true
		}
		i = j
	}
	return false
}

// deferExitsBeforeNextIter reports whether a defer at stmts[idx] inside a loop
// block cannot accumulate across iterations because stmts unconditionally ends
// with a return (and contains no break/continue/goto targeting an enclosing loop).
func deferExitsBeforeNextIter(stmts []ast.Stmt, idx int) bool {
	if idx < 0 || idx+1 >= len(stmts) {
		return false
	}
	tail := stmts[idx+1:]
	if !stmtUnconditionallyReturns(tail[len(tail)-1]) {
		return false
	}
	for _, s := range tail {
		if containsLoopEscape(s) {
			return false
		}
	}
	return true
}

func stmtUnconditionallyReturns(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BlockStmt:
		return len(x.List) > 0 && stmtUnconditionallyReturns(x.List[len(x.List)-1])
	default:
		return false
	}
}

func containsLoopEscape(s ast.Stmt) bool {
	escaped := false
	ast.Inspect(s, func(n ast.Node) bool {
		if escaped {
			return false
		}
		switch node := n.(type) {
		case *ast.FuncLit, *ast.ForStmt, *ast.RangeStmt:
			return false
		case *ast.BranchStmt:
			if node.Tok == token.CONTINUE || node.Tok == token.BREAK || node.Tok == token.GOTO {
				escaped = true
				return false
			}
		}
		return true
	})
	return escaped
}
