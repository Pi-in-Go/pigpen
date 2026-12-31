package pi_permission_system

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// The path and external_directory gates: the cross-cutting gates of handlers/gates/path.ts and
// external-directory.ts over the path a call names, and a word-level scan of a simple bash
// command's words. Paths resolve against cwd; match values carry the lexical absolute path, its
// cwd-relative alias, the `..`-resolved typed spelling, and the symlink-resolved canonical alias.

// currentPathFlavor is the platform's path flavor: path surfaces fold case and separators on Windows, exactly on
// POSIX (path-surfaces.ts PATH_SURFACES routed through the session's PathFlavor).
var currentPathFlavor = func() PathFlavor {
	if runtime.GOOS == "windows" {
		return Win32PathFlavor
	}
	return PosixPathFlavor
}()

// readOnlyPathTools are the path-bearing tools that only read the filesystem (READ_ONLY_PATH_BEARING_TOOLS).
var readOnlyPathTools = map[string]bool{"read": true, "find": true, "grep": true, "ls": true}

// capabilitySurfaceForTool is the narrowest family surface a tool's identity proves (capabilitySurfaceForTool):
// the read-only tools prove a read, write proves a write, everything else proves nothing and reaches the bare
// family, whose members are folded most-restrictive.
func capabilitySurfaceForTool(family, tool string) string {
	switch {
	case readOnlyPathTools[tool]:
		return family + "_read"
	case tool == "write":
		return family + "_write"
	}
	return family
}

// capabilitySurfaceForEffect is capabilitySurfaceForEffect: a proven read or write names its directional member,
// an unproven effect reaches the bare family.
func capabilitySurfaceForEffect(family, effect string) string {
	switch effect {
	case "read", "write":
		return family + "_" + effect
	}
	return family
}

// surfaceFamilyOf is the family a surface belongs to (surfaceFamilyOf): itself, unless it is one of the directional
// members of the path or external_directory families.
func surfaceFamilyOf(surface string) string {
	for _, suffix := range []string{"_read", "_write"} {
		if strings.HasSuffix(surface, suffix) {
			family := strings.TrimSuffix(surface, suffix)
			if family == "path" || family == "external_directory" {
				return family
			}
		}
	}
	return surface
}

// checkPathSurface answers one path-surface check: a bare family folds over both directional members, most
// restrictive first (the resolver's family fold); any other surface evaluates its values as aliases of one access
// (evaluateAnyValue).
func (p *Policy) checkPathSurface(surface string, values []string, session Ruleset) Found {
	members := sessionSurfaces // the two directional members of a bare family, else the surface itself
	if surface != "path" && surface != "external_directory" {
		return evaluateWithSessionLayer(surface, values, p.rules, session, currentPathFlavor)
	}
	worst := Found{}
	haveWorst := false
	for _, member := range members(surface) {
		found := evaluateWithSessionLayer(member, values, p.rules, session, currentPathFlavor)
		switch {
		case found.Rule.Action == "deny":
			return found
		case found.Rule.Action == "ask" && (!haveWorst || worst.Rule.Action != "ask"):
			worst, haveWorst = found, true
		case !haveWorst:
			worst, haveWorst = found, true
		}
	}
	return worst
}

// pathGateVerdict is a path gate's verdict for a check that resolved to deny or ask, and allow for allow.
func (p *Policy) pathGateVerdict(found Found, surface, value string) Verdict {
	switch found.Rule.Action {
	case "allow":
		return Verdict{}
	case "ask":
		return pathAsk(surface, found.Rule.Pattern, value)
	}
	return Verdict{Block: true, Reason: tagged(denySentence(surface, found.Rule))}
}

// denySentence is the original's policy-denial render in the port's compact clause style (agent-renderer.ts
// renderPolicyDenial): the surface, the rule when a config or session rule matched, and the operator's reason.
func denySentence(surface string, r Rule) string {
	var b strings.Builder
	b.WriteString("Denied by policy: '" + surface + "'")
	if r.Origin.Layer == "config" || r.Origin.Layer == "session" {
		b.WriteString(" (rule '" + r.Pattern + "')")
	}
	b.WriteString(".")
	if r.Reason != nil && *r.Reason != "" {
		b.WriteString(" Reason: " + *r.Reason + ".")
	}
	return b.String()
}

