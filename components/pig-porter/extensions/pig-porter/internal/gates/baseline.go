// Package gates implements pure-Go AST verification gates, recording integrity
// checks, seeded held-out perturbations, and structured mismatch clustering.
package gates

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// TestBaseline captures monotonic test-suite metrics extracted via Go AST.
type TestBaseline struct {
	TestFuncs  int `json:"testFuncs"`
	FuzzFuncs  int `json:"fuzzFuncs"`
	Subtests   int `json:"subtests"`
	Assertions int `json:"assertions"`
	Skips      int `json:"skips"`
	Files      int `json:"files"`
}

// BaselineReport summarizes a monotonic baseline comparison.
type BaselineReport struct {
	Previous   TestBaseline `json:"previous"`
	Current    TestBaseline `json:"current"`
	Violations []string     `json:"violations,omitempty"`
}

// OK reports whether the current test suite satisfies monotonic baseline rules.
func (r *BaselineReport) OK() bool {
	return r != nil && len(r.Violations) == 0
}

// ScanTestBaseline walks dir and parses all *_test.go files using go/parser
// and go/ast to count Test*/Fuzz* functions, t.Run subtests, assertions
// (Error*/Fatal*/Fail*), and skips (Skip*).
func ScanTestBaseline(dir string) (TestBaseline, error) {
	var b TestBaseline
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
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse test file %q: %w", path, err)
		}
		b.Files++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			if strings.HasPrefix(name, "Test") && len(name) > 4 {
				b.TestFuncs++
			} else if strings.HasPrefix(name, "Fuzz") && len(name) > 4 {
				b.FuzzFuncs++
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Run":
				b.Subtests++
			case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
				b.Assertions++
			case "Skip", "Skipf", "SkipNow":
				b.Skips++
			}
			return true
		})
		return nil
	})
	if err != nil {
		return TestBaseline{}, err
	}
	return b, nil
}

// CheckBaseline compares cur against prev and fails if TestFuncs, FuzzFuncs,
// Subtests, or Assertions decreased, or if Skips increased.
func CheckBaseline(prev, cur TestBaseline) *BaselineReport {
	rep := &BaselineReport{
		Previous: prev,
		Current:  cur,
	}
	if cur.TestFuncs < prev.TestFuncs {
		rep.Violations = append(rep.Violations,
			fmt.Sprintf("test function count shrank: %d -> %d", prev.TestFuncs, cur.TestFuncs))
	}
	if cur.FuzzFuncs < prev.FuzzFuncs {
		rep.Violations = append(rep.Violations,
			fmt.Sprintf("fuzz function count shrank: %d -> %d", prev.FuzzFuncs, cur.FuzzFuncs))
	}
	if cur.Subtests < prev.Subtests {
		rep.Violations = append(rep.Violations,
			fmt.Sprintf("t.Run subtest count shrank: %d -> %d", prev.Subtests, cur.Subtests))
	}
	if cur.Assertions < prev.Assertions {
		rep.Violations = append(rep.Violations,
			fmt.Sprintf("assertion count shrank: %d -> %d", prev.Assertions, cur.Assertions))
	}
	if cur.Skips > prev.Skips {
		rep.Violations = append(rep.Violations,
			fmt.Sprintf("t.Skip count rose: %d -> %d", prev.Skips, cur.Skips))
	}
	return rep
}

// LoadBaseline reads baseline.json from path.
func LoadBaseline(path string) (TestBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return TestBaseline{}, err
	}
	var b TestBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return TestBaseline{}, err
	}
	return b, nil
}

// SaveBaseline writes b as indented JSON to path.
func SaveBaseline(path string, b TestBaseline) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}
