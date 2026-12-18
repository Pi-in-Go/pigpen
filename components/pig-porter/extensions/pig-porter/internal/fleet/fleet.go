package fleet

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// UpstreamRef captures an upstream dependency or source pinned by a Piglet repo.
type UpstreamRef struct {
	Name     string `json:"name"`
	URL      string `json:"url,omitempty"`
	Revision string `json:"revision,omitempty"`
	Version  string `json:"version,omitempty"`
	License  string `json:"license,omitempty"`
	Path     string `json:"path,omitempty"`
	Source   string `json:"source,omitempty"` // provenance.json | inventory.json | ports.json
}

// StatusRow represents a single row in a STATUS.jsonl parity ledger.
type StatusRow struct {
	Line     int    `json:"line,omitempty"`
	ID       string `json:"id"`
	Status   string `json:"status"`
	Piglet   string `json:"piglet,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Why      string `json:"why,omitempty"`
	Raw      string `json:"-"`
}

// HostAPIGap represents a host SDK / PiG core hook gap extracted from GAPS.md or status entries.
type HostAPIGap struct {
	Repo        string `json:"repo"`
	Piglet      string `json:"piglet,omitempty"`
	API         string `json:"api"`
	Description string `json:"description"`
	SourceFile  string `json:"sourceFile,omitempty"`
}

// PortRegistryEntry represents one entry in ports/ports.json.
type PortRegistryEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind,omitempty"`
	Status        string   `json:"status,omitempty"`
	TargetPackage string   `json:"targetPackage,omitempty"`
	OtherTargets  []string `json:"otherTargets,omitempty"`
	Upstream      struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		Commit string `json:"commit"`
		Path   string `json:"path"`
	} `json:"upstream"`
}

// PigletInfo holds all discovered parity artifacts for one piglet inside a repo.
type PigletInfo struct {
	Name                   string         `json:"name"`
	Dir                    string         `json:"dir"`
	ProvenanceFile         string         `json:"provenanceFile,omitempty"`
	PortMapFile            string         `json:"portMapFile,omitempty"`
	InventoryFile          string         `json:"inventoryFile,omitempty"`
	InventoryJSONLFile     string         `json:"inventoryJsonlFile,omitempty"`
	UpstreamInventoryJSONL string         `json:"upstreamInventoryJsonlFile,omitempty"`
	StatusJSONLFile        string         `json:"statusJsonlFile,omitempty"`
	ParityMDFile           string         `json:"parityMdFile,omitempty"`
	GapsMDFile             string         `json:"gapsMdFile,omitempty"`
	GapBaselineFile        string         `json:"gapBaselineFile,omitempty"`
	DecisionsMDFile        string         `json:"decisionsMdFile,omitempty"`
	Upstreams              []UpstreamRef  `json:"upstreams,omitempty"`
	InventoryCount         int            `json:"inventoryCount"`
	PortMapCount           int            `json:"portMapCount"`
	PortMapCounts          map[string]int `json:"portMapCounts,omitempty"`
	StatusRowCount         int            `json:"statusRowCount"`
	GapBaselineCount       int            `json:"gapBaselineCount"`
	StatusRows             []StatusRow    `json:"-"`
	HostAPIGaps            []HostAPIGap   `json:"hostApiGaps,omitempty"`
}

// RepoInfo holds all discovered metadata and piglets for a repository.
type RepoInfo struct {
	Name        string        `json:"name"`
	Path        string        `json:"path"`
	GoModFiles  []string      `json:"goModFiles,omitempty"`
	SDKVersions []string      `json:"sdkVersions,omitempty"`
	Workflows   []string      `json:"workflows,omitempty"`
	Upstreams   []UpstreamRef `json:"upstreams,omitempty"`
	Piglets     []PigletInfo  `json:"piglets,omitempty"`
}

// Fleet is the top-level discovered fleet inventory.
type Fleet struct {
	Roots     []string            `json:"roots"`
	PortsFile string              `json:"portsFile,omitempty"`
	Ports     []PortRegistryEntry `json:"ports,omitempty"`
	Repos     []RepoInfo          `json:"repos"`
}