// extractToolPath is the path the cross-cutting gates read from a tool call: the `path` string input every
// path-bearing tool and, by convention, any other tool carries (getToolInputPath).
func extractToolPath(tool string, input map[string]any) string {
	if tool == "bash" || input == nil {
		return ""
	}
	p, _ := input["path"].(string)
	return jsTrim(p)
}

// pathGate is the cross-cutting path gate (describePathGate): it applies when the path-family check resolves to
// deny or ask through a rule the operator wrote — a config or session rule. When only the universal default fired
// the gate steps aside, so a config without a `path` key does not prompt on its paths (#58).
func (p *Policy) pathGate(tool, path, cwd string, session Ruleset) Verdict {
	if cwd == "" || path == "" {
		return Verdict{}
	}
	values := pathPolicyValues(path, cwd)
	if len(values) == 0 {
		return Verdict{}
	}
	surface := capabilitySurfaceForTool("path", tool)
	found := p.checkPathSurface(surface, values, session)
	if found.Rule.Action == "allow" {
		return Verdict{}
	}
	if !found.Rule.Origin.isConfig() && !found.Rule.Origin.isSession() {
		return Verdict{}
	}
	return p.pathGateVerdict(found, surface, path)
}

// externalDirectoryGate is the external-directory boundary gate (describeExternalDirectoryGate): it applies when
// the path resolves outside the working directory. Unlike the path gate it has no backward-compatibility skip —
// the original asks about an external path through the `external_directory` surface and, when the config names
// none, through the universal default.
func (p *Policy) externalDirectoryGate(tool, path, cwd string, session Ruleset) Verdict {
	if cwd == "" || path == "" {
		return Verdict{}
	}
	values := pathPolicyValues(path, cwd)
	if len(values) == 0 {
		return Verdict{}
	}
	if !pathOutsideCwd(path, cwd) {
		return Verdict{}
	}
	surface := capabilitySurfaceForTool("external_directory", tool)
	found := p.checkPathSurface(surface, values, session)
	return p.pathGateVerdict(found, surface, path)
}

// pathOutsideCwd judges the boundary on the canonical (symlink-resolved) form when one exists, else the lexical form.
func pathOutsideCwd(path, cwd string) bool {
	resolved := comparablePath(path, cwd)
	if resolved == "" {
		return false
	}
	base := cwd
	if c := canonicalizePath(resolved); c != "" {
		resolved = c
	}
	if c := canonicalizePath(base); c != "" {
		base = c
	}
	return !isWithinDir(resolved, base)
}

// ── path normalization values ────────────────────────────────────────────────

var wrappingQuote = regexp.MustCompile(`^['"]|['"]$`)

// normalizePathPolicyLiteral is normalizePathPolicyLiteral: trim, one wrapping quote at each end, the
// OpenCode-style leading @, and ~ / $HOME / ${HOME} expansion. It does not resolve against a base.
func normalizePathPolicyLiteral(value string) string {
	t := wrappingQuote.ReplaceAllString(jsTrim(value), "")
	if t == "" {
		return ""
	}
	t = strings.TrimPrefix(t, "@")
	return expandHomePath(t)
}

// comparablePath is normalizePathForComparison on POSIX: the policy literal resolved against cwd. "" when nothing is left.
func comparablePath(value, cwd string) string {
	t := normalizePathPolicyLiteral(value)
	if t == "" {
		return ""
	}
	if filepath.IsAbs(t) {
		return filepath.Clean(t)
	}
	if cwd == "" {
		return filepath.Clean(t)
	}
	return filepath.Join(cwd, t)
}

