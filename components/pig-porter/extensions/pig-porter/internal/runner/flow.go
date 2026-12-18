// Package runner flow.go implements multi-turn dynamic variable capture
// (RFC 6901 JSON Pointer or text extraction) and `{{varName}}` substitution
// with path-traversal protection.
//
// Adapted from rust-anything's src/http_flow.rs.
package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/delivery"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/spec"
)

// ExpandFlowVars recursively substitutes `{{varName}}` placeholders in string
// arguments inside args using vars, returning a new map without mutating args.
// It rejects invalid variable identifiers, missing variables, NUL bytes, and
// `.` / `..` path traversal segments introduced by substituted values.
func ExpandFlowVars(args map[string]any, vars map[string]string) (map[string]any, error) {
	if args == nil {
		return nil, nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		expanded, err := expandFlowValue(k, v, vars)
		if err != nil {
			return nil, err
		}
		out[k] = expanded
	}
	return out, nil
}

func expandFlowValue(key string, v any, vars map[string]string) (any, error) {
	switch val := v.(type) {
	case string:
		return expandFlowString(key, val, vars)
	case map[string]any:
		out := make(map[string]any, len(val))
		for mk, mv := range val {
			ev, err := expandFlowValue(mk, mv, vars)
			if err != nil {
				return nil, err
			}
			out[mk] = ev
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			ev, err := expandFlowValue(key, item, vars)
			if err != nil {
				return nil, err
			}
			out[i] = ev
		}
		return out, nil
	default:
		return v, nil
	}
}

func expandFlowString(key, tmpl string, vars map[string]string) (string, error) {
	if !strings.Contains(tmpl, "{{") && !strings.Contains(tmpl, "}}") {
		return tmpl, nil
	}
	var b strings.Builder
	pos := 0
	substituted := false
	for pos < len(tmpl) {
		idx := strings.Index(tmpl[pos:], "{{")
		if idx < 0 {
			rest := tmpl[pos:]
			if strings.Contains(rest, "}}") {
				return "", fmt.Errorf("flow arg %q: unmatched '}}' in %q", key, tmpl)
			}
			b.WriteString(rest)
			break
		}
		start := pos + idx
		prefix := tmpl[pos:start]
		if strings.Contains(prefix, "}}") {
			return "", fmt.Errorf("flow arg %q: unmatched '}}' before '{{' in %q", key, tmpl)
		}
		endRel := strings.Index(tmpl[start+2:], "}}")
		if endRel < 0 {
			return "", fmt.Errorf("flow arg %q: unclosed '{{' in %q", key, tmpl)
		}
		end := start + 2 + endRel + 2
		varName := tmpl[start+2 : end-2]
		if !isFlowIdent(varName) {
			return "", fmt.Errorf("flow arg %q: invalid flow variable name %q", key, varName)
		}
		val, ok := vars[varName]
		if !ok {
			return "", fmt.Errorf("flow arg %q: missing flow variable %q", key, varName)
		}
		if err := validateFlowSubstitution(varName, val); err != nil {
			return "", err
		}
		b.WriteString(prefix)
		b.WriteString(val)
		pos = end
		substituted = true
	}
	res := b.String()
	if substituted && (strings.Contains(res, "/") || strings.Contains(res, `\`)) {
		if hasDotPathSegment(res) {
			return "", fmt.Errorf("flow arg %q: substituted path %q contains '.' or '..' traversal segment", key, res)
		}
	}
	return res, nil
}

func validateFlowSubstitution(varName, val string) error {
	if strings.ContainsRune(val, '\x00') {
		return fmt.Errorf("flow variable %q contains NUL byte", varName)
	}
	if val == "." || val == ".." || hasDotPathSegment(val) {
		return fmt.Errorf("flow variable %q value %q rejected: path traversal '.' or '..' segment not allowed", varName, val)
	}
	return nil
}

func hasDotPathSegment(s string) bool {
	if s == "." || s == ".." {
		return true
	}
	segs := strings.FieldsFunc(s, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	for _, seg := range segs {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func isFlowIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func checkFlowPointer(pointer string) error {
	if pointer == "" {
		return nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return fmt.Errorf("flow JSON pointer %q must be empty or start with '/'", pointer)
	}
	for i := 0; i < len(pointer); i++ {
		if pointer[i] == '~' {
			if i+1 >= len(pointer) || (pointer[i+1] != '0' && pointer[i+1] != '1') {
				return fmt.Errorf("flow JSON pointer %q has invalid '~' escape", pointer)
			}
			i++
		}
	}
	return nil
}

// CaptureFlowVars extracts variables defined in capture (varName -> RFC 6901 JSON Pointer,
// or "" for raw text) from one or more tool result payloads and stores them in vars.
func CaptureFlowVars(capture map[string]string, toolResults []string, vars map[string]string) error {
	if len(capture) == 0 {
		return nil
	}
	if vars == nil {
		return fmt.Errorf("flow capture: destination vars map is nil")
	}
	names := make([]string, 0, len(capture))
	for k := range capture {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		ptr := capture[name]
		if !isFlowIdent(name) {
			return fmt.Errorf("flow capture: invalid variable name %q", name)
		}
		if err := checkFlowPointer(ptr); err != nil {
			return fmt.Errorf("flow capture %q: %w", name, err)
		}
		if _, dup := vars[name]; dup {
			return fmt.Errorf("flow capture: duplicate capture variable %q", name)
		}
		val, err := extractCapturedValue(ptr, toolResults)
		if err != nil {
			return fmt.Errorf("flow capture %q (%s): %w", name, ptr, err)
		}
		vars[name] = val
	}
	return nil
}

func extractCapturedValue(pointer string, toolResults []string) (string, error) {
	if len(toolResults) == 0 {
		return "", fmt.Errorf("no tool results available for capture")
	}
	var lastErr error
	for _, raw := range toolResults {
		trimmed := strings.TrimSpace(raw)
		if pointer == "" {
			if trimmed != "" {
				return trimmed, nil
			}
			lastErr = fmt.Errorf("empty tool result text")
			continue
		}
		val, err := extractJSONPointerScalar(trimmed, pointer)
		if err == nil {
			return val, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("pointer %q did not match any tool result", pointer)
	}
	return "", lastErr
}

func extractJSONPointerScalar(payload, pointer string) (string, error) {
	dec := json.NewDecoder(bytes.NewBufferString(payload))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("tool result is not valid JSON: %w", err)
	}
	node, err := delivery.ResolveJSONPointer(doc, pointer)
	if err != nil {
		return "", err
	}
	switch v := node.(type) {
	case string:
		if v == "" {
			return "", fmt.Errorf("captured string at %q is empty", pointer)
		}
		return v, nil
	case json.Number:
		return v.String(), nil
	case bool:
		return strconv.FormatBool(v), nil
	default:
		return "", fmt.Errorf("captured value at %q must be a non-empty scalar (string, number, or bool), got %T", pointer, node)
	}
}

// collectFlowCapturePointers gathers varName -> pointer mappings across turns for diff normalization.
func collectFlowCapturePointers(turns []spec.TurnSpec) map[string]string {
	out := make(map[string]string)
	for _, t := range turns {
		for k, v := range t.FlowCapture {
			if _, exists := out[k]; !exists {
				out[k] = v
			}
		}
	}
	return out
}
