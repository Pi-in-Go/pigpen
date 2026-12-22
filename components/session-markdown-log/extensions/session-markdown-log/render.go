package sessionmarkdownlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	maxToolArgsBytes   = 8192
	maxToolResultBytes = 4096
	maxToolResultLines = 80
)

type headerMeta struct {
	SessionID string
	Model     string
	StartedAt time.Time
}

// renderHeader builds the initial Markdown document header for a new log or export.
func renderHeader(meta headerMeta) string {
	var b strings.Builder
	b.WriteString("# Session Log\n\n")
	if meta.SessionID != "" {
		fmt.Fprintf(&b, "- **Session ID:** `%s`\n", sanitizeInline(meta.SessionID))
	}
	if meta.Model != "" {
		fmt.Fprintf(&b, "- **Model:** `%s`\n", sanitizeInline(meta.Model))
	}
	ts := meta.StartedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	fmt.Fprintf(&b, "- **Timestamp:** %s\n\n---\n\n", ts.UTC().Format(time.RFC3339))
	return b.String()
}

// renderEntries formats a slice of BranchEntry items into Markdown.
// It pairs tool calls on assistant entries with following toolResult entries
// in the same slice so each tool invocation renders call args and bounded result together.
func renderEntries(entries []sdk.BranchEntry) string {
	if len(entries) == 0 {
		return ""
	}
	consumed := make([]bool, len(entries))
	var b strings.Builder

	for i := range entries {
		if consumed[i] {
			continue
		}
		e := entries[i]
		switch e.Type {
		case "compaction":
			b.WriteString("> *Context compacted.*\n\n")
			continue
		case "branch_summary":
			if text := strings.TrimSpace(e.Content); text != "" {
				b.WriteString("> **Branch summary:** ")
				b.WriteString(strings.ReplaceAll(text, "\n", "\n> "))
				b.WriteString("\n\n")
			}
			continue
		case "custom_message":
			if text := strings.TrimSpace(e.Content); text != "" {
				b.WriteString(text)
				b.WriteString("\n\n")
			}
			continue
		case "message":
			// handled below
		default:
			continue
		}

		switch e.Role {
		case "user":
			renderUser(&b, e.Content)
		case "bashExecution":
			renderUser(&b, e.Content)
		case "assistant":
			renderAssistant(&b, entries, i, consumed)
		case "toolResult":
			renderToolResultOnly(&b, e)
		}
	}
	return b.String()
}

func renderUser(b *strings.Builder, content string) {
	b.WriteString("## User\n\n")
	text := strings.TrimSpace(content)
	if text == "" {
		b.WriteString("*(empty)*\n\n")
		return
	}
	b.WriteString(text)
	b.WriteString("\n\n")
}

func renderAssistant(b *strings.Builder, entries []sdk.BranchEntry, idx int, consumed []bool) {
	e := entries[idx]

	if thinking := strings.TrimSpace(e.Thinking); thinking != "" {
		b.WriteString("<details><summary>Thinking</summary>\n\n")
		b.WriteString(thinking)
		b.WriteString("\n\n</details>\n\n")
	}

	for _, tc := range e.ToolCalls {
		name := tc.Name
		if name == "" {
			name = "unknown"
		}
		fmt.Fprintf(b, "### Tool: %s\n\n", sanitizeInline(name))

		argsText, lang := formatToolArgs(tc.Args)
		if argsText != "" {
			writeFencedBlock(b, lang, argsText)
			b.WriteByte('\n')
		}

		if resIdx, ok := matchToolResult(entries, idx+1, consumed, tc); ok {
			consumed[resIdx] = true
			writeToolResultBlock(b, entries[resIdx])
		}
	}

	if text := strings.TrimSpace(e.Content); text != "" {
		b.WriteString("## Assistant\n\n")
		b.WriteString(text)
		b.WriteString("\n\n")
	}
}

func renderToolResultOnly(b *strings.Builder, e sdk.BranchEntry) {
	name := e.ToolName
	if name == "" {
		name = "unknown"
	}
	fmt.Fprintf(b, "### Tool: %s\n\n", sanitizeInline(name))
	writeToolResultBlock(b, e)
}

func matchToolResult(entries []sdk.BranchEntry, start int, consumed []bool, tc sdk.ToolCallInfo) (int, bool) {
	if tc.ID != "" {
		for j := start; j < len(entries); j++ {
			if consumed[j] || entries[j].Type != "message" || entries[j].Role != "toolResult" {
				continue
			}
			if entries[j].ToolCallID == tc.ID {
				return j, true
			}
		}
	}
	for j := start; j < len(entries); j++ {
		if consumed[j] {
			continue
		}
		if entries[j].Type == "message" && entries[j].Role == "user" {
			break
		}
		if entries[j].Type == "message" && entries[j].Role == "toolResult" && entries[j].ToolCallID == "" {
			if tc.Name == "" || entries[j].ToolName == "" || entries[j].ToolName == tc.Name {
				return j, true
			}
		}
	}
	return 0, false
}

func writeToolResultBlock(b *strings.Builder, res sdk.BranchEntry) {
	label := "**Result:**"
	if res.IsError {
		label = "**Result (error):**"
	}
	b.WriteString(label)
	b.WriteString("\n\n")
	bounded := boundText(strings.TrimSpace(res.Content), maxToolResultBytes, maxToolResultLines)
	if bounded == "" {
		bounded = "(empty)"
	}
	writeFencedBlock(b, "text", bounded)
	b.WriteByte('\n')
}

func formatToolArgs(raw string) (formatted, lang string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", "json"
	}
	var buf bytes.Buffer
	if json.Valid([]byte(trimmed)) && json.Indent(&buf, []byte(trimmed), "", "  ") == nil {
		return boundText(buf.String(), maxToolArgsBytes, 0), "json"
	}
	return boundText(trimmed, maxToolArgsBytes, 0), "text"
}

// writeFencedBlock writes content inside a backtick fence longer than any
// backtick run present inside content.
func writeFencedBlock(b *strings.Builder, lang, content string) {
	fenceLen := 3
	run := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			if run >= fenceLen {
				fenceLen = run + 1
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", fenceLen)
	b.WriteString(fence)
	if lang != "" {
		b.WriteString(lang)
	}
	b.WriteByte('\n')
	b.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(fence)
	b.WriteByte('\n')
}

// boundText truncates s to at most maxLines lines and maxBytes UTF-8 bytes,
// appending a concise truncation note when trimmed.
func boundText(s string, maxBytes, maxLines int) string {
	if s == "" {
		return ""
	}
	origBytes := len(s)
	truncated := false

	if maxLines > 0 {
		lines := strings.SplitAfter(s, "\n")
		if len(lines) > maxLines {
			s = strings.TrimRight(strings.Join(lines[:maxLines], ""), "\n")
			truncated = true
		}
	}
	if maxBytes > 0 && len(s) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimRight(s[:cut], "\n")
		truncated = true
	}
	if truncated {
		return fmt.Sprintf("%s\n... (truncated, %d bytes total)", s, origBytes)
	}
	return s
}

func sanitizeInline(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
