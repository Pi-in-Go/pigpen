package fleet

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ValidStatus reports whether s is a valid canonical STATUS.jsonl status value.
func ValidStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ported", "partial", "missing", "host", "designed_out", "designed-out":
		return true
	default:
		return false
	}
}

// AuditIssue describes a single parity ledger or metadata defect found during audit.
type AuditIssue struct {
	Repo     string `json:"repo"`
	Piglet   string `json:"piglet,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	RowID    string `json:"rowId,omitempty"`
	Code     string `json:"code"`
	Severity string `json:"severity"` // error | warn
	Message  string `json:"message"`
}

// RepoAudit summarizes audit findings for one repository.
type RepoAudit struct {
	Repo   string       `json:"repo"`
	Path   string       `json:"path"`
	OK     bool         `json:"ok"`
	Issues []AuditIssue `json:"issues,omitempty"`
}

// FleetAuditReport summarizes audit findings across the entire fleet.
type FleetAuditReport struct {
	Repos      []RepoAudit  `json:"repos"`
	TotalRepos int          `json:"totalRepos"`
	CleanRepos int          `json:"cleanRepos"`
	ErrorCount int          `json:"errorCount"`
	WarnCount  int          `json:"warnCount"`
	Issues     []AuditIssue `json:"issues,omitempty"`
}

// OK reports whether the audit found zero errors.
func (r *FleetAuditReport) OK() bool {
	return r != nil && r.ErrorCount == 0
}

// AuditFleet audits every repository in fl.
func AuditFleet(fl *Fleet) *FleetAuditReport {
	rep := &FleetAuditReport{
		TotalRepos: len(fl.Repos),
	}
	for _, repo := range fl.Repos {
		ra := AuditRepo(repo)
		rep.Repos = append(rep.Repos, ra)
		if ra.OK {
			rep.CleanRepos++
		}
		for _, iss := range ra.Issues {
			rep.Issues = append(rep.Issues, iss)
			if iss.Severity == "error" {
				rep.ErrorCount++
			} else {
				rep.WarnCount++
			}
		}
	}
	return rep
}

// AuditRepo audits all piglets and metadata files in a single repository.
func AuditRepo(repo RepoInfo) RepoAudit {
	ra := RepoAudit{
		Repo: repo.Name,
		Path: repo.Path,
		OK:   true,
	}
	add := func(iss AuditIssue) {
		iss.Repo = repo.Name
		if iss.Severity == "" {
			iss.Severity = "error"
		}
		if iss.Severity == "error" {
			ra.OK = false
		}
		ra.Issues = append(ra.Issues, iss)
	}

	for _, p := range repo.Piglets {
		auditPiglet(repo.Path, p, add)
	}

	return ra
}

func auditPiglet(repoRoot string, p PigletInfo, add func(AuditIssue)) {
	// 1. Audit STATUS.jsonl
	if p.StatusJSONLFile != "" {
		relStatus := relOrBase(repoRoot, p.StatusJSONLFile)
		seenIDs := make(map[string]int)

		for _, row := range p.StatusRows {
			// Check malformed JSON line
			var check map[string]any
			if err := json.Unmarshal([]byte(row.Raw), &check); err != nil {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					Code:     "MALFORMED_JSONL",
					Severity: "error",
					Message:  fmt.Sprintf("invalid JSON on line %d: %v", row.Line, err),
				})
				continue
			}

			if strings.TrimSpace(row.ID) == "" {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					Code:     "MISSING_ID",
					Severity: "error",
					Message:  fmt.Sprintf("line %d missing non-empty id", row.Line),
				})
			} else {
				if prev, dup := seenIDs[row.ID]; dup {
					add(AuditIssue{
						Piglet:   p.Name,
						File:     relStatus,
						Line:     row.Line,
						RowID:    row.ID,
						Code:     "DUPLICATE_ID",
						Severity: "error",
						Message:  fmt.Sprintf("duplicate id %q (first seen on line %d)", row.ID, prev),
					})
				} else {
					seenIDs[row.ID] = row.Line
				}
			}

			// Detect shifted columns (classic naive Markdown '|' split bug)
			if looksLikeShiftedRow(row) {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					RowID:    row.ID,
					Code:     "SHIFTED_COLUMNS",
					Severity: "error",
					Message:  fmt.Sprintf("shifted columns detected (status=%q, piglet=%q, evidence=%q)", row.Status, row.Piglet, row.Evidence),
				})
			} else if !ValidStatus(row.Status) {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					RowID:    row.ID,
					Code:     "INVALID_STATUS",
					Severity: "error",
					Message:  fmt.Sprintf("invalid status %q (expected ported|partial|missing|host|designed_out|designed-out)", row.Status),
				})
			}

			// Detect stray backticks in piglet or evidence fields
			if hasStrayBackticks(row.Piglet) {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					RowID:    row.ID,
					Code:     "STRAY_BACKTICKS",
					Severity: "error",
					Message:  fmt.Sprintf("stray/unbalanced backticks in piglet field: %q", row.Piglet),
				})
			}
			if hasStrayBackticks(row.Evidence) {
				add(AuditIssue{
					Piglet:   p.Name,
					File:     relStatus,
					Line:     row.Line,
					RowID:    row.ID,
					Code:     "STRAY_BACKTICKS",
					Severity: "error",
					Message:  fmt.Sprintf("stray/unbalanced backticks in evidence field: %q", row.Evidence),
				})
			}

			// Check evidence file references on disk (when status is ported/partial and evidence looks like a file path)
			if strings.TrimSpace(row.Evidence) != "" && !looksLikeShiftedRow(row) {
				for _, refPath := range extractEvidenceFilePaths(row.Evidence) {
					if !evidencePathExists(repoRoot, p.Dir, refPath) {
						add(AuditIssue{
							Piglet:   p.Name,
							File:     relStatus,
							Line:     row.Line,
							RowID:    row.ID,
							Code:     "BROKEN_EVIDENCE_REF",
							Severity: "error",
							Message:  fmt.Sprintf("evidence file reference %q does not exist on disk", refPath),
						})
					}
				}
			}
		}
	}

	// 2. Denominator mismatches: STATUS.jsonl vs inventory.json vs portmap.json
	if p.StatusRowCount > 0 && p.InventoryCount > 0 && p.StatusRowCount != p.InventoryCount {
		add(AuditIssue{
			Piglet:   p.Name,
			File:     relOrBase(repoRoot, p.StatusJSONLFile),
			Code:     "DENOMINATOR_MISMATCH",
			Severity: "error",
			Message:  fmt.Sprintf("STATUS.jsonl has %d row(s) but inventory has %d item(s)", p.StatusRowCount, p.InventoryCount),
		})
	}
	if p.PortMapCount > 0 && p.InventoryCount > 0 && p.PortMapCount != p.InventoryCount {
		add(AuditIssue{
			Piglet:   p.Name,
			File:     relOrBase(repoRoot, p.PortMapFile),
			Code:     "DENOMINATOR_MISMATCH",
			Severity: "error",
			Message:  fmt.Sprintf("portmap.json has %d entry(s) but inventory has %d item(s)", p.PortMapCount, p.InventoryCount),
		})
	}
	if p.StatusRowCount > 0 && p.PortMapCount > 0 && p.StatusRowCount != p.PortMapCount {
		add(AuditIssue{
			Piglet:   p.Name,
			File:     relOrBase(repoRoot, p.StatusJSONLFile),
			Code:     "DENOMINATOR_MISMATCH",
			Severity: "error",
			Message:  fmt.Sprintf("STATUS.jsonl has %d row(s) but portmap.json has %d entry(s)", p.StatusRowCount, p.PortMapCount),
		})
	}

	// 3. Stale upstream revision references: GAPS.md vs provenance.json
	if p.GapsMDFile != "" && len(p.Upstreams) > 0 {
		checkStaleGapsRevisions(repoRoot, p, add)
	}

	// 4. Markdown PORT_MAP.md validation (when discovered as fallback portmap)
	if p.PortMapFile != "" && strings.HasSuffix(strings.ToLower(p.PortMapFile), ".md") {
		auditPortMapMarkdown(repoRoot, p, add)
	}
}

func auditPortMapMarkdown(repoRoot string, p PigletInfo, add func(AuditIssue)) {
	raw, err := os.ReadFile(p.PortMapFile)
	if err != nil {
		return
	}
	relPM := relOrBase(repoRoot, p.PortMapFile)
	rows := parsePortMapMarkdownRows(string(raw))
	seen := make(map[string]int, len(rows))
	for _, r := range rows {
		if prev, dup := seen[r.Upstream]; dup {
			add(AuditIssue{
				Piglet:   p.Name,
				File:     relPM,
				Line:     r.Line,
				RowID:    r.Upstream,
				Code:     "DUPLICATE_ID",
				Severity: "error",
				Message:  fmt.Sprintf("duplicate PORT_MAP row %q (first seen on line %d)", r.Upstream, prev),
			})
		} else {
			seen[r.Upstream] = r.Line
		}
		if normalizePortMapMarkdownStatus(r.Status) == "UNKNOWN" {
			add(AuditIssue{
				Piglet:   p.Name,
				File:     relPM,
				Line:     r.Line,
				RowID:    r.Upstream,
				Code:     "INVALID_STATUS",
				Severity: "error",
				Message:  fmt.Sprintf("unknown PORT_MAP status %q for %s", r.Status, r.Upstream),
			})
		}
	}
}

func looksLikeShiftedRow(r StatusRow) bool {
	st := strings.TrimSpace(r.Status)
	if ValidStatus(st) {
		return false
	}
	// Indicators of shifted Markdown table columns:
	// - status contains backslash, slash, backtick, or bracket
	// - piglet field holds a status word like PORTED/PARTIAL/MISSING
	if strings.ContainsAny(st, `/\`+"`[]") {
		return true
	}
	if ValidStatus(strings.TrimSpace(r.Piglet)) {
		return true
	}
	return false
}

