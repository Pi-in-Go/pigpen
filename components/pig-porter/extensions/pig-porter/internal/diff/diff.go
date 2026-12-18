// Package diff implements true side-by-side dual-lane differential comparison
// between an upstream coding agent (e.g. hermes-agent, omp, copilot, codex,
// claude-code) and its fused Go Piglet port running identical scripted turns
// over loopback mock LLM servers on identical workspaces.
//
// Unlike simple tool-name-only checks, Compare inspects:
//  1. Advertised tool inventory (with explicit ToolAliases + optional allowlists)
//  2. Tool JSON schema parameters (required fields + property names + types)
//  3. Final workspace file trees (byte-for-byte equality on every file)
//  4. Tool result payloads fed back to the LLM on subsequent turns
//  5. System prompt structural markers (optional)
//  6. Exit code and external network hygiene (port MUST have 0 egress)
package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/MichaelKinsy/pigpen/pig-porter/internal/allowlist"
	"github.com/MichaelKinsy/pigpen/pig-porter/internal/gates"
)

// ToolSchema captures the normalized JSON schema of one advertised LLM tool.
type ToolSchema struct {
	Name       string            `json:"name"`
	Required   []string          `json:"required,omitempty"`
	Properties map[string]string `json:"properties,omitempty"` // propName -> normalized type string
}

