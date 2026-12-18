package porter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
)

func TestFleetVerify_MultiGateAuditStaticBaselineExecTestsExcludeAndCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}

	root := t.TempDir()
	repo := filepath.Join(root, "demo-piglet")
	cacheDir := filepath.Join(root, "cache")

	// 1. Parity artifacts (clean).
	pDir := filepath.Join(repo, "piglets", "demo", "proof")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(repo, "piglets", "demo", "PARITY.md"), []byte("| Cap | Status |\n|---|---|\n| Read | PORTED |\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "STATUS.jsonl"), []byte(`{"id":"tool:read","status":"ported","piglet":"read.go","evidence":"piglets/demo/PARITY.md"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "inventory.json"), []byte(`{"schemaVersion":1,"items":[{"id":"tool:read"}]}`), 0o644)

	// 2. Clean Go module under components/core.
	coreDir := filepath.Join(repo, "components", "core")
	_ = os.MkdirAll(coreDir, 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "go.mod"), []byte("module example.com/demo/core\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(coreDir, "core.go"), []byte("package core\nfunc Sum(a, b int) int { return a + b }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(coreDir, "core_test.go"), []byte("package core\nimport \"testing\"\nfunc TestSum(t *testing.T) { if Sum(2, 3) != 5 { t.Fatal(\"bad\") } }\n"), 0o644)

	// 3. Monotonic baseline at .pig-porter/baseline.json.
	base, err := gates.ScanTestBaseline(repo)
	if err != nil {
		t.Fatalf("ScanTestBaseline: %v", err)
	}
	basePath := filepath.Join(repo, ".pig-porter", "baseline.json")
	if err := gates.SaveBaseline(basePath, base); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}

	// 4. Clean multi-gate verify (audit + static + baseline + go test -race + cache) MUST PASS.
	res, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:     []string{repo},
		Format:    "json",
		ExecTests: true,
		CacheDir:  cacheDir,
	})
	if err != nil {
		t.Fatalf("RunFleet verify: %v", err)
	}
	if res.ExitCode != ExitOK {
		t.Fatalf("expected ExitOK, got %d:\n%s", res.ExitCode, res.Output)
	}
	var vrep FleetVerifyReport
	if err := json.Unmarshal([]byte(res.Output), &vrep); err != nil {
		t.Fatalf("unmarshal FleetVerifyReport: %v", err)
	}
	if !vrep.OK() || len(vrep.Repos) != 1 || !vrep.Repos[0].StaticGateOK || !vrep.Repos[0].BaselineOK || !vrep.Repos[0].GoTestsOK || len(vrep.Repos[0].GoTests) != 1 {
		t.Fatalf("unexpected clean FleetVerifyReport: %+v", vrep)
	}

	// 5. Plant a broken frontend module: MUST FAIL without --exclude-dir, MUST PASS with --exclude-dir frontend!
	feDir := filepath.Join(repo, "components", "frontend")
	_ = os.MkdirAll(feDir, 0o755)
	_ = os.WriteFile(filepath.Join(feDir, "go.mod"), []byte("module example.com/demo/frontend\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(feDir, "fe.go"), []byte("package frontend\nfunc Stub() { panic(\"TODO: blocked\") }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(feDir, "fe_test.go"), []byte("package frontend\nimport \"testing\"\nfunc TestFail(t *testing.T) { t.Fatal(\"blocked #206\") }\n"), 0o644)

	resFail, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:     []string{repo},
		Format:    "md",
		ExecTests: true,
		CacheDir:  cacheDir,
	})
	if err != nil {
		t.Fatalf("RunFleet verify (with broken frontend): %v", err)
	}
	if resFail.ExitCode != ExitFail {
		t.Fatalf("expected ExitFail without --exclude-dir, got %d:\n%s", resFail.ExitCode, resFail.Output)
	}
	if !strings.Contains(resFail.Output, "PANIC_STUB") {
		t.Fatalf("expected static gate PANIC_STUB finding in output:\n%s", resFail.Output)
	}

	resExcl, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:       []string{repo},
		Format:      "json",
		ExecTests:   true,
		ExcludeDirs: []string{"frontend"},
		CacheDir:    cacheDir,
	})
	if err != nil {
		t.Fatalf("RunFleet verify (excluding frontend): %v", err)
	}
	if resExcl.ExitCode != ExitOK {
		t.Fatalf("expected ExitOK when frontend is explicitly excluded, got %d:\n%s", resExcl.ExitCode, resExcl.Output)
	}
	var vrepExcl FleetVerifyReport
	_ = json.Unmarshal([]byte(resExcl.Output), &vrepExcl)
	foundSkippedFE := false
	for _, m := range vrepExcl.Repos[0].GoTests {
		if strings.Contains(m.ModuleDir, "frontend") && m.Skipped {
			foundSkippedFE = true
		}
	}
	if !foundSkippedFE {
		t.Fatalf("expected frontend module marked skipped via --exclude-dir, got %+v", vrepExcl.Repos[0].GoTests)
	}

	// 6. Shrink test baseline (remove TestSum and TestFail) -> MUST FAIL baseline gate!
	_ = os.WriteFile(filepath.Join(coreDir, "core_test.go"), []byte("package core\nimport \"testing\"\nfunc TestOnlySkip(t *testing.T) { t.Skip(\"nope\") }\n"), 0o644)
	_ = os.RemoveAll(feDir)
	resBaseFail, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:    []string{repo},
		Format:   "md",
		CacheDir: cacheDir,
	})
	if err != nil {
		t.Fatalf("RunFleet verify (baseline fail): %v", err)
	}
	if resBaseFail.ExitCode != ExitFail || !strings.Contains(resBaseFail.Output, "baseline:") {
		t.Fatalf("expected ExitFail + baseline violation, got code=%d:\n%s", resBaseFail.ExitCode, resBaseFail.Output)
	}
}

