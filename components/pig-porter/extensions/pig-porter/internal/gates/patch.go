package gates

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// PatchFinding describes a patch-hygiene violation in a .patch/.diff file.
type PatchFinding struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Code    string `json:"code"` // BAD_DIFF_PREFIX | PERSONAL_PATH | AI_TRAILER | LOCAL_REPLACE_LEAK | NO_PATCH_FILES | INVALID_PATCH
	Message string `json:"message"`
}

// PatchCheckOptions configures CheckPatchHygiene.
type PatchCheckOptions struct {
	PatchFiles []string
	PatchDir   string
}

// PatchCheckReport summarizes patch-hygiene verification across one or more patch files.
type PatchCheckReport struct {
	FilesChecked int            `json:"filesChecked"`
	Findings     []PatchFinding `json:"findings,omitempty"`
}

// OK reports whether zero patch-hygiene violations were found.
func (r *PatchCheckReport) OK() bool {
	return r != nil && len(r.Findings) == 0 && r.FilesChecked > 0
}

// FormatMarkdown renders PatchCheckReport as a concise Markdown summary.
func (r *PatchCheckReport) FormatMarkdown() string {
	var b strings.Builder
	b.WriteString("# Patch Hygiene Report\n\n")
	verdict := "PASS"
	if !r.OK() {
		verdict = "FAIL"
	}
	fmt.Fprintf(&b, "- **Verdict:** **%s** (%d file(s) checked, %d finding(s))\n", verdict, r.FilesChecked, len(r.Findings))
	if len(r.Findings) > 0 {
		b.WriteString("\n## Findings\n\n")
		for _, f := range r.Findings {
			if f.Line > 0 {
				fmt.Fprintf(&b, "- `%s:%d` [%s] %s\n", f.File, f.Line, f.Code, f.Message)
			} else {
				fmt.Fprintf(&b, "- `%s` [%s] %s\n", f.File, f.Code, f.Message)
			}
		}
	}
	return b.String()
}

var (
	hunkHeaderRe     = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	diffGitStandard  = regexp.MustCompile(`^diff --git ("?a/[^"]+"?) ("?b/[^"]+"?)$`)
	inlineReplaceRe  = regexp.MustCompile(`^\s*replace\s+\S+(?:\s+\S+)?\s*=>\s*(\S+)\s*$`)
)

// CheckPatchHygiene verifies patch files for standard a/ b/ (--no-mnemonic-prefix)
// diff headers, zero personal macOS home paths, zero AI trailers,
// and zero local go.mod replace leaks.
func CheckPatchHygiene(opts PatchCheckOptions) (*PatchCheckReport, error) {
	rep := &PatchCheckReport{}

	var files []string
	seen := make(map[string]bool)
	addFile := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			files = append(files, clean)
		}
	}
	for _, f := range opts.PatchFiles {
		addFile(f)
	}
	if strings.TrimSpace(opts.PatchDir) != "" {
		entries, err := os.ReadDir(opts.PatchDir)
		if err != nil {
			return nil, fmt.Errorf("read patch dir %q: %w", opts.PatchDir, err)
		}
		var dirFiles []string
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext == ".patch" || ext == ".diff" {
				dirFiles = append(dirFiles, filepath.Join(opts.PatchDir, e.Name()))
			}
		}
		sort.Strings(dirFiles)
		for _, f := range dirFiles {
			addFile(f)
		}
	}

	if len(files) == 0 {
		rep.Findings = append(rep.Findings, PatchFinding{
			File:    filepath.ToSlash(opts.PatchDir),
			Code:    "NO_PATCH_FILES",
			Message: "no .patch or .diff files found to check",
		})
		return rep, nil
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read patch %q: %w", f, err)
		}
		rep.FilesChecked++
		display := filepath.ToSlash(f)
		checkSinglePatch(display, string(raw), rep)
	}
	return rep, nil
}

