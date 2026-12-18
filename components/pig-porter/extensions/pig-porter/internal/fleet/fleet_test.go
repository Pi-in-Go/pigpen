package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMarkdownTables_EscapedPipesInlineCodeMissingColsMultiline(t *testing.T) {
	md := `# Parity Matrix

| Capability | Upstream Ref | Status | Implementation |
|---|---|---|---|
| Plan Mode (` + "`/plan [off\\|<message>]`" + `) | ` + "`packages/plan/index.ts`" + ` | PORTED | ` + "`ext.go`" + ` (` + "`cmdPlan`" + `) |
| 4 Presets (` + "`/preset standard\\|ptc\\|minimal\\|cordis`" + `) | ` + "`presets/`" + ` | PORTED | ` + "`ext.go`" + ` (` + "`cmdPreset`" + `) |
| Inline Pipe (` + "`a|b|c`" + `) | ` + "`pipe.ts`" + ` | PARTIAL | ` + "`pipe.go`" + `<br>line2 |
| Missing Cols | ` + "`short.ts`" + ` |
continuation text
`
	tables := ParseMarkdownTables(md)
	if len(tables) != 1 {
		t.Fatalf("expected 1 table, got %d", len(tables))
	}
	tbl := tables[0]
	if len(tbl.Headers) != 4 {
		t.Fatalf("expected 4 headers, got %d: %v", len(tbl.Headers), tbl.Headers)
	}
	if len(tbl.Rows) != 4 {
		t.Fatalf("expected 4 rows, got %d", len(tbl.Rows))
	}

	// Row 0: escaped pipe inside inline code span
	if tbl.Rows[0][2] != "PORTED" {
		t.Fatalf("row 0 col 2 = %q, want PORTED (row=%v)", tbl.Rows[0][2], tbl.Rows[0])
	}
	if !strings.Contains(tbl.Rows[0][0], "/plan [off|<message>]") {
		t.Fatalf("row 0 col 0 should unescape pipe: got %q", tbl.Rows[0][0])
	}

	// Row 1: multiple escaped pipes
	if tbl.Rows[1][2] != "PORTED" {
		t.Fatalf("row 1 col 2 = %q, want PORTED", tbl.Rows[1][2])
	}

	// Row 2: unescaped pipes inside inline code + <br> multiline
	if tbl.Rows[2][2] != "PARTIAL" {
		t.Fatalf("row 2 col 2 = %q, want PARTIAL", tbl.Rows[2][2])
	}
	if !strings.Contains(tbl.Rows[2][3], "\nline2") {
		t.Fatalf("row 2 col 3 should preserve <br> newline: %q", tbl.Rows[2][3])
	}

	// Row 3: missing columns padded + continuation line appended
	if len(tbl.Rows[3]) != 4 {
		t.Fatalf("row 3 should be padded to 4 cols, got %d", len(tbl.Rows[3]))
	}
	if !strings.Contains(tbl.Rows[3][3], "continuation text") {
		t.Fatalf("row 3 should include continuation text: %q", tbl.Rows[3][3])
	}
	if len(tbl.ColumnErrs) == 0 {
		t.Fatalf("expected ColumnErrs for short row")
	}
}