func TestFleetVerify_DegradedStrictEscalationAndGoModLocalReplace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}

	root := t.TempDir()
	repo := filepath.Join(root, "degraded-demo")
	pDir := filepath.Join(repo, "piglets", "demo", "proof")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(repo, "piglets", "demo", "PARITY.md"), []byte("| Cap | Status |\n|---|---|\n| Read | PORTED |\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "STATUS.jsonl"), []byte(`{"id":"tool:read","status":"ported","piglet":"read.go","evidence":"piglets/demo/PARITY.md"}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "inventory.json"), []byte(`{"schemaVersion":1,"items":[{"id":"tool:read"}]}`), 0o644)

	coreDir := filepath.Join(repo, "components", "core")
	_ = os.MkdirAll(coreDir, 0o755)
	_ = os.WriteFile(filepath.Join(coreDir, "go.mod"), []byte("module example.com/demo/core\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(coreDir, "core.go"), []byte("package core\nfunc One() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(coreDir, "core_test.go"), []byte("package core\nimport \"testing\"\nfunc TestOne(t *testing.T) { if One() != 1 { t.Fatal(\"bad\") } }\n"), 0o644)

	// Suite without binary triggers degraded status in ExecSuites.
	suitesDir := filepath.Join(repo, "suites")
	_ = os.MkdirAll(suitesDir, 0o755)
	_ = os.WriteFile(filepath.Join(suitesDir, "demo.json"), []byte(`{"version":1,"name":"demo","agent":"demo","scenarios":[{"id":"s1","prompt":"hi"}]}`), 0o644)

	// 1. Non-strict verify with CGO_ENABLED=0 + missing suite binary reports DEGRADED and exits 0.
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("PORTER_BIN", "")
	resDegraded, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:      []string{repo},
		Format:     "json",
		ExecTests:  true,
		ExecSuites: true,
	})
	if err != nil {
		t.Fatalf("RunFleet degraded: %v", err)
	}
	if resDegraded.ExitCode != ExitOK {
		t.Fatalf("expected non-strict degraded ExitOK, got %d:\n%s", resDegraded.ExitCode, resDegraded.Output)
	}
	var repDeg FleetVerifyReport
	if err := json.Unmarshal([]byte(resDegraded.Output), &repDeg); err != nil {
		t.Fatalf("unmarshal degraded report: %v", err)
	}
	if repDeg.Status != gates.GateStatusDegraded || repDeg.Degraded != 1 || repDeg.Repos[0].Status != gates.GateStatusDegraded {
		t.Fatalf("expected degraded report status, got %+v", repDeg)
	}
	if len(repDeg.Repos[0].GoTests) != 1 || repDeg.Repos[0].GoTests[0].Status != gates.GateStatusDegraded {
		t.Fatalf("expected GoModuleTestResult degraded under CGO_ENABLED=0, got %+v", repDeg.Repos[0].GoTests)
	}
	if len(repDeg.Repos[0].Suites) != 1 || repDeg.Repos[0].Suites[0].Status != gates.GateStatusDegraded {
		t.Fatalf("expected SuiteVerifySummary degraded when binary missing, got %+v", repDeg.Repos[0].Suites)
	}

	// 2. Strict mode turns degraded into ExitFail.
	resStrict, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:      []string{repo},
		Format:     "md",
		Strict:     true,
		ExecTests:  true,
		ExecSuites: true,
	})
	if err != nil {
		t.Fatalf("RunFleet strict degraded: %v", err)
	}
	if resStrict.ExitCode != ExitFail || !strings.Contains(resStrict.Output, "degraded (--strict)") {
		t.Fatalf("expected ExitFail on --strict degraded, got code=%d:\n%s", resStrict.ExitCode, resStrict.Output)
	}

	// 3. Plant local replace in go.mod -> fails GoMod gate even in non-strict mode.
	_ = os.WriteFile(filepath.Join(coreDir, "go.mod"), []byte("module example.com/demo/core\n\ngo 1.24\n\nreplace example.com/ext => ../../../external\n"), 0o644)
	resLocalRep, err := RunFleet(context.Background(), "verify", FleetOptions{
		Repos:  []string{repo},
		Format: "md",
	})
	if err != nil {
		t.Fatalf("RunFleet local replace: %v", err)
	}
	if resLocalRep.ExitCode != ExitFail || !strings.Contains(resLocalRep.Output, "LOCAL_REPLACE") {
		t.Fatalf("expected ExitFail + LOCAL_REPLACE, got code=%d:\n%s", resLocalRep.ExitCode, resLocalRep.Output)
	}
}
