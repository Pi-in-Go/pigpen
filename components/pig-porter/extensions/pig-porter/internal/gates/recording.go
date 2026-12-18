package gates

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RecordingCompareOptions captures the per-case comparison strictness recorded
// in recorded-from.json so future verification runs can fail closed on loosening.
type RecordingCompareOptions struct {
	CompareSchemas          bool     `json:"compareSchemas"`
	CompareFiles            bool     `json:"compareFiles"`
	RequireSameTurnCount    bool     `json:"requireSameTurnCount"`
	RequirePortZeroNet      bool     `json:"requirePortZeroNet"`
	IgnoreUpstreamOnlyTools []string `json:"ignoreUpstreamOnlyTools,omitempty"`
	IgnorePortOnlyTools     []string `json:"ignorePortOnlyTools,omitempty"`
	IgnoreSchemaTools       []string `json:"ignoreSchemaTools,omitempty"`
	IgnoreFilePaths         []string `json:"ignoreFilePaths,omitempty"`
}

// RecordingManifest represents a recorded-from.json provenance & integrity manifest.
type RecordingManifest struct {
	SchemaVersion     int                                `json:"schemaVersion"`
	UpstreamName      string                             `json:"upstreamName,omitempty"`
	UpstreamRev       string                             `json:"upstreamRev,omitempty"`
	UpstreamBinSHA256 string                             `json:"upstreamBinSHA256,omitempty"`
	SuiteSHA256       string                             `json:"suiteSHA256,omitempty"`
	Strict            bool                               `json:"strict"`
	CasesCount        int                                `json:"casesCount"`
	CasesHash         string                             `json:"cases_hash"`
	CompareOptions    map[string]RecordingCompareOptions `json:"compareOptions,omitempty"`
	Files             map[string]string                  `json:"files"` // relative path -> sha256 hex
}

// RecordingReport summarizes recording manifest integrity & anti-loosening verification.
type RecordingReport struct {
	ManifestPath string   `json:"manifestPath"`
	Verified     int      `json:"verified"`
	Violations   []string `json:"violations,omitempty"`
}

// OK reports whether the recording manifest passed all integrity and anti-loosening checks.
func (r *RecordingReport) OK() bool {
	return r != nil && len(r.Violations) == 0
}

// ComputeCasesHash returns a deterministic SHA-256 hex digest over sorted case IDs / payloads.
func ComputeCasesHash(caseIDs []string) string {
	sorted := append([]string(nil), caseIDs...)
	sort.Strings(sorted)
	h := sha256.New()
	for _, id := range sorted {
		_, _ = fmt.Fprintln(h, strings.TrimSpace(id))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// VerifyRecordingManifest validates recorded-from.json at manifestPath:
// - Verifies every file SHA-256 listed in Files relative to baseDir (defaults to manifest dir).
// - Verifies CasesHash matches ComputeCasesHash(actualCases) (prefix or exact) when actualCases is non-nil.
// - Enforces anti-loosening against prevManifest (if non-nil): fails if CasesCount decreased,
//   Strict was downgraded from true to false, or CasesHash was emptied.
func VerifyRecordingManifest(manifestPath, baseDir string, actualCases []string, prevManifest *RecordingManifest) (*RecordingReport, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read recording manifest %q: %w", manifestPath, err)
	}
	var m RecordingManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse recording manifest %q: %w", manifestPath, err)
	}
	if baseDir == "" {
		baseDir = filepath.Dir(manifestPath)
	}

	rep := &RecordingReport{
		ManifestPath: manifestPath,
	}

	if strings.TrimSpace(m.CasesHash) == "" {
		rep.Violations = append(rep.Violations, "cases_hash is empty")
	}

	// Verify file SHA-256 digests in deterministic order.
	fileKeys := make([]string, 0, len(m.Files))
	for k := range m.Files {
		fileKeys = append(fileKeys, k)
	}
	sort.Strings(fileKeys)
	for _, rel := range fileKeys {
		want := strings.ToLower(strings.TrimSpace(m.Files[rel]))
		full := filepath.Join(baseDir, filepath.FromSlash(rel))
		data, err := os.ReadFile(full)
		if err != nil {
			rep.Violations = append(rep.Violations, fmt.Sprintf("recorded file %q missing: %v", rel, err))
			continue
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if got != want {
			rep.Violations = append(rep.Violations, fmt.Sprintf("recorded file %q SHA-256 mismatch: want %s, got %s", rel, want, got))
			continue
		}
		rep.Verified++
	}

	// Verify prefix / exact cases_hash if actualCases provided.
	if actualCases != nil {
		actualHash := ComputeCasesHash(actualCases)
		wantHash := strings.ToLower(strings.TrimSpace(m.CasesHash))
		if wantHash != "" && !strings.HasPrefix(actualHash, wantHash) {
			rep.Violations = append(rep.Violations, fmt.Sprintf("cases_hash mismatch: manifest has %q, actual is %q", wantHash, actualHash))
		}
		if m.CasesCount > 0 && len(actualCases) < m.CasesCount {
			rep.Violations = append(rep.Violations, fmt.Sprintf("recorded cases shrunk: manifest expects %d, got %d", m.CasesCount, len(actualCases)))
		}
	}

	// Anti-loosening guard against previous manifest.
	if prevManifest != nil {
		if m.CasesCount < prevManifest.CasesCount {
			rep.Violations = append(rep.Violations, fmt.Sprintf("anti-loosening violation: casesCount decreased %d -> %d", prevManifest.CasesCount, m.CasesCount))
		}
		if prevManifest.Strict && !m.Strict {
			rep.Violations = append(rep.Violations, "anti-loosening violation: strict mode downgraded from true to false")
		}
		if len(m.Files) < len(prevManifest.Files) {
			rep.Violations = append(rep.Violations, fmt.Sprintf("anti-loosening violation: recorded files count decreased %d -> %d", len(prevManifest.Files), len(m.Files)))
		}
		if len(prevManifest.CompareOptions) > 0 {
			rep.Violations = append(rep.Violations, CheckCompareOptionsNotLoosened(prevManifest.CompareOptions, m.CompareOptions)...)
		}
	}

	return rep, nil
}

// LoadRecordingManifest reads and parses recorded-from.json from path.
func LoadRecordingManifest(path string) (*RecordingManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read recording manifest %q: %w", path, err)
	}
	var m RecordingManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse recording manifest %q: %w", path, err)
	}
	return &m, nil
}

