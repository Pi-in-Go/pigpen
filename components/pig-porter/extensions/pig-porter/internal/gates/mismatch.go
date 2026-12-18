package gates

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// Mismatch records the exact first-diff location for a behavioral discrepancy.
type Mismatch struct {
	CaseID   string `json:"caseId,omitempty"`
	Channel  string `json:"channel"` // stdout | stderr | pty | tern | tool | json | file
	Path     string `json:"path"`    // file path, JSON path, or screen region
	Kind     string `json:"kind"`    // text-diff | line-count | missing-key | extra-key | type-mismatch | value-mismatch | array-length | exit-code | missing-file | extra-file
	Line     int    `json:"line"`    // 1-based line number
	Col      int    `json:"col"`     // 1-based column number
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

// MismatchCluster groups structurally equivalent mismatches under a deterministic GroupID.
type MismatchCluster struct {
	GroupID        string     `json:"groupId"`
	Channel        string     `json:"channel"`
	NormalizedPath string     `json:"normalizedPath"`
	Kind           string     `json:"kind"`
	Count          int        `json:"count"`
	Items          []Mismatch `json:"items"`
}

// MismatchGroup is an alias for MismatchCluster for ergonomic report consumption.
type MismatchGroup = MismatchCluster

// LocalizeMismatch finds the first differing (line, col) between expected and actual
// and returns a structured Mismatch (or nil if identical).
func LocalizeMismatch(caseID, channel, path, expected, actual string) *Mismatch {
	expNorm := strings.ReplaceAll(expected, "\r\n", "\n")
	actNorm := strings.ReplaceAll(actual, "\r\n", "\n")
	if expNorm == actNorm {
		return nil
	}

	expLines := strings.Split(expNorm, "\n")
	actLines := strings.Split(actNorm, "\n")

	minLen := len(expLines)
	if len(actLines) < minLen {
		minLen = len(actLines)
	}
	for i := 0; i < minLen; i++ {
		if expLines[i] != actLines[i] {
			col := firstDiffCol(expLines[i], actLines[i])
			return &Mismatch{
				CaseID:   caseID,
				Channel:  channel,
				Path:     path,
				Kind:     "text-diff",
				Line:     i + 1,
				Col:      col,
				Expected: expLines[i],
				Actual:   actLines[i],
			}
		}
	}

	// One output has extra trailing lines.
	kind := "line-count"
	expLine, actLine := "", ""
	if len(expLines) > minLen {
		expLine = expLines[minLen]
	}
	if len(actLines) > minLen {
		actLine = actLines[minLen]
	}
	return &Mismatch{
		CaseID:   caseID,
		Channel:  channel,
		Path:     path,
		Kind:     kind,
		Line:     minLen + 1,
		Col:      1,
		Expected: expLine,
		Actual:   actLine,
	}
}

func firstDiffCol(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	n := len(ra)
	if len(rb) < n {
		n = len(rb)
	}
	for i := 0; i < n; i++ {
		if ra[i] != rb[i] {
			return i + 1
		}
	}
	return n + 1
}

var (
	indexNumRe = regexp.MustCompile(`\[\d+\]`)
	hexRunRe   = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
	tmpDirRe   = regexp.MustCompile(`/(?:private/)?tmp/[^/\s]+`)
)

// NormalizeMismatchPath canonicalizes volatile path segments (array indices,
// temp directories, hex IDs) so equivalent mismatches cluster together.
func NormalizeMismatchPath(p string) string {
	p = strings.TrimSpace(p)
	p = tmpDirRe.ReplaceAllString(p, "/tmp/<TMP>")
	p = indexNumRe.ReplaceAllString(p, "[*]")
	p = hexRunRe.ReplaceAllString(p, "<HEX>")
	return p
}

// ClusterMismatches groups mismatches by (channel, normalizedPath, kind) into
// deterministic SHA-256-derived GroupIDs sorted by GroupID.
func ClusterMismatches(items []Mismatch) []MismatchCluster {
	byKey := make(map[string]*MismatchCluster)
	for _, m := range items {
		normPath := NormalizeMismatchPath(m.Path)
		key := fmt.Sprintf("%s|%s|%s", m.Channel, normPath, m.Kind)
		cl, ok := byKey[key]
		if !ok {
			sum := sha256.Sum256([]byte(key))
			cl = &MismatchCluster{
				GroupID:        "grp-" + hex.EncodeToString(sum[:4]),
				Channel:        m.Channel,
				NormalizedPath: normPath,
				Kind:           m.Kind,
			}
			byKey[key] = cl
		}
		cl.Items = append(cl.Items, m)
		cl.Count++
	}

	out := make([]MismatchCluster, 0, len(byKey))
	for _, cl := range byKey {
		out = append(out, *cl)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].GroupID < out[j].GroupID
	})
	return out
}