// ToolTurnResult captures a tool-result message observed in a subsequent LLM request body.
type ToolTurnResult struct {
	CallID  string `json:"callId,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// LaneCapture is the normalized behavioral trace captured from one lane
// (either upstream or port) after running the scripted conversation.
type LaneCapture struct {
	Label       string                `json:"label"`
	ExitCode    int                   `json:"exitCode"`
	Turns       int                   `json:"turns"`
	Tools       map[string]ToolSchema `json:"tools"`
	ToolResults []ToolTurnResult      `json:"toolResults,omitempty"`
	SystemText  string                `json:"systemText,omitempty"`
	Files       map[string]string     `json:"files"`
	FlowVars    map[string]string     `json:"flowVars,omitempty"`
	NetAttempts int                   `json:"netAttempts"`
	Stdout      string                `json:"stdout,omitempty"`
	Stderr      string                `json:"stderr,omitempty"`
}

// CompareOptions controls strictness and documented mappings for Compare.
type CompareOptions struct {
	// ToolAliases maps upstream tool name -> port tool name (documented renames).
	ToolAliases map[string]string
	// RequiredSharedTools lists canonical tool names that MUST exist in both lanes.
	RequiredSharedTools []string
	// IgnoreUpstreamOnlyTools lists upstream-only tool names explicitly allowed to be absent in port.
	IgnoreUpstreamOnlyTools []string
	// IgnorePortOnlyTools lists port-only tool names explicitly allowed to be extra in port.
	IgnorePortOnlyTools []string
	// CompareSchemas enables JSON schema required-parameter and property-type comparison
	// for every shared tool (strictly fails if port misses a required upstream parameter
	// or changes a shared property's primitive type, unless listed in IgnoreSchemaTools).
	CompareSchemas bool
	// IgnoreSchemaTools skips schema checks for specific canonical tool names.
	IgnoreSchemaTools []string
	// CompareFiles verifies that both lanes end with byte-identical workspace files
	// (default true when nil).
	CompareFiles *bool
	// IgnoreFilePaths skips specific relative paths during workspace file comparison.
	IgnoreFilePaths []string
	// RequireSameTurnCount verifies both lanes made the same number of LLM requests.
	RequireSameTurnCount bool
	// RequirePortZeroNet enforces 0 external network attempts on the port lane (default true).
	RequirePortZeroNet *bool
	// PortToolResultContains asserts substrings inside tool-result messages sent back
	// to the LLM by the port lane (indexed by tool name or call ID).
	PortToolResultContains map[string]string
	// UpstreamToolResultContains asserts substrings inside tool-result messages sent back
	// to the LLM by the upstream lane.
	UpstreamToolResultContains map[string]string
	// CaseID identifies the diff scenario for allowlist matching and mismatch localization.
	CaseID string
	// AllowlistTracker optionally records allowlist hits across diff channels
	// (surface, tool, e2e) so matching documented divergences suppress failures
	// without causing false zero-hit stale allowlist errors.
	AllowlistTracker *allowlist.Tracker
	// FlowCapturePointers maps captured varName -> RFC 6901 JSON Pointer across turns.
	FlowCapturePointers map[string]string
	// FlowResponseRefs lists flow binding names or "/pointer[=varName]" refs to normalize
	// to {"$flow_binding": name} when comparing upstream and port tool results.
	FlowResponseRefs []string
}

// SchemaDrift describes one tool schema mismatch between upstream and port.
type SchemaDrift struct {
	Tool                 string   `json:"tool"`
	MissingRequiredProps []string `json:"missingRequiredProps,omitempty"`
	ExtraRequiredProps   []string `json:"extraRequiredProps,omitempty"`
	MissingProps         []string `json:"missingProps,omitempty"`
	TypeMismatches       []string `json:"typeMismatches,omitempty"`
}

// Result is the structured differential comparison report.
type Result struct {
	SharedTools    []string              `json:"sharedTools"`
	MissingInPort  []string              `json:"missingInPort,omitempty"`
	ExtraInPort    []string              `json:"extraInPort,omitempty"`
	SchemaDrifts   []SchemaDrift         `json:"schemaDrifts,omitempty"`
	FileDiffs      []string              `json:"fileDiffs,omitempty"`
	MismatchGroups []gates.MismatchGroup `json:"mismatchGroups,omitempty"`
	UpstreamTurns  int                   `json:"upstreamTurns"`
	PortTurns      int                   `json:"portTurns"`
	UpstreamNet    int                   `json:"upstreamNet"`
	PortNet        int                   `json:"portNet"`
	Failures       []string              `json:"failures,omitempty"`
}

// CompareResult is an alias for Result.
type CompareResult = Result

// OK reports whether Compare produced zero failures.
func (r Result) OK() bool { return len(r.Failures) == 0 }

// Typed wire structs avoid double-unmarshaling and untyped map[string]any
// allocations during differential extraction.
type rawLLMBody struct {
	System       json.RawMessage `json:"system"`
	Instructions string          `json:"instructions"`
	Tools        []rawToolEntry  `json:"tools"`
	Messages     []rawMessage    `json:"messages"`
	Input        json.RawMessage `json:"input"`
}

type rawToolEntry struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	InputSchema json.RawMessage `json:"input_schema"`
	Parameters  json.RawMessage `json:"parameters"`
	Function    *struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type rawInputItem struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	CallID  string          `json:"call_id"`
	Name    string          `json:"name"`
	Output  json.RawMessage `json:"output"`
	IsError bool            `json:"is_error"`
}

type rawToolSchema struct {
	Required   []string                 `json:"required"`
	Properties map[string]rawSchemaProp `json:"properties"`
}

type rawSchemaProp struct {
	Type  json.RawMessage `json:"type"`
	AnyOf []rawSchemaProp `json:"anyOf"`
}

type rawMessage struct {
	Role       string          `json:"role"`
	Name       string          `json:"name"`
	ToolCallID string          `json:"tool_call_id"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type rawContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// ExtractFromRawBodies parses OpenAI Chat Completions, OpenAI Responses API,
// and Anthropic Messages request bodies in a single typed JSON pass to extract
// advertised tool schemas, system prompt text, and tool-result messages returned
// to the LLM across turns.
func ExtractFromRawBodies(rawBodies []string) (map[string]ToolSchema, string, []ToolTurnResult) {
	tools := make(map[string]ToolSchema)
	var systemPrompt string
	callIDToName := make(map[string]string)
	parsedBodies := make([]rawLLMBody, 0, len(rawBodies))
	parsedInputs := make([][]rawInputItem, 0, len(rawBodies))

	for _, raw := range rawBodies {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var body rawLLMBody
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			continue
		}

		// 1. Extract tools (only unmarshal each tool's schema once per unique tool name).
		for _, t := range body.Tools {
			var name string
			var schemaRaw json.RawMessage
			if t.Function != nil {
				name = t.Function.Name
				schemaRaw = t.Function.Parameters
			} else {
				name = t.Name
				if name == "" && t.Type != "" {
					name = t.Type
				}
				if len(t.InputSchema) > 0 {
					schemaRaw = t.InputSchema
				} else {
					schemaRaw = t.Parameters
				}
			}
			if name == "" {
				continue
			}
			if _, exists := tools[name]; !exists {
				tools[name] = parseTypedToolSchema(name, schemaRaw)
			}
		}

		// 2. Extract system prompt once (Anthropic `system`, Responses `instructions`, or system/developer message).
		if systemPrompt == "" && len(body.System) > 0 {
			systemPrompt = extractRawContentText(body.System)
		}
		if systemPrompt == "" && strings.TrimSpace(body.Instructions) != "" {
			systemPrompt = body.Instructions
		}

		// 3. Map assistant tool_call / tool_use IDs -> tool names.
		for i := range body.Messages {
			m := &body.Messages[i]
			switch m.Role {
			case "system", "developer":
				if systemPrompt == "" && len(m.Content) > 0 {
					systemPrompt = extractRawContentText(m.Content)
				}
			case "assistant":
				for _, tc := range m.ToolCalls {
					if tc.ID != "" && tc.Function.Name != "" {
						callIDToName[tc.ID] = tc.Function.Name
					}
				}
				if isJSONArray(m.Content) {
					var blocks []rawContentBlock
					if json.Unmarshal(m.Content, &blocks) == nil {
						for _, b := range blocks {
							if b.Type == "tool_use" && b.ID != "" && b.Name != "" {
								callIDToName[b.ID] = b.Name
							}
						}
					}
				}
			}
		}

		var inputItems []rawInputItem
		if isJSONArray(body.Input) {
			if json.Unmarshal(body.Input, &inputItems) == nil {
				for i := range inputItems {
					it := &inputItems[i]
					switch it.Type {
					case "function_call", "custom_tool_call":
						if it.CallID != "" && it.Name != "" {
							callIDToName[it.CallID] = it.Name
						}
					case "message", "":
						if (it.Role == "system" || it.Role == "developer") && systemPrompt == "" && len(it.Content) > 0 {
							systemPrompt = extractRawContentText(it.Content)
						}
					}
				}
			}
		}

		parsedBodies = append(parsedBodies, body)
		parsedInputs = append(parsedInputs, inputItems)
	}

	// Collect tool-result messages from the already-parsed bodies (newest-first to avoid
	// duplicates when full history is resent each turn, preserving execution order).
	var results []ToolTurnResult
	seen := make(map[string]struct{})
	for i := len(parsedBodies) - 1; i >= 0; i-- {
		msgs := parsedBodies[i].Messages
		var turnResults []ToolTurnResult
		for j := range msgs {
			m := &msgs[j]
			if m.Role == "tool" {
				cid := m.ToolCallID
				name := m.Name
				if name == "" {
					name = callIDToName[cid]
				}
				if cid != "" {
					key := cid + "|" + name
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
				}
				turnResults = append(turnResults, ToolTurnResult{
					CallID:  cid,
					Tool:    name,
					Content: extractRawContentText(m.Content),
				})
			} else if m.Role == "user" && isJSONArray(m.Content) {
				var blocks []rawContentBlock
				if json.Unmarshal(m.Content, &blocks) == nil {
					for _, b := range blocks {
						if b.Type != "tool_result" {
							continue
						}
						cid := b.ToolUseID
						name := callIDToName[cid]
						if cid != "" {
							key := cid + "|" + name
							if _, dup := seen[key]; dup {
								continue
							}
							seen[key] = struct{}{}
						}
						turnResults = append(turnResults, ToolTurnResult{
							CallID:  cid,
							Tool:    name,
							Content: extractRawContentText(b.Content),
							IsError: b.IsError,
						})
					}
				}
			}
		}
		for j := range parsedInputs[i] {
			it := &parsedInputs[i][j]
			if it.Type != "function_call_output" && it.Type != "custom_tool_call_output" {
				continue
			}
			cid := it.CallID
			name := callIDToName[cid]
			if cid != "" {
				key := cid + "|" + name
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
			}
			turnResults = append(turnResults, ToolTurnResult{
				CallID:  cid,
				Tool:    name,
				Content: extractRawContentText(it.Output),
				IsError: it.IsError,
			})
		}
		if len(turnResults) > 0 {
			results = append(turnResults, results...)
		}
	}

	return tools, systemPrompt, results
}

