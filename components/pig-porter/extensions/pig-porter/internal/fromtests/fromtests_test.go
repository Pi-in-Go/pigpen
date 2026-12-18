package fromtests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

func TestExtract_MultiLanguageAndCommentsIgnored(t *testing.T) {
	root := t.TempDir()

	files := map[string]string{
		"tests/math.test.ts": `
// test("commented out test", () => {});
/*
  it("block commented test", () => {});
*/
const re = /foo/;
const ok = re.test("foo");

describe("calculator", () => {
  it("adds numbers", () => {
    expect(1 + 1).toBe(2);
  });
  test.skip('subtracts numbers', () => {});
  describe("nested", () => {
    it(` + "`multiplies`" + `, () => {});
  });
});
`,
		"tests/helper.js": `
test("js standalone test", () => {});
`,
		"tests/test_parser.py": `
# def test_commented_out(): pass
"""
def test_in_docstring():
    pass
"""
class TestParser:
    def test_valid_tokens(self):
        assert True

    async def test_async_stream(self):
        assert True

def test_top_level():
    assert True
`,
		"src/lib.rs": `
// #[test]
// fn commented_test() {}

#[cfg(test)]
mod tests {
    #[test]
    fn parses_header() {
        assert_eq!(1, 1);
    }

    #[tokio::test]
    #[ignore]
    async fn async_fetch() {
        assert!(true);
    }
}
`,
		"pkg/calc_test.go": `package pkg

import "testing"

func helperNotATest() {}

func TestAdd(t *testing.T) {
	if 1+1 != 2 {
		t.Fatal("math broken")
	}
}

func TestSub(t *testing.T) {}
`,
		// Must be skipped by directory ignore rules.
		"node_modules/dep/index.test.js": `
test("should never be scanned", () => {});
`,
	}

	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	rep, err := Extract(Options{Root: root, Seed: 1})
	if err != nil {
		t.Fatalf("Extract failed: %v", err)
	}

	if rep.FilesScanned != 5 {
		t.Fatalf("FilesScanned = %d, want 5", rep.FilesScanned)
	}
	if rep.TotalFound != 11 {
		t.Fatalf("TotalFound = %d, want 11; got cases: %+v", rep.TotalFound, rep.Cases)
	}

	names := make(map[string]bool)
	for _, c := range rep.Cases {
		names[c.Language+":"+c.Name] = true
	}

	want := []string{
		"ts:calculator > adds numbers",
		"ts:calculator > subtracts numbers",
		"ts:calculator > nested > multiplies",
		"js:js standalone test",
		"python:TestParser.test_valid_tokens",
		"python:TestParser.test_async_stream",
		"python:test_top_level",
		"rust:tests::parses_header",
		"rust:tests::async_fetch",
		"go:TestAdd",
		"go:TestSub",
	}
	for _, w := range want {
		if !names[w] {
			t.Errorf("missing extracted case %q; got %+v", w, names)
		}
	}
	if names["ts:commented out test"] || names["ts:block commented test"] || names["ts:foo"] {
		t.Errorf("commented or regex.test call leaked into extracted cases: %+v", names)
	}
	if names["python:test_commented_out"] || names["python:test_in_docstring"] {
		t.Errorf("python comment/docstring leaked into extracted cases: %+v", names)
	}
	if names["rust:commented_test"] {
		t.Errorf("rust commented test leaked into extracted cases: %+v", names)
	}
	if names["js:should never be scanned"] {
		t.Errorf("node_modules test leaked into extracted cases: %+v", names)
	}

	// Verify generated JSON is valid spec.Suite and passes spec.LoadSuite validation.
	js, err := rep.FormatJSON()
	if err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}
	suitePath := filepath.Join(t.TempDir(), "extracted-suite.json")
	if err := os.WriteFile(suitePath, []byte(js), 0o644); err != nil {
		t.Fatalf("write suite: %v", err)
	}
	loaded, err := spec.LoadSuite(suitePath)
	if err != nil {
		t.Fatalf("spec.LoadSuite failed on emitted JSON: %v", err)
	}
	if len(loaded.Scenarios) != 11 {
		t.Fatalf("loaded suite scenarios = %d, want 11", len(loaded.Scenarios))
	}
}

func TestExtract_DeterministicReservoirSamplingAcrossSeeds(t *testing.T) {
	root := t.TempDir()
	var sb strings.Builder
	sb.WriteString("package big\nimport \"testing\"\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "func TestCase%02d(t *testing.T) {}\n", i)
	}
	if err := os.WriteFile(filepath.Join(root, "big_test.go"), []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write big_test.go: %v", err)
	}

	rep1a, err := Extract(Options{Root: root, Seed: 42, MaxCases: 10})
	if err != nil {
		t.Fatalf("Extract 42a: %v", err)
	}
	rep1b, err := Extract(Options{Root: root, Seed: 42, MaxCases: 10})
	if err != nil {
		t.Fatalf("Extract 42b: %v", err)
	}
	rep2, err := Extract(Options{Root: root, Seed: 99, MaxCases: 10})
	if err != nil {
		t.Fatalf("Extract 99: %v", err)
	}

	if rep1a.TotalFound != 40 || rep1a.SampledCount != 10 || len(rep1a.Cases) != 10 {
		t.Fatalf("unexpected counts: total=%d sampled=%d len=%d", rep1a.TotalFound, rep1a.SampledCount, len(rep1a.Cases))
	}

	j1a, _ := json.Marshal(rep1a.Cases)
	j1b, _ := json.Marshal(rep1b.Cases)
	j2, _ := json.Marshal(rep2.Cases)
	if string(j1a) != string(j1b) {
		t.Fatalf("same seed produced non-deterministic output:\n%s\nvs\n%s", j1a, j1b)
	}
	if string(j1a) == string(j2) {
		t.Fatalf("different seeds produced identical samples: %s", j1a)
	}
}

func TestExtract_EmptyDescribeHandledGracefully(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "empty.spec.ts")
	if err := os.WriteFile(p, []byte(`describe("solo suite", () => {});`+"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	rep, err := Extract(Options{Root: root})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if rep.TotalFound != 1 || rep.Cases[0].Kind != "suite" || rep.Cases[0].Name != "solo suite" {
		t.Fatalf("unexpected result for solo describe: %+v", rep.Cases)
	}
}
