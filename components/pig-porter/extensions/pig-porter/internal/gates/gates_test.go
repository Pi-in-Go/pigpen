package gates

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMonotonicTestBaseline(t *testing.T) {
	dir := t.TempDir()
	src := `package sample
import "testing"
func TestAlpha(t *testing.T) {
	t.Run("sub1", func(t *testing.T) {
		if false { t.Errorf("boom") }
	})
}
func FuzzBeta(f *testing.F) {
	f.Fuzz(func(t *testing.T, s string) {
		if false { t.Fatal("fail") }
	})
}
`
	fPath := filepath.Join(dir, "sample_test.go")
	if err := os.WriteFile(fPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	prev, err := ScanTestBaseline(dir)
	if err != nil {
		t.Fatalf("ScanTestBaseline: %v", err)
	}
	if prev.TestFuncs != 1 || prev.FuzzFuncs != 1 || prev.Subtests != 1 || prev.Assertions != 2 || prev.Skips != 0 {
		t.Fatalf("unexpected baseline counts: %+v", prev)
	}

	// Save & reload baseline.json
	bPath := filepath.Join(dir, "baseline.json")
	if err := SaveBaseline(bPath, prev); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadBaseline(bPath)
	if err != nil || loaded != prev {
		t.Fatalf("LoadBaseline mismatch: %+v vs %+v (err=%v)", loaded, prev, err)
	}

	// Shrink assertions and add skip -> must fail
	shrunk := `package sample
import "testing"
func TestAlpha(t *testing.T) { t.Skip("later") }
`
	_ = os.WriteFile(fPath, []byte(shrunk), 0o644)
	cur, _ := ScanTestBaseline(dir)
	rep := CheckBaseline(prev, cur)
	if rep.OK() || len(rep.Violations) < 4 {
		t.Fatalf("expected >=4 baseline violations, got %+v", rep.Violations)
	}
}

func TestStaticGates_StubsEmbedFixtureAndScope(t *testing.T) {
	dir := t.TempDir()
	badGo := `package prod
import _ "embed"
//go:embed testdata/suite_fixture.json
var embedded string
// TODO: finish this
func Broken() string {
	panic("TODO: unimplemented")
}
func Hardcoded() string {
	return "SECRET_GOLDEN_FIXTURE_TOKEN_999"
}
`
	if err := os.WriteFile(filepath.Join(dir, "prod.go"), []byte(badGo), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := CheckStaticGates(dir, StaticGateOptions{
		FixtureStrings: []string{"SECRET_GOLDEN_FIXTURE_TOKEN_999"},
		ChangedFiles:   []string{"components/pig-porter/ok.go", "unrelated/secret.go"},
		AllowedGlobs:   []string{"components/pig-porter/"},
	})
	if err != nil {
		t.Fatalf("CheckStaticGates: %v", err)
	}
	codes := make(map[string]bool)
	for _, f := range rep.Findings {
		codes[f.Code] = true
	}
	for _, want := range []string{"TODO_STUB", "PANIC_STUB", "EMBED_FIXTURE", "HARDCODED_FIXTURE", "OUT_OF_SCOPE"} {
		if !codes[want] {
			t.Errorf("expected static finding %q, got %v", want, codes)
		}
	}
}

func TestRecordingIntegrityAndAntiLoosening(t *testing.T) {
	dir := t.TempDir()
	data := []byte("recorded-data\n")
	_ = os.WriteFile(filepath.Join(dir, "case.jsonl"), data, 0o644)
	sum := sha256.Sum256(data)
	cases := []string{"a", "b", "c"}
	fullHash := ComputeCasesHash(cases)

	m := RecordingManifest{
		SchemaVersion: 1,
		Strict:        true,
		CasesCount:    3,
		CasesHash:     fullHash[:16], // prefix hash
		Files:         map[string]string{"case.jsonl": hex.EncodeToString(sum[:])},
	}
	raw, _ := json.Marshal(m)
	mPath := filepath.Join(dir, "recorded-from.json")
	_ = os.WriteFile(mPath, raw, 0o644)

	rep, err := VerifyRecordingManifest(mPath, dir, cases, &m)
	if err != nil || !rep.OK() {
		t.Fatalf("expected clean recording verify, err=%v viols=%+v", err, rep.Violations)
	}

	// Anti-loosening: drop strict and shrink cases
	loosened := m
	loosened.Strict = false
	loosened.CasesCount = 2
	raw2, _ := json.Marshal(loosened)
	_ = os.WriteFile(mPath, raw2, 0o644)
	rep2, _ := VerifyRecordingManifest(mPath, dir, cases, &m)
	if rep2.OK() {
		t.Fatalf("expected anti-loosening failure")
	}
}

func TestPerturbArgsDeterminismAndMismatchClustering(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"path":  map[string]any{"type": "string"},
			"limit": map[string]any{"type": "integer"},
			"tags":  map[string]any{"type": "array"},
		},
	}
	args := map[string]any{
		"path":  "foo.txt",
		"limit": 10,
		"tags":  []any{"a", "b", "c"},
	}
	p1 := PerturbArgs(42, schema, args)
	p2 := PerturbArgs(42, schema, args)
	if !reflect.DeepEqual(p1, p2) {
		t.Fatalf("PerturbArgs not deterministic")
	}
	if len(p1) < 6 {
		t.Fatalf("expected >= 6 perturbed variants, got %d", len(p1))
	}

	m1 := LocalizeMismatch("c1", "stdout", "/tmp/run-1234/items[0].text", "line1\nhello world", "line1\nhello earth")
	m2 := LocalizeMismatch("c2", "stdout", "/tmp/run-9999/items[7].text", "line1\nfoo", "line1\nbar")
	if m1 == nil || m1.Line != 2 || m1.Col != 7 {
		t.Fatalf("unexpected localization: %+v", m1)
	}
	clusters := ClusterMismatches([]Mismatch{*m1, *m2})
	if len(clusters) != 1 || clusters[0].Count != 2 {
		t.Fatalf("expected 1 cluster of 2 equivalent mismatches, got %+v", clusters)
	}
}