func TestAuditAndRepairStatusJSONL_AllDefectTypes(t *testing.T) {
	dir := t.TempDir()
	pDir := filepath.Join(dir, "piglets", "pig-dsh")
	proofDir := filepath.Join(pDir, "proof")
	if err := os.MkdirAll(proofDir, 0o755); err != nil {
		t.Fatal(err)
	}

	parityMD := `# pig-dsh Parity
| Capability | Upstream Ref | Status | Implementation |
|---|---|---|---|
| Plan Mode (` + "`/plan [off\\|<message>]`" + `) | ` + "`packages/plan/index.ts`" + ` | PORTED | ` + "`components/pig-dsh/ext.go` (`cmdPlan`)" + ` |
| Presets (` + "`/preset standard\\|minimal`" + `) | ` + "`packages/presets/`" + ` | PORTED | ` + "`components/pig-dsh/ext.go` (`cmdPreset`)" + ` |
`
	if err := os.WriteFile(filepath.Join(pDir, "PARITY.md"), []byte(parityMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pDir, "provenance.json"), []byte(`{"upstreams":[{"name":"dsh","url":"https://example.com/dsh","revision":"aaaa111122223333"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proofDir, "GAPS.md"), []byte("# Gaps\nUpstream commit `bbbb999988887777`\n## Core Hooks Needed\n1. Remaining — `fe.Theme.Colors` accent token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Inventory has 3 items, STATUS.jsonl has 5 lines (including malformed, shifted, dup, broken ref, stray backtick)
	if err := os.WriteFile(filepath.Join(proofDir, "inventory.json"), []byte(`{"schemaVersion":1,"items":[{"id":"dsh:plan"},{"id":"dsh:presets"},{"id":"dsh:extra"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	statusContent := strings.Join([]string{
		`{"id":"dsh:plan-mode","status":"packages/plan/index.ts","piglet":"PORTED","evidence":"piglets/pig-dsh/PARITY.md"}`,
		`{"id":"dsh:presets","status":"minimal\\","piglet":"cordis` + "`)" + `","evidence":"piglets/pig-dsh/PARITY.md"}`,
		`{"id":"dsh:presets","status":"ported","piglet":"ext.go","evidence":"nonexistent/missing_test.go:TestX"}`,
		`{"id":"dsh:bad-status","status":"unknown_status","piglet":"ext.go","evidence":"piglets/pig-dsh/PARITY.md"}`,
		`{not-valid-json`,
	}, "\n") + "\n"
	statusPath := filepath.Join(proofDir, "STATUS.jsonl")
	if err := os.WriteFile(statusPath, []byte(statusContent), 0o644); err != nil {
		t.Fatal(err)
	}

	fl, err := Discover([]string{dir}, "")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	audit := AuditFleet(fl)
	if audit.OK() {
		t.Fatalf("expected audit to fail")
	}

	codes := make(map[string]bool)
	for _, iss := range audit.Issues {
		codes[iss.Code] = true
	}
	for _, want := range []string{
		"SHIFTED_COLUMNS",
		"DUPLICATE_ID",
		"BROKEN_EVIDENCE_REF",
		"INVALID_STATUS",
		"MALFORMED_JSONL",
		"STRAY_BACKTICKS",
		"DENOMINATOR_MISMATCH",
		"STALE_UPSTREAM_REF",
	} {
		if !codes[want] {
			t.Errorf("expected audit code %q, got codes=%v", want, codes)
		}
	}

	// Test deterministic repair
	rep, err := RepairStatusJSONL(dir, statusPath, filepath.Join(pDir, "PARITY.md"))
	if err != nil {
		t.Fatalf("RepairStatusJSONL: %v", err)
	}
	if rep.DroppedDups != 1 {
		t.Fatalf("expected 1 dropped duplicate, got %d", rep.DroppedDups)
	}
	if rep.FixedRows < 2 {
		t.Fatalf("expected >= 2 fixed rows, got %d", rep.FixedRows)
	}
	for _, r := range rep.Rows {
		if strings.Contains(r.Piglet, "`") {
			t.Errorf("repaired piglet still has backticks: %q", r.Piglet)
		}
	}

	// Test cross-repo gap aggregation by host-api
	gaps := AggregateGaps(fl, "host-api")
	if gaps.TotalGaps == 0 {
		t.Fatalf("expected host-api gap from GAPS.md")
	}
	if gaps.Groups[0].Key != "fe.Theme.Colors" {
		t.Fatalf("expected host-api group fe.Theme.Colors, got %q", gaps.Groups[0].Key)
	}
}

func TestLoadProvenanceUpstreams_RepoRepositoryVersionSHAAndParityDiscovery(t *testing.T) {
	dir := t.TempDir()
	// 1. pig-freehand style: "repository": "microsoft/FreeHand"
	fhDir := filepath.Join(dir, "pig-freehand")
	if err := os.MkdirAll(filepath.Join(fhDir, "piglets", "freehand-minimal", "proof"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fhDir, "piglets", "freehand-minimal", "provenance.json"), []byte(`{
		"upstreams": [{
			"name": "FreeHand",
			"repository": "microsoft/FreeHand",
			"revision": "a60d2bf0c0f1d26d81b2767942be0ee86b394fa9",
			"path": "src/freehand/prompt.md"
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fhDir, "piglets", "freehand-minimal", "proof", "portmap.json"), []byte(`{"entries":[{"id":"fh:1","status":"PORTED"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. piggy style: "repo": "https://github.com/earendil-works/pi" + "version": "1.8.0+41ab8bc45d"
	// + docs/parity/PORT_MAP.md + docs/parity/ported-baseline.txt fallback discovery.
	piggyDir := filepath.Join(dir, "piggy")
	if err := os.MkdirAll(filepath.Join(piggyDir, "docs", "parity"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piggyDir, "provenance.json"), []byte(`{
		"upstreams": [{
			"name": "earendil-works/pi (apps/p4)",
			"repo": "https://github.com/earendil-works/pi",
			"version": "1.8.0+41ab8bc45d",
			"path": "apps/p4"
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piggyDir, "docs", "parity", "PORT_MAP.md"), []byte(`# PORT_MAP
| upstream | piggy | status |
|---|---|---|
| `+"`apps/p4/src/app.ts`"+` | `+"`internal/base/app.go`"+` | ✅ |
| `+"`apps/p4/src/new.ts`"+` | (not started) | ⬜ |
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piggyDir, "docs", "parity", "ported-baseline.txt"), []byte("apps/p4/src/app.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Unpinned version without SHA must stay empty revision.
	unpinnedDir := filepath.Join(dir, "unpinned")
	if err := os.MkdirAll(unpinnedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unpinnedDir, "provenance.json"), []byte(`{
		"upstreams": [{"name": "skins", "repo": "https://github.com/earendil-works/pi", "version": "1.8.0"}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	fl, err := Discover([]string{dir}, "")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	byName := make(map[string]RepoInfo)
	for _, r := range fl.Repos {
		byName[r.Name] = r
	}

	fh := byName["pig-freehand"]
	if len(fh.Upstreams) != 1 || fh.Upstreams[0].URL != "https://github.com/microsoft/FreeHand" || fh.Upstreams[0].Revision != "a60d2bf0c0f1d26d81b2767942be0ee86b394fa9" {
		t.Fatalf("unexpected pig-freehand upstreams: %+v", fh.Upstreams)
	}
	pg := byName["piggy"]
	if len(pg.Upstreams) != 1 || pg.Upstreams[0].URL != "https://github.com/earendil-works/pi" || pg.Upstreams[0].Revision != "41ab8bc45d" {
		t.Fatalf("unexpected piggy upstreams: %+v", pg.Upstreams)
	}
	if len(pg.Piglets) != 1 || pg.Piglets[0].PortMapCount != 2 || pg.Piglets[0].GapBaselineCount != 1 {
		t.Fatalf("unexpected piggy parity discovery: %+v", pg.Piglets)
	}
	if up := byName["unpinned"]; len(up.Upstreams) != 1 || up.Upstreams[0].Revision != "" {
		t.Fatalf("expected unpinned version 1.8.0 to leave Revision empty, got %+v", up.Upstreams)
	}
	if audit := AuditFleet(fl); !audit.OK() {
		t.Fatalf("expected audit OK, got issues: %+v", audit.Issues)
	}
}