func hasStrayBackticks(s string) bool {
	if !strings.Contains(s, "`") {
		return false
	}
	// Odd number of backticks is always stray/unbalanced.
	if strings.Count(s, "`")%2 != 0 {
		return true
	}
	// Also flag leading/trailing unmatched backtick fragments like "foo` (`bar`)"
	if strings.HasPrefix(strings.TrimSpace(s), "`") && !strings.HasSuffix(strings.TrimSpace(s), "`") {
		return true
	}
	return false
}

var nonFileEvidencePrefixes = []string{
	"e2e/", "dropin/", "pty/", "tern/", "diff/", "unit:", "http://", "https://",
}

func extractEvidenceFilePaths(evidence string) []string {
	var paths []string
	// Split on `;` or `,` for multi-reference evidence strings.
	parts := strings.FieldsFunc(evidence, func(r rune) bool {
		return r == ';' || r == ','
	})
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		tok = strings.Trim(tok, "`\"'")
		if tok == "" {
			continue
		}
		// Strip trailing parenthetical notes like "(TestFoo)".
		if idx := strings.Index(tok, " ("); idx > 0 {
			tok = strings.TrimSpace(tok[:idx])
		}
		tok = strings.Trim(tok, "`\"'")
		lower := strings.ToLower(tok)
		skip := false
		for _, pref := range nonFileEvidencePrefixes {
			if strings.HasPrefix(lower, pref) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		// Strip :Symbol or :line suffix (avoid stripping Windows drive letter C:\).
		if idx := strings.Index(tok, ":"); idx > 1 {
			tok = tok[:idx]
		}
		tok = strings.TrimSpace(tok)
		// Only check tokens that look like relative file paths (contain '/' and a file extension).
		if strings.Contains(tok, "/") && !strings.ContainsAny(tok, " \t*?[]") {
			ext := filepath.Ext(tok)
			if ext != "" && len(ext) <= 8 {
				paths = append(paths, tok)
			}
		}
	}
	return paths
}