func TestDiffJSONAndBoolPerturbAndCompareOptionsAntiLoosening(t *testing.T) {
	exp := []byte(`{"name":"a","count":1,"tags":["x","y"],"onlyExp":true}`)
	act := []byte(`{"name":"b","count":"1","tags":["x"],"onlyAct":false}`)
	ms, err := DiffJSON("c1", "json", "cfg.json", exp, act)
	if err != nil {
		t.Fatalf("DiffJSON error: %v", err)
	}
	kinds := make(map[string]bool)
	for _, m := range ms {
		kinds[m.Kind] = true
	}
	for _, want := range []string{"value-mismatch", "type-mismatch", "missing-key", "extra-key", "array-length"} {
		if !kinds[want] {
			t.Errorf("expected DiffJSON kind %q, got %v (mismatches=%+v)", want, kinds, ms)
		}
	}
	var groups []MismatchGroup = ClusterMismatches(ms)
	if len(groups) == 0 {
		t.Fatalf("expected non-empty MismatchGroups")
	}

	// Bool flip perturbation
	boolVariants := PerturbArgs(7, map[string]any{
		"properties": map[string]any{"flag": map[string]any{"type": "boolean"}},
	}, map[string]any{"flag": true})
	if len(boolVariants) != 1 || boolVariants[0].Kind != "bool-flip" || boolVariants[0].Args["flag"] != false {
		t.Fatalf("unexpected bool perturbation: %+v", boolVariants)
	}

	// CompareOptions anti-loosening
	rec := map[string]RecordingCompareOptions{
		"c1": {CompareSchemas: true, CompareFiles: true, RequirePortZeroNet: true},
		"c2": {CompareFiles: true, RequirePortZeroNet: true},
	}
	cur := map[string]RecordingCompareOptions{
		"c1": {CompareSchemas: false, CompareFiles: true, RequirePortZeroNet: true, IgnoreFilePaths: []string{"sneaky.txt"}},
	}
	viols := CheckCompareOptionsNotLoosened(rec, cur)
	if len(viols) < 3 {
		t.Fatalf("expected >=3 anti-loosening violations (downgraded schema, expanded ignores, deleted case), got %v", viols)
	}

	// Static gates on this package itself must pass (no false positive on doc comments) and respect ExcludeDirs.
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "frontend"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "frontend", "bad.go"), []byte("package fe\nfunc X() { panic(\"TODO\") }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "ok.go"), []byte("package ok\nfunc Good() int { return 1 }\n"), 0o644)
	repFail, err := CheckStaticGates(dir, StaticGateOptions{})
	if err != nil || repFail.OK() {
		t.Fatalf("expected failure without ExcludeDirs, err=%v rep=%+v", err, repFail)
	}
	repOK, err := CheckStaticGates(dir, StaticGateOptions{ExcludeDirs: []string{"frontend"}})
	if err != nil || !repOK.OK() {
		t.Fatalf("expected pass with ExcludeDirs=[frontend], err=%v rep=%+v", err, repOK)
	}
}

