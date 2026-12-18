package obligations

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFamilyFingerprintDeterminismAndWaiverVerification(t *testing.T) {
	itemsA := []Obligation{
		{ID: "tool:read", Family: FamilyTool, Name: "read", Completeness: CompletenessComplete, Status: "ported"},
		{ID: "tool:write", Family: FamilyTool, Name: "write", Completeness: CompletenessPartial, UnresolvedSites: []string{"b.go", "a.go"}, Status: "waived", WaiverHeading: "ADR-001 Waive Write Tool"},
	}
	itemsB := []Obligation{
		{ID: "tool:write", Family: FamilyTool, Name: "write", Completeness: CompletenessPartial, UnresolvedSites: []string{"a.go", "b.go"}, Status: "waived", WaiverHeading: "ADR-001 Waive Write Tool"},
		{ID: "tool:read", Family: FamilyTool, Name: "read", Completeness: CompletenessComplete, Status: "ported"},
	}

	fpA := ComputeFamilyFingerprint(FamilyTool, itemsA)
	fpB := ComputeFamilyFingerprint(FamilyTool, itemsB)
	if fpA == "" || fpA != fpB {
		t.Fatalf("fingerprint not deterministic across reordering: %q vs %q", fpA, fpB)
	}

	fams := SummarizeFamilies(itemsA)
	if fams[FamilyTool].Completeness != CompletenessPartial {
		t.Fatalf("expected partial completeness, got %q", fams[FamilyTool].Completeness)
	}

	dir := t.TempDir()
	decPath := filepath.Join(dir, "DECISIONS.md")
	decMD := "## ADR-001 Waive Write Tool\n\nFamily: tool\nFingerprint: " + fpA + "\n\nWaived because host handles writes.\n"
	if err := os.WriteFile(decPath, []byte(decMD), 0o644); err != nil {
		t.Fatal(err)
	}

	rep := VerifyWaivers(decPath, itemsA, fams)
	if !rep.OK() {
		t.Fatalf("expected clean waiver report, got violations: %+v", rep.Violations)
	}

	// Mutate inventory -> fingerprint changes -> stale fingerprint MUST be detected!
	itemsChanged := append(append([]Obligation(nil), itemsA...), Obligation{
		ID: "tool:delete", Family: FamilyTool, Name: "delete", Completeness: CompletenessEnumerated, Status: "missing",
	})
	famsChanged := SummarizeFamilies(itemsChanged)
	staleRep := VerifyWaivers(decPath, itemsChanged, famsChanged)
	if staleRep.OK() {
		t.Fatalf("expected stale fingerprint violation after inventory change")
	}
	foundStale := false
	for _, v := range staleRep.Violations {
		if v.Code == "STALE_FINGERPRINT" {
			foundStale = true
		}
	}
	if !foundStale {
		t.Fatalf("expected STALE_FINGERPRINT violation, got %+v", staleRep.Violations)
	}

	// Empty waiver body must fail.
	_ = os.WriteFile(decPath, []byte("## ADR-001 Waive Write Tool\n\n"), 0o644)
	emptyRep := VerifyWaivers(decPath, itemsA, fams)
	if emptyRep.OK() || emptyRep.Violations[0].Code != "EMPTY_WAIVER_BODY" {
		t.Fatalf("expected EMPTY_WAIVER_BODY, got %+v", emptyRep.Violations)
	}
}