func evidencePathExists(repoRoot, pigletDir, rel string) bool {
	clean := filepath.FromSlash(rel)
	candidates := []string{
		filepath.Join(repoRoot, clean),
		filepath.Join(pigletDir, clean),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return true
		}
	}
	return false
}

var gitSHARe = regexp.MustCompile(`\b([0-9a-f]{7,40})\b`)
var vgitSHARe = regexp.MustCompile(`\bvgit\.([0-9a-f]{7,40})\b`)

func checkStaleGapsRevisions(repoRoot string, p PigletInfo, add func(AuditIssue)) {
	raw, err := os.ReadFile(p.GapsMDFile)
	if err != nil {
		return
	}
	content := string(raw)

	var pinnedSHAs []string
	for _, u := range p.Upstreams {
		rev := strings.ToLower(strings.TrimSpace(u.Revision))
		if len(rev) >= 7 && isHex(rev) {
			pinnedSHAs = append(pinnedSHAs, rev)
		}
	}
	if len(pinnedSHAs) == 0 {
		return
	}

	// Only inspect header/preamble lines (first 10 lines) where GAPS.md states upstream version/revision.
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	limit := 10
	if len(lines) < limit {
		limit = len(lines)
	}
	preamble := strings.Join(lines[:limit], "\n")

	var foundSHAs []string
	for _, m := range vgitSHARe.FindAllStringSubmatch(preamble, -1) {
		foundSHAs = append(foundSHAs, strings.ToLower(m[1]))
	}
	// Also match explicit commit SHAs in backticks or parens in preamble (length >= 7, at least one a-f and one 0-9 to avoid words/dates).
	for _, m := range gitSHARe.FindAllStringSubmatch(preamble, -1) {
		sha := strings.ToLower(m[1])
		if hasDigitAndHexLetter(sha) {
			foundSHAs = append(foundSHAs, sha)
		}
	}

	seen := make(map[string]bool)
	for _, sha := range foundSHAs {
		if seen[sha] {
			continue
		}
		seen[sha] = true
		matched := false
		for _, pinned := range pinnedSHAs {
			if strings.HasPrefix(pinned, sha) || strings.HasPrefix(sha, pinned) {
				matched = true
				break
			}
		}
		if !matched {
			add(AuditIssue{
				Piglet:   p.Name,
				File:     relOrBase(repoRoot, p.GapsMDFile),
				Code:     "STALE_UPSTREAM_REF",
				Severity: "warn",
				Message:  fmt.Sprintf("GAPS.md references upstream commit %q which does not match pinned provenance revision(s) %v", sha, pinnedSHAs),
			})
		}
	}
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

func hasDigitAndHexLetter(s string) bool {
	hasD, hasL := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasD = true
		} else if c >= 'a' && c <= 'f' {
			hasL = true
		}
	}
	return hasD && hasL
}