func TestStaticGates_CaseSensitiveTodoDomainWordVsStubs(t *testing.T) {
	// Lowercase domain word "todo" in errors/panics/returns must NOT false-trigger.
	okDir := t.TempDir()
	okGo := `package todo
import (
	"errors"
	"fmt"
)
func Validate(id string) error {
	if id == "" {
		return fmt.Errorf("todo id missing")
	}
	if id == "bad" {
		return errors.New("todo item not found")
	}
	return nil
}
func EmptyLabel() string {
	return "No todo items."
}
`
	if err := os.WriteFile(filepath.Join(okDir, "todo.go"), []byte(okGo), 0o644); err != nil {
		t.Fatal(err)
	}
	repOK, err := CheckStaticGates(okDir, StaticGateOptions{})
	if err != nil || !repOK.OK() {
		t.Fatalf("expected lowercase domain word 'todo' to pass static gates, err=%v findings=%+v", err, repOK.Findings)
	}

	// Uppercase TODO / FIXME and explicit stub keywords must still be rejected.
	cases := []struct {
		name string
		src  string
		code string
	}{
		{"fmt_TODO", "package p\nimport \"fmt\"\nfunc F() error { return fmt.Errorf(\"TODO: implement later\") }\n", "PLACEHOLDER_RETURN"},
		{"errors_FIXME", "package p\nimport \"errors\"\nfunc F() error { return errors.New(\"FIXME broken\") }\n", "PLACEHOLDER_RETURN"},
		{"panic_TODO", "package p\nfunc F() { panic(\"TODO\") }\n", "PANIC_STUB"},
		{"panic_not_impl", "package p\nfunc F() { panic(\"not implemented\") }\n", "PANIC_STUB"},
		{"errors_unimpl", "package p\nimport \"errors\"\nfunc F() error { return errors.New(\"unimplemented\") }\n", "PLACEHOLDER_RETURN"},
		{"errors_stub", "package p\nimport \"errors\"\nfunc F() error { return errors.New(\"stub\") }\n", "PLACEHOLDER_RETURN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "bad.go"), []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			rep, err := CheckStaticGates(d, StaticGateOptions{})
			if err != nil {
				t.Fatalf("CheckStaticGates: %v", err)
			}
			if rep.OK() {
				t.Fatalf("expected finding %s for %s, got 0 findings", tc.code, tc.name)
			}
			found := false
			for _, f := range rep.Findings {
				if f.Code == tc.code {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected finding code %s, got %+v", tc.code, rep.Findings)
			}
		})
	}
}

func TestStaticGates_OmpDomainCommentsAndPlaceholderStrings(t *testing.T) {
	// Domain comments like `// TODO HUD shares...` and UI/security error strings like
	// `"placeholder/"` or `"secret placeholder key"` must NOT false-trigger.
	okDir := t.TempDir()
	okGo := `package domain
import "fmt"

// TODO HUD shares the exact titanium dark / host UITheme palette without extra borders.
func RenderHUD() string { return "ok" }

func ValidateSelector(sel string) error {
	return fmt.Errorf("Playwright-only selector %q is not supported; use CSS or aria/, text/, xpath/, pierce/, label/, placeholder/, testid/, alt/, title/, role/ selectors.", sel)
}

func RegisterSecret(k string) error {
	if k == "secret" {
		return fmt.Errorf("cannot register the secret placeholder key itself")
	}
	return nil
}
`
	if err := os.WriteFile(filepath.Join(okDir, "domain.go"), []byte(okGo), 0o644); err != nil {
		t.Fatal(err)
	}
	repOK, err := CheckStaticGates(okDir, StaticGateOptions{})
	if err != nil || !repOK.OK() {
		t.Fatalf("expected domain comments/strings to pass static gates, err=%v findings=%+v", err, repOK.Findings)
	}

	// Real stubs MUST still fail closed.
	badCases := []struct {
		name string
		src  string
		code string
	}{
		{"comment_TODO_colon", "package p\n// TODO: implement\nfunc F() {}\n", "TODO_STUB"},
		{"panic_TODO", "package p\nfunc F() { panic(\"TODO\") }\n", "PANIC_STUB"},
		{"panic_not_impl", "package p\nfunc F() { panic(\"not implemented\") }\n", "PANIC_STUB"},
		{"errors_not_impl", "package p\nimport \"errors\"\nfunc F() error { return errors.New(\"not implemented\") }\n", "PLACEHOLDER_RETURN"},
		{"fmt_TODO", "package p\nimport \"fmt\"\nfunc F() error { return fmt.Errorf(\"TODO: fix\") }\n", "PLACEHOLDER_RETURN"},
		{"errors_placeholder", "package p\nimport \"errors\"\nfunc F() (string, error) { return \"\", errors.New(\"placeholder\") }\n", "PLACEHOLDER_RETURN"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "stub.go"), []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			rep, err := CheckStaticGates(d, StaticGateOptions{})
			if err != nil {
				t.Fatalf("CheckStaticGates: %v", err)
			}
			found := false
			for _, f := range rep.Findings {
				if f.Code == tc.code {
					found = true
				}
			}
			if rep.OK() || !found {
				t.Fatalf("expected %s for %s, got findings=%+v", tc.code, tc.name, rep.Findings)
			}
		})
	}
}
