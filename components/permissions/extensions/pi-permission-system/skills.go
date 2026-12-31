package pi_permission_system

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Port of the skill-read gate (src/handlers/gates/skill-read.ts), the skill file ownership of
// src/path/skill-files.ts, and the skill catalogues of the system prompt
// (src/exposure/skill-prompt-sanitizer.ts: parseAllSkillPromptSections, listedSkills, withoutDeniedSkills). A `read` of
// a file inside a listed skill is decided by the `skill` surface for every skill that owns it — a skill's deny blocks
// reading its files, a skill's ask asks; the rule is resolved at the call, never carried from the prompt.

type skillPromptEntry struct{ name, description, location string }

// skillLocation is a skill the prompt lists: its name and the file it was loaded from.
type skillLocation struct {
	name, filePath string
}

// skillEntry is a listed skill the policy does not deny, with its location and base directory made comparable.
type skillEntry struct {
	name, state       string
	location, baseDir string
}

var (
	skillBlockRegexp       = regexp.MustCompile(`<skill>((?s:.*?))</skill>`)
	skillNameRegexp        = regexp.MustCompile(`<name>((?s:.*?))</name>`)
	skillDescriptionRegexp = regexp.MustCompile(`<description>((?s:.*?))</description>`)
	skillLocationRegexp    = regexp.MustCompile(`<location>((?s:.*?))</location>`)
	xmlEntities            = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'")
)

func decodeXML(s string) string {
	// The original replaces &amp; last, so "&amp;lt;" becomes "&lt;", not "<".
	return strings.ReplaceAll(xmlEntities.Replace(s), "&amp;", "&")
}

// parseAllSkillPromptSections returns the entries of every <available_skills> block, one slice per block.
func parseAllSkillPromptSections(prompt string) [][]skillPromptEntry {
	const open, close = "<available_skills>", "</available_skills>"
	var sections [][]skillPromptEntry
	for start := 0; start < len(prompt); {
		i := strings.Index(prompt[start:], open)
		if i < 0 {
			break
		}
		i += start
		j := strings.Index(prompt[i+len(open):], close)
		if j < 0 {
			break
		}
		j += i + len(open)
		var entries []skillPromptEntry
		for _, m := range skillBlockRegexp.FindAllStringSubmatch(prompt[i+len(open):j], -1) {
			name, description, location := skillNameRegexp.FindStringSubmatch(m[1]), skillDescriptionRegexp.FindStringSubmatch(m[1]),
				skillLocationRegexp.FindStringSubmatch(m[1])
			if name == nil || description == nil || location == nil {
				continue
			}
			e := skillPromptEntry{decodeXML(jsTrim(name[1])), decodeXML(jsTrim(description[1])), decodeXML(jsTrim(location[1]))}
			if e.name == "" || e.location == "" {
				continue
			}
			entries = append(entries, e)
		}
		sections = append(sections, entries)
		start = j + len(close)
	}
	return sections
}

// listedSkills returns every skill the prompt's <available_skills> catalogues list, whatever policy says of them:
// a denied or hidden skill's files are the ones a read must still be checked against (listedSkills).
func listedSkills(prompt string) []skillLocation {
	var out []skillLocation
	for _, section := range parseAllSkillPromptSections(prompt) {
		for _, e := range section {
			out = append(out, skillLocation{name: e.name, filePath: e.location})
		}
	}
	return out
}

// listedSkillEntries is listedSkills with the prompt's raw file locations preserved (for the gate).
func listedSkillEntries(prompt string) []skillLocation { return listedSkills(prompt) }

// isWithinDir is the isWithin of the platform's flavor: the directory itself or a path below it. The parent and
// its prefix are outside, judged with the platform's separator so a Windows `..` is caught too.
func isWithinDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	if path == dir {
		return true
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ── skill file ownership (src/path/skill-files.ts) ───────────────────────────

// accessPath is a path's lexical and canonical (symlink-resolved) forms.
type accessPath struct {
	lexical, canonical string
}

func accessPathFor(raw, cwd string) accessPath {
	lexical := comparablePath(raw, cwd)
	canonical := ""
	if lexical != "" {
		canonical = canonicalizePath(lexical)
	}
	return accessPath{lexical: lexical, canonical: canonical}
}

// nativeReadAccessPath is the file Pi's built-in read opens for raw (Unicode spaces, @, ~, file:// URL, cwd).
func nativeReadAccessPath(raw, cwd string) accessPath {
	lexical := resolveNativeToolTarget(wrappingQuote.ReplaceAllString(jsTrim(raw), ""), cwd)
	if lexical != "" && !filepath.IsAbs(lexical) && cwd != "" {
		lexical = filepath.Join(cwd, lexical)
	}
	canonical := ""
	if lexical != "" {
		canonical = canonicalizePath(lexical)
	}
	return accessPath{lexical: lexical, canonical: canonical}
}

type placedSkill struct {
	name       string
	file       accessPath
	folder     accessPath
	ownsFolder bool
}

func foldSkillPath(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	}
	return p
}

