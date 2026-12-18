package gates

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCheckGoMod_LocalReplaceRules(t *testing.T) {
	root := t.TempDir()

	// 1. Intra-repo replace (cmd/cli -> ../..) is allowed.
	cliDir := filepath.Join(root, "cmd", "cli")
	_ = os.MkdirAll(cliDir, 0o755)
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/root\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cliDir, "go.mod"), []byte("module example.com/root/cmd/cli\n\ngo 1.24\n\nreplace example.com/root => ../..\n"), 0o644)

	repOK, err := CheckGoMod(root, GoModGateOptions{})
	if err != nil {
		t.Fatalf("CheckGoMod clean: %v", err)
	}
	if !repOK.OK() || repOK.FilesScanned != 2 {
		t.Fatalf("expected intra-repo replace to pass with 2 files scanned, got %+v", repOK)
	}

	// 2. Plant relative replace pointing outside repoRoot -> LOCAL_REPLACE.
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte(`module example.com/root

go 1.24

replace (
	example.com/outside => ../sibling
	example.com/abs => /tmp/localpkg
	example.com/remote v1.0.0 => example.com/fork v1.0.1
)
`), 0o644)

	repBad, err := CheckGoMod(root, GoModGateOptions{})
	if err != nil {
		t.Fatalf("CheckGoMod bad: %v", err)
	}
	if repBad.OK() || len(repBad.Findings) != 2 {
		t.Fatalf("expected 2 LOCAL_REPLACE findings, got %+v", repBad)
	}
	for _, f := range repBad.Findings {
		if f.Code != "LOCAL_REPLACE" || f.Severity != "error" {
			t.Errorf("unexpected finding: %+v", f)
		}
	}

	// 3. CheckStaticGates wires CheckGoMod automatically.
	_ = os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	sg, err := CheckStaticGates(root, StaticGateOptions{})
	if err != nil {
		t.Fatalf("CheckStaticGates: %v", err)
	}
	if sg.OK() || sg.GoMod == nil || len(sg.Findings) != 2 {
		t.Fatalf("expected CheckStaticGates to fail on LOCAL_REPLACE, got %+v", sg)
	}
}

func TestCheckGoMod_NewDependencyAgainstGitHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Porter Test",
			"GIT_AUTHOR_EMAIL=porter@example.com",
			"GIT_COMMITTER_NAME=Porter Test",
			"GIT_COMMITTER_EMAIL=porter@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init")
	baseMod := `module example.com/proj

go 1.24

require example.com/existing v1.0.0
`
	_ = os.WriteFile(filepath.Join(repo, "go.mod"), []byte(baseMod), 0o644)
	runGit("add", "go.mod")
	runGit("commit", "-m", "init")

	// Add one allowed new direct dep, one unapproved new direct dep, and one indirect dep.
	updatedMod := `module example.com/proj

go 1.24

require (
	example.com/existing v1.0.0
	example.com/allowed/sub v1.1.0
	example.com/unapproved v0.2.0
	example.com/indirect v0.1.0 // indirect
)
`
	_ = os.WriteFile(filepath.Join(repo, "go.mod"), []byte(updatedMod), 0o644)

	rep, err := CheckGoMod(repo, GoModGateOptions{
		AllowedModules: []string{"example.com/allowed"},
	})
	if err != nil {
		t.Fatalf("CheckGoMod: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("expected non-strict CheckGoMod OK on warn-only NEW_DEPENDENCY, got %+v", rep)
	}
	if len(rep.Findings) != 1 || rep.Findings[0].Code != "NEW_DEPENDENCY" || rep.Findings[0].Module != "example.com/unapproved" {
		t.Fatalf("expected 1 NEW_DEPENDENCY for example.com/unapproved, got %+v", rep.Findings)
	}

	repStrict, err := CheckGoMod(repo, GoModGateOptions{
		AllowedModules: []string{"example.com/allowed"},
		Strict:         true,
	})
	if err != nil {
		t.Fatalf("CheckGoMod strict: %v", err)
	}
	if repStrict.OK() {
		t.Fatalf("expected strict CheckGoMod to fail on NEW_DEPENDENCY")
	}
}
