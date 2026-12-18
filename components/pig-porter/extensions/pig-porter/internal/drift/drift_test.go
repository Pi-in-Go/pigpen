package drift

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
)

func TestClassifyThreeWayAllStates(t *testing.T) {
	if got := ClassifyThreeWay("a", "a", "a"); got != ClassClean {
		t.Fatalf("got %q, want clean", got)
	}
	if got := ClassifyThreeWay("a", "a", "b"); got != ClassPortRegression {
		t.Fatalf("got %q, want port_regression", got)
	}
	if got := ClassifyThreeWay("a", "b", "b"); got != ClassOriginalChanged {
		t.Fatalf("got %q, want original_changed", got)
	}
	if got := ClassifyThreeWay("a", "b", "a"); got != ClassOriginalChangedPortStillOld {
		t.Fatalf("got %q, want original_changed_port_still_old", got)
	}
	if got := ClassifyThreeWay("a", "b", "c"); got != ClassBothDiffer {
		t.Fatalf("got %q, want both_differ", got)
	}
}

func TestCompareDrift_MultiUpstreamSubtreesAndUpstreamMap(t *testing.T) {
	dir := t.TempDir()
	upMapPath := filepath.Join(dir, "upstreams.json")
	upMapJSON := `{
		"https://github.com/org/mono#pkg/a": {"url": "https://github.com/org/mono", "subtree": "pkg/a", "targetRev": "222222222222"},
		"https://github.com/org/clean": "111111111111"
	}`
	if err := os.WriteFile(upMapPath, []byte(upMapJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	upMap, err := LoadUpstreamMap(upMapPath)
	if err != nil {
		t.Fatalf("LoadUpstreamMap: %v", err)
	}

	fl := &fleet.Fleet{
		Repos: []fleet.RepoInfo{
			{
				Name: "repo-multi",
				Upstreams: []fleet.UpstreamRef{
					{Name: "mono-a", URL: "https://github.com/org/mono", Path: "pkg/a", Revision: "111111111111"},
					{Name: "clean-dep", URL: "https://github.com/org/clean", Revision: "111111111111"},
					{Name: "unpinned-dep", URL: "https://github.com/org/unpinned", Revision: ""},
				},
			},
			{
				Name: "repo-native",
			},
		},
	}

	rep, err := CompareDrift(context.Background(), fl, Options{UpstreamMap: upMap})
	if err != nil {
		t.Fatalf("CompareDrift: %v", err)
	}
	if !rep.HasDrift() {
		t.Fatalf("expected HasDrift == true")
	}
	if rep.Counts[ClassOriginalChangedPortStillOld] != 1 ||
		rep.Counts[ClassClean] != 1 ||
		rep.Counts[ClassUnpinned] != 1 ||
		rep.Counts[ClassNoUpstream] != 1 {
		t.Fatalf("unexpected drift counts: %+v", rep.Counts)
	}
}

func TestCompareDrift_CatchesRepositoryAndRepoProvenanceDrift(t *testing.T) {
	dir := t.TempDir()
	// pig-freehand style ("repository": "microsoft/FreeHand")
	fhDir := filepath.Join(dir, "pig-freehand")
	if err := os.MkdirAll(filepath.Join(fhDir, "components", "freehand"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fhDir, "components", "freehand", "provenance.json"), []byte(`{
		"upstreams": [{
			"name": "FreeHand",
			"repository": "microsoft/FreeHand",
			"revision": "a60d2bf0c0f1d26d81b2767942be0ee86b394fa9",
			"path": "src/freehand/prompt.md"
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// piggy style ("repo": "https://github.com/earendil-works/pi", "version": "1.8.0+41ab8bc45d")
	pgDir := filepath.Join(dir, "piggy")
	if err := os.MkdirAll(pgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pgDir, "provenance.json"), []byte(`{
		"upstreams": [{
			"name": "earendil-works/pi (apps/p4)",
			"repo": "https://github.com/earendil-works/pi",
			"version": "1.8.0+41ab8bc45d",
			"path": "apps/p4"
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	upMapPath := filepath.Join(dir, "upstream-map.json")
	if err := os.WriteFile(upMapPath, []byte(`{
		"https://github.com/microsoft/FreeHand": "50ffa8842478ff61982d1b2b543fe8486412566c",
		"https://github.com/earendil-works/pi": "4952f7374a992341b5afb37b4488e7ea59524251"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	upMap, err := LoadUpstreamMap(upMapPath)
	if err != nil {
		t.Fatalf("LoadUpstreamMap: %v", err)
	}
	fl, err := fleet.Discover([]string{dir}, "")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	rep, err := CompareDrift(context.Background(), fl, Options{UpstreamMap: upMap})
	if err != nil {
		t.Fatalf("CompareDrift: %v", err)
	}
	if rep.Counts[ClassOriginalChangedPortStillOld] != 2 || rep.Counts[ClassUnpinned] != 0 {
		t.Fatalf("expected 2 original_changed_port_still_old and 0 unpinned, got counts=%+v entries=%+v", rep.Counts, rep.Entries)
	}
}
