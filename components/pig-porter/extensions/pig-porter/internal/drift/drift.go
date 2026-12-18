// Package drift implements three-way upstream drift comparison across a Piglet
// fleet, supporting multi-upstream repos, monorepo subtrees, offline metadata
// inspection, --upstream-map overrides, and optional git ls-remote fetching.
package drift

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/fleet"
)

// Classification enumerates the three-way upstream drift states.
type Classification string

const (
	ClassOriginalChanged             Classification = "original_changed"
	ClassOriginalChangedPortStillOld Classification = "original_changed_port_still_old"
	ClassPortRegression              Classification = "port_regression"
	ClassBothDiffer                  Classification = "both_differ"
	ClassClean                       Classification = "clean"
	ClassNoUpstream                  Classification = "no_upstream"
	ClassUnpinned                    Classification = "unpinned"
)

// ClassifyThreeWay classifies behavioral diffs from three observable outputs:
// pinned upstream output, target upstream output, and current port output.
func ClassifyThreeWay(pinnedOut, targetOut, portOut string) Classification {
	origChanged := pinnedOut != targetOut
	if !origChanged {
		if portOut == targetOut {
			return ClassClean
		}
		return ClassPortRegression
	}
	if portOut == targetOut {
		return ClassOriginalChanged
	}
	if portOut == pinnedOut {
		return ClassOriginalChangedPortStillOld
	}
	return ClassBothDiffer
}

// TargetSpec defines an explicit target revision/HEAD (and optional behavioral
// fingerprints) for an upstream repository or monorepo subtree.
type TargetSpec struct {
	Name             string `json:"name,omitempty"`
	URL              string `json:"url,omitempty"`
	Subtree          string `json:"subtree,omitempty"`
	TargetRev        string `json:"targetRev"`
	PinnedOutputHash string `json:"pinnedOutputHash,omitempty"`
	TargetOutputHash string `json:"targetOutputHash,omitempty"`
	PortOutputHash   string `json:"portOutputHash,omitempty"`
}

// Options configures CompareDrift.
type Options struct {
	// Fetch enables live `git ls-remote` queries for upstream HEAD revisions.
	Fetch bool
	// FetchTimeout bounds each `git ls-remote` call (defaults to 10s).
	FetchTimeout time.Duration
	// UpstreamMap maps upstream name, URL, or "url#subtree" to a TargetSpec.
	UpstreamMap map[string]TargetSpec
	// Audit optionally provides pre-computed fleet audit findings for port state.
	Audit *fleet.FleetAuditReport
}

// LoadUpstreamMap loads a JSON upstream-map file. Accepts either a JSON object
// mapping key -> TargetSpec or key -> revision string, or an array of TargetSpec.
func LoadUpstreamMap(path string) (map[string]TargetSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read upstream map %q: %w", path, err)
	}
	trimmed := strings.TrimSpace(string(raw))
	out := make(map[string]TargetSpec)
	if strings.HasPrefix(trimmed, "[") {
		var list []TargetSpec
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("parse upstream map array %q: %w", path, err)
		}
		for _, t := range list {
			for _, k := range targetKeys(t) {
				out[k] = t
			}
		}
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("parse upstream map %q: %w", path, err)
	}
	for k, v := range obj {
		var rev string
		if err := json.Unmarshal(v, &rev); err == nil {
			out[k] = TargetSpec{Name: k, TargetRev: strings.TrimSpace(rev)}
			continue
		}
		var spec TargetSpec
		if err := json.Unmarshal(v, &spec); err != nil {
			return nil, fmt.Errorf("parse upstream map entry %q: %w", k, err)
		}
		out[k] = spec
		for _, tk := range targetKeys(spec) {
			if _, exists := out[tk]; !exists {
				out[tk] = spec
			}
		}
	}
	return out, nil
}

func targetKeys(t TargetSpec) []string {
	var keys []string
	if t.URL != "" && t.Subtree != "" {
		keys = append(keys, normalizeURL(t.URL)+"#"+strings.Trim(t.Subtree, "/"))
	}
	if t.URL != "" {
		keys = append(keys, normalizeURL(t.URL))
	}
	if t.Name != "" && t.Subtree != "" {
		keys = append(keys, strings.ToLower(t.Name)+"#"+strings.Trim(t.Subtree, "/"))
	}
	if t.Name != "" {
		keys = append(keys, strings.ToLower(t.Name))
	}
	return keys
}