// resolveParentSegments resolves `.` and `..` segments in the text, as far as they go without a base
// (`src/../x` is `x`, `../x` stays). A value with no `..` is returned unchanged.
func resolveParentSegments(value string) string {
	seps := "/"
	if runtime.GOOS == "windows" {
		seps = `/\`
	}
	hasParent := false
	for i := 0; i+1 < len(value); i++ {
		if value[i] == '.' && value[i+1] == '.' && (i == 0 || strings.ContainsRune(seps, rune(value[i-1]))) {
			if i+2 == len(value) || strings.ContainsRune(seps, rune(value[i+2])) {
				hasParent = true
				break
			}
		}
	}
	if !hasParent {
		return value
	}
	sep := "/"
	if runtime.GOOS == "windows" {
		sep = `\`
	}
	absolute := strings.HasPrefix(value, sep) || (runtime.GOOS == "windows" && strings.HasPrefix(value, "/"))
	parts := strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(seps, r) })
	var stack []string
	for _, p := range parts {
		switch p {
		case "", ".":
		case "..":
			if len(stack) > 0 && stack[len(stack)-1] != ".." {
				stack = stack[:len(stack)-1]
			} else if !absolute {
				stack = append(stack, "..")
			}
		default:
			stack = append(stack, p)
		}
	}
	out := strings.Join(stack, sep)
	if absolute {
		out = sep + out
	}
	if out == "" {
		if absolute {
			return sep
		}
		return "."
	}
	return out
}

// canonicalizePath resolves symlinks best-effort: an existing path through EvalSymlinks, else the nearest
// existing ancestor resolved with the missing tail rejoined. Returns the cleaned lexical path on failure.
func canonicalizePath(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if r, err := filepath.EvalSymlinks(clean); err == nil {
		return r
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{r}, tail...)...)
		}
	}
	return clean
}

// pathPolicyValues are the lookup values for one path: the absolute lexical form, its cwd-relative alias inside
// cwd, the `..`-resolved typed spelling, and the canonical (symlink-resolved) alias when it differs.
func pathPolicyValues(pathValue, cwd string) []string {
	literal := normalizePathPolicyLiteral(pathValue)
	if literal == "" {
		return nil
	}
	if literal == "*" {
		return []string{"*"}
	}
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	absolute := comparablePath(pathValue, cwd)
	add(absolute)
	if absolute != "" && cwd != "" {
		base := comparablePath(cwd, cwd)
		if base != "" && absolute != base && isWithinDir(absolute, base) {
			if rel, err := filepath.Rel(base, absolute); err == nil && rel != "" && rel != "." {
				add(rel)
			}
		}
	}
	add(resolveParentSegments(literal))
	if absolute != "" {
		add(canonicalizePath(absolute))
	}
	return out
}

// ── the bash word scan ───────────────────────────────────────────────────────

// bashReadCommands and bashWriteCommands are the command names whose word arguments prove a direction for the
// bash path and external-directory gates (the original's command-effects table, a small subset): a read-only
// command's external words are reads, a writing command's are writes, and an unknown command proves nothing,
// so its words reach the bare family and are folded most-restrictive (fail-closed).
var (
	bashReadCommands = map[string]bool{
		"cat": true, "head": true, "tail": true, "less": true, "more": true, "ls": true, "dir": true, "wc": true,
		"file": true, "stat": true, "du": true, "df": true, "grep": true, "rg": true, "egrep": true, "fgrep": true,
		"diff": true, "cmp": true, "md5sum": true, "sha1sum": true, "sha256sum": true, "sha512sum": true, "cksum": true,
		"which": true, "whereis": true, "man": true, "echo": true, "printf": true, "pwd": true, "tree": true,
		"strings": true, "hexdump": true, "od": true, "sort": true, "uniq": true, "cut": true, "tr": true,
		"basename": true, "dirname": true, "realpath": true, "readlink": true, "test": true, "hostname": true,
		"uname": true, "date": true, "id": true, "whoami": true, "groups": true, "env": true, "printenv": true,
		"sleep": true, "true": true, "false": true,
	}
	bashWriteCommands = map[string]bool{
		"rm": true, "rmdir": true, "mv": true, "touch": true, "mkdir": true, "chmod": true, "chown": true,
		"chgrp": true, "ln": true, "tee": true, "dd": true, "truncate": true, "install": true, "cp": true,
	}
)

// commandDirectionOfWords reports the direction a command's words prove, peering through an indirection wrapper
// to the command it runs.
func commandDirectionOfWords(words []string) string {
	if len(words) == 0 {
		return "unproven"
	}
	if classifyWrapperWords(words) == "indirection" {
		if inner, ok := unwrapIndirection(words); ok && len(inner) > 0 {
			words = inner
		}
	}
	name := commandBasename(words[0])
	switch {
	case bashReadCommands[name]:
		return "read"
	case bashWriteCommands[name]:
		return "write"
	}
	return "unproven"
}

// tokenDirection is the direction a unit's words prove: "read", "write" or "unproven".
func tokenDirection(unit string) string {
	return commandDirectionOfWords(fieldWords(jsTrim(unit)))
}

// hasHomeToken reports whether a word opens with ~, $HOME or ${HOME} in a path-like way.
func hasHomeToken(word string) bool {
	_, ok := splitHomePrefix(word)
	return ok
}

// hasParentTraversal reports a `..` standing as a whole path segment.
func hasParentTraversal(word string) bool {
	for _, seg := range strings.FieldsFunc(word, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// isPathToken reports whether a word of a simple command looks like a filesystem path the external gate could
// judge: a POSIX absolute path, a Windows drive path, a UNC path, a home prefix (~ / $HOME / ${HOME}), or a
// path carrying a `..` segment.
func isPathToken(word string) bool {
	if word == "" || strings.HasPrefix(word, "-") {
		return false
	}
	if strings.HasPrefix(word, "/") {
		return true
	}
	if hasHomeToken(word) {
		return true
	}
	if len(word) >= 3 && word[1] == ':' && (word[2] == '\\' || word[2] == '/') {
		c := word[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	if hasParentTraversal(word) {
		return true
	}
	return false
}

// isRulePathToken is the broader classifier for cross-cutting path rules: the external gate's shapes plus
// dot-files, `./` relative paths, and any token carrying a separator (POSIX `/`, and `\` on Windows).
func isRulePathToken(word string) bool {
	if word == "" || strings.HasPrefix(word, "-") {
		return false
	}
	if idx := strings.IndexByte(word, '='); idx != -1 {
		slash := strings.IndexByte(word, '/')
		if slash == -1 || idx < slash {
			return false
		}
	}
	if strings.HasPrefix(word, "@") && !strings.HasPrefix(word, "@/") {
		return false
	}
	if i := strings.Index(word, "://"); i > 0 && !strings.HasPrefix(word, "/") {
		return false
	}
	if isPathToken(word) {
		return true
	}
	if strings.HasPrefix(word, ".") {
		return true
	}
	if strings.Contains(word, "/") {
		return true
	}
	if runtime.GOOS == "windows" && strings.Contains(word, `\`) {
		return true
	}
	return false
}

// redirectDirection is the direction a redirect operator proves for its target: "read" for the input forms, "write"
// for everything else.
func redirectDirection(operator string) string {
	if strings.HasPrefix(operator, "<") {
		return "read"
	}
	return "write"
}

// isRedirectOperator reports a bare redirect operator word: >, >>, &>, <, <<, <<-, <<<, or a digit prefix before one
// of the writing forms (2>, 1>>). Only an operator's target is judged by the operator; the rest of the unit keeps the
// command's own direction.
func isRedirectOperator(word string) bool {
	switch word {
	case ">", ">>", "&>", "<", "<<", "<<-", "<<<":
		return true
	}
	i := strings.IndexByte(word, '>')
	if i > 0 {
		digits := true
		for _, c := range word[:i] {
			if c < '0' || c > '9' {
				digits = false
				break
			}
		}
		return digits
	}
	return false
}

// foldCdTarget applies a literal `cd` target to base, returning the base for the following units. A target the
// shell computes (variables other than HOME/PWD, command substitution, `cd -`, globs) makes the base unknown (""),
// so later relative tokens are judged conservatively.
func foldCdTarget(base, unit string) (string, bool) {
	words := fieldWords(unit)
	if len(words) == 0 || commandBasename(words[0]) != "cd" {
		return base, false
	}
	var target string
	operandStarted := false
	for _, w := range words[1:] {
		if strings.HasPrefix(w, "-") && w != "--" {
			continue
		}
		if w == "--" && !operandStarted {
			continue
		}
		target = w
		operandStarted = true
		break
	}
	if !operandStarted {
		return homeDir(), true
	}
	if target == "-" || strings.ContainsAny(target, "*?$`") {
		// $HOME / ${HOME} alone is settled by splitHomePrefix below.
		if rest, ok := splitHomePrefix(target); ok {
			if rest == "" {
				return homeDir(), true
			}
			target = homeDir() + rest
		} else {
			return "", true
		}
	} else if rest, ok := splitHomePrefix(target); ok {
		if rest == "" {
			target = homeDir()
		} else {
			target = homeDir() + rest
		}
	}
	if strings.ContainsAny(target, "*?[") {
		return "", true
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target), true
	}
	if base == "" {
		return "", true
	}
	return filepath.Join(base, target), true
}