// Discover scans roots (and optional portsFile) to build a Fleet inventory.
// Each root may be either a single repository directory or a parent directory
// containing multiple repositories.
func Discover(roots []string, portsFile string) (*Fleet, error) {
	if len(roots) == 0 {
		return nil, fmt.Errorf("fleet discover: at least one root directory is required")
	}

	fl := &Fleet{
		Roots: append([]string(nil), roots...),
	}

	seenRepos := make(map[string]bool)
	var repoDirs []string

	for _, r := range roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			return nil, fmt.Errorf("resolve root %q: %w", r, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("stat root %q: %w", r, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("root %q is not a directory", r)
		}

		if looksLikeRepo(abs) {
			if !seenRepos[abs] {
				seenRepos[abs] = true
				repoDirs = append(repoDirs, abs)
			}
			continue
		}

		entries, err := os.ReadDir(abs)
		if err != nil {
			return nil, fmt.Errorf("read root %q: %w", r, err)
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			cand := filepath.Join(abs, e.Name())
			if looksLikeRepo(cand) && !seenRepos[cand] {
				seenRepos[cand] = true
				repoDirs = append(repoDirs, cand)
			}
		}
	}

	sort.Strings(repoDirs)

	// Auto-discover ports/ports.json if not explicitly supplied.
	if strings.TrimSpace(portsFile) == "" {
		for _, dir := range repoDirs {
			cand := filepath.Join(dir, "ports", "ports.json")
			if fileExists(cand) {
				portsFile = cand
				break
			}
		}
	}
	if strings.TrimSpace(portsFile) != "" {
		fl.PortsFile = portsFile
		if entries, err := loadPortsJSON(portsFile); err == nil {
			fl.Ports = entries
		}
	}

	for _, dir := range repoDirs {
		ri, err := discoverRepo(dir)
		if err != nil {
			return nil, err
		}
		fl.Repos = append(fl.Repos, ri)
	}

	return fl, nil
}

func looksLikeRepo(dir string) bool {
	for _, marker := range []string{".git", "piglets", "components", "provenance.json", "portmap.json", "go.mod"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
}

func discoverRepo(repoDir string) (RepoInfo, error) {
	ri := RepoInfo{
		Name: filepath.Base(repoDir),
		Path: repoDir,
	}

	// Scan .github/workflows/*.yml|*.yaml
	wfDir := filepath.Join(repoDir, ".github", "workflows")
	if entries, err := os.ReadDir(wfDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext == ".yml" || ext == ".yaml" {
				ri.Workflows = append(ri.Workflows, filepath.ToSlash(filepath.Join(".github", "workflows", e.Name())))
			}
		}
		sort.Strings(ri.Workflows)
	}

	// Find go.mod files (depth <= 4) and extract PiG SDK versions.
	sdkSeen := make(map[string]bool)
	_ = filepath.WalkDir(repoDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == ".devenv" {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(repoDir, path)
			if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 4 {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			rel, _ := filepath.Rel(repoDir, path)
			ri.GoModFiles = append(ri.GoModFiles, filepath.ToSlash(rel))
			if ver := parseSDKVersionFromGoMod(path); ver != "" && !sdkSeen[ver] {
				sdkSeen[ver] = true
				ri.SDKVersions = append(ri.SDKVersions, ver)
			}
		}
		return nil
	})
	sort.Strings(ri.GoModFiles)
	sort.Strings(ri.SDKVersions)

	// Discover piglets under piglets/<name>/.
	pigletsDir := filepath.Join(repoDir, "piglets")
	if entries, err := os.ReadDir(pigletsDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			pDir := filepath.Join(pigletsDir, e.Name())
			pi := discoverPiglet(ri.Name, e.Name(), pDir)
			if pi.hasAnyArtifact() {
				ri.Piglets = append(ri.Piglets, pi)
			}
		}
	}

	// If no piglets/ subdir had artifacts, check repo root itself as a single piglet.
	if len(ri.Piglets) == 0 {
		pi := discoverPiglet(ri.Name, ri.Name, repoDir)
		if pi.hasAnyArtifact() {
			ri.Piglets = append(ri.Piglets, pi)
		}
	}

	// Also collect component-level provenance.json upstreams if repo has none yet.
	upSeen := make(map[string]bool)
	addUpstream := func(u UpstreamRef) {
		key := u.Name + "|" + u.URL + "|" + u.Revision
		if key == "||" || upSeen[key] {
			return
		}
		upSeen[key] = true
		ri.Upstreams = append(ri.Upstreams, u)
	}
	for _, p := range ri.Piglets {
		for _, u := range p.Upstreams {
			addUpstream(u)
		}
	}
	compDir := filepath.Join(repoDir, "components")
	if entries, err := os.ReadDir(compDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			prov := filepath.Join(compDir, e.Name(), "provenance.json")
			if fileExists(prov) {
				for _, u := range loadProvenanceUpstreams(prov) {
					addUpstream(u)
				}
			}
		}
	}

	return ri, nil
}