// Entry records the drift status for one (repo, piglet, upstream) tuple.
type Entry struct {
	Repo           string         `json:"repo"`
	Piglet         string         `json:"piglet,omitempty"`
	UpstreamName   string         `json:"upstreamName,omitempty"`
	UpstreamURL    string         `json:"upstreamUrl,omitempty"`
	Subtree        string         `json:"subtree,omitempty"`
	PinnedRev      string         `json:"pinnedRev,omitempty"`
	TargetRev      string         `json:"targetRev,omitempty"`
	Classification Classification `json:"classification"`
	Reason         string         `json:"reason,omitempty"`
}

// DriftReport summarizes three-way drift across a fleet.
type DriftReport struct {
	Entries []Entry                `json:"entries"`
	Counts  map[Classification]int `json:"counts"`
}

// HasDrift reports whether any entry indicates upstream drift, regression, or unpinned state.
func (r *DriftReport) HasDrift() bool {
	if r == nil {
		return false
	}
	for _, e := range r.Entries {
		switch e.Classification {
		case ClassOriginalChanged, ClassOriginalChangedPortStillOld, ClassPortRegression, ClassBothDiffer, ClassUnpinned:
			return true
		}
	}
	return false
}

// CompareDrift runs three-way drift analysis across every repository in fl.
func CompareDrift(ctx context.Context, fl *fleet.Fleet, opts Options) (*DriftReport, error) {
	if fl == nil {
		return nil, fmt.Errorf("drift: fleet is nil")
	}
	audit := opts.Audit
	if audit == nil {
		audit = fleet.AuditFleet(fl)
	}
	repoHasRegression := make(map[string]bool, len(audit.Repos))
	for _, ra := range audit.Repos {
		if !ra.OK {
			repoHasRegression[ra.Repo] = true
		}
	}

	// Build normalized lookup from UpstreamMap.
	targetLookup := make(map[string]TargetSpec, len(opts.UpstreamMap)*2)
	for k, v := range opts.UpstreamMap {
		targetLookup[k] = v
		targetLookup[strings.ToLower(k)] = v
		targetLookup[normalizeURL(k)] = v
	}

	// Also build fallback index from ports/ports.json if present.
	portsRev := make(map[string]string)
	for _, p := range fl.Ports {
		if p.Upstream.URL != "" && p.Upstream.Commit != "" {
			portsRev[normalizeURL(p.Upstream.URL)] = p.Upstream.Commit
		}
	}

	remoteCache := make(map[string]string)
	timeout := opts.FetchTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	rep := &DriftReport{
		Counts: make(map[Classification]int),
	}

	for _, repo := range fl.Repos {
		if len(repo.Upstreams) == 0 {
			e := Entry{
				Repo:           repo.Name,
				Classification: ClassNoUpstream,
				Reason:         "no upstream provenance or inventory references found",
			}
			rep.Entries = append(rep.Entries, e)
			rep.Counts[e.Classification]++
			continue
		}

		for _, up := range repo.Upstreams {
			e := Entry{
				Repo:         repo.Name,
				UpstreamName: up.Name,
				UpstreamURL:  up.URL,
				Subtree:      up.Path,
				PinnedRev:    strings.TrimSpace(up.Revision),
			}

			if e.PinnedRev == "" {
				e.Classification = ClassUnpinned
				e.Reason = "upstream entry has no pinned revision/commit SHA"
				rep.Entries = append(rep.Entries, e)
				rep.Counts[e.Classification]++
				continue
			}

			// Look up target spec from UpstreamMap (most specific: url#subtree, url, name#subtree, name).
			target, foundTarget := lookupTarget(targetLookup, up)
			if !foundTarget && opts.Fetch && up.URL != "" {
				fetchURL := expandShorthandRepoURL(up.URL)
				normURL := normalizeURL(fetchURL)
				rev, cached := remoteCache[normURL]
				if !cached {
					fetched, err := gitLSRemoteHead(ctx, fetchURL, timeout)
					if err == nil && fetched != "" {
						rev = fetched
						remoteCache[normURL] = rev
					}
				}
				if rev != "" {
					target = TargetSpec{Name: up.Name, URL: up.URL, TargetRev: rev}
					foundTarget = true
				}
			}
			if !foundTarget && up.URL != "" {
				if rev, ok := portsRev[normalizeURL(up.URL)]; ok {
					target = TargetSpec{Name: up.Name, URL: up.URL, TargetRev: rev}
					foundTarget = true
				}
			}

			e.TargetRev = strings.TrimSpace(target.TargetRev)
			hasPortErr := repoHasRegression[repo.Name]

			// If three-way behavioral output hashes are provided, use exact behavioral classification.
			if target.PinnedOutputHash != "" && target.TargetOutputHash != "" && target.PortOutputHash != "" {
				e.Classification = ClassifyThreeWay(target.PinnedOutputHash, target.TargetOutputHash, target.PortOutputHash)
				e.Reason = "classified via three-way behavioral output digests"
			} else if e.TargetRev != "" && !revisionsMatch(e.PinnedRev, e.TargetRev) {
				if hasPortErr {
					e.Classification = ClassBothDiffer
					e.Reason = fmt.Sprintf("upstream moved %s -> %s and port has audit errors", shortSHA(e.PinnedRev), shortSHA(e.TargetRev))
				} else {
					e.Classification = ClassOriginalChangedPortStillOld
					e.Reason = fmt.Sprintf("upstream moved %s -> %s while port remains pinned to %s", shortSHA(e.PinnedRev), shortSHA(e.TargetRev), shortSHA(e.PinnedRev))
				}
			} else if hasPortErr {
				e.Classification = ClassPortRegression
				e.Reason = "upstream unchanged, but port has local audit/evidence errors"
			} else {
				e.Classification = ClassClean
				if e.TargetRev != "" {
					e.Reason = fmt.Sprintf("pinned %s matches target %s", shortSHA(e.PinnedRev), shortSHA(e.TargetRev))
				} else {
					e.Reason = fmt.Sprintf("pinned %s (offline; no newer target supplied)", shortSHA(e.PinnedRev))
				}
			}

			rep.Entries = append(rep.Entries, e)
			rep.Counts[e.Classification]++
		}
	}

	sort.Slice(rep.Entries, func(i, j int) bool {
		if rep.Entries[i].Repo != rep.Entries[j].Repo {
			return rep.Entries[i].Repo < rep.Entries[j].Repo
		}
		return rep.Entries[i].UpstreamName < rep.Entries[j].UpstreamName
	})

	return rep, nil
}