// bashGates scans a command's units word by word for paths, applying the cross-cutting path gate over every path
// token and the external-directory boundary gate over the ones outside the working directory. A redirect's target
// is judged by the operator; the effective directory folds each literal `cd`; a unit's command word is executed,
// not accessed as an operand.
func (p *Policy) bashExternalGate(cmd, cwd string, session Ruleset) Verdict {
	if cwd == "" {
		return Verdict{}
	}
	var best Verdict
	consider := func(v Verdict) {
		best = worstVerdict(best, v)
	}
	base := cwd
	for _, unit := range splitChainUnits(cmd) {
		words := fieldWords(unit)
		if len(words) == 0 {
			continue
		}
		defaultDirection := commandDirectionOfWords(words)
		first := 0
		if !isRedirectOperator(words[0]) && !isEnvAssignment(words[0]) {
			first = 1 // the unit's command word: executed, not accessed
		}
		judge := func(word, direction string) {
			if base == "" {
				return
			}
			values := pathPolicyValues(word, base)
			if len(values) == 0 {
				return
			}
			// The cross-cutting path gate: only config/session rules prompt (backward-compatibility skip, #58).
			pathSurface := capabilitySurfaceForEffect("path", direction)
			found := p.checkPathSurface(pathSurface, values, session)
			if found.Rule.Action != "allow" && (found.Rule.Origin.isConfig() || found.Rule.Origin.isSession()) {
				consider(p.pathGateVerdict(found, pathSurface, word))
			}
			if pathOutsideCwd(word, base) {
				extSurface := capabilitySurfaceForEffect("external_directory", direction)
				extFound := p.checkPathSurface(extSurface, values, session)
				if extFound.Rule.Action != "allow" {
					consider(p.pathGateVerdict(extFound, extSurface, word))
				}
			}
		}
		for i := first; i < len(words); i++ {
			word := words[i]
			if isRedirectOperator(word) {
				if i+1 < len(words) {
					i++
					judge(words[i], redirectDirection(word))
				}
				continue
			}
			if !bashPathArgCandidate(word, base) {
				continue
			}
			judge(word, defaultDirection)
		}
		if next, isCd := foldCdTarget(base, unit); isCd {
			base = next
		}
	}
	return best
}