// DiffJSON compares two JSON payloads structurally and returns deterministic,
// path-localized Mismatch entries (missing-key, extra-key, type-mismatch,
// array-length, and value-mismatch). If either payload is not valid JSON,
// DiffJSON falls back to LocalizeMismatch on the raw text and returns an error.
func DiffJSON(caseID, channel, rootPath string, expected, actual []byte) ([]Mismatch, error) {
	var expVal, actVal any
	if err := json.Unmarshal(expected, &expVal); err != nil {
		if m := LocalizeMismatch(caseID, channel, rootPath, string(expected), string(actual)); m != nil {
			return []Mismatch{*m}, fmt.Errorf("parse expected JSON at %s: %w", rootPath, err)
		}
		return nil, fmt.Errorf("parse expected JSON at %s: %w", rootPath, err)
	}
	if err := json.Unmarshal(actual, &actVal); err != nil {
		if m := LocalizeMismatch(caseID, channel, rootPath, string(expected), string(actual)); m != nil {
			return []Mismatch{*m}, fmt.Errorf("parse actual JSON at %s: %w", rootPath, err)
		}
		return nil, fmt.Errorf("parse actual JSON at %s: %w", rootPath, err)
	}
	var out []Mismatch
	diffJSONValues(caseID, channel, rootPath, expVal, actVal, &out)
	return out, nil
}

func diffJSONValues(caseID, channel, path string, exp, act any, out *[]Mismatch) {
	if reflect.DeepEqual(exp, act) {
		return
	}
	expType := jsonKind(exp)
	actType := jsonKind(act)
	if expType != actType {
		*out = append(*out, Mismatch{
			CaseID:   caseID,
			Channel:  channel,
			Path:     path,
			Kind:     "type-mismatch",
			Line:     1,
			Col:      1,
			Expected: fmt.Sprintf("%s(%s)", expType, compactJSON(exp)),
			Actual:   fmt.Sprintf("%s(%s)", actType, compactJSON(act)),
		})
		return
	}

	switch e := exp.(type) {
	case map[string]any:
		a := act.(map[string]any)
		keySet := make(map[string]struct{}, len(e)+len(a))
		for k := range e {
			keySet[k] = struct{}{}
		}
		for k := range a {
			keySet[k] = struct{}{}
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			ev, eOK := e[k]
			av, aOK := a[k]
			switch {
			case eOK && !aOK:
				*out = append(*out, Mismatch{
					CaseID:   caseID,
					Channel:  channel,
					Path:     childPath,
					Kind:     "missing-key",
					Line:     1,
					Col:      1,
					Expected: compactJSON(ev),
					Actual:   "<missing>",
				})
			case !eOK && aOK:
				*out = append(*out, Mismatch{
					CaseID:   caseID,
					Channel:  channel,
					Path:     childPath,
					Kind:     "extra-key",
					Line:     1,
					Col:      1,
					Expected: "<absent>",
					Actual:   compactJSON(av),
				})
			default:
				diffJSONValues(caseID, channel, childPath, ev, av, out)
			}
		}

	case []any:
		a := act.([]any)
		if len(e) != len(a) {
			*out = append(*out, Mismatch{
				CaseID:   caseID,
				Channel:  channel,
				Path:     path,
				Kind:     "array-length",
				Line:     1,
				Col:      1,
				Expected: fmt.Sprintf("len=%d", len(e)),
				Actual:   fmt.Sprintf("len=%d", len(a)),
			})
		}
		minLen := len(e)
		if len(a) < minLen {
			minLen = len(a)
		}
		for i := 0; i < minLen; i++ {
			diffJSONValues(caseID, channel, fmt.Sprintf("%s[%d]", path, i), e[i], a[i], out)
		}

	default:
		*out = append(*out, Mismatch{
			CaseID:   caseID,
			Channel:  channel,
			Path:     path,
			Kind:     "value-mismatch",
			Line:     1,
			Col:      1,
			Expected: compactJSON(exp),
			Actual:   compactJSON(act),
		})
	}
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func compactJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(raw)
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}
