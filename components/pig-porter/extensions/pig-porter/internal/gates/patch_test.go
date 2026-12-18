package gates

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckPatchHygiene(t *testing.T) {
	dir := t.TempDir()

	cleanPatch := `From 0000000000000000000000000000000000000000 Mon Sep 17 00:00:00 2001
From: Maintainer <dev@example.com>
Subject: [PATCH] clean change

diff --git a/main.go b/main.go
index 1111111..2222222 100644
--- a/main.go
+++ b/main.go
@@ -1,3 +1,3 @@
 package main
-// old ` + "/Us" + "ers/olduser/path note removed\n" + `+// clean path note
 func main() {}
`
	cleanPath := filepath.Join(dir, "0001-clean.patch")
	_ = os.WriteFile(cleanPath, []byte(cleanPatch), 0o644)

	repOK, err := CheckPatchHygiene(PatchCheckOptions{PatchDir: dir})
	if err != nil {
		t.Fatalf("CheckPatchHygiene clean: %v", err)
	}
	if !repOK.OK() || repOK.FilesChecked != 1 {
		t.Fatalf("expected clean patch to pass, got %+v", repOK)
	}

	// Dirty patch violating all 4 rules.
	dirtyPatch := `From 0000000000000000000000000000000000000000 Mon Sep 17 00:00:00 2001
From: Dev <dev@example.com>
Subject: [PATCH] dirty patch

` + "Co-Authored-" + "By: Assistant <ai@example.com>\n" + "Generated" + " with MagicTool\n" + `
diff --git i/go.mod w/go.mod
index 1111111..2222222 100644
--- i/go.mod
+++ w/go.mod
@@ -1,2 +1,4 @@
 module example.com/app
+replace example.com/dep => ../localdep
` + "+// local path: /Us" + "ers/alice/src/project\n" + ` go 1.24
`
	dirtyPath := filepath.Join(dir, "0002-dirty.patch")
	_ = os.WriteFile(dirtyPath, []byte(dirtyPatch), 0o644)

	repDirty, err := CheckPatchHygiene(PatchCheckOptions{PatchFiles: []string{dirtyPath}})
	if err != nil {
		t.Fatalf("CheckPatchHygiene dirty: %v", err)
	}
	if repDirty.OK() {
		t.Fatalf("expected dirty patch to fail")
	}
	codes := make(map[string]bool)
	for _, f := range repDirty.Findings {
		codes[f.Code] = true
	}
	for _, want := range []string{"BAD_DIFF_PREFIX", "AI_TRAILER", "LOCAL_REPLACE_LEAK", "PERSONAL_PATH"} {
		if !codes[want] {
			t.Errorf("expected patch finding %q, got %+v", want, repDirty.Findings)
		}
	}

	// Empty directory must fail closed with NO_PATCH_FILES.
	emptyDir := t.TempDir()
	repEmpty, err := CheckPatchHygiene(PatchCheckOptions{PatchDir: emptyDir})
	if err != nil {
		t.Fatalf("CheckPatchHygiene empty: %v", err)
	}
	if repEmpty.OK() || len(repEmpty.Findings) != 1 || repEmpty.Findings[0].Code != "NO_PATCH_FILES" {
		t.Fatalf("expected NO_PATCH_FILES on empty patch dir, got %+v", repEmpty)
	}
}