// sessionWith is the composed ruleset the checks run on (kept for callers that need the flat view).
func (p *Policy) sessionWith(session Ruleset) Ruleset {
	if len(session) == 0 {
		return p.rules
	}
	out := make(Ruleset, 0, len(p.rules)+len(session))
	out = append(out, p.rules...)
	return append(out, session...)
}

// normalizeUnicodeSpaces is Pi's normalizeUnicodeSpaces: the Unicode space variants become a plain space.
func normalizeUnicodeSpaces(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\u00a0' || r == '\u202f' || r == '\u205f' || r == '\u3000' || (r >= '\u2000' && r <= '\u200a'):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// resolveNativeToolTarget mirrors Pi's built-in tool path resolution for the parts the port reads: Unicode
// spaces, one leading @, `~` expansion (not $HOME), a `file://` URL, then resolution against cwd.
func resolveNativeToolTarget(rawPath, cwd string) string {
	spaced := normalizeUnicodeSpaces(rawPath)
	unprefixed := strings.TrimPrefix(spaced, "@")
	if unprefixed == "~" {
		unprefixed = homeDir()
	} else if strings.HasPrefix(unprefixed, "~/") {
		unprefixed = filepath.Join(homeDir(), unprefixed[2:])
	}
	if strings.HasPrefix(unprefixed, "file://") {
		if u, err := url.Parse(unprefixed); err == nil && (u.Host == "" || u.Host == "localhost") {
			unprefixed = u.Path
		}
	}
	if strings.HasPrefix(unprefixed, "/") || (runtime.GOOS == "windows" && filepath.IsAbs(unprefixed)) {
		return filepath.Clean(unprefixed)
	}
	if cwd == "" {
		return filepath.Clean(unprefixed)
	}
	return filepath.Join(cwd, unprefixed)
}

var _ = os.Lstat // keep os import for existence probes in helpers
