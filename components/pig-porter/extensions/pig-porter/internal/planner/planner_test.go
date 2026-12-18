package planner

import (
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/drift"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
)

func TestBuildWorkOrders_DeterministicAndDeduplicated(t *testing.T) {
	fl := &fleet.Fleet{
		Repos: []fleet.RepoInfo{
			{Name: "pig-dsh", Path: "/tmp/pig-dsh"},
		},
	}
	audit := &fleet.FleetAuditReport{
		Issues: []fleet.AuditIssue{
			{Repo: "pig-dsh", Piglet: "pig-dsh", File: "proof/STATUS.jsonl", RowID: "r1", Code: "SHIFTED_COLUMNS", Severity: "error"},
			{Repo: "pig-dsh", Piglet: "pig-dsh", File: "proof/STATUS.jsonl", RowID: "r2", Code: "SHIFTED_COLUMNS", Severity: "error"},
		},
	}
	gaps := &fleet.GapReport{
		Groups: []fleet.GapGroup{
			{
				Key: "pig-dsh",
				Items: []fleet.GapItem{
					{Repo: "pig-dsh", Piglet: "pig-dsh", ID: "tool:foo", Status: "missing"},
					{Repo: "pig-dsh", Piglet: "pig-dsh", ID: "host-api:fe.Footer", Status: "host", HostAPI: "fe.Footer"},
				},
			},
		},
	}
	dr := &drift.DriftReport{
		Entries: []drift.Entry{
			{Repo: "pig-dsh", UpstreamName: "dsh", PinnedRev: "111111111111", TargetRev: "222222222222", Classification: drift.ClassOriginalChangedPortStillOld},
			// Duplicate drift entry for same (repo, featureID, upstreamRange) must be deduplicated
			{Repo: "pig-dsh", UpstreamName: "dsh", PinnedRev: "111111111111", TargetRev: "222222222222", Classification: drift.ClassOriginalChangedPortStillOld},
		},
	}

	p1 := BuildWorkOrders(fl, audit, gaps, dr)
	p2 := BuildWorkOrders(fl, audit, gaps, dr)
	if p1.TotalOrders != 4 {
		t.Fatalf("expected 4 deduplicated work orders (audit + drift + host-api + gap-close), got %d", p1.TotalOrders)
	}
	for i := range p1.Orders {
		if p1.Orders[i].ID != p2.Orders[i].ID {
			t.Fatalf("non-deterministic order ID at %d: %q vs %q", i, p1.Orders[i].ID, p2.Orders[i].ID)
		}
	}
	if p1.Orders[0].Priority != "P0" {
		t.Fatalf("expected P0 audit-fix first, got %+v", p1.Orders[0])
	}
	if _, err := p1.FormatJSON(); err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}
	if md := p1.FormatMarkdown(); md == "" {
		t.Fatalf("FormatMarkdown returned empty")
	}
}