func (p PigletInfo) hasAnyArtifact() bool {
	return p.ProvenanceFile != "" || p.PortMapFile != "" || p.InventoryFile != "" ||
		p.InventoryJSONLFile != "" || p.UpstreamInventoryJSONL != "" ||
		p.StatusJSONLFile != "" || p.ParityMDFile != "" || p.GapsMDFile != ""
}

func discoverPiglet(repoName, pigletName, pDir string) PigletInfo {
	pi := PigletInfo{
		Name: pigletName,
		Dir:  pDir,
	}

	findFirst := func(candidates ...string) string {
		for _, c := range candidates {
			full := filepath.Join(pDir, c)
			if fileExists(full) {
				return full
			}
		}
		return ""
	}

	pi.ProvenanceFile = findFirst("provenance.json")
	pi.PortMapFile = findFirst("proof/portmap.json", "portmap.json", "docs/parity/PORT_MAP.md")
	pi.InventoryFile = findFirst("proof/inventory.json", "inventory.json")
	pi.InventoryJSONLFile = findFirst("proof/inventory.jsonl", "inventory.jsonl")
	pi.UpstreamInventoryJSONL = findFirst("proof/upstream-inventory.jsonl", "upstream-inventory.jsonl")
	pi.StatusJSONLFile = findFirst("proof/STATUS.jsonl", "STATUS.jsonl")
	pi.ParityMDFile = findFirst("PARITY.md", "proof/PARITY.md")
	pi.GapsMDFile = findFirst("proof/GAPS.md", "GAPS.md")
	pi.GapBaselineFile = findFirst("proof/gap-baseline.txt", "gap-baseline.txt", "docs/parity/ported-baseline.txt", "docs/parity/gap-baseline.txt")
	pi.DecisionsMDFile = findFirst("DECISIONS.md", "proof/DECISIONS.md")

	if pi.ProvenanceFile != "" {
		pi.Upstreams = append(pi.Upstreams, loadProvenanceUpstreams(pi.ProvenanceFile)...)
	}
	if pi.InventoryFile != "" {
		cnt, up := loadInventorySummary(pi.InventoryFile)
		pi.InventoryCount = cnt
		if up != nil && !hasUpstream(pi.Upstreams, *up) {
			pi.Upstreams = append(pi.Upstreams, *up)
		}
	}
	if pi.InventoryCount == 0 && pi.InventoryJSONLFile != "" {
		pi.InventoryCount = countNonEmptyLines(pi.InventoryJSONLFile)
	}
	if pi.InventoryCount == 0 && pi.UpstreamInventoryJSONL != "" {
		pi.InventoryCount = countNonEmptyLines(pi.UpstreamInventoryJSONL)
	}
	if pi.PortMapFile != "" {
		cnt, counts := loadPortMapSummary(pi.PortMapFile)
		pi.PortMapCount = cnt
		pi.PortMapCounts = counts
	}
	if pi.StatusJSONLFile != "" {
		rows := loadStatusRowsRaw(pi.StatusJSONLFile)
		pi.StatusRows = rows
		pi.StatusRowCount = len(rows)
	}
	if pi.GapBaselineFile != "" {
		pi.GapBaselineCount = countBaselineLines(pi.GapBaselineFile)
	}
	if pi.GapsMDFile != "" {
		pi.HostAPIGaps = parseGapsMDHostAPIs(repoName, pigletName, pi.GapsMDFile)
	}

	return pi
}