// CheckCompareOptionsNotLoosened verifies that current per-case compare options
// did not drop any recorded cases, disable strict comparison flags, or expand
// ignore lists compared to recorded compare options.
func CheckCompareOptionsNotLoosened(recorded, current map[string]RecordingCompareOptions) []string {
	if len(recorded) == 0 {
		return nil
	}
	keys := make([]string, 0, len(recorded))
	for k := range recorded {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var violations []string
	for _, id := range keys {
		rec := recorded[id]
		cur, ok := current[id]
		if !ok {
			violations = append(violations, fmt.Sprintf("anti-loosening violation: recorded case %q deleted from current suite", id))
			continue
		}
		if rec.CompareSchemas && !cur.CompareSchemas {
			violations = append(violations, fmt.Sprintf("anti-loosening violation [%s]: compareSchemas downgraded true -> false", id))
		}
		if rec.CompareFiles && !cur.CompareFiles {
			violations = append(violations, fmt.Sprintf("anti-loosening violation [%s]: compareFiles downgraded true -> false", id))
		}
		if rec.RequireSameTurnCount && !cur.RequireSameTurnCount {
			violations = append(violations, fmt.Sprintf("anti-loosening violation [%s]: requireSameTurnCount downgraded true -> false", id))
		}
		if rec.RequirePortZeroNet && !cur.RequirePortZeroNet {
			violations = append(violations, fmt.Sprintf("anti-loosening violation [%s]: requirePortZeroNet downgraded true -> false", id))
		}
		violations = append(violations, checkIgnoreListNotExpanded(id, "ignoreUpstreamOnlyTools", rec.IgnoreUpstreamOnlyTools, cur.IgnoreUpstreamOnlyTools)...)
		violations = append(violations, checkIgnoreListNotExpanded(id, "ignorePortOnlyTools", rec.IgnorePortOnlyTools, cur.IgnorePortOnlyTools)...)
		violations = append(violations, checkIgnoreListNotExpanded(id, "ignoreSchemaTools", rec.IgnoreSchemaTools, cur.IgnoreSchemaTools)...)
		violations = append(violations, checkIgnoreListNotExpanded(id, "ignoreFilePaths", rec.IgnoreFilePaths, cur.IgnoreFilePaths)...)
	}
	return violations
}

func checkIgnoreListNotExpanded(caseID, field string, recorded, current []string) []string {
	if len(current) == 0 {
		return nil
	}
	recSet := make(map[string]bool, len(recorded))
	for _, s := range recorded {
		recSet[s] = true
	}
	var added []string
	for _, s := range current {
		if !recSet[s] {
			added = append(added, s)
		}
	}
	if len(added) == 0 {
		return nil
	}
	sort.Strings(added)
	return []string{fmt.Sprintf("anti-loosening violation [%s]: %s added new ignore(s): %s", caseID, field, strings.Join(added, ", "))}
}
