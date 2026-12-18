package selftest

import (
	"strings"
	"testing"
)

func TestRunSelfTest_AllPlantedDefectsCaughtAndCleanPasses(t *testing.T) {
	rep := RunSelfTest()
	if !rep.OK() {
		t.Fatalf("RunSelfTest failed:\n%s", rep.FormatMarkdown())
	}
	if rep.Passed != 21 || rep.Failed != 0 {
		t.Fatalf("unexpected selftest counts: passed=%d failed=%d", rep.Passed, rep.Failed)
	}
	js, err := rep.FormatJSON()
	if err != nil || !strings.Contains(js, "clean-control-fixture") || !strings.Contains(js, "defect-provenance-repository-repo-drift") {
		t.Fatalf("unexpected JSON output: err=%v js=%s", err, js)
	}
}
