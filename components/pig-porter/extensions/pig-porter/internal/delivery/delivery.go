// Package delivery enforces a 32 KiB result budget on large tool responses,
// persisting oversized payloads on disk and exposing RFC 6901 JSON Pointer,
// match filtering, and offset/limit slicing via BudgetManager.Query.
//
// Adapted from go-anything's internal/delivery/delivery.go.
package delivery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DefaultMaxBytes is the 32 KiB delivery budget threshold.
const DefaultMaxBytes = 32 * 1024

// BudgetManager stores oversized payloads in a cache directory and returns
// compact budgeted summaries with a resultId for paged/pointer retrieval.
type BudgetManager struct {
	dir      string
	maxBytes int
}

// BudgetedResult represents the outcome of applying the delivery budget to a payload.
type BudgetedResult struct {
	Truncated  bool   `json:"truncated"`
	ResultID   string `json:"resultId,omitempty"`
	TotalBytes int    `json:"totalBytes"`
	MaxBytes   int    `json:"maxBytes,omitempty"`
	Preview    string `json:"preview,omitempty"`
	Hint       string `json:"hint,omitempty"`
	Payload    string `json:"-"`
}

// NewBudgetManager creates a BudgetManager rooted at dir (defaults to
// os.TempDir()/pig-porter-delivery) with maxBytes threshold (defaults to DefaultMaxBytes).
func NewBudgetManager(dir string, maxBytes int) *BudgetManager {
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(os.TempDir(), "pig-porter-delivery")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	return &BudgetManager{
		dir:      dir,
		maxBytes: maxBytes,
	}
}

// DefaultManager returns a BudgetManager using the default temp directory and 32 KiB limit.
func DefaultManager() *BudgetManager {
	return NewBudgetManager("", DefaultMaxBytes)
}

// Dir returns the storage directory used by this BudgetManager.
func (m *BudgetManager) Dir() string {
	return m.dir
}

// MaxBytes returns the configured byte threshold.
func (m *BudgetManager) MaxBytes() int {
	return m.maxBytes
}

// Budget checks payload against maxBytes. If len(payload) <= maxBytes, it returns
// the raw payload unchanged. Otherwise it persists the full payload under resultID
// and returns a compact JSON summary with truncated=true and a porter_result hint.
func (m *BudgetManager) Budget(resultID, payload string) BudgetedResult {
	total := len(payload)
	if total <= m.maxBytes {
		return BudgetedResult{
			Truncated:  false,
			ResultID:   resultID,
			TotalBytes: total,
			MaxBytes:   m.maxBytes,
			Payload:    payload,
		}
	}

	id := normalizeResultID(resultID, payload)
	if err := m.store(id, payload); err != nil {
		// Fall back to a bounded error summary if storage fails, never overflowing budget.
		previewCap := min(512, max(64, m.maxBytes/4))
		res := BudgetedResult{
			Truncated:  true,
			ResultID:   id,
			TotalBytes: total,
			MaxBytes:   m.maxBytes,
			Preview:    utf8Preview(payload, previewCap),
			Hint:       fmt.Sprintf("Result exceeded %d byte delivery budget and could not be persisted (%v).", m.maxBytes, err),
		}
		res.Payload = marshalBudgetSummary(res)
		return res
	}

	previewCap := min(2048, max(64, m.maxBytes/3))
	hint := fmt.Sprintf("Result exceeded %d byte delivery budget (%d bytes total). Inspect full content with porter_result(resultId=%q) using jsonPointer, match, offset, or limit.", m.maxBytes, total, id)

	res := BudgetedResult{
		Truncated:  true,
		ResultID:   id,
		TotalBytes: total,
		MaxBytes:   m.maxBytes,
		Preview:    utf8Preview(payload, previewCap),
		Hint:       hint,
	}
	summary := marshalBudgetSummary(res)
	if len(summary) > m.maxBytes && previewCap > 64 {
		res.Preview = utf8Preview(payload, 64)
		summary = marshalBudgetSummary(res)
	}
	res.Payload = summary
	return res
}