func skillForm(a accessPath, boundary bool) string {
	if boundary {
		if a.canonical != "" {
			return foldSkillPath(a.canonical)
		}
		return ""
	}
	return foldSkillPath(a.lexical)
}

func skillWithin(path, dir string) bool {
	if runtime.GOOS == "windows" {
		return isWithinDir(strings.ToLower(path), strings.ToLower(dir))
	}
	return isWithinDir(path, dir)
}

func entryExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// placesOf is SkillFiles.placesOf: where a skill's location may lie, as written and (unless it is an absolute path
// to an existing entry) also as `read` would interpret it. A folder holding SKILL.md owns the folder; a loose .md
// file is a single-file skill owning only its file.
// skillDirname is Node's path.dirname for the location's own spelling: it does not collapse repeated
// separators, so a `file:///…` location's folder stays a URL instead of becoming `file:/…`.
func skillDirname(path string) string {
	i := strings.LastIndexAny(path, `/\`)
	if i < 0 {
		return "."
	}
	if i == 0 {
		return string(path[0])
	}
	return path[:i]
}

func placesOf(skill skillLocation, cwd string) []placedSkill {
	loc := normalizePathPolicyLiteral(skill.filePath)
	if loc == "" {
		return nil
	}
	dir := skillDirname(loc)
	folderLiteral := dir + string(filepath.Separator)
	if dir == string(filepath.Separator) {
		folderLiteral = dir
	}
	ownsFolder := filepath.Base(loc) == "SKILL.md"
	asWritten := placedSkill{
		name:       skill.name,
		file:       accessPathFor(loc, cwd),
		folder:     accessPathFor(folderLiteral, cwd),
		ownsFolder: ownsFolder,
	}
	if (strings.HasPrefix(loc, "/") || filepath.IsAbs(loc)) && entryExists(asWritten.file.lexical) {
		return []placedSkill{asWritten}
	}
	fallback := placedSkill{
		name:       skill.name,
		file:       nativeReadAccessPath(loc, cwd),
		folder:     nativeReadAccessPath(folderLiteral, cwd),
		ownsFolder: ownsFolder,
	}
	return []placedSkill{asWritten, fallback}
}

// mostSpecificOwners is SkillFiles.mostSpecificOwners: the skills whose own file it is, else those with the
// longest folder containing it, so a skill nested in another keeps its own files. A skill's file settles the
// matter only when it is not itself a link into another location.
func mostSpecificOwners(placed []placedSkill, target string, boundary bool) []string {
	if target == "" {
		return nil
	}
	var exactNames []string
	sawUnlinked := false
	seenName := map[string]bool{}
	for _, p := range placed {
		if skillForm(p.file, boundary) != target {
			continue
		}
		if !sawUnlinked {
			base := filepath.Base(p.file.lexical)
			join := filepath.Join(skillForm(p.folder, boundary), base)
			if runtime.GOOS == "windows" {
				join = strings.ToLower(join)
			}
			if join == target {
				sawUnlinked = true
			}
		}
		if !seenName[p.name] {
			seenName[p.name] = true
			exactNames = append(exactNames, p.name)
		}
	}
	if sawUnlinked {
		return exactNames
	}
	type root struct {
		name string
		path string
	}
	var containing []root
	deepest := -1
	for _, p := range placed {
		if !p.ownsFolder {
			continue
		}
		r := skillForm(p.folder, boundary)
		if r == "" || !skillWithin(target, r) {
			continue
		}
		containing = append(containing, root{p.name, r})
		if len(r) > deepest {
			deepest = len(r)
		}
	}
	out := append([]string{}, exactNames...)
	for _, c := range containing {
		if len(c.path) == deepest && !seenName[c.name] {
			seenName[c.name] = true
			out = append(out, c.name)
		}
	}
	return out
}

// skillOwners returns the names of the skills whose files include target (SkillFiles.ownersOf): the most specific
// owners under the lexical form, union the most specific owners under the canonical form so a symlink cannot hide
// whose file it is.
func skillOwners(target accessPath, skills []skillLocation, cwd string) []string {
	var placed []placedSkill
	for _, s := range skills {
		placed = append(placed, placesOf(s, cwd)...)
	}
	var out []string
	seen := map[string]bool{}
	add := func(names []string) {
		for _, n := range names {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	add(mostSpecificOwners(placed, skillForm(target, false), false))
	add(mostSpecificOwners(placed, skillForm(target, true), true))
	return out
}

// ── prompt visibility and the gate ───────────────────────────────────────────

// visibleSkillEntries lists the prompt's skills the policy does not deny, in catalogue order (withoutDeniedSkills).
func (p *Policy) visibleSkillEntries(prompt, cwd string) []skillEntry {
	var out []skillEntry
	for _, section := range parseAllSkillPromptSections(prompt) {
		for _, e := range section {
			state := Evaluate("skill", e.name, p.rules, PosixPathFlavor, "").Action
			if state == "deny" {
				continue
			}
			out = append(out, skillEntry{name: e.name, state: state, location: comparablePath(e.location, cwd),
				baseDir: comparablePath(filepath.Dir(e.location), cwd)})
		}
	}
	return out
}

// findSkillPathMatch is the old prompt-entry lookup (least specific owners), kept for the prompt-sanitizer
// exercises: the gate itself uses skillOwners over the raw listed locations.
func findSkillPathMatch(path string, entries []skillEntry) *skillEntry {
	if path == "" {
		return nil
	}
	for i := range entries {
		if entries[i].location != "" && path == entries[i].location {
			return &entries[i]
		}
	}
	var best *skillEntry
	for i := range entries {
		if !isWithinDir(path, entries[i].baseDir) {
			continue
		}
		if best == nil || len(entries[i].baseDir) > len(best.baseDir) {
			best = &entries[i]
		}
	}
	return best
}

// skillRead is the skill-read gate for a `read` call: every skill that owns the path is resolved on the `skill`
// surface at the call, and the most restrictive wins (deny > ask > allow). A deny blocks with the policy denial
// text; an ask asks about the skill, carrying no session option, as in the original.
func skillRead(p *Policy, tool string, input map[string]any, skills []skillLocation, cwd string, session Ruleset) Verdict {
	if tool != "read" || len(skills) == 0 {
		return Verdict{}
	}
	path, _ := input["path"].(string)
	if path == "" {
		return Verdict{}
	}
	target := nativeReadAccessPath(path, cwd)
	owners := skillOwners(target, skills, cwd)
	if len(owners) == 0 {
		return Verdict{}
	}
	type verdict struct {
		name string
		rule Rule
	}
	var worst verdict
	have := false
	for _, name := range owners {
		r := evaluateWithSessionLayer("skill", []string{name}, p.rules, session, PosixPathFlavor).Rule
		if !have || restrictiveness[r.Action] > restrictiveness[worst.rule.Action] {
			worst = verdict{name, r}
			have = true
		}
		if r.Action == "deny" {
			break
		}
	}
	if !have || worst.rule.Action == "allow" {
		return Verdict{}
	}
	if worst.rule.Action == "deny" {
		return Verdict{Block: true, Reason: tagged(denySentence("skill", worst.rule))}
	}
	if p.autoApprove {
		return Verdict{}
	}
	a := skillAsk(worst.name, "read")
	return Verdict{Ask: &a}
}

// promptText is the system prompt of a before_agent_start event, a string or a list of strings.
func promptText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, s := range x {
			if t, ok := s.(string); ok {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// withoutDeniedSkills filters skills the policy denies by name (withoutDeniedSkills).
func withoutDeniedSkills(skills []skillLocation, p *Policy) []skillLocation {
	var out []skillLocation
	for _, s := range skills {
		if Evaluate("skill", s.name, p.rules, PosixPathFlavor, "").Action != "deny" {
			out = append(out, s)
		}
	}
	return out
}
