package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLI_SelfTestAndAliasesAndExitCodes(t *testing.T) {
	// 1. selftest passes with exit code 0
	if code := run([]string{"selftest", "--format", "json"}); code != 0 {
		t.Fatalf("porter selftest exited %d, want 0", code)
	}

	// 2. portmap-check alias is accepted (usage error 2 when --file missing, not unknown subcommand)
	if code := run([]string{"portmap-check"}); code != 2 {
		t.Fatalf("porter portmap-check without --file exited %d, want 2", code)
	}

	// 3. fleet exit codes: 2 for missing --root/--repo, 1 for audit error, 4 for gaps, 3 for drift
	if code := run([]string{"fleet", "audit"}); code != 2 {
		t.Fatalf("porter fleet audit without --root exited %d, want 2", code)
	}

	dir := t.TempDir()
	pDir := filepath.Join(dir, "piglets", "demo", "proof")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "piglets", "demo", "provenance.json"), []byte(`{"upstreams":[{"name":"up","url":"https://example.com/up","revision":"111111111111"}]}`), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "STATUS.jsonl"), []byte(`{"id":"tool:a","status":"missing","piglet":"a.go"}`+"\n"), 0o644)

	if code := run([]string{"fleet", "gaps", "--repo", dir, "--format", "json"}); code != 4 {
		t.Fatalf("porter fleet gaps exited %d, want 4", code)
	}

	upMap := filepath.Join(dir, "up.json")
	_ = os.WriteFile(upMap, []byte(`{"https://example.com/up":"222222222222"}`), 0o644)
	if code := run([]string{"fleet", "drift", "--repo", dir, "--upstream-map", upMap, "--format", "json"}); code != 3 {
		t.Fatalf("porter fleet drift exited %d, want 3", code)
	}

	// 4. fleet verify runs real multi-gate checks (including static gates) and accepts new flags.
	cleanRepo := t.TempDir()
	_ = os.MkdirAll(filepath.Join(cleanRepo, "components", "ok"), 0o755)
	_ = os.WriteFile(filepath.Join(cleanRepo, "components", "ok", "ok.go"), []byte("package ok\nfunc F() int { return 1 }\n"), 0o644)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	if code := run([]string{"fleet", "verify", "--repo", cleanRepo, "--cache-dir", cacheDir, "--exclude-dir", "frontend", "--format", "json"}); code != 0 {
		t.Fatalf("porter fleet verify on clean repo exited %d, want 0", code)
	}

	// Plant panic("TODO") stub -> fleet verify MUST fail with exit code 1.
	_ = os.WriteFile(filepath.Join(cleanRepo, "components", "ok", "ok.go"), []byte("package ok\nfunc F() int { panic(\"TODO\") }\n"), 0o644)
	if code := run([]string{"fleet", "verify", "--repo", cleanRepo, "--cache-dir", cacheDir, "--format", "json"}); code != 1 {
		t.Fatalf("porter fleet verify with planted panic stub exited %d, want 1", code)
	}

	// 5. verify accepts --held-out-seed, --record-dir, --verify-recordings, --baseline, --static-gates, --cache-dir flags.
	if code := run([]string{"verify", "--held-out-seed", "42", "--static-gates", "--cache-dir", cacheDir}); code != 2 {
		t.Fatalf("porter verify without --suite exited %d, want 2", code)
	}

	// 6. fleet patch-check passes on clean patch and fails on dirty patch.
	patchDir := t.TempDir()
	cleanPatch := filepath.Join(patchDir, "0001-ok.patch")
	_ = os.WriteFile(cleanPatch, []byte("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"), 0o644)
	if code := run([]string{"fleet", "patch-check", "--patch-dir", patchDir, "--format", "json"}); code != 0 {
		t.Fatalf("porter fleet patch-check on clean dir exited %d, want 0", code)
	}
	dirtyPatch := filepath.Join(patchDir, "0002-bad.patch")
	_ = os.WriteFile(dirtyPatch, []byte("Co-Authored-"+"By: Bot <bot@example.com>\ndiff --git i/a.go w/a.go\n--- i/a.go\n+++ w/a.go\n@@ -1 +1 @@\n-old\n+/Us"+"ers/bob/secret\n"), 0o644)
	if code := run([]string{"fleet", "patch-check", "--patch", dirtyPatch}); code != 1 {
		t.Fatalf("porter fleet patch-check on dirty patch exited %d, want 1", code)
	}

	// 7. from-tests usage + extraction + --out suite JSON.
	if code := run([]string{"from-tests"}); code != 2 {
		t.Fatalf("porter from-tests without --root exited %d, want 2", code)
	}
	upDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(upDir, "sample_test.go"), []byte("package s\nimport \"testing\"\nfunc TestAlpha(t *testing.T) {}\n"), 0o644)
	outSuite := filepath.Join(t.TempDir(), "out.json")
	if code := run([]string{"from-tests", "--root", upDir, "--seed", "7", "--max-cases", "5", "--out", outSuite, "--format", "json"}); code != 0 {
		t.Fatalf("porter from-tests exited %d, want 0", code)
	}
	if _, err := os.Stat(outSuite); err != nil {
		t.Fatalf("expected --out file %s to exist: %v", outSuite, err)
	}

	// 8. explore usage + spec mode (pass and fail).
	if code := run([]string{"explore"}); code != 2 {
		t.Fatalf("porter explore without --spec exited %d, want 2", code)
	}
	specPass := filepath.Join(t.TempDir(), "pass.json")
	_ = os.WriteFile(specPass, []byte(`{
  "version": 1,
  "name": "cli-pass",
  "initialState": "s0",
  "actions": [{"name": "ping"}],
  "states": {
    "s0": {"fields": {"n": 0}, "transitions": {"ping": {"next": "s0", "output": "pong"}}}
  }
}`), 0o644)
	if code := run([]string{"explore", "--spec", specPass, "--states", "10", "--depth", "2", "--seed", "1", "--format", "json"}); code != 0 {
		t.Fatalf("porter explore pass spec exited %d, want 0", code)
	}

	specFail := filepath.Join(t.TempDir(), "fail.json")
	_ = os.WriteFile(specFail, []byte(`{
  "version": 1,
  "name": "cli-fail",
  "initialState": "s0",
  "actions": [{"name": "step"}, {"name": "probe"}],
  "states": {
    "s0": {"fields": {"p": 0}, "transitions": {"step": {"next": "s1", "output": "ok"}, "probe": {"next": "s0", "output": "0"}}},
    "s1": {"fields": {"p": 1}, "transitions": {"step": {"next": "s1", "output": "ok"}, "probe": {"next": "s1", "output": "1"}}}
  },
  "candidateStates": {
    "s0": {"fields": {"p": 0}, "transitions": {"step": {"next": "s0", "output": "ok"}, "probe": {"next": "s0", "output": "0"}}},
    "s1": {"fields": {"p": 1}, "transitions": {"step": {"next": "s1", "output": "ok"}, "probe": {"next": "s1", "output": "1"}}}
  }
}`), 0o644)
	if code := run([]string{"explore", "--spec", specFail, "--states", "10", "--depth", "3", "--seed", "1", "--format", "md"}); code != 1 {
		t.Fatalf("porter explore fail spec exited %d, want 1", code)
	}
}
