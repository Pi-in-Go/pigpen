package pi_permission_system

import (
	"regexp"
	"strings"
)

// Port of src/access-intent/bash/bash-arity.ts and the bash parts of src/presentation/pattern-suggest.ts:
// the arity table, comment stripping, wrapper-aware session suggestions and chain grants.

// bashArity is ARITY from bash-arity.ts: keys are lowercase space-joined command prefixes, values the
// total token count defining the human-understandable subcommand.
var bashArity = map[string]int{
	"cd":  2,
	"git": 2, "hg": 2, "svn": 2,
	"npm": 2, "npm run": 3, "npm exec": 3, "npx": 2,
	"pnpm": 2, "pnpm run": 3, "pnpm exec": 3, "pnpm dlx": 3,
	"yarn": 2, "yarn run": 3, "bun": 2, "bun run": 3, "bun add": 2, "bun x": 3,
	"deno": 2, "deno run": 3, "deno task": 3, "deno compile": 3,
	"pip": 2, "pip3": 2, "uv": 2, "uv run": 3, "uv pip": 3,
	"cargo": 2,
	"go":    2, "go run": 3,
	"bundle": 2, "bundle exec": 3,
	"docker": 2, "docker compose": 3, "docker container": 3, "docker image": 3, "docker network": 3, "docker volume": 3,
	"podman": 2, "podman compose": 3,
	"kubectl": 2, "helm": 2,
	"aws": 3, "az": 3, "gcloud": 3, "gh": 2, "gh pr": 3, "gh issue": 3, "gh repo": 3, "fly": 2, "vercel": 2, "wrangler": 2,
	"make": 1, "bazel": 2,
	"terraform": 2, "tofu": 2, "pulumi": 2,
	"systemctl": 2, "service": 2,
	"ls": 1, "ll": 1, "la": 1, "cat": 1, "less": 1, "more": 1, "head": 1, "tail": 1, "grep": 1, "rg": 1, "ag": 1,
	"find": 1, "touch": 1, "mkdir": 1, "rm": 1, "cp": 1, "mv": 1, "ln": 1, "chmod": 1, "chown": 1, "du": 1, "df": 1,
	"echo": 1, "printf": 1, "diff": 1, "patch": 1, "wc": 1, "sort": 1, "uniq": 1, "awk": 1, "sed": 1, "tar": 1, "zip": 1, "unzip": 1,
	"curl": 1, "wget": 1, "ssh": 1, "scp": 1, "rsync": 1, "ping": 1,
	"kill": 1, "killall": 1, "pkill": 1,
	"brew": 2, "apt": 2, "apt-get": 2, "yum": 2, "dnf": 2,
}

// arityPrefix returns the semantically meaningful prefix tokens (bash-arity.ts prefix): the longest-match-wins
// lookup in bashArity, defaulting to arity 1.
func arityPrefix(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	for n := len(tokens); n >= 1; n-- {
		parts := make([]string, n)
		for i := 0; i < n; i++ {
			parts[i] = strings.ToLower(tokens[i])
		}
		if arity, ok := bashArity[strings.Join(parts, " ")]; ok {
			if arity > len(tokens) {
				arity = len(tokens)
			}
			return tokens[:arity]
		}
	}
	return tokens[:1]
}

// stripBashCommentLines removes lines whose first non-whitespace character is `#` and trims the result.
func stripBashCommentLines(command string) string {
	lines := strings.Split(command, "\n")
	meaningful := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimLeftFunc(line, isJSSpace), "#") {
			continue
		}
		meaningful = append(meaningful, line)
	}
	return jsTrim(strings.Join(meaningful, "\n"))
}

// exactBashCommand is the command as the matcher sees it: trimmed with leading shell comment lines stripped.
// Empty when nothing is left.
func exactBashCommand(command string) string {
	trimmed := jsTrim(command)
	if trimmed == "" {
		return ""
	}
	return stripBashCommentLines(trimmed)
}

var bashBlanks = regexp.MustCompile(`[ \t\n]+`)

