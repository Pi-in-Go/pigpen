// Package fleet implements multi-repo Piglet fleet discovery, strict Markdown
// table parsing, STATUS.jsonl auditing and deterministic repair, and
// cross-repo gap aggregation.
package fleet

import (
	"strings"
)

// MarkdownTable represents a parsed GitHub-Flavored Markdown table.
type MarkdownTable struct {
	Headers    []string
	Rows       [][]string
	StartLine  int // 1-based line number of header row
	ColumnErrs []string
}

// ParseMarkdownTables extracts all GitHub-Flavored Markdown tables from md.
// It properly handles escaped pipes (\|), inline code spans (`...`), optional
// argument brackets ([a\|b]), missing columns, and <br> / continuation lines.
func ParseMarkdownTables(md string) []MarkdownTable {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var tables []MarkdownTable

	inFence := false
	fenceChar := byte(0)

	i := 0
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			i++
			continue
		}
		if inFence {
			i++
			continue
		}

		// A Markdown table starts with a header row containing '|' followed by a separator row.
		if i+1 < len(lines) && looksLikeTableRow(lines[i]) && isSeparatorRow(lines[i+1]) {
			headers := SplitMarkdownRow(lines[i])
			sepCols := SplitMarkdownRow(lines[i+1])
			if len(headers) > 0 && len(sepCols) > 0 {
				tbl := MarkdownTable{
					Headers:   headers,
					StartLine: i + 1,
				}
				if len(headers) != len(sepCols) {
					tbl.ColumnErrs = append(tbl.ColumnErrs,
						"header/separator column count mismatch")
				}
				i += 2
				for i < len(lines) {
					rowTrim := strings.TrimSpace(lines[i])
					if rowTrim == "" {
						break
					}
					if strings.HasPrefix(rowTrim, "#") || strings.HasPrefix(rowTrim, "```") || strings.HasPrefix(rowTrim, "~~~") {
						break
					}
					if !looksLikeTableRow(lines[i]) {
						// Continuation line for previous row's last cell if indented or prose.
						if len(tbl.Rows) > 0 {
							last := tbl.Rows[len(tbl.Rows)-1]
							last[len(last)-1] = strings.TrimSpace(last[len(last)-1] + " " + rowTrim)
							i++
							continue
						}
						break
					}
					cells := SplitMarkdownRow(lines[i])
					if len(cells) < len(headers) {
						tbl.ColumnErrs = append(tbl.ColumnErrs,
							"row has fewer columns than header")
						for len(cells) < len(headers) {
							cells = append(cells, "")
						}
					} else if len(cells) > len(headers) {
						tbl.ColumnErrs = append(tbl.ColumnErrs,
							"row has more columns than header")
					}
					for ci := range cells {
						cells[ci] = normalizeCellWhitespace(cells[ci])
					}
					tbl.Rows = append(tbl.Rows, cells)
					i++
				}
				tables = append(tables, tbl)
				continue
			}
		}
		i++
	}
	return tables
}

// ParseMarkdownTable returns the first Markdown table found in md, or nil if none.
func ParseMarkdownTable(md string) *MarkdownTable {
	tables := ParseMarkdownTables(md)
	if len(tables) == 0 {
		return nil
	}
	return &tables[0]
}

// SplitMarkdownRow splits a single Markdown table row into unescaped, trimmed cells.
// Pipes inside inline code spans (`...`, including multi-backtick spans) and
// backslash-escaped pipes (\|) are preserved as literal cell content rather than
// splitting columns.
func SplitMarkdownRow(line string) []string {
	s := strings.TrimSpace(line)
	if s == "" {
		return nil
	}
	// Strip optional leading pipe.
	if strings.HasPrefix(s, "|") {
		s = s[1:]
	}
	// Strip optional trailing unescaped pipe.
	if endsWithUnescapedPipe(s) {
		s = s[:len(s)-1]
	}

	var cells []string
	var cur strings.Builder
	inCode := false
	codeTicks := 0

	for i := 0; i < len(s); {
		ch := s[i]

		// Handle backtick code spans (single or multiple backticks).
		if ch == '`' {
			run := 0
			for i+run < len(s) && s[i+run] == '`' {
				run++
			}
			cur.WriteString(s[i : i+run])
			if !inCode {
				inCode = true
				codeTicks = run
			} else if run == codeTicks {
				inCode = false
				codeTicks = 0
			}
			i += run
			continue
		}

		// Handle escaped pipe \| both outside and inside code spans.
		if ch == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i += 2
			continue
		}

		// Split on unescaped pipe outside code spans.
		if ch == '|' && !inCode {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			i++
			continue
		}

		cur.WriteByte(ch)
		i++
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func endsWithUnescapedPipe(s string) bool {
	if !strings.HasSuffix(s, "|") {
		return false
	}
	bs := 0
	for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
		bs++
	}
	return bs%2 == 0
}

func looksLikeTableRow(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	// Must contain at least one unescaped pipe outside backticks (or leading/trailing pipe).
	if strings.HasPrefix(t, "|") {
		return true
	}
	inCode := false
	for i := 0; i < len(t); i++ {
		if t[i] == '`' {
			inCode = !inCode
			continue
		}
		if t[i] == '\\' && i+1 < len(t) {
			i++
			continue
		}
		if t[i] == '|' && !inCode {
			return true
		}
	}
	return false
}

func isSeparatorRow(line string) bool {
	if !looksLikeTableRow(line) {
		return false
	}
	cols := SplitMarkdownRow(line)
	if len(cols) == 0 {
		return false
	}
	for _, c := range cols {
		c = strings.TrimSpace(c)
		if c == "" {
			return false
		}
		c = strings.TrimPrefix(c, ":")
		c = strings.TrimSuffix(c, ":")
		if len(c) < 1 {
			return false
		}
		for i := 0; i < len(c); i++ {
			if c[i] != '-' {
				return false
			}
		}
	}
	return true
}

func normalizeCellWhitespace(s string) string {
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = strings.ReplaceAll(s, "<br>", "\n")
	return strings.TrimSpace(s)
}