func hasUpstream(list []UpstreamRef, u UpstreamRef) bool {
	for _, x := range list {
		if (x.URL != "" && x.URL == u.URL) || (x.Name != "" && strings.EqualFold(x.Name, u.Name) && x.Revision == u.Revision) {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func parseSDKVersionFromGoMod(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "PiG/extensions/sdk") {
			fields := strings.Fields(line)
			for i, f := range fields {
				if strings.Contains(f, "PiG/extensions/sdk") && i+1 < len(fields) {
					return fields[i+1]
				}
			}
		}
	}
	return ""
}

type provenanceEntry struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	Repo       string `json:"repo"`
	Repository string `json:"repository"`
	Revision   string `json:"revision"`
	Commit     string `json:"commit"`
	Version    string `json:"version"`
	License    string `json:"license"`
	Path       string `json:"path"`
	Directory  string `json:"directory"`
}

var (
	fullHexSHARe     = regexp.MustCompile(`\b([0-9a-fA-F]{40})\b`)
	versionPlusSHARe = regexp.MustCompile(`\+([0-9a-fA-F]{7,40})\b`)
	ownerRepoRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func normalizeProvenanceURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "://") && ownerRepoRe.MatchString(u) {
		owner, _, _ := strings.Cut(u, "/")
		if !strings.Contains(owner, ".") {
			return "https://github.com/" + u
		}
	}
	return u
}

func extractProvenanceRevision(rev, commit, version string) string {
	if s := strings.TrimSpace(rev); s != "" {
		return s
	}
	if s := strings.TrimSpace(commit); s != "" {
		return s
	}
	v := strings.TrimSpace(version)
	if v == "" {
		return ""
	}
	if m := fullHexSHARe.FindStringSubmatch(v); m != nil {
		return strings.ToLower(m[1])
	}
	if m := versionPlusSHARe.FindStringSubmatch(v); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

func loadProvenanceUpstreams(path string) []UpstreamRef {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Upstreams    []provenanceEntry `json:"upstreams"`
		Dependencies []provenanceEntry `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []UpstreamRef
	appendEntries := func(entries []provenanceEntry) {
		for _, u := range entries {
			url := normalizeProvenanceURL(firstNonEmpty(u.URL, u.Repo, u.Repository))
			rev := extractProvenanceRevision(u.Revision, u.Commit, u.Version)
			sub := firstNonEmpty(u.Path, u.Directory)
			if u.Name == "" && url == "" {
				continue
			}
			out = append(out, UpstreamRef{
				Name:     u.Name,
				URL:      url,
				Revision: rev,
				Version:  u.Version,
				License:  u.License,
				Path:     sub,
				Source:   "provenance.json",
			})
		}
	}
	appendEntries(doc.Upstreams)
	appendEntries(doc.Dependencies)
	return out
}

func loadInventorySummary(path string) (int, *UpstreamRef) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, nil
	}
	var doc struct {
		Upstream struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			RepoURL string `json:"repoUrl"`
			Commit  string `json:"commit"`
		} `json:"upstream"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, nil
	}
	var up *UpstreamRef
	if doc.Upstream.Name != "" || doc.Upstream.RepoURL != "" || doc.Upstream.Commit != "" {
		up = &UpstreamRef{
			Name:     doc.Upstream.Name,
			URL:      doc.Upstream.RepoURL,
			Revision: doc.Upstream.Commit,
			Version:  doc.Upstream.Version,
			Source:   "inventory.json",
		}
	}
	return len(doc.Items), up
}

type portMapMarkdownRow struct {
	Line     int
	Upstream string
	GoCell   string
	Status   string
}