func relOrBase(root, path string) string {
	if root == "" {
		return path
	}
	if r, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(r)
	}
	return path
}

// RepairResult describes the outcome of RepairStatusJSONL.
type RepairResult struct {
	Path        string      `json:"path"`
	OriginalCnt int         `json:"originalCount"`
	RepairedCnt int         `json:"repairedCount"`
	FixedRows   int         `json:"fixedRows"`
	DroppedDups int         `json:"droppedDuplicates"`
	Rows        []StatusRow `json:"rows"`
	Content     string      `json:"-"`
}

// RepairStatusJSONL deterministically repairs malformed STATUS.jsonl rows using
// PARITY.md (parsed with ParseMarkdownTables) when available, plus cleaning
// stray backticks, normalizing statuses, and removing duplicate IDs.
func RepairStatusJSONL(repoRoot, statusPath, parityPath string) (*RepairResult, error) {
	origRows := loadStatusRowsRaw(statusPath)
	res := &RepairResult{
		Path:        statusPath,
		OriginalCnt: len(origRows),
	}

	// Build a lookup table from PARITY.md if present.
	type parityRow struct {
		status string
		impl   string
	}
	parityByKey := make(map[string]parityRow)
	var parityOrder []parityRow
	if parityPath != "" && fileExists(parityPath) {
		if raw, err := os.ReadFile(parityPath); err == nil {
			tables := ParseMarkdownTables(string(raw))
			for _, tbl := range tables {
				capIdx, statusIdx, implIdx := findParityColumns(tbl.Headers)
				if statusIdx < 0 {
					continue
				}
				for _, r := range tbl.Rows {
					st := normalizeStatusToken(safeCell(r, statusIdx))
					impl := cleanBackticks(safeCell(r, implIdx))
					capText := safeCell(r, capIdx)
					pr := parityRow{status: st, impl: impl}
					parityOrder = append(parityOrder, pr)
					if capText != "" {
						parityByKey[slugify(capText)] = pr
					}
				}
			}
		}
	}

	seen := make(map[string]bool)
	for i, row := range origRows {
		if strings.TrimSpace(row.ID) == "" {
			continue
		}
		if seen[row.ID] {
			res.DroppedDups++
			continue
		}
		seen[row.ID] = true

		fixed := false
		repaired := StatusRow{
			ID:       strings.TrimSpace(row.ID),
			Status:   strings.TrimSpace(row.Status),
			Piglet:   strings.TrimSpace(row.Piglet),
			Evidence: strings.TrimSpace(row.Evidence),
			Why:      strings.TrimSpace(row.Why),
		}

		// Fix shifted columns using PARITY.md if available, or heuristic unshift.
		if looksLikeShiftedRow(repaired) || !ValidStatus(repaired.Status) {
			if pr, ok := lookupParityRow(repaired.ID, i, parityByKey, parityOrder); ok && ValidStatus(pr.status) {
				repaired.Status = pr.status
				if pr.impl != "" {
					repaired.Piglet = pr.impl
				}
				if parityPath != "" && (repaired.Evidence == "" || looksLikeShiftedRow(row)) {
					repaired.Evidence = relOrBase(repoRoot, parityPath)
				}
				fixed = true
			} else if ValidStatus(repaired.Piglet) {
				repaired.Status = normalizeStatusToken(repaired.Piglet)
				repaired.Piglet = ""
				fixed = true
			} else {
				repaired.Status = normalizeStatusToken(repaired.Status)
				fixed = true
			}
		} else {
			norm := normalizeStatusToken(repaired.Status)
			if norm != repaired.Status {
				repaired.Status = norm
				fixed = true
			}
		}

		cleanedPiglet := cleanBackticks(repaired.Piglet)
		if cleanedPiglet != repaired.Piglet {
			repaired.Piglet = cleanedPiglet
			fixed = true
		}
		cleanedEvidence := cleanBackticks(repaired.Evidence)
		if cleanedEvidence != repaired.Evidence {
			repaired.Evidence = cleanedEvidence
			fixed = true
		}

		if fixed {
			res.FixedRows++
		}
		res.Rows = append(res.Rows, repaired)
	}

	var b strings.Builder
	for _, r := range res.Rows {
		out := struct {
			ID       string `json:"id"`
			Status   string `json:"status"`
			Piglet   string `json:"piglet,omitempty"`
			Evidence string `json:"evidence,omitempty"`
			Why      string `json:"why,omitempty"`
		}{
			ID:       r.ID,
			Status:   r.Status,
			Piglet:   r.Piglet,
			Evidence: r.Evidence,
			Why:      r.Why,
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	res.RepairedCnt = len(res.Rows)
	res.Content = b.String()
	return res, nil
}

func findParityColumns(headers []string) (capIdx, statusIdx, implIdx int) {
	capIdx, statusIdx, implIdx = 0, -1, -1
	for i, h := range headers {
		low := strings.ToLower(strings.TrimSpace(h))
		switch {
		case strings.Contains(low, "status"):
			statusIdx = i
		case strings.Contains(low, "implementation") || strings.Contains(low, "piglet") || strings.Contains(low, "port"):
			if implIdx < 0 {
				implIdx = i
			}
		case strings.Contains(low, "capability") || strings.Contains(low, "feature") || strings.Contains(low, "command") || strings.Contains(low, "surface"):
			capIdx = i
		}
	}
	return capIdx, statusIdx, implIdx
}

func safeCell(row []string, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}

func normalizeStatusToken(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	low = strings.Trim(low, "`*")
	switch {
	case low == "ported" || strings.HasPrefix(low, "ported"):
		return "ported"
	case low == "partial" || strings.HasPrefix(low, "partial"):
		return "partial"
	case low == "missing" || low == "gap" || strings.HasPrefix(low, "missing"):
		return "missing"
	case low == "host" || strings.HasPrefix(low, "host"):
		return "host"
	case low == "designed_out" || low == "designed-out" || strings.HasPrefix(low, "designed"):
		return "designed_out"
	default:
		return low
	}
}

func cleanBackticks(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "`") {
		return s
	}
	// Strip stray backticks cleanly so paths and symbol annotations are plain text.
	return strings.TrimSpace(strings.ReplaceAll(s, "`", ""))
}

func slugify(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func lookupParityRow[T any](id string, idx int, byKey map[string]T, order []T) (T, bool) {
	var zero T
	// Try matching suffix after ':' in id (e.g. "dsh:plan-mode-plan-off")
	key := id
	if _, after, ok := strings.Cut(id, ":"); ok {
		key = after
	}
	if v, ok := byKey[key]; ok {
		return v, true
	}
	for k, v := range byKey {
		if strings.HasPrefix(k, key) || strings.HasPrefix(key, k) {
			return v, true
		}
	}
	if idx >= 0 && idx < len(order) {
		return order[idx], true
	}
	return zero, false
}

// GapItem represents a single open parity gap across the fleet.
type GapItem struct {
	Repo    string `json:"repo"`
	Piglet  string `json:"piglet,omitempty"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	HostAPI string `json:"hostApi,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Source  string `json:"source,omitempty"`
}

// GapGroup holds gaps grouped by a chosen key (repo, status, or host-api).
type GapGroup struct {
	Key   string    `json:"key"`
	Count int       `json:"count"`
	Items []GapItem `json:"items"`
}

// GapReport aggregates open gaps across the fleet.
type GapReport struct {
	GroupBy   string     `json:"groupBy"`
	TotalGaps int        `json:"totalGaps"`
	Groups    []GapGroup `json:"groups"`
}

// AggregateGaps collects open gaps across fl and groups them by repo|status|host-api.
func AggregateGaps(fl *Fleet, groupBy string) *GapReport {
	if groupBy == "" {
		groupBy = "repo"
	}
	groupBy = strings.ToLower(strings.TrimSpace(groupBy))

	var all []GapItem
	seen := make(map[string]bool)
	addGap := func(g GapItem) {
		key := g.Repo + "|" + g.Piglet + "|" + g.ID + "|" + g.HostAPI
		if seen[key] {
			return
		}
		seen[key] = true
		all = append(all, g)
	}

	for _, repo := range fl.Repos {
		for _, p := range repo.Piglets {
			// From STATUS.jsonl
			for _, r := range p.StatusRows {
				st := strings.ToLower(strings.TrimSpace(r.Status))
				if st == "missing" || st == "partial" || st == "gap" || st == "host" {
					addGap(GapItem{
						Repo:    repo.Name,
						Piglet:  p.Name,
						ID:      r.ID,
						Status:  st,
						HostAPI: inferHostAPI(r.Why + " " + r.Evidence + " " + r.Piglet),
						Reason:  firstNonEmpty(r.Why, r.Evidence),
						Source:  "STATUS.jsonl",
					})
				}
			}
			// From portmap.json GAP / HOST entries
			if p.PortMapFile != "" {
				for _, g := range loadPortMapGaps(repo.Name, p.Name, p.PortMapFile) {
					addGap(g)
				}
			}
			// From GAPS.md Core Hooks Needed / Host APIs
			for _, hg := range p.HostAPIGaps {
				addGap(GapItem{
					Repo:    repo.Name,
					Piglet:  p.Name,
					ID:      "host-api:" + hg.API,
					Status:  "host",
					HostAPI: hg.API,
					Reason:  hg.Description,
					Source:  "GAPS.md",
				})
			}
		}
	}

	grouped := make(map[string][]GapItem)
	for _, g := range all {
		var k string
		switch groupBy {
		case "status":
			k = g.Status
		case "host-api":
			if g.HostAPI == "" {
				if g.Status == "host" {
					k = "(unspecified-host-api)"
				} else {
					continue
				}
			} else {
				k = g.HostAPI
			}
		default:
			k = g.Repo
		}
		grouped[k] = append(grouped[k], g)
	}

	keys := make([]string, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rep := &GapReport{
		GroupBy: groupBy,
	}
	for _, k := range keys {
		items := grouped[k]
		sort.Slice(items, func(i, j int) bool {
			if items[i].Repo != items[j].Repo {
				return items[i].Repo < items[j].Repo
			}
			return items[i].ID < items[j].ID
		})
		rep.Groups = append(rep.Groups, GapGroup{
			Key:   k,
			Count: len(items),
			Items: items,
		})
		rep.TotalGaps += len(items)
	}
	return rep
}

func loadPortMapGaps(repoName, pigletName, path string) []GapItem {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if strings.HasSuffix(strings.ToLower(path), ".md") {
		var out []GapItem
		for _, r := range parsePortMapMarkdownRows(string(raw)) {
			norm := normalizePortMapMarkdownStatus(r.Status)
			if norm == "GAP" || norm == "PARTIAL" || norm == "BROKEN" {
				out = append(out, GapItem{
					Repo:   repoName,
					Piglet: pigletName,
					ID:     r.Upstream,
					Status: strings.ToLower(norm),
					Reason: r.GoCell,
					Source: "PORT_MAP.md",
				})
			}
		}
		return out
	}
	var doc struct {
		Entries []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Why    string `json:"why"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []GapItem
	for _, e := range doc.Entries {
		st := strings.ToLower(strings.TrimSpace(e.Status))
		if st == "gap" || st == "missing" || st == "partial" || st == "host" {
			out = append(out, GapItem{
				Repo:    repoName,
				Piglet:  pigletName,
				ID:      e.ID,
				Status:  st,
				HostAPI: inferHostAPI(e.Why),
				Reason:  e.Why,
				Source:  "portmap.json",
			})
		}
	}
	return out
}

func inferHostAPI(text string) string {
	m := hostAPIPattern.FindStringSubmatch(text)
	if len(m) > 1 {
		return m[1]
	}
	for _, pat := range []string{"fe.Theme.Colors", "fe.Footer", "fe.Editor", "ctx.ShowDialog", "ctx.Select", "ctx.ModelRegistry"} {
		if strings.Contains(text, pat) {
			return pat
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// FormatMarkdown renders a concise Markdown table of discovered fleet repos.
func (f *Fleet) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Piglet Fleet Discovery\n\n")
	fmt.Fprintf(&b, "- **Repos:** %d\n", len(f.Repos))
	if f.PortsFile != "" {
		fmt.Fprintf(&b, "- **Ports Registry:** `%s` (%d entries)\n", f.PortsFile, len(f.Ports))
	}
	b.WriteString("\n| Repo | Piglets | Upstreams | SDK | Inventory | PortMap | STATUS.jsonl |\n")
	b.WriteString("| --- | ---: | ---: | --- | ---: | ---: | ---: |\n")
	for _, r := range f.Repos {
		inv, pm, st := 0, 0, 0
		for _, p := range r.Piglets {
			inv += p.InventoryCount
			pm += p.PortMapCount
			st += p.StatusRowCount
		}
		sdk := strings.Join(r.SDKVersions, ", ")
		if sdk == "" {
			sdk = "-"
		}
		fmt.Fprintf(&b, "| `%s` | %d | %d | `%s` | %d | %d | %d |\n",
			r.Name, len(r.Piglets), len(r.Upstreams), sdk, inv, pm, st)
	}
	return b.String()
}

// FormatMarkdown renders the FleetAuditReport in Markdown.
func (r *FleetAuditReport) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Fleet Audit Report\n\n")
	verdict := "PASS"
	if !r.OK() {
		verdict = "FAIL"
	}
	fmt.Fprintf(&b, "- **Verdict:** **%s** (%d/%d repos clean, %d error(s), %d warning(s))\n\n",
		verdict, r.CleanRepos, r.TotalRepos, r.ErrorCount, r.WarnCount)

	b.WriteString("| Repo | Status | Errors | Warnings |\n")
	b.WriteString("| --- | --- | ---: | ---: |\n")
	for _, ra := range r.Repos {
		errs, warns := 0, 0
		for _, iss := range ra.Issues {
			if iss.Severity == "error" {
				errs++
			} else {
				warns++
			}
		}
		st := "CLEAN"
		if !ra.OK {
			st = "FAIL"
		} else if warns > 0 {
			st = "WARN"
		}
		fmt.Fprintf(&b, "| `%s` | **%s** | %d | %d |\n", ra.Repo, st, errs, warns)
	}

	if len(r.Issues) > 0 {
		b.WriteString("\n## Issues\n\n")
		b.WriteString("| Repo | Piglet | Code | Severity | Location | Message |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
		for _, iss := range r.Issues {
			loc := iss.File
			if iss.Line > 0 {
				loc = fmt.Sprintf("%s:%d", iss.File, iss.Line)
			}
			msg := strings.ReplaceAll(iss.Message, "|", `\|`)
			msg = strings.ReplaceAll(msg, "\n", " ")
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %s | `%s` | %s |\n",
				iss.Repo, iss.Piglet, iss.Code, iss.Severity, loc, msg)
		}
	}
	return b.String()
}

// FormatMarkdown renders the GapReport in Markdown.
func (r *GapReport) FormatMarkdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Fleet Gaps (grouped by `%s`)\n\n", r.GroupBy)
	fmt.Fprintf(&b, "- **Total Gaps:** %d across %d group(s)\n\n", r.TotalGaps, len(r.Groups))
	if len(r.Groups) == 0 {
		b.WriteString("No open gaps found.\n")
		return b.String()
	}
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "## `%s` (%d)\n\n", g.Key, g.Count)
		b.WriteString("| Repo | Piglet | ID | Status | Source | Reason |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
		for _, it := range g.Items {
			reason := strings.ReplaceAll(it.Reason, "|", `\|`)
			reason = strings.ReplaceAll(reason, "\n", " ")
			if len(reason) > 140 {
				reason = reason[:137] + "..."
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | `%s` | %s |\n",
				it.Repo, it.Piglet, it.ID, it.Status, it.Source, reason)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