func splitBashBlanks(s string) []string {
	parts := bashBlanks.Split(s, -1)
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitJSSpace(s string) []string {
	return strings.FieldsFunc(s, isJSSpace)
}

var shellSyntax = regexp.MustCompile("[`'\"\\\\$|&;<>(){}[\\]*?!~#]")

// literalWordsOf marks each whitespace token computed when it carries shell syntax the split cannot read.
func literalWordsOf(tokens []string) []string {
	_ = shellSyntax
	return tokens
}

func hasShellSyntax(token string) bool {
	return strings.ContainsAny(token, "'\"\\$`|&;<>(){}[]*?!~#")
}

// sessionCommandIndex is wrapper-analysis.ts sessionCommandIndex: 0 for an ordinary command, the count of
// peeled wrapper words when every layer may be generalized past, or ok=false to keep the whole command.
func sessionCommandIndex(tokens []string) (int, bool) {
	if len(tokens) == 0 {
		return 0, true
	}
	for _, t := range tokens {
		if hasShellSyntax(t) {
			return 0, false
		}
	}
	if classifyWrapperWords(tokens) == "" {
		return 0, true
	}
	inner, layers, payload, ok := peelLayers(tokens)
	if payload != "" || !ok {
		return 0, false
	}
	for _, layer := range layers {
		if !generalizesLayer(layer) {
			return 0, false
		}
	}
	if !reachedLiteralCommand(inner) {
		return 0, false
	}
	count := 0
	for _, layer := range layers {
		count += len(layer)
	}
	return count, true
}

var xargsReplacePattern = regexp.MustCompile(`^-[^-]*[Ii]`)

// generalizesLayer reports whether a session pattern may keep a peeled layer literal and vary what follows its
// inner command (wrapper-analysis.ts generalizesLayer).
func generalizesLayer(layer []string) bool {
	if len(layer) == 0 {
		return false
	}
	name := commandBasename(layer[0])
	if name == "" {
		return false
	}
	if name == "watch" || name == "parallel" || name == "rush" || name == "rust-parallel" {
		return false
	}
	if name == "xargs" {
		for _, w := range layer[1:] {
			if xargsReplacePattern.MatchString(w) || strings.HasPrefix(w, "--r") {
				return false
			}
		}
		return true
	}
	if name == "sudo" || name == "env" || name == "doas" {
		return true
	}
	if isAdmittedModifierLayer(layer) {
		return true
	}
	for _, w := range layer[1:] {
		if strings.HasPrefix(w, "-") {
			return false
		}
	}
	return true
}

// suggestBashPattern suggests a session-approval pattern from a command string (pattern-suggest.ts).
func suggestBashPattern(command string) string {
	stripped := exactBashCommand(command)
	if stripped == "" {
		return ""
	}
	tokens := splitJSSpace(stripped)
	if len(tokens) == 1 {
		return stripped
	}
	if len(tokens) == 0 {
		return ""
	}
	words := splitBashBlanks(stripped)
	idx, ok := sessionCommandIndex(words)
	if !ok {
		return stripped
	}
	if idx > 0 && idx <= len(words) {
		meaningful := append([]string{}, words[:idx]...)
		meaningful = append(meaningful, arityPrefix(words[idx:])...)
		return strings.Join(meaningful, " ") + " *"
	}
	meaningful := arityPrefix(tokens)
	if len(meaningful) >= len(tokens) {
		return stripped + "*"
	}
	return strings.Join(meaningful, " ") + " *"
}

// wrapperOptionRefused reports a wrapper option whose peel the port refuses (the mode changes what runs).
var refusedWrapperFlags = map[string]map[string]bool{
	"sudo": {"-D": true, "-e": true, "-h": true, "-i": true, "-R": true, "-s": true,
		"--chdir": true, "--chroot": true, "--edit": true, "--host": true, "--login": true, "--shell": true},
	"env": {"-a": true, "-C": true, "-P": true, "-S": true,
		"--argv0": true, "--chdir": true, "--env0-from": true, "--split-string": true},
	"doas":  {"-C": true, "-s": true},
	"xargs": {"-J": true},
}

func wrapperOptionRefused(name, word string) bool {
	refused := refusedWrapperFlags[name]
	if refused == nil || !strings.HasPrefix(word, "-") {
		return false
	}
	if nameWord := word; strings.Contains(word, "=") {
		nameWord = word[:strings.IndexByte(word, '=')]
		if refused[nameWord] {
			return true
		}
	}
	if refused[word] {
		return true
	}
	// A short cluster carrying a refused letter refuses (e.g. -ns on sudo).
	if strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") && len(word) > 1 {
		for _, c := range word[1:] {
			if refused["-"+string(c)] {
				return true
			}
		}
	}
	return false
}

// wrapperOptionRefusedIndex reports whether any wrapper option in words[1:] is refused.
func wrapperOptionRefusedIndex(name string, words []string) bool {
	for _, w := range words[1:] {
		if isEnvAssignment(w) {
			continue
		}
		if !strings.HasPrefix(w, "-") {
			continue
		}
		if wrapperOptionRefused(name, w) {
			return true
		}
	}
	return false
}

// bashChainPatterns is suggestBashChainSessionPatterns: one deny-aware pattern per asking unit, deduplicated,
// with a label naming them all.
func (p *Policy) bashChainPatterns(units []askingUnit) (patterns, denies []string) {
	seen := map[string]bool{}
	seenDeny := map[string]bool{}
	for _, u := range units {
		pattern, covered := p.denyAwareBashPattern(u.command)
		if pattern == "" {
			continue
		}
		if !seen[pattern] {
			seen[pattern] = true
			patterns = append(patterns, pattern)
		}
		for _, d := range covered {
			if !seenDeny[d] {
				seenDeny[d] = true
				denies = append(denies, d)
			}
		}
	}
	return
}

// suggestBashChainSessionPatterns is exported for tests; it returns the patterns and label of a chain's units.
func suggestBashChainSessionPatterns(commands []string) ([]string, string) {
	units := make([]askingUnit, len(commands))
	for i, c := range commands {
		units[i] = askingUnit{command: c}
	}
	p := NewPolicy(Config{})
	patterns, denies := p.bashChainPatterns(units)
	return patterns, bashSessionLabel(patterns, denies)
}
