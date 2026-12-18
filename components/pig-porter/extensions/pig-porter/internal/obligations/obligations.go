// Package obligations implements pig-porter's typed behavioral obligation
// model, deterministic SHA-256 family fingerprints, and DECISIONS.md ADR waiver
// verification with stale-fingerprint detection.
package obligations

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Family enumerates the typed behavioral obligation families.
type Family string

const (
	FamilyTool      Family = "tool"
	FamilyCommand   Family = "command"
	FamilyFlag      Family = "flag"
	FamilyEnv       Family = "env"
	FamilyKeybind   Family = "keybind"
	FamilyConfig    Family = "config"
	FamilyErrorPath Family = "error-path"
)

// AllFamilies lists all valid obligation families in canonical order.
var AllFamilies = []Family{
	FamilyTool,
	FamilyCommand,
	FamilyFlag,
	FamilyEnv,
	FamilyKeybind,
	FamilyConfig,
	FamilyErrorPath,
}

// ValidFamily reports whether f is a recognized obligation family.
func ValidFamily(f Family) bool {
	switch f {
	case FamilyTool, FamilyCommand, FamilyFlag, FamilyEnv, FamilyKeybind, FamilyConfig, FamilyErrorPath:
		return true
	default:
		return false
	}
}

// Completeness describes how completely an obligation family was enumerated.
type Completeness string

const (
	CompletenessComplete   Completeness = "complete"
	CompletenessEnumerated Completeness = "enumerated"
	CompletenessPartial    Completeness = "partial"
	CompletenessUnknown    Completeness = "unknown"
	CompletenessNoneFound  Completeness = "none-found"
)

// ValidCompleteness reports whether c is a valid completeness level.
func ValidCompleteness(c Completeness) bool {
	switch c {
	case CompletenessComplete, CompletenessEnumerated, CompletenessPartial, CompletenessUnknown, CompletenessNoneFound:
		return true
	default:
		return false
	}
}

// Obligation represents a single typed behavioral obligation extracted from upstream.
type Obligation struct {
	ID              string       `json:"id"`
	Family          Family       `json:"family"`
	Name            string       `json:"name"`
	Description     string       `json:"description,omitempty"`
	UpstreamRef     string       `json:"upstreamRef,omitempty"`
	Status          string       `json:"status,omitempty"` // ported|partial|missing|host|designed_out|waived
	Completeness    Completeness `json:"completeness,omitempty"`
	UnresolvedSites []string     `json:"unresolvedSites,omitempty"`
	Evidence        []string     `json:"evidence,omitempty"`
	WaiverHeading   string       `json:"waiverHeading,omitempty"`
}

// FamilySummary aggregates all obligations of one Family with its deterministic SHA-256 fingerprint.
type FamilySummary struct {
	Family          Family       `json:"family"`
	Completeness    Completeness `json:"completeness"`
	Count           int          `json:"count"`
	UnresolvedSites []string     `json:"unresolvedSites,omitempty"`
	Fingerprint     string       `json:"fingerprint"`
}