// Query retrieves a persisted payload by resultID and optionally traverses an RFC 6901
// JSON Pointer, filters by match substring (or field=value on JSON arrays), and slices
// by offset/limit (item indices for JSON arrays, byte offsets for text).
func (m *BudgetManager) Query(resultID, jsonPointer, match string, offset, limit int) (string, error) {
	id := strings.TrimSpace(resultID)
	if err := validateSafeID(id); err != nil {
		return "", err
	}
	if offset < 0 {
		return "", fmt.Errorf("delivery query: offset must be >= 0, got %d", offset)
	}
	if limit < 0 {
		return "", fmt.Errorf("delivery query: limit must be >= 0, got %d", limit)
	}

	path := filepath.Join(m.dir, id+".payload")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("delivery query: no stored result found for resultId %q", id)
		}
		return "", fmt.Errorf("delivery query: read %q: %w", id, err)
	}

	ptr := strings.TrimSpace(jsonPointer)
	if ptr != "" {
		if !strings.HasPrefix(ptr, "/") {
			return "", fmt.Errorf("delivery query: jsonPointer must be empty or start with '/', not %q", ptr)
		}
		doc, err := decodeJSONAny(raw)
		if err != nil {
			return "", fmt.Errorf("delivery query: stored payload for %q is not valid JSON: %w", id, err)
		}
		target, err := ResolveJSONPointer(doc, ptr)
		if err != nil {
			return "", fmt.Errorf("delivery query: %w", err)
		}
		switch v := target.(type) {
		case []any:
			filtered := filterJSONArray(v, match)
			if offset > len(filtered) {
				return "", fmt.Errorf("delivery query: offset %d exceeds matching item count %d", offset, len(filtered))
			}
			end := len(filtered)
			if limit > 0 && offset+limit < end {
				end = offset + limit
			}
			sliced := filtered[offset:end]
			out, merr := json.MarshalIndent(sliced, "", "  ")
			if merr != nil {
				return "", fmt.Errorf("delivery query: marshal slice: %w", merr)
			}
			return string(out), nil
		case string:
			return applyTextFilterAndSlice(v, match, offset, limit), nil
		default:
			out, merr := json.MarshalIndent(v, "", "  ")
			if merr != nil {
				return "", fmt.Errorf("delivery query: marshal target: %w", merr)
			}
			return applyTextFilterAndSlice(string(out), match, offset, limit), nil
		}
	}

	return applyTextFilterAndSlice(string(raw), match, offset, limit), nil
}

// ResolveJSONPointer traverses an RFC 6901 JSON Pointer inside doc.
func ResolveJSONPointer(doc any, pointer string) (any, error) {
	if pointer == "" {
		return doc, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("invalid JSON pointer %q (must start with '/')", pointer)
	}
	cur := doc
	tokens := strings.Split(pointer, "/")[1:]
	for _, rawTok := range tokens {
		tok := unescapePointerToken(rawTok)
		switch node := cur.(type) {
		case map[string]any:
			val, ok := node[tok]
			if !ok {
				return nil, fmt.Errorf("JSON pointer %q: missing key %q", pointer, tok)
			}
			cur = val
		case []any:
			if tok == "" || (len(tok) > 1 && tok[0] == '0') {
				return nil, fmt.Errorf("JSON pointer %q: invalid array index %q", pointer, tok)
			}
			idx, err := strconv.Atoi(tok)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, fmt.Errorf("JSON pointer %q: array index %q out of range (len=%d)", pointer, tok, len(node))
			}
			cur = node[idx]
		default:
			return nil, fmt.Errorf("JSON pointer %q: cannot traverse %T at token %q", pointer, cur, tok)
		}
	}
	return cur, nil
}

func unescapePointerToken(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
}

func decodeJSONAny(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func filterJSONArray(items []any, match string) []any {
	if match == "" {
		return items
	}
	key, val, hasKV := strings.Cut(match, "=")
	out := make([]any, 0, len(items))
	for _, item := range items {
		if hasKV {
			if obj, ok := item.(map[string]any); ok {
				if fieldVal, exists := obj[key]; exists && scalarString(fieldVal) == val {
					out = append(out, item)
					continue
				}
			}
		}
		raw, err := json.Marshal(item)
		if err == nil && strings.Contains(string(raw), match) {
			out = append(out, item)
		}
	}
	return out
}

func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case nil:
		return "null"
	default:
		return fmt.Sprint(t)
	}
}

func applyTextFilterAndSlice(text, match string, offset, limit int) string {
	if match != "" {
		lines := strings.Split(text, "\n")
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.Contains(line, match) {
				kept = append(kept, line)
			}
		}
		text = strings.Join(kept, "\n")
	}
	if offset == 0 && limit == 0 {
		return text
	}
	if offset >= len(text) {
		return ""
	}
	end := len(text)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return text[offset:end]
}

func (m *BudgetManager) store(id, payload string) error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return fmt.Errorf("create delivery dir: %w", err)
	}
	target := filepath.Join(m.dir, id+".payload")
	tmp := filepath.Join(m.dir, fmt.Sprintf(".tmp-%s-%d-%d", id, os.Getpid(), time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("open temp delivery file: %w", err)
	}
	if _, werr := f.WriteString(payload); werr != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write delivery payload: %w", werr)
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close delivery payload: %w", cerr)
	}
	if rerr := os.Rename(tmp, target); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename delivery payload: %w", rerr)
	}
	return nil
}

func normalizeResultID(resultID, payload string) string {
	id := strings.TrimSpace(resultID)
	if id != "" && validateSafeID(id) == nil {
		return id
	}
	sum := sha256.Sum256([]byte(payload))
	return "res-" + hex.EncodeToString(sum[:12])
}

func validateSafeID(id string) error {
	if id == "" || id == "." || id == ".." {
		return fmt.Errorf("delivery query: invalid resultId %q", id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("delivery query: resultId %q contains invalid character %q", id, c)
		}
	}
	return nil
}

func utf8Preview(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func marshalBudgetSummary(res BudgetedResult) string {
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"truncated":true,"resultId":%q,"totalBytes":%d}`, res.ResultID, res.TotalBytes)
	}
	return string(raw)
}
