// Package planner generates deterministic, deduplicated agent work orders
// from fleet audit, gap, and upstream drift findings.
package planner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/drift"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
)

// WorkOrder is a deterministic, self-contained unit of porting/repair work for an agent.
type WorkOrder struct {
	ID                 string   `json:"id"`
	Repo               string   `json:"repo"`
	Piglet             string   `json:"piglet,omitempty"`
	FeatureID          string   `json:"featureId"`
	Category           string   `json:"category"` // audit-fix | drift-sync | gap-close | host-api
	Priority           string   `json:"priority"` // P0 | P1 | P2
	BaseSHA            string   `json:"baseSha,omitempty"`
	OldUpstreamSHA     string   `json:"oldUpstreamSha,omitempty"`
	TargetUpstreamSHA  string   `json:"targetUpstreamSha,omitempty"`
	UpstreamRange      string   `json:"upstreamRange,omitempty"`
	Summary            string   `json:"summary"`
	AffectedItems      []string `json:"affectedItems,omitempty"`
	FileOwnership      []string `json:"fileOwnership,omitempty"`
	VerifyCommands     []string `json:"verifyCommands,omitempty"`
	AcceptanceCriteria []string `json:"acceptanceCriteria,omitempty"`
}

// Plan holds the complete set of deduplicated work orders.
type Plan struct {
	TotalOrders int         `json:"totalOrders"`
	Orders      []WorkOrder `json:"orders"`
}

// BuildWorkOrders generates deterministic work orders deduplicated by
// (repo, featureID, upstreamRange) from fleet discovery, audit, gaps, and drift reports.
func BuildWorkOrders(fl *fleet.Fleet, audit *fleet.FleetAuditReport, gaps *fleet.GapReport, dr *drift.DriftReport) *Plan {
	if fl == nil {
		return &Plan{}
	}
	if audit == nil {
		audit = fleet.AuditFleet(fl)
	}
	if gaps == nil {
		gaps = fleet.AggregateGaps(fl, "repo")
	}

	repoByName := make(map[string]fleet.RepoInfo, len(fl.Repos))
	baseSHAs := make(map[string]string, len(fl.Repos))
	for _, r := range fl.Repos {
		repoByName[r.Name] = r
		baseSHAs[r.Name] = gitHeadSHA(r.Path)
	}

	seen := make(map[string]bool)
	var orders []WorkOrder

	addOrder := func(wo WorkOrder) {
		dedupKey := fmt.Sprintf("%s|%s|%s", wo.Repo, wo.FeatureID, wo.UpstreamRange)
		if seen[dedupKey] {
			return
		}
		seen[dedupKey] = true
		wo.ID = stableOrderID(wo.Repo, wo.FeatureID, wo.UpstreamRange)
		if wo.BaseSHA == "" {
			wo.BaseSHA = baseSHAs[wo.Repo]
		}
		orders = append(orders, wo)
	}

	// 1. P0 work orders from fleet audit errors (grouped per repo + piglet + error code).
	type auditKey struct {
		repo, piglet, code string
	}
	auditGroups := make(map[auditKey][]fleet.AuditIssue)
	for _, iss := range audit.Issues {
		if iss.Severity != "error" {
			continue
		}
		k := auditKey{repo: iss.Repo, piglet: iss.Piglet, code: iss.Code}
		auditGroups[k] = append(auditGroups[k], iss)
	}
	for k, issues := range auditGroups {
		var affected []string
		files := make(map[string]bool)
		for _, iss := range issues {
			if iss.RowID != "" {
				affected = append(affected, iss.RowID)
			} else if iss.File != "" {
				affected = append(affected, iss.File)
			}
			if iss.File != "" {
				files[iss.File] = true
			}
		}
		sort.Strings(affected)
		ownership := sortedKeys(files)
		featureID := fmt.Sprintf("audit:%s:%s", k.piglet, strings.ToLower(k.code))
		addOrder(WorkOrder{
			Repo:          k.repo,
			Piglet:        k.piglet,
			FeatureID:     featureID,
			Category:      "audit-fix",
			Priority:      "P0",
			Summary:       fmt.Sprintf("Fix %d %s audit error(s) in %s/%s", len(issues), k.code, k.repo, k.piglet),
			AffectedItems: uniqueStrings(affected),
			FileOwnership: ownership,
			VerifyCommands: []string{
				fmt.Sprintf("porter fleet audit --repo %s --format md", repoByName[k.repo].Path),
			},
			AcceptanceCriteria: []string{
				fmt.Sprintf("Zero %s errors in `porter fleet audit` for %s", k.code, k.repo),
				"All STATUS.jsonl rows parse cleanly with valid status and existing evidence paths",
			},
		})
	}

	// 2. P1 work orders from upstream drift.
	if dr != nil {
		for _, e := range dr.Entries {
			switch e.Classification {
			case drift.ClassOriginalChangedPortStillOld, drift.ClassBothDiffer, drift.ClassPortRegression, drift.ClassUnpinned:
				upRange := formatRange(e.PinnedRev, e.TargetRev)
				featureID := "drift:" + strings.ToLower(strings.ReplaceAll(e.UpstreamName, " ", "-"))
				if featureID == "drift:" {
					featureID = "drift:upstream"
				}
				addOrder(WorkOrder{
					Repo:              e.Repo,
					Piglet:            e.Piglet,
					FeatureID:         featureID,
					Category:          "drift-sync",
					Priority:          "P1",
					OldUpstreamSHA:    e.PinnedRev,
					TargetUpstreamSHA: e.TargetRev,
					UpstreamRange:     upRange,
					Summary:           fmt.Sprintf("Reconcile upstream drift (%s) for %s (%s)", e.Classification, e.UpstreamName, upRange),
					AffectedItems:     []string{e.UpstreamName},
					FileOwnership:     []string{"piglets/", "components/"},
					VerifyCommands: []string{
						fmt.Sprintf("porter fleet drift --repo %s --format md", repoByName[e.Repo].Path),
						"GOWORK=off go test -race ./...",
					},
					AcceptanceCriteria: []string{
						fmt.Sprintf("Upstream %s reconciled to %s with clean drift report", e.UpstreamName, shortSHA(e.TargetRev)),
						"All unit tests and parity checks pass",
					},
				})
			}
		}
	}

	// 3. P1/P2 work orders from open parity gaps (grouped per repo + piglet).
	type gapKey struct {
		repo, piglet, category string
	}
	gapGroups := make(map[gapKey][]fleet.GapItem)
	for _, grp := range gaps.Groups {
		for _, it := range grp.Items {
			cat := "gap-close"
			if it.Status == "host" || it.HostAPI != "" {
				cat = "host-api"
			}
			k := gapKey{repo: it.Repo, piglet: it.Piglet, category: cat}
			gapGroups[k] = append(gapGroups[k], it)
		}
	}
	for k, items := range gapGroups {
		var affected []string
		for _, it := range items {
			affected = append(affected, it.ID)
		}
		sort.Strings(affected)
		prio := "P2"
		if k.category == "host-api" {
			prio = "P1"
		}
		featureID := fmt.Sprintf("%s:%s", k.category, k.piglet)
		addOrder(WorkOrder{
			Repo:          k.repo,
			Piglet:        k.piglet,
			FeatureID:     featureID,
			Category:      k.category,
			Priority:      prio,
			Summary:       fmt.Sprintf("Resolve %d open %s item(s) in %s/%s", len(items), k.category, k.repo, k.piglet),
			AffectedItems: uniqueStrings(affected),
			FileOwnership: []string{fmt.Sprintf("piglets/%s/", k.piglet), "components/"},
			VerifyCommands: []string{
				fmt.Sprintf("porter fleet gaps --repo %s --format md", repoByName[k.repo].Path),
				"GOWORK=off go test -race ./...",
			},
			AcceptanceCriteria: []string{
				fmt.Sprintf("Close or document waiver for %d open item(s) in %s/%s", len(items), k.repo, k.piglet),
				"Gap baseline shrinks monotonically",
			},
		})
	}

	sort.Slice(orders, func(i, j int) bool {
		if orders[i].Priority != orders[j].Priority {
			return orders[i].Priority < orders[j].Priority
		}
		if orders[i].Repo != orders[j].Repo {
			return orders[i].Repo < orders[j].Repo
		}
		if orders[i].FeatureID != orders[j].FeatureID {
			return orders[i].FeatureID < orders[j].FeatureID
		}
		return orders[i].ID < orders[j].ID
	})

	return &Plan{
		TotalOrders: len(orders),
		Orders:      orders,
	}
}