func parsePortMapMarkdownRows(content string) []portMapMarkdownRow {
	var rows []portMapMarkdownRow
	for idx, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := SplitMarkdownRow(line)
		if len(cells) < 3 {
			continue
		}
		up := strings.TrimSpace(cells[0])
		if !strings.HasPrefix(up, "`") || !strings.HasSuffix(up, "`") {
			continue
		}
		up = strings.Trim(up, "`")
		if !strings.HasPrefix(up, "packages/") && !strings.HasPrefix(up, "apps/") {
			continue
		}
		rows = append(rows, portMapMarkdownRow{
			Line:     idx + 1,
			Upstream: up,
			GoCell:   strings.TrimSpace(cells[1]),
			Status:   strings.TrimSpace(cells[len(cells)-1]),
		})
	}
	return rows
}

func normalizePortMapMarkdownStatus(status string) string {
	fields := strings.Fields(status)
	tok := status
	if len(fields) > 0 {
		tok = fields[0]
	}
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "✅", "ported":
		return "PORTED"
	case "🟡", "partial":
		return "PARTIAL"
	case "⬜", "missing", "gap":
		return "GAP"
	case "🔴", "broken":
		return "BROKEN"
	case "⏸", "deferred":
		return "DEFERRED"
	case "n/a", "host":
		return "NA"
	default:
		return "UNKNOWN"
	}
}

func loadPortMapSummary(path string) (int, map[string]int) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, nil
	}
	if strings.HasSuffix(strings.ToLower(path), ".md") {
		rows := parsePortMapMarkdownRows(string(raw))
		counts := make(map[string]int)
		for _, r := range rows {
			counts[normalizePortMapMarkdownStatus(r.Status)]++
		}
		return len(rows), counts
	}
	var doc struct {
		Entries []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, nil
	}
	counts := make(map[string]int)
	for _, e := range doc.Entries {
		st := strings.ToUpper(strings.TrimSpace(e.Status))
		if st == "" {
			st = "UNKNOWN"
		}
		counts[st]++
	}
	return len(doc.Entries), counts
}

func loadPortsJSON(path string) ([]PortRegistryEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Ports []PortRegistryEntry `json:"ports"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Ports, nil
}

func countNonEmptyLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	n := 0
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			n++
		}
	}
	return n
}

func countBaselineLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n++
	}
	return n
}

func loadStatusRowsRaw(path string) []StatusRow {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var rows []StatusRow
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r StatusRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			r = StatusRow{Line: lineNo, Raw: line}
		} else {
			r.Line = lineNo
			r.Raw = line
		}
		rows = append(rows, r)
	}
	return rows
}

var hostAPIPattern = regexp.MustCompile("`(fe\\.[A-Za-z0-9_.]+|ctx\\.[A-Za-z0-9_.()]+|sdk\\.[A-Za-z0-9_.]+|extensions/sdk/[A-Za-z0-9_./]+)`")

func parseGapsMDHostAPIs(repoName, pigletName, gapsPath string) []HostAPIGap {
	raw, err := os.ReadFile(gapsPath)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inCoreHooks := false
	var gaps []HostAPIGap

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "##") {
			lower := strings.ToLower(trim)
			inCoreHooks = strings.Contains(lower, "core hook") ||
				strings.Contains(lower, "host api") ||
				strings.Contains(lower, "sdk")
			continue
		}
		if !inCoreHooks || trim == "" {
			continue
		}
		lower := strings.ToLower(trim)
		// Skip already-adopted summary items.
		if strings.Contains(lower, "**adopted:**") || strings.HasPrefix(lower, "1. **adopted") {
			continue
		}
		if strings.Contains(lower, "remaining") || strings.Contains(lower, "**api:**") || strings.Contains(lower, "needed") || strings.HasPrefix(trim, "- ") || (len(trim) > 2 && trim[0] >= '1' && trim[0] <= '9' && trim[1] == '.') {
			matches := hostAPIPattern.FindAllStringSubmatch(trim, -1)
			if len(matches) > 0 {
				api := matches[0][1]
				gaps = append(gaps, HostAPIGap{
					Repo:        repoName,
					Piglet:      pigletName,
					API:         api,
					Description: trim,
					SourceFile:  gapsPath,
				})
			}
		}
	}
	return gaps
}