func isJSONArray(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '[':
			return true
		default:
			return false
		}
	}
	return false
}

func parseTypedToolSchema(name string, raw json.RawMessage) ToolSchema {
	ts := ToolSchema{
		Name:       name,
		Properties: make(map[string]string),
	}
	if len(raw) == 0 {
		return ts
	}
	var obj rawToolSchema
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ts
	}
	if len(obj.Required) > 0 {
		req := make([]string, 0, len(obj.Required))
		for _, r := range obj.Required {
			if r != "" {
				req = append(req, r)
			}
		}
		sort.Strings(req)
		ts.Required = req
	}
	if len(obj.Properties) > 0 {
		ts.Properties = make(map[string]string, len(obj.Properties))
		for k, prop := range obj.Properties {
			ts.Properties[k] = normalizeTypedProp(prop)
		}
	}
	return ts
}

func normalizeTypedProp(prop rawSchemaProp) string {
	if len(prop.Type) > 0 {
		if isJSONArray(prop.Type) {
			var arr []string
			if json.Unmarshal(prop.Type, &arr) == nil {
				parts := make([]string, 0, len(arr))
				for _, s := range arr {
					if s == "" || s == "null" {
						continue
					}
					if s == "integer" {
						s = "number"
					}
					parts = append(parts, s)
				}
				sort.Strings(parts)
				if len(parts) > 0 {
					return strings.Join(dedupStrings(parts), "|")
				}
			}
		} else {
			var s string
			if json.Unmarshal(prop.Type, &s) == nil && s != "" {
				if s == "integer" {
					return "number"
				}
				return s
			}
		}
	}
	if len(prop.AnyOf) > 0 {
		parts := make([]string, 0, len(prop.AnyOf))
		for _, sub := range prop.AnyOf {
			nt := normalizeTypedProp(sub)
			if nt != "null" && nt != "any" {
				parts = append(parts, nt)
			}
		}
		sort.Strings(parts)
		if len(parts) > 0 {
			return strings.Join(dedupStrings(parts), "|")
		}
	}
	return "any"
}

func extractRawContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if isJSONArray(raw) {
		var blocks []rawContentBlock
		if json.Unmarshal(raw, &blocks) == nil {
			var sb strings.Builder
			for _, b := range blocks {
				if b.Text != "" {
					sb.WriteString(b.Text)
				}
			}
			return sb.String()
		}
		var strs []string
		if json.Unmarshal(raw, &strs) == nil {
			return strings.Join(strs, "")
		}
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// Compare evaluates parity between upstream and port LaneCaptures under opts.
func Compare(upstream, port LaneCapture, opts CompareOptions) Result {
	res := Result{
		UpstreamTurns: upstream.Turns,
		PortTurns:     port.Turns,
		UpstreamNet:   upstream.NetAttempts,
		PortNet:       port.NetAttempts,
	}
	var mismatches []gates.Mismatch

	allow := func(channels []string, subject, text string) bool {
		if opts.AllowlistTracker == nil {
			return false
		}
		for _, ch := range channels {
			if _, ok := opts.AllowlistTracker.Match(ch, opts.CaseID, subject, text); ok {
				return true
			}
		}
		return false
	}

	if upstream.ExitCode != 0 {
		msg := fmt.Sprintf("upstream %q exited %d (stderr=%q)", upstream.Label, upstream.ExitCode, truncate(upstream.Stderr, 260))
		if !allow([]string{"e2e", "surface"}, "exitCode", msg) {
			res.Failures = append(res.Failures, msg)
		}
		mismatches = append(mismatches, gates.Mismatch{
			CaseID:   opts.CaseID,
			Channel:  "stdout",
			Path:     "upstream.exitCode",
			Kind:     "exit-code",
			Line:     1,
			Col:      1,
			Expected: "0",
			Actual:   fmt.Sprintf("%d", upstream.ExitCode),
		})
	}
	if port.ExitCode != 0 {
		msg := fmt.Sprintf("port %q exited %d (stderr=%q)", port.Label, port.ExitCode, truncate(port.Stderr, 260))
		if !allow([]string{"e2e", "surface"}, "exitCode", msg) {
			res.Failures = append(res.Failures, msg)
		}
		mismatches = append(mismatches, gates.Mismatch{
			CaseID:   opts.CaseID,
			Channel:  "stdout",
			Path:     "port.exitCode",
			Kind:     "exit-code",
			Line:     1,
			Col:      1,
			Expected: "0",
			Actual:   fmt.Sprintf("%d", port.ExitCode),
		})
	}

	requireZeroNet := true
	if opts.RequirePortZeroNet != nil {
		requireZeroNet = *opts.RequirePortZeroNet
	}
	if requireZeroNet && port.NetAttempts > 0 {
		res.Failures = append(res.Failures, fmt.Sprintf("port made %d external network attempt(s); expected 0", port.NetAttempts))
	}

	if opts.RequireSameTurnCount && upstream.Turns != port.Turns {
		msg := fmt.Sprintf("turn count drift: upstream=%d port=%d", upstream.Turns, port.Turns)
		if !allow([]string{"e2e", "surface"}, "turns", msg) {
			res.Failures = append(res.Failures, msg)
		}
	}

	// Canonicalize upstream tool names through ToolAliases.
	canonUp := make(map[string]ToolSchema, len(upstream.Tools))
	for name, sc := range upstream.Tools {
		mapped := name
		if alias, ok := opts.ToolAliases[name]; ok && alias != "" {
			mapped = alias
		}
		sc.Name = mapped
		canonUp[mapped] = sc
	}

	ignoreUp := toSet(opts.IgnoreUpstreamOnlyTools)
	ignorePort := toSet(opts.IgnorePortOnlyTools)
	ignoreSchema := toSet(opts.IgnoreSchemaTools)

	var unallowedMissing []string
	for name := range canonUp {
		if _, ok := port.Tools[name]; ok {
			res.SharedTools = append(res.SharedTools, name)
		} else if !ignoreUp[name] {
			res.MissingInPort = append(res.MissingInPort, name)
			msg := fmt.Sprintf("port missing upstream-advertised tool %q", name)
			if !allow([]string{"surface", "tool", "e2e"}, name, msg) {
				unallowedMissing = append(unallowedMissing, name)
				mismatches = append(mismatches, gates.Mismatch{
					CaseID:   opts.CaseID,
					Channel:  "tool",
					Path:     "tools." + name,
					Kind:     "missing-key",
					Line:     1,
					Col:      1,
					Expected: name,
					Actual:   "<missing>",
				})
			}
		}
	}
	for name := range port.Tools {
		if _, ok := canonUp[name]; !ok && !ignorePort[name] {
			res.ExtraInPort = append(res.ExtraInPort, name)
			// Record PORT_EXTRA allowlist hits if an allowlist rule documents this extra tool.
			_ = allow([]string{"surface", "tool", "e2e"}, name, fmt.Sprintf("port extra tool %q", name))
		}
	}
	sort.Strings(res.SharedTools)
	sort.Strings(res.MissingInPort)
	sort.Strings(res.ExtraInPort)
	sort.Strings(unallowedMissing)

	if len(unallowedMissing) > 0 {
		msg := fmt.Sprintf("port missing %d upstream-advertised tool(s): %s", len(unallowedMissing), strings.Join(unallowedMissing, ", "))
		if !allow([]string{"surface", "tool", "e2e"}, "", msg) {
			res.Failures = append(res.Failures, msg)
		}
	}

	for _, req := range opts.RequiredSharedTools {
		_, inUp := canonUp[req]
		_, inPort := port.Tools[req]
		if !inUp {
			msg := fmt.Sprintf("required shared tool %q missing from upstream", req)
			if !allow([]string{"surface", "tool", "e2e"}, req, msg) {
				res.Failures = append(res.Failures, msg)
			}
		}
		if !inPort {
			msg := fmt.Sprintf("required shared tool %q missing from port", req)
			if !allow([]string{"surface", "tool", "e2e"}, req, msg) {
				res.Failures = append(res.Failures, msg)
			}
		}
	}

	// Compare tool JSON schemas on shared tools.
	if opts.CompareSchemas {
		for _, name := range res.SharedTools {
			if ignoreSchema[name] {
				continue
			}
			upS := canonUp[name]
			portS := port.Tools[name]
			drift := compareToolSchemas(name, upS, portS)
			if len(drift.MissingRequiredProps) > 0 || len(drift.ExtraRequiredProps) > 0 || len(drift.TypeMismatches) > 0 {
				res.SchemaDrifts = append(res.SchemaDrifts, drift)
				msg := formatSchemaDrift(drift)
				if !allow([]string{"tool", "surface", "e2e"}, name, msg) {
					res.Failures = append(res.Failures, msg)
				}
				if upJSON, err1 := json.Marshal(upS); err1 == nil {
					if portJSON, err2 := json.Marshal(portS); err2 == nil {
						if ms, _ := gates.DiffJSON(opts.CaseID, "tool", "tools."+name, upJSON, portJSON); len(ms) > 0 {
							mismatches = append(mismatches, ms...)
						}
					}
				}
			}
		}
	}

	// Compare workspace files byte-for-byte.
	compareFiles := true
	if opts.CompareFiles != nil {
		compareFiles = *opts.CompareFiles
	}
	if compareFiles {
		ignoreFiles := toSet(opts.IgnoreFilePaths)
		allPaths := make(map[string]struct{})
		for p := range upstream.Files {
			if !ignoreFiles[p] {
				allPaths[p] = struct{}{}
			}
		}
		for p := range port.Files {
			if !ignoreFiles[p] {
				allPaths[p] = struct{}{}
			}
		}
		paths := make([]string, 0, len(allPaths))
		for p := range allPaths {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		for _, p := range paths {
			uVal, uOK := upstream.Files[p]
			pVal, pOK := port.Files[p]
			switch {
			case uOK && !pOK:
				msg := fmt.Sprintf("workspace file %q created by upstream but missing in port", p)
				res.FileDiffs = append(res.FileDiffs, msg)
				if !allow([]string{"e2e", "surface"}, p, msg) {
					res.Failures = append(res.Failures, msg)
				}
				mismatches = append(mismatches, gates.Mismatch{
					CaseID:   opts.CaseID,
					Channel:  "file",
					Path:     p,
					Kind:     "missing-file",
					Line:     1,
					Col:      1,
					Expected: truncate(uVal, 120),
					Actual:   "<missing>",
				})
			case !uOK && pOK:
				msg := fmt.Sprintf("workspace file %q created by port but absent in upstream", p)
				res.FileDiffs = append(res.FileDiffs, msg)
				if !allow([]string{"e2e", "surface"}, p, msg) {
					res.Failures = append(res.Failures, msg)
				}
				mismatches = append(mismatches, gates.Mismatch{
					CaseID:   opts.CaseID,
					Channel:  "file",
					Path:     p,
					Kind:     "extra-file",
					Line:     1,
					Col:      1,
					Expected: "<absent>",
					Actual:   truncate(pVal, 120),
				})
			case uVal != pVal:
				msg := fmt.Sprintf("workspace file %q content differs (upstream=%q, port=%q)", p, truncate(uVal, 120), truncate(pVal, 120))
				res.FileDiffs = append(res.FileDiffs, msg)
				if !allow([]string{"e2e", "surface"}, p, msg) {
					res.Failures = append(res.Failures, msg)
				}
				if looksLikeJSONFile(p, uVal, pVal) {
					if ms, _ := gates.DiffJSON(opts.CaseID, "json", p, []byte(uVal), []byte(pVal)); len(ms) > 0 {
						mismatches = append(mismatches, ms...)
					}
				} else if m := gates.LocalizeMismatch(opts.CaseID, "file", p, uVal, pVal); m != nil {
					mismatches = append(mismatches, *m)
				}
			}
		}
	}

	upResults := NormalizeFlowToolResults(upstream.ToolResults, upstream.FlowVars, opts.FlowCapturePointers, opts.FlowResponseRefs)
	portResults := NormalizeFlowToolResults(port.ToolResults, port.FlowVars, opts.FlowCapturePointers, opts.FlowResponseRefs)

	// Collect structured mismatches when corresponding tool results differ between lanes.
	mismatches = append(mismatches, diffToolResults(opts.CaseID, upResults, portResults)...)

	// Check tool result expectations on port and upstream lanes.
	for _, f := range checkToolResults("port", portResults, opts.PortToolResultContains) {
		if !allow([]string{"tool", "e2e", "surface"}, f.key, f.msg) {
			res.Failures = append(res.Failures, f.msg)
		}
		if m := gates.LocalizeMismatch(opts.CaseID, "tool", "toolResults.port."+f.key, f.expected, f.actual); m != nil {
			mismatches = append(mismatches, *m)
		}
	}
	for _, f := range checkToolResults("upstream", upResults, opts.UpstreamToolResultContains) {
		if !allow([]string{"tool", "e2e", "surface"}, f.key, f.msg) {
			res.Failures = append(res.Failures, f.msg)
		}
		if m := gates.LocalizeMismatch(opts.CaseID, "tool", "toolResults.upstream."+f.key, f.expected, f.actual); m != nil {
			mismatches = append(mismatches, *m)
		}
	}

	if len(mismatches) > 0 {
		res.MismatchGroups = gates.ClusterMismatches(mismatches)
	}

	return res
}

func compareToolSchemas(name string, up, port ToolSchema) SchemaDrift {
	drift := SchemaDrift{Tool: name}
	upReq := toSet(up.Required)
	portReq := toSet(port.Required)

	for _, r := range up.Required {
		if !portReq[r] {
			// Only flag if the property is missing entirely from port; making a required arg optional
			// with a default is looser, but omitting the property breaks callers.
			if _, hasProp := port.Properties[r]; !hasProp {
				drift.MissingRequiredProps = append(drift.MissingRequiredProps, r)
			}
		}
	}
	for _, r := range port.Required {
		if !upReq[r] {
			// Port requiring an argument that upstream treats as optional breaks callers!
			drift.ExtraRequiredProps = append(drift.ExtraRequiredProps, r)
		}
	}

	// Check shared property primitive type compatibility.
	var propNames []string
	for k := range up.Properties {
		propNames = append(propNames, k)
	}
	sort.Strings(propNames)
	for _, k := range propNames {
		upT := up.Properties[k]
		portT, ok := port.Properties[k]
		if !ok {
			drift.MissingProps = append(drift.MissingProps, k)
			continue
		}
		if upT != "any" && portT != "any" && !typesCompatible(upT, portT) {
			drift.TypeMismatches = append(drift.TypeMismatches, fmt.Sprintf("%s(up=%s,port=%s)", k, upT, portT))
		}
	}
	return drift
}

func typesCompatible(a, b string) bool {
	if a == b {
		return true
	}
	// If either is a union containing the other (e.g. "string|array" vs "string"), treat as compatible.
	aParts := strings.Split(a, "|")
	bParts := strings.Split(b, "|")
	for _, ap := range aParts {
		for _, bp := range bParts {
			if ap == bp {
				return true
			}
		}
	}
	return false
}

func formatSchemaDrift(d SchemaDrift) string {
	var parts []string
	if len(d.MissingRequiredProps) > 0 {
		parts = append(parts, "missing required props: "+strings.Join(d.MissingRequiredProps, ","))
	}
	if len(d.ExtraRequiredProps) > 0 {
		parts = append(parts, "port requires upstream-optional props: "+strings.Join(d.ExtraRequiredProps, ","))
	}
	if len(d.TypeMismatches) > 0 {
		parts = append(parts, "type mismatches: "+strings.Join(d.TypeMismatches, ","))
	}
	return fmt.Sprintf("schema drift on tool %q: %s", d.Tool, strings.Join(parts, "; "))
}

type toolResultFailure struct {
	key      string
	msg      string
	expected string
	actual   string
}

func checkToolResults(lane string, results []ToolTurnResult, expected map[string]string) []toolResultFailure {
	if len(expected) == 0 {
		return nil
	}
	keys := make([]string, 0, len(expected))
	for k := range expected {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var failures []toolResultFailure
	for _, k := range keys {
		needle := expected[k]
		matched := false
		var last string
		for _, tr := range results {
			if tr.CallID == k || tr.Tool == k {
				last = tr.Content
				if strings.Contains(tr.Content, needle) {
					matched = true
					break
				}
			}
		}
		if !matched {
			failures = append(failures, toolResultFailure{
				key:      k,
				msg:      fmt.Sprintf("%s tool result[%q] missing %q (got %q)", lane, k, needle, truncate(last, 200)),
				expected: needle,
				actual:   last,
			})
		}
	}
	return failures
}

func diffToolResults(caseID string, upstream, port []ToolTurnResult) []gates.Mismatch {
	if len(upstream) == 0 || len(port) == 0 {
		return nil
	}
	portByKey := make(map[string]ToolTurnResult, len(port))
	for i, tr := range port {
		k := toolResultKey(tr, i)
		portByKey[k] = tr
	}
	var out []gates.Mismatch
	for i, u := range upstream {
		k := toolResultKey(u, i)
		p, ok := portByKey[k]
		if !ok || u.Content == p.Content {
			continue
		}
		path := "toolResults." + k
		if looksLikeJSONBlob(u.Content) && looksLikeJSONBlob(p.Content) {
			if ms, _ := gates.DiffJSON(caseID, "tool", path, []byte(u.Content), []byte(p.Content)); len(ms) > 0 {
				out = append(out, ms...)
				continue
			}
		}
		if m := gates.LocalizeMismatch(caseID, "tool", path, u.Content, p.Content); m != nil {
			out = append(out, *m)
		}
	}
	return out
}

func toolResultKey(tr ToolTurnResult, idx int) string {
	if tr.CallID != "" {
		return tr.CallID
	}
	if tr.Tool != "" {
		return fmt.Sprintf("%s[%d]", tr.Tool, idx)
	}
	return fmt.Sprintf("[%d]", idx)
}

func looksLikeJSONFile(path, a, b string) bool {
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		return true
	}
	return looksLikeJSONBlob(a) && looksLikeJSONBlob(b)
}

func looksLikeJSONBlob(s string) bool {
	t := strings.TrimSpace(s)
	return (strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")) ||
		(strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"))
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func dedupStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	prev := ""
	for i, s := range items {
		if i == 0 || s != prev {
			out = append(out, s)
			prev = s
		}
	}
	return out
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// NormalizeFlowCapture returns a shallow copy of cap with ToolResults normalized
// for flow bindings (`{"$flow_binding": name}`).
func NormalizeFlowCapture(cap LaneCapture, capturePtrs map[string]string, responseRefs []string) LaneCapture {
	if len(capturePtrs) == 0 && len(responseRefs) == 0 {
		return cap
	}
	out := cap
	out.ToolResults = NormalizeFlowToolResults(cap.ToolResults, cap.FlowVars, capturePtrs, responseRefs)
	return out
}

// NormalizeFlowToolResults replaces dynamic flow-captured values and referenced
// JSON pointers in ToolResults with `{"$flow_binding": name}` so dual-lane diffing
// and 3-way recording digests treat dynamically generated IDs identically.
func NormalizeFlowToolResults(results []ToolTurnResult, flowVars map[string]string, capturePtrs map[string]string, responseRefs []string) []ToolTurnResult {
	if len(results) == 0 || (len(capturePtrs) == 0 && len(responseRefs) == 0) {
		return results
	}

	ptrToVar := make(map[string]string)
	valToVar := make(map[string]string)

	for name, ptr := range capturePtrs {
		if ptr != "" {
			ptrToVar[ptr] = name
		}
		if v := flowVars[name]; v != "" {
			valToVar[v] = name
		}
	}

	for _, ref := range responseRefs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if ptr, name, ok := strings.Cut(ref, "="); ok && strings.HasPrefix(ptr, "/") {
			name = strings.TrimSpace(name)
			if name != "" {
				ptrToVar[ptr] = name
				if v := flowVars[name]; v != "" {
					valToVar[v] = name
				}
			}
			continue
		}
		if strings.HasPrefix(ref, "/") {
			name := ""
			for vName, cPtr := range capturePtrs {
				if cPtr == ref {
					name = vName
					break
				}
			}
			if name == "" {
				parts := strings.Split(strings.TrimPrefix(ref, "/"), "/")
				name = parts[len(parts)-1]
			}
			if name != "" {
				ptrToVar[ref] = name
			}
			continue
		}
		if v := flowVars[ref]; v != "" {
			valToVar[v] = ref
		}
	}

	if len(ptrToVar) == 0 && len(valToVar) == 0 {
		return results
	}

	// Sort values longest-first for deterministic plain-text replacement.
	sortedVals := make([]string, 0, len(valToVar))
	for v := range valToVar {
		sortedVals = append(sortedVals, v)
	}
	sort.Slice(sortedVals, func(i, j int) bool {
		if len(sortedVals[i]) != len(sortedVals[j]) {
			return len(sortedVals[i]) > len(sortedVals[j])
		}
		return sortedVals[i] < sortedVals[j]
	})

	sortedPtrs := make([]string, 0, len(ptrToVar))
	for p := range ptrToVar {
		sortedPtrs = append(sortedPtrs, p)
	}
	sort.Strings(sortedPtrs)

	out := make([]ToolTurnResult, len(results))
	for i, tr := range results {
		trCopy := tr
		trCopy.Content = normalizeFlowContent(tr.Content, sortedPtrs, ptrToVar, sortedVals, valToVar)
		out[i] = trCopy
	}
	return out
}

func normalizeFlowContent(content string, sortedPtrs []string, ptrToVar map[string]string, sortedVals []string, valToVar map[string]string) string {
	if looksLikeJSONBlob(content) {
		dec := json.NewDecoder(bytes.NewBufferString(content))
		dec.UseNumber()
		var doc any
		if err := dec.Decode(&doc); err == nil {
			for _, ptr := range sortedPtrs {
				doc = replaceJSONPointerBinding(doc, ptr, ptrToVar[ptr])
			}
			if len(valToVar) > 0 {
				doc = replaceFlowScalarValues(doc, valToVar)
			}
			if raw, merr := json.Marshal(doc); merr == nil {
				return string(raw)
			}
		}
	}
	out := content
	for _, val := range sortedVals {
		binding := fmt.Sprintf(`{"$flow_binding":%q}`, valToVar[val])
		out = strings.ReplaceAll(out, val, binding)
	}
	return out
}

func replaceFlowScalarValues(node any, valToVar map[string]string) any {
	switch v := node.(type) {
	case map[string]any:
		if _, isBinding := v["$flow_binding"]; isBinding && len(v) == 1 {
			return v
		}
		for k, mv := range v {
			v[k] = replaceFlowScalarValues(mv, valToVar)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = replaceFlowScalarValues(item, valToVar)
		}
		return v
	case string:
		if name, ok := valToVar[v]; ok {
			return map[string]any{"$flow_binding": name}
		}
		return v
	case json.Number:
		if name, ok := valToVar[v.String()]; ok {
			return map[string]any{"$flow_binding": name}
		}
		return v
	default:
		return node
	}
}

func replaceJSONPointerBinding(doc any, pointer, bindingName string) any {
	if !strings.HasPrefix(pointer, "/") {
		return doc
	}
	tokens := strings.Split(pointer, "/")[1:]
	return setJSONPointerBinding(doc, tokens, bindingName)
}

func setJSONPointerBinding(node any, tokens []string, bindingName string) any {
	if len(tokens) == 0 {
		return map[string]any{"$flow_binding": bindingName}
	}
	tok := strings.ReplaceAll(strings.ReplaceAll(tokens[0], "~1", "/"), "~0", "~")
	switch cur := node.(type) {
	case map[string]any:
		child, ok := cur[tok]
		if !ok {
			return node
		}
		if len(tokens) == 1 {
			if _, isObj := child.(map[string]any); !isObj {
				if _, isArr := child.([]any); !isArr {
					cur[tok] = map[string]any{"$flow_binding": bindingName}
				}
			}
			return cur
		}
		cur[tok] = setJSONPointerBinding(child, tokens[1:], bindingName)
		return cur
	case []any:
		if tok == "" || (len(tok) > 1 && tok[0] == '0') {
			return node
		}
		idx, err := strconv.Atoi(tok)
		if err != nil || idx < 0 || idx >= len(cur) {
			return node
		}
		if len(tokens) == 1 {
			if _, isObj := cur[idx].(map[string]any); !isObj {
				if _, isArr := cur[idx].([]any); !isArr {
					cur[idx] = map[string]any{"$flow_binding": bindingName}
				}
			}
			return cur
		}
		cur[idx] = setJSONPointerBinding(cur[idx], tokens[1:], bindingName)
		return cur
	default:
		return node
	}
}