// ComputeFamilyFingerprint returns a deterministic SHA-256 hex digest over all
// obligations belonging to family (sorted by ID, Name, UpstreamRef, Description, UnresolvedSites).
func ComputeFamilyFingerprint(family Family, items []Obligation) string {
	filtered := make([]Obligation, 0, len(items))
	for _, it := range items {
		if it.Family == family {
			filtered = append(filtered, it)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].ID != filtered[j].ID {
			return filtered[i].ID < filtered[j].ID
		}
		if filtered[i].Name != filtered[j].Name {
			return filtered[i].Name < filtered[j].Name
		}
		return filtered[i].UpstreamRef < filtered[j].UpstreamRef
	})

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "family:%s\n", family)
	for _, it := range filtered {
		sites := append([]string(nil), it.UnresolvedSites...)
		sort.Strings(sites)
		_, _ = fmt.Fprintf(h, "id=%s|name=%s|ref=%s|desc=%s|comp=%s|sites=%s\n",
			strings.TrimSpace(it.ID),
			strings.TrimSpace(it.Name),
			strings.TrimSpace(it.UpstreamRef),
			strings.TrimSpace(it.Description),
			strings.TrimSpace(string(it.Completeness)),
			strings.Join(sites, ","),
		)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SummarizeFamilies computes FamilySummary entries for all families present in items.
func SummarizeFamilies(items []Obligation) map[Family]FamilySummary {
	byFam := make(map[Family][]Obligation)
	for _, it := range items {
		byFam[it.Family] = append(byFam[it.Family], it)
	}
	out := make(map[Family]FamilySummary, len(byFam))
	for fam, list := range byFam {
		comp := CompletenessComplete
		var sites []string
		siteSeen := make(map[string]bool)
		for _, it := range list {
			if it.Completeness != "" && completenessRank(it.Completeness) < completenessRank(comp) {
				comp = it.Completeness
			}
			for _, s := range it.UnresolvedSites {
				s = strings.TrimSpace(s)
				if s != "" && !siteSeen[s] {
					siteSeen[s] = true
					sites = append(sites, s)
				}
			}
		}
		sort.Strings(sites)
		out[fam] = FamilySummary{
			Family:          fam,
			Completeness:    comp,
			Count:           len(list),
			UnresolvedSites: sites,
			Fingerprint:     ComputeFamilyFingerprint(fam, list),
		}
	}
	return out
}

func completenessRank(c Completeness) int {
	switch c {
	case CompletenessComplete:
		return 4
	case CompletenessEnumerated:
		return 3
	case CompletenessPartial:
		return 2
	case CompletenessNoneFound:
		return 1
	default:
		return 0
	}
}

// DecisionSection represents a single heading + body section in DECISIONS.md.
type DecisionSection struct {
	Heading     string
	Level       int
	Line        int
	Body        string
	Fingerprint string // optional extracted "Fingerprint: <hex>" metadata
	Family      Family // optional extracted "Family: <family>" metadata
}

var (
	headingRe     = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)
	fingerprintRe = regexp.MustCompile(`(?i)\bfingerprint\s*:\s*` + "`?" + `([0-9a-f]{16,64})` + "`?")
	familyMetaRe  = regexp.MustCompile(`(?i)\bfamily\s*:\s*` + "`?" + `([a-z-]+)` + "`?")
)

// ParseDecisionsMD parses Markdown headings and their non-empty body sections.
func ParseDecisionsMD(content string) []DecisionSection {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var sections []DecisionSection
	var cur *DecisionSection
	var bodyLines []string

	flush := func() {
		if cur == nil {
			return
		}
		body := strings.TrimSpace(strings.Join(bodyLines, "\n"))
		cur.Body = body
		if m := fingerprintRe.FindStringSubmatch(body); len(m) > 1 {
			cur.Fingerprint = strings.ToLower(m[1])
		}
		if m := familyMetaRe.FindStringSubmatch(body); len(m) > 1 {
			cur.Family = Family(strings.ToLower(m[1]))
		}
		sections = append(sections, *cur)
		cur = nil
		bodyLines = nil
	}

	for i, line := range lines {
		if m := headingRe.FindStringSubmatch(line); len(m) == 3 {
			flush()
			cur = &DecisionSection{
				Heading: strings.TrimSpace(m[2]),
				Level:   len(m[1]),
				Line:    i + 1,
			}
			continue
		}
		if cur != nil {
			bodyLines = append(bodyLines, line)
		}
	}
	flush()
	return sections
}

// WaiverViolation describes an invalid, empty, or stale ADR waiver.
type WaiverViolation struct {
	ObligationID string `json:"obligationId,omitempty"`
	Heading      string `json:"heading,omitempty"`
	Code         string `json:"code"` // MISSING_DECISIONS_FILE | MISSING_WAIVER_HEADING | EMPTY_WAIVER_BODY | STALE_FINGERPRINT
	Message      string `json:"message"`
}

// WaiverReport summarizes ADR waiver verification results.
type WaiverReport struct {
	DecisionsFile string            `json:"decisionsFile"`
	Checked       int               `json:"checked"`
	Violations    []WaiverViolation `json:"violations,omitempty"`
}

// OK reports whether all checked waivers passed without violations.
func (r *WaiverReport) OK() bool {
	return r != nil && len(r.Violations) == 0
}