func checkSinglePatch(file, content string, rep *PatchCheckReport) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	var (
		oldRem, newRem  int
		inHunk          bool
		sawDiffHeader   bool
		currentTarget   string
		inGoModReplace  bool
		binaryFilePatch bool
	)

	for idx, line := range lines {
		lineNum := idx + 1

		if inHunk {
			switch {
			case strings.HasPrefix(line, `\ No newline`):
				continue
			case strings.HasPrefix(line, "-"):
				if oldRem > 0 {
					oldRem--
				}
				if oldRem == 0 && newRem == 0 {
					inHunk = false
				}
				continue
			case strings.HasPrefix(line, "+"):
				if newRem > 0 {
					newRem--
				}
				if oldRem == 0 && newRem == 0 {
					inHunk = false
				}
				added := line[1:]
				checkPatchLineContent(file, lineNum, added, currentTarget, &inGoModReplace, true, rep)
				continue
			case strings.HasPrefix(line, " "):
				if oldRem > 0 {
					oldRem--
				}
				if newRem > 0 {
					newRem--
				}
				if oldRem == 0 && newRem == 0 {
					inHunk = false
				}
				// Track context `replace (` block state in go.mod.
				if isGoModPath(currentTarget) {
					trimmed := strings.TrimSpace(line[1:])
					if strings.HasPrefix(trimmed, "replace (") || trimmed == "replace(" {
						inGoModReplace = true
					} else if inGoModReplace && (trimmed == ")" || strings.HasPrefix(trimmed, ")")) {
						inGoModReplace = false
					}
				}
				continue
			default:
				// Early hunk termination (malformed or truncated).
				inHunk = false
				oldRem, newRem = 0, 0
			}
		}

		// Outside hunk: check diff headers and commit message / metadata.
		if strings.HasPrefix(line, "diff --git ") {
			sawDiffHeader = true
			inGoModReplace = false
			binaryFilePatch = false
			if !diffGitStandard.MatchString(line) {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "BAD_DIFF_PREFIX",
					Message: fmt.Sprintf("non-standard diff --git header (expected a/ b/ --no-mnemonic-prefix): %s", line),
				})
			} else {
				m := diffGitStandard.FindStringSubmatch(line)
				currentTarget = strings.TrimPrefix(strings.Trim(m[2], `"`), "b/")
			}
			continue
		}

		if line == "GIT binary patch" || strings.HasPrefix(line, "Binary files ") {
			sawDiffHeader = true
			binaryFilePatch = true
			continue
		}

		if strings.HasPrefix(line, "--- ") {
			sawDiffHeader = true
			p := strings.TrimSpace(strings.TrimPrefix(line, "--- "))
			pNoQuote := strings.Trim(p, `"`)
			if pNoQuote != "/dev/null" && !strings.HasPrefix(pNoQuote, "a/") {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "BAD_DIFF_PREFIX",
					Message: fmt.Sprintf("non-standard --- header (expected a/ or /dev/null): %s", line),
				})
			}
			continue
		}

		if strings.HasPrefix(line, "+++ ") {
			sawDiffHeader = true
			p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
			pNoQuote := strings.Trim(p, `"`)
			if pNoQuote != "/dev/null" && !strings.HasPrefix(pNoQuote, "b/") {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "BAD_DIFF_PREFIX",
					Message: fmt.Sprintf("non-standard +++ header (expected b/ or /dev/null): %s", line),
				})
			} else if strings.HasPrefix(pNoQuote, "b/") {
				currentTarget = strings.TrimPrefix(pNoQuote, "b/")
			}
			continue
		}

		if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
			oldCount := 1
			if m[2] != "" {
				if v, err := strconv.Atoi(m[2]); err == nil {
					oldCount = v
				}
			}
			newCount := 1
			if m[4] != "" {
				if v, err := strconv.Atoi(m[4]); err == nil {
					newCount = v
				}
			}
			oldRem = oldCount
			newRem = newCount
			inHunk = oldRem > 0 || newRem > 0
			continue
		}

		if !binaryFilePatch {
			checkPatchLineContent(file, lineNum, line, currentTarget, &inGoModReplace, false, rep)
		}
	}

	if !sawDiffHeader {
		rep.Findings = append(rep.Findings, PatchFinding{
			File:    file,
			Code:    "INVALID_PATCH",
			Message: "patch contains no unified diff headers",
		})
	}
}

