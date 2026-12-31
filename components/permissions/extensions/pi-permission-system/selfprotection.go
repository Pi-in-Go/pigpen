package pi_permission_system

import (
	"path/filepath"
	"strings"
)

// Port of src/handlers/gates/self-protection.ts and src/policy/self-protection.ts: an agent's write to this
// extension's policy files and its bash launch of `pi` with a flag that relaxes policy become an ask only a
// human may approve. A deny stands; anything else, a session grant included, asks.

const (
	selfProtectionPolicyFile    = "policy-file"
	selfProtectionRelaxedLaunch = "relaxed-launch"
)

// protectedRoot is a labelled root: a directory protecting itself and below, or a file.
type protectedRoot struct {
	path string
	kind string
}

// protectedRoots lists the policy roots self-protection guards: the global config.json and config.local.json,
// the global agents directory, and the project's config files and agent definitions (whatever the project's
// trust, as the original guards them).
func protectedRoots(agentDir, cwd string) []protectedRoot {
	roots := []protectedRoot{
		{filepath.Join(agentDir, "extensions", extensionID, "config.json"), selfProtectionPolicyFile},
		{filepath.Join(agentDir, "extensions", extensionID, "config.local.json"), selfProtectionPolicyFile},
		{filepath.Join(agentDir, "agents"), selfProtectionPolicyFile},
	}
	if cwd != "" {
		roots = append(roots,
			protectedRoot{filepath.Join(cwd, ".pi", "extensions", extensionID, "config.json"), selfProtectionPolicyFile},
			protectedRoot{filepath.Join(cwd, ".pi", "extensions", extensionID, "config.local.json"), selfProtectionPolicyFile},
			protectedRoot{filepath.Join(cwd, ".pi", "agents"), selfProtectionPolicyFile},
		)
	}
	return roots
}

// foldProtected lowercases a path for containment: both sides are case-folded on every platform, because a
// case-insensitive volume opens Config.JSON as config.json (protected-paths.ts).
func foldProtected(p string) string {
	if p == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(p))
}

// protectedKindOfTarget returns the protection kind of the first root containing target, or "" when none does.
// Containment is tested twice, lexical against lexical and canonical against canonical, so a symlink into a root is
// caught by its resolved form.
func protectedKindOfTarget(target accessPath, agentDir, cwd string) string {
	if target.lexical == "" {
		return ""
	}
	lexical := foldProtected(target.lexical)
	canonical := foldProtected(target.canonical)
	for _, root := range protectedRoots(agentDir, cwd) {
		rootLex := foldProtected(comparablePath(root.path, cwd))
		rootCan := foldProtected(canonicalizePath(rootLex))
		if isWithinDir(lexical, rootLex) || (canonical != "" && rootCan != "" && isWithinDir(canonical, rootCan)) {
			return root.kind
		}
	}
	return ""
}

// selfProtectionAsk builds the human-only ask for a self-protected call, or false when the call reaches no
// protected target. A read-only tool or a proven-read bash token raises nothing; a parent of a protected root is
// not a target.
func (p *Policy) selfProtectionAsk(tool string, input map[string]any, cwd string, session Ruleset) (Ask, bool) {
	agent := agentDir()
	if tool == "bash" {
		cmd, _ := input["command"].(string)
		return p.bashSelfProtection(cmd, cwd, agent, session)
	}
	path := extractToolPath(tool, input)
	if path == "" || readOnlyPathTools[tool] {
		return Ask{}, false
	}
	target := nativeReadAccessPath(path, cwd)
	if protectedKindOfTarget(target, agent, cwd) != selfProtectionPolicyFile {
		return Ask{}, false
	}
	surface := capabilitySurfaceForTool("path", tool)
	return Ask{Surface: surface, Pattern: "<policy-file>", Value: path, Tool: tool, HumanOnly: true}, true
}

// bashSelfProtection scans a command's units for a write (or an unproven-effect access) to a protected root and
// for a launch of `pi` with a relaxing flag. Units inside an inline shell payload count too.
func (p *Policy) bashSelfProtection(cmd, cwd, agent string, session Ruleset) (Ask, bool) {
	base := cwd
	for _, unit := range splitChainUnits(cmd) {
		words := parseUnitWords(unit)
		if a, ok := p.bashUnitSelfProtection(unit, words, base, agent, session); ok {
			return a, true
		}
		if next, isCd := foldCdTarget(base, unit); isCd {
			base = next
		}
	}
	return Ask{}, false
}