func expandShorthandRepoURL(u string) string {
	trimmed := strings.TrimSpace(u)
	if trimmed != "" && !strings.Contains(trimmed, "://") && strings.Count(trimmed, "/") == 1 {
		owner, _, _ := strings.Cut(trimmed, "/")
		if !strings.Contains(owner, ".") && !strings.ContainsAny(trimmed, " \t") {
			return "https://github.com/" + trimmed
		}
	}
	return trimmed
}

func lookupTarget(m map[string]TargetSpec, up fleet.UpstreamRef) (TargetSpec, bool) {
	candidates := []string{}
	sub := strings.Trim(up.Path, "/")
	urlForms := []string{normalizeURL(up.URL)}
	if expanded := normalizeURL(expandShorthandRepoURL(up.URL)); expanded != "" && expanded != urlForms[0] {
		urlForms = append(urlForms, expanded)
	}
	for _, normURL := range urlForms {
		if normURL == "" {
			continue
		}
		if sub != "" {
			candidates = append(candidates, normURL+"#"+sub)
		}
		candidates = append(candidates, normURL)
	}
	if up.Name != "" && sub != "" {
		candidates = append(candidates, strings.ToLower(up.Name)+"#"+sub)
	}
	if up.Name != "" {
		candidates = append(candidates, strings.ToLower(up.Name))
	}
	for _, k := range candidates {
		if t, ok := m[k]; ok {
			return t, true
		}
	}
	return TargetSpec{}, false
}

func normalizeURL(u string) string {
	u = strings.TrimSpace(strings.ToLower(u))
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimSuffix(u, "/")
	return u
}

func revisionsMatch(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func gitLSRemoteHead(ctx context.Context, url string, timeout time.Duration) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, "git", "ls-remote", url, "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty ls-remote output for %s", url)
	}
	return strings.TrimSpace(fields[0]), nil
}

// FormatMarkdown renders DriftReport as a Markdown table.
func (r *DriftReport) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Fleet Upstream Drift Report\n\n")
	status := "CLEAN"
	if r.HasDrift() {
		status = "DRIFT_DETECTED"
	}
	fmt.Fprintf(&b, "- **Status:** **%s** (%d upstream link(s))\n\n", status, len(r.Entries))
	b.WriteString("| Repo | Upstream | Pinned | Target | Classification | Reason |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, e := range r.Entries {
		upName := e.UpstreamName
		if e.Subtree != "" {
			upName += " (" + e.Subtree + ")"
		}
		if upName == "" {
			upName = "-"
		}
		pinned := shortSHA(e.PinnedRev)
		if pinned == "" {
			pinned = "-"
		}
		target := shortSHA(e.TargetRev)
		if target == "" {
			target = "-"
		}
		reason := strings.ReplaceAll(e.Reason, "|", `\|`)
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | `%s` | %s |\n",
			e.Repo, upName, pinned, target, e.Classification, reason)
	}
	return b.String()
}