// VerifyWaivers validates every waived obligation against decisionsPath
// (requiring an existing heading and non-empty body) and verifies that any
// fingerprint recorded in DECISIONS.md still matches the current family fingerprint.
func VerifyWaivers(decisionsPath string, items []Obligation, families map[Family]FamilySummary) *WaiverReport {
	rep := &WaiverReport{
		DecisionsFile: decisionsPath,
	}

	var waived []Obligation
	for _, it := range items {
		st := strings.ToLower(strings.TrimSpace(it.Status))
		if it.WaiverHeading != "" || st == "waived" || st == "designed_out" || st == "designed-out" {
			waived = append(waived, it)
		}
	}

	raw, err := os.ReadFile(decisionsPath)
	if err != nil {
		if len(waived) > 0 {
			rep.Violations = append(rep.Violations, WaiverViolation{
				Code:    "MISSING_DECISIONS_FILE",
				Message: fmt.Sprintf("cannot read DECISIONS.md at %q: %v", decisionsPath, err),
			})
		}
		return rep
	}

	sections := ParseDecisionsMD(string(raw))
	byHeading := make(map[string]DecisionSection, len(sections))
	for _, s := range sections {
		byHeading[normalizeHeading(s.Heading)] = s
	}

	// Verify every waived obligation's heading and non-empty body + fingerprint match.
	for _, it := range waived {
		rep.Checked++
		if strings.TrimSpace(it.WaiverHeading) == "" {
			rep.Violations = append(rep.Violations, WaiverViolation{
				ObligationID: it.ID,
				Code:         "MISSING_WAIVER_HEADING",
				Message:      fmt.Sprintf("obligation %q is waived/designed_out but has no waiverHeading", it.ID),
			})
			continue
		}
		sec, ok := byHeading[normalizeHeading(it.WaiverHeading)]
		if !ok {
			rep.Violations = append(rep.Violations, WaiverViolation{
				ObligationID: it.ID,
				Heading:      it.WaiverHeading,
				Code:         "MISSING_WAIVER_HEADING",
				Message:      fmt.Sprintf("waiver heading %q for %q not found in %s", it.WaiverHeading, it.ID, decisionsPath),
			})
			continue
		}
		if strings.TrimSpace(sec.Body) == "" {
			rep.Violations = append(rep.Violations, WaiverViolation{
				ObligationID: it.ID,
				Heading:      sec.Heading,
				Code:         "EMPTY_WAIVER_BODY",
				Message:      fmt.Sprintf("waiver heading %q in %s has an empty body", sec.Heading, decisionsPath),
			})
		}
		if sec.Fingerprint != "" {
			fam := it.Family
			if sec.Family != "" {
				fam = sec.Family
			}
			if fs, ok := families[fam]; ok && fs.Fingerprint != "" {
				if !strings.HasPrefix(fs.Fingerprint, sec.Fingerprint) && fs.Fingerprint != sec.Fingerprint {
					rep.Violations = append(rep.Violations, WaiverViolation{
						ObligationID: it.ID,
						Heading:      sec.Heading,
						Code:         "STALE_FINGERPRINT",
						Message:      fmt.Sprintf("waiver %q records fingerprint %s but current %s family fingerprint is %s", sec.Heading, sec.Fingerprint, fam, fs.Fingerprint),
					})
				}
			}
		}
	}

	// Also check any standalone DECISIONS.md sections declaring both Family and Fingerprint.
	for _, sec := range sections {
		if sec.Fingerprint == "" || sec.Family == "" {
			continue
		}
		fs, ok := families[sec.Family]
		if !ok || fs.Fingerprint == "" {
			continue
		}
		if !strings.HasPrefix(fs.Fingerprint, sec.Fingerprint) && fs.Fingerprint != sec.Fingerprint {
			dup := false
			for _, v := range rep.Violations {
				if v.Code == "STALE_FINGERPRINT" && v.Heading == sec.Heading {
					dup = true
					break
				}
			}
			if !dup {
				rep.Violations = append(rep.Violations, WaiverViolation{
					Heading: sec.Heading,
					Code:    "STALE_FINGERPRINT",
					Message: fmt.Sprintf("decision %q records fingerprint %s but current %s family fingerprint is %s", sec.Heading, sec.Fingerprint, sec.Family, fs.Fingerprint),
				})
			}
		}
	}

	return rep
}

func normalizeHeading(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.Trim(s, "`")
	return strings.Join(strings.Fields(s), " ")
}