var (
	personalUsersPrefix = "/Us" + "ers/"
	aiCoAuthorMarker    = "co-authored-" + "by:"
	aiGeneratedMarker   = "generated " + "with"
)

func checkPatchLineContent(
	file string,
	lineNum int,
	text string,
	currentTarget string,
	inGoModReplace *bool,
	isAddedLine bool,
	rep *PatchCheckReport,
) {
	if strings.Contains(text, personalUsersPrefix) {
		rep.Findings = append(rep.Findings, PatchFinding{
			File:    file,
			Line:    lineNum,
			Code:    "PERSONAL_PATH",
			Message: "personal " + personalUsersPrefix + " path leak detected",
		})
	}

	low := strings.ToLower(text)
	if strings.Contains(low, aiCoAuthorMarker) || strings.Contains(low, aiGeneratedMarker+" ") || strings.HasPrefix(strings.TrimSpace(low), aiGeneratedMarker) {
		rep.Findings = append(rep.Findings, PatchFinding{
			File:    file,
			Line:    lineNum,
			Code:    "AI_TRAILER",
			Message: "AI attribution trailer detected",
		})
	}

	if !isAddedLine {
		return
	}

	// Check local replace leaks on added lines in go.mod (or inline replace directives).
	codePart := text
	if idx := strings.Index(codePart, "//"); idx >= 0 {
		codePart = codePart[:idx]
	}
	trimmed := strings.TrimSpace(codePart)
	if trimmed == "" {
		return
	}

	if isGoModPath(currentTarget) {
		if strings.HasPrefix(trimmed, "replace (") || trimmed == "replace(" {
			*inGoModReplace = true
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, "replace"), "("))
			if strings.HasSuffix(rest, ")") {
				*inGoModReplace = false
				rest = strings.TrimSpace(strings.TrimSuffix(rest, ")"))
			}
			if repSpec, ok := parseReplaceSpec(lineNum, rest); ok && isLocalReplaceTarget(repSpec.target) {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "LOCAL_REPLACE_LEAK",
					Message: fmt.Sprintf("local go.mod replace leak: %s => %s", repSpec.oldMod, repSpec.target),
				})
			}
			return
		}
		if *inGoModReplace {
			if trimmed == ")" || strings.HasPrefix(trimmed, ")") {
				*inGoModReplace = false
				return
			}
			if repSpec, ok := parseReplaceSpec(lineNum, trimmed); ok && isLocalReplaceTarget(repSpec.target) {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "LOCAL_REPLACE_LEAK",
					Message: fmt.Sprintf("local go.mod replace leak: %s => %s", repSpec.oldMod, repSpec.target),
				})
			}
			return
		}
		if strings.HasPrefix(trimmed, "replace ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "replace"))
			if repSpec, ok := parseReplaceSpec(lineNum, rest); ok && isLocalReplaceTarget(repSpec.target) {
				rep.Findings = append(rep.Findings, PatchFinding{
					File:    file,
					Line:    lineNum,
					Code:    "LOCAL_REPLACE_LEAK",
					Message: fmt.Sprintf("local go.mod replace leak: %s => %s", repSpec.oldMod, repSpec.target),
				})
			}
			return
		}
	} else if m := inlineReplaceRe.FindStringSubmatch(trimmed); m != nil && isLocalReplaceTarget(m[1]) {
		rep.Findings = append(rep.Findings, PatchFinding{
			File:    file,
			Line:    lineNum,
			Code:    "LOCAL_REPLACE_LEAK",
			Message: fmt.Sprintf("local replace leak: => %s", m[1]),
		})
	}
}

func isGoModPath(p string) bool {
	return p == "go.mod" || strings.HasSuffix(p, "/go.mod")
}