func stableOrderID(repo, featureID, upstreamRange string) string {
	sum := sha256.Sum256([]byte(repo + "|" + featureID + "|" + upstreamRange))
	return "wo-" + hex.EncodeToString(sum[:6])
}

func formatRange(oldSHA, newSHA string) string {
	o, n := shortSHA(oldSHA), shortSHA(newSHA)
	if o == "" && n == "" {
		return ""
	}
	if n == "" {
		return o
	}
	if o == "" {
		return ".." + n
	}
	return o + ".." + n
}

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func gitHeadSHA(repoPath string) string {
	if repoPath == "" {
		return ""
	}
	cmd := exec.Command("git", "-C", repoPath, "rev-parse", "--short=12", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// FormatJSON renders Plan as indented JSON.
func (p *Plan) FormatJSON() (string, error) {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

// FormatMarkdown renders Plan as a Markdown document.
func (p *Plan) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Fleet Agent Work Orders\n\n")
	fmt.Fprintf(&b, "- **Total Work Orders:** %d\n\n", p.TotalOrders)
	if len(p.Orders) == 0 {
		b.WriteString("No work orders needed — fleet is clean.\n")
		return b.String()
	}
	b.WriteString("| ID | Priority | Category | Repo | Piglet | Summary |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, o := range p.Orders {
		sum := strings.ReplaceAll(o.Summary, "|", `\|`)
		fmt.Fprintf(&b, "| `%s` | **%s** | `%s` | `%s` | `%s` | %s |\n",
			o.ID, o.Priority, o.Category, o.Repo, o.Piglet, sum)
	}
	return b.String()
}