func (p *Policy) bashUnitSelfProtection(unit string, words []unitWord, base, agent string, session Ruleset) (Ask, bool) {
	if len(words) == 0 {
		return Ask{}, false
	}
	vals := make([]string, len(words))
	for i, w := range words {
		vals[i] = w.value
	}
	// A launch of pi with a relaxing flag: the unit or anything it runs.
	if launchesRelaxedPi(vals) {
		return Ask{Surface: "bash", Pattern: "<relaxed-pi-launch>", Value: jsTrim(unit), Tool: "bash", HumanOnly: true}, true
	}
	if kind := classifyWrapperWords(vals); kind == "indirection" {
		if innerText, innerWords, payload := peelUnitText(unit, words); payload != "" {
			for _, u := range splitChainUnits(payload) {
				if a, ok := p.bashUnitSelfProtection(u, parseUnitWords(u), base, agent, session); ok {
					return a, true
				}
			}
		} else if innerText != "" {
			if launchesRelaxedPi(valuesOfUnitWords(innerWords)) {
				return Ask{Surface: "bash", Pattern: "<relaxed-pi-launch>", Value: jsTrim(unit), Tool: "bash", HumanOnly: true}, true
			}
		}
	} else if kind == "opaque-payload" {
		payload := opaquePayloadOfWords(vals)
		for _, u := range splitChainUnits(payload) {
			if a, ok := p.bashUnitSelfProtection(u, parseUnitWords(u), base, agent, session); ok {
				return a, true
			}
		}
	}
	if base == "" {
		return Ask{}, false
	}
	direction := commandDirectionOfWords(vals)
	first := 0
	if !isRedirectOperator(words[0].value) && !isEnvAssignment(words[0].value) {
		first = 1
	}
	for i := first; i < len(words); i++ {
		w := words[i]
		dir := direction
		if isRedirectOperator(w.value) {
			if i+1 >= len(words) {
				continue
			}
			i++
			dir = redirectDirection(w.value)
			w = words[i]
		}
		if dir == "read" || strings.HasPrefix(w.value, "-") || isEnvAssignment(w.value) || w.value == "" {
			continue
		}
		target := accessPathFor(w.value, base)
		if protectedKindOfTarget(target, agent, base) == "" {
			continue
		}
		surface := capabilitySurfaceForEffect("path", dir)
		return Ask{Surface: surface, Pattern: "<policy-file>", Value: w.value, Tool: "bash", HumanOnly: true}, true
	}
	return Ask{}, false
}

func valuesOfUnitWords(words []unitWord) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.value
	}
	return out
}

var piProgramNames = map[string]bool{"pi": true, "pi-coding-agent": true}

var relaxingPiFlags = []string{"--auto-approve", "--unrestricted", "--no-extensions", "-ne"}

// programNameOf is the last segment of a word naming a program, on either separator, without an @version suffix.
func programNameOf(value string) string {
	base := value
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.IndexByte(base, '@'); i > 0 {
		base = base[:i]
	}
	return base
}

// launchesRelaxedPi reports whether a command unit launches pi with a flag that relaxes policy: this extension's
// launching flags (--auto-approve, --unrestricted) or one of Pi's extension-disabling flags (--no-extensions, -ne).
// A flag word counts anywhere after the program name.
func launchesRelaxedPi(words []string) bool {
	start := -1
	for i, w := range words {
		if piProgramNames[programNameOf(w)] {
			start = i
			break
		}
	}
	if start == -1 {
		return false
	}
	for _, w := range words[start+1:] {
		if strings.Contains(w, "$") || strings.HasPrefix(w, "`") {
			// A computed word may lead with a dash (or may itself spell a flag); fail closed.
			return true
		}
		for _, flag := range relaxingPiFlags {
			if w == flag || strings.HasPrefix(w, flag+"=") {
				return true
			}
		}
	}
	return false
}
