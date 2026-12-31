package pi_permission_system

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Port of the parts of the bash surface's decision that need no parser: classifyWrapperWords and
// floorExemptionOf from src/access-intent/bash/wrapper-analysis.ts, command spellings from
// command-enumeration.ts, and resolveBashCommandCheck (src/handlers/gates/bash-command.ts) for a chain of
// simple commands.

// shellWrapperNames run an inline program after a -c flag cluster (wrapper-analysis.ts SHELL_WRAPPER_NAMES).
var shellWrapperNames = map[string]bool{"bash": true, "sh": true, "dash": true, "zsh": true, "ksh": true}

// indirectionWrapperNames always run a following command (wrapper-analysis.ts INDIRECTION_WRAPPER_NAMES).
var indirectionWrapperNames = map[string]bool{
	"sudo": true, "env": true, "xargs": true, "time": true, "nohup": true, "timeout": true, "nice": true, "parallel": true,
	"rust-parallel": true, "rush": true, "doas": true, "setsid": true, "stdbuf": true, "watch": true, "flock": true,
}

// execConditionalWrappers run a command per result only with one of these flags (wrapper-analysis.ts EXEC_CONDITIONAL_WRAPPERS).
var execConditionalWrappers = map[string]map[string]bool{
	"find": {"-exec": true, "-execdir": true, "-ok": true, "-okdir": true},
	"fd":   {"-x": true, "--exec": true, "-X": true, "--exec-batch": true},
}

// pureReaderCommands are the pure-reader core the floor exemption admits (command-effects.ts coreAdmissions, minus the
// commands whose read claim needs an option-and-script proof the port does not read: sed, awk). No arguments make a
// core command write a file, so an indirection wrapper around one may stand aside and let the inner command's rule
// decide (floorExemption, ADR 0013 §11).
var pureReaderCommands = map[string]bool{
	"cat": true, "head": true, "tail": true, "wc": true, "grep": true, "egrep": true, "fgrep": true, "rg": true,
	"diff": true, "ls": true, "stat": true, "pwd": true, "basename": true, "dirname": true, "realpath": true,
	"echo": true, "which": true, "cd": true, "find": true, "fd": true, "sort": true,
}

// retractionFlags are the arguments that withdraw a guarded core command's read claim (command-effects.ts
// RETRACTION_GUARDS, the subset the port reads): a writer option on sort, a write or exec predicate on find or fd.
var retractionFlags = map[string]map[string]bool{
	"sort": {"-o": true, "--output": true},
	"find": {"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true, "-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true},
	"fd":   {"-x": true, "--exec": true, "-X": true, "--exec-batch": true},
}

// valueTakingFlags are each wrapper's options that consume the following word, so skipping a wrapper's own arguments
// does not mistake an option's value for the inner command (wrapper-analysis.ts VALUE_TAKING_FLAGS).
var valueTakingFlags = map[string]map[string]bool{
	"sudo":    {"-u": true, "-g": true, "-p": true, "-C": true, "-h": true, "-U": true, "-r": true, "-t": true},
	"doas":    {"-u": true, "-C": true},
	"env":     {"-u": true, "-C": true, "--unset": true, "--chdir": true},
	"xargs":   {"-n": true, "-P": true, "-I": true, "-i": true, "-d": true, "-E": true, "-L": true, "-l": true, "-s": true, "-a": true},
	"timeout": {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"nice":    {"-n": true, "--adjustment": true},
	"time":    {"-o": true, "-f": true, "--output": true, "--format": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true, "--input": true, "--output": true, "--error": true},
	"watch":   {"-n": true, "--interval": true},
	"flock":   {"-w": true, "-E": true, "--timeout": true, "--conflict-exit-code": true},
}

// leadingOperandWrappers take a bare operand (a duration, a lock file) before the inner command
// (wrapper-analysis.ts LEADING_OPERAND_WRAPPERS).
var leadingOperandWrappers = map[string]bool{"timeout": true, "flock": true}

// executionModifierFlags are the flags each execution modifier admits (wrapper-analysis.ts EXECUTION_MODIFIER_FLAGS).
var executionModifierFlags = map[string]map[string]bool{
	"time":    {"-p": true, "-l": true, "-h": true},
	"timeout": {"-f": true, "--foreground": true, "-p": true, "--preserve-status": true, "-v": true, "--verbose": true},
	"nice":    {},
	"stdbuf":  {},
	"setsid":  {},
}

// writingOptions are a modifier's value-taking options that write a file and are never admitted (WRITING_OPTIONS).
var writingOptions = map[string]map[string]bool{
	"time": {"-o": true, "--output": true},
}

// executableModifierNames is the set of wrappers the execution-modifier exemption knows.
var executableModifierNames = map[string]bool{"time": true, "timeout": true, "nice": true, "stdbuf": true, "setsid": true}

// isEnvAssignment reports a NAME=value environment prefix.
func isEnvAssignment(word string) bool {
	i := strings.IndexByte(word, '=')
	if i <= 0 {
		return false
	}
	for j := 0; j < i; j++ {
		c := word[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
			if j == 0 && c >= '0' && c <= '9' {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// innerCommandIndex is the index of the word beginning a wrapper's inner command (wrapper-analysis.ts
// innerCommandIndex): the wrapper name, its environment assignments, its options (consuming a following value where
// the wrapper takes one), a leading operand where the wrapper takes one, and an exec flag's command; -1 when the
// wrapper's own options run out first.
func innerCommandIndex(words []string) int {
	if len(words) == 0 {
		return -1
	}
	name := commandBasename(words[0])
	if flags := execConditionalWrappers[name]; flags != nil {
		for i, a := range words[1:] {
			if flags[a] {
				return i + 3 // words[i+1] is the flag; the command begins at words[i+2], whose index is i+3
			}
		}
	}
	valueTaking := valueTakingFlags[name]
	operandPending := leadingOperandWrappers[name]
	index := 1
	for index < len(words) {
		word := words[index]
		switch {
		case word == "--":
			if operandPending {
				return index + 2
			}
			return index + 1
		case isEnvAssignment(word):
			index++
		case strings.HasPrefix(word, "-"):
			if wrapperOptionRefused(name, word) {
				return -1
			}
			if valueTaking != nil && valueTaking[word] {
				index += 2
			} else {
				index++
			}
		case operandPending:
			operandPending = false
			index++
		default:
			return index
		}
	}
	return -1
}

// execTerminatorIndex is the index of a find/fd exec clause's `;` or `+` terminator, which belongs to the search tool
// and not to the command it runs, or len(words) when there is none.
func execTerminatorIndex(words []string, start int) int {
	for i := start; i < len(words); i++ {
		if t := strings.TrimPrefix(words[i], `\`); t == ";" || t == "+" {
			return i
		}
	}
	return len(words)
}

// unwrapIndirection peels a wrapper unit's indirection layers to the inner command (wrapper-analysis.ts
// unwrapIndirection): ok is false for an inline-shell payload (an inner *program* the port never parsed), for a
// wrapper whose options never yield a command, and for a unit that does not unwrap to something new.
func unwrapIndirection(words []string) ([]string, bool) {
	current := words
	for depth := 0; depth < 4; depth++ {
		kind := classifyWrapperWords(current)
		if kind == "" {
			return current, len(current) < len(words)
		}
		if kind == "opaque-payload" {
			return nil, false
		}
		start := innerCommandIndex(current)
		if start == -1 || start >= len(current) {
			return nil, false
		}
		current = current[start:execTerminatorIndex(current, start)]
	}
	return nil, false
}

// hasComputedWord reports a word the shell may rewrite (expansion, glob, brace, escape).
func hasComputedWord(word string) bool {
	return strings.ContainsAny(word, "$`*?[{\\")
}

// hasComputedWordIn reports a computed word after the wrapper name.
func hasComputedWordIn(words []string) bool {
	for _, w := range words[1:] {
		if hasComputedWord(w) {
			return true
		}
	}
	return false
}

// attachedValue reports `--long=value` or a short option with its value attached (`-sKILL`).
func attachedValue(word string, valueTaking map[string]bool) bool {
	if strings.HasPrefix(word, "--") {
		if i := strings.IndexByte(word, '='); i > 0 {
			return valueTaking[word[:i]]
		}
		return false
	}
	return len(word) > 2 && valueTaking[word[:2]]
}

// isAdmittedModifierLayer reports a peeled layer that is an execution modifier whose every word before the inner
// command is one it admits (wrapper-analysis.ts isAdmittedModifierLayer).
func isAdmittedModifierLayer(layer []string) bool {
	if len(layer) == 0 {
		return false
	}
	name := commandBasename(layer[0])
	if !executableModifierNames[name] {
		return false
	}
	flags := executionModifierFlags[name]
	valueTaking := map[string]bool{}
	for f := range valueTakingFlags[name] {
		if !writingOptions[name][f] {
			valueTaking[f] = true
		}
	}
	for index := 1; index < len(layer); index++ {
		word := layer[index]
		if isEnvAssignment(word) || word == "--" {
			continue
		}
		if !strings.HasPrefix(word, "-") {
			continue
		}
		if flags[word] {
			continue
		}
		if valueTaking[word] {
			index++
			continue
		}
		if !attachedValue(word, valueTaking) {
			return false
		}
	}
	return true
}

var (
	literalCommandName = regexp.MustCompile(`^[A-Za-z0-9_./+@%,:][A-Za-z0-9_./+@%,:-]*$`)
	reservedWords      = map[string]bool{
		"!": true, "{": true, "}": true, "[[": true, "]]": true, "case": true, "coproc": true, "do": true, "done": true,
		"elif": true, "else": true, "esac": true, "fi": true, "for": true, "function": true, "if": true, "in": true,
		"select": true, "then": true, "time": true, "until": true, "while": true,
	}
)

// reachedLiteralCommand reports a peel that ended at an ordinary command spelled as a literal name.
func reachedLiteralCommand(inner []string) bool {
	if classifyWrapperWords(inner) != "" || len(inner) == 0 {
		return false
	}
	name := inner[0]
	return literalCommandName.MatchString(name) && !reservedWords[name]
}

// peelLayers peels a unit's indirection layers, returning the inner command words, the peeled layer words, the
// opaque payload (if the walk stopped at an inline shell) and whether a full peel succeeded.
func peelLayers(words []string) (inner []string, layers [][]string, payload string, ok bool) {
	current := words
	for depth := 0; depth < 4; depth++ {
		kind := classifyWrapperWords(current)
		if kind == "" {
			return current, layers, "", len(layers) > 0
		}
		if kind == "opaque-payload" {
			return nil, layers, opaquePayloadOfWords(current), false
		}
		start := innerCommandIndex(current)
		if start <= 0 || start >= len(current) {
			return nil, layers, "", false
		}
		end := execTerminatorIndex(current, start)
		layers = append(layers, current[:start])
		current = current[start:end]
	}
	return nil, layers, "", false
}

// opaquePayloadOfWords extracts the inline program of a shell -c or eval unit.
func opaquePayloadOfWords(words []string) string {
	if len(words) == 0 {
		return ""
	}
	name := commandBasename(words[0])
	if name == "eval" {
		return strings.Join(words[1:], " ")
	}
	if shellWrapperNames[name] {
		if idx := shortFlagCIndex(words[1:]); idx != -1 {
			if idx+2 < len(words) {
				return words[idx+2]
			}
		}
	}
	return ""
}

// floorExemption reports why a wrapper unit's floor has no reason left to hold, or "" when it still does:
// "no-command" (a bare env runs nothing), "core-reader" (the inner command proves a read), or
// "execution-modifier" (every layer only changes how the literal inner command runs).
func floorExemption(words []string, hasWriteRedirect bool) string {
	if classifyWrapperWords(words) != "indirection" {
		return ""
	}
	name := commandBasename(words[0])
	if name == "env" && innerCommandIndex(words) == -1 && !hasComputedWordIn(words) {
		return "no-command"
	}
	inner, layers, _, ok := peelLayers(words)
	if !ok || len(layers) == 0 || len(inner) == 0 {
		return ""
	}
	for _, layer := range layers {
		if hasComputedWordIn(layer) {
			return ""
		}
	}
	head := commandBasename(inner[0])
	if pureReaderCommands[head] && !hasWriteRedirect {
		retracted := false
		for _, a := range inner[1:] {
			if retractionFlags[head][a] {
				retracted = true
				break
			}
		}
		if !retracted {
			return "core-reader"
		}
	}
	allModifiers := true
	for _, layer := range layers {
		if !isAdmittedModifierLayer(layer) {
			allModifiers = false
			break
		}
	}
	if allModifiers && reachedLiteralCommand(inner) {
		return "execution-modifier"
	}
	return ""
}

// isTransparentWrapper reports whether a wrapper unit's floor has no reason left to hold because its inner
// command proves a read (floorExemption "core-reader").
func isTransparentWrapper(words []string, hasWriteRedirect bool) bool {
	return floorExemption(words, hasWriteRedirect) == "core-reader"
}

// hasWriteRedirect reports whether a unit writes a file through a redirect operator (>, >>, &>, N>, N>>).
func hasWriteRedirect(words []string) bool {
	for _, w := range words {
		if w == ">" || w == ">>" || w == "&>" {
			return true
		}
		if i := strings.IndexByte(w, '>'); i > 0 {
			digits := true
			for _, c := range w[:i] {
				if c < '0' || c > '9' {
					digits = false
					break
				}
			}
			if digits && (w[i:] == ">" || w[i:] == ">>") {
				return true
			}
		}
	}
	return false
}

// splitChainUnits splits a shell program into its top-level command units on &&, ||, ;, |, & and newlines outside
// quotes. Unlike bashUnits it keeps units the port cannot read as words: the plain-value path needs each unit to
// classify its wrapper even when quoting or expansion makes the words unreadable.
func splitChainUnits(cmd string) []string {
	var units []string
	start, inSingle, inDouble := 0, false, false
	flush := func(end int) {
		if u := strings.TrimSpace(cmd[start:end]); u != "" {
			units = append(units, u)
		}
	}
	for i := 0; i < len(cmd); i++ {
		switch c := cmd[i]; {
		case c == '\\' && !inSingle:
			i++
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case inSingle || inDouble:
		case c == '&' || c == '|':
			if i+1 < len(cmd) && cmd[i+1] == c {
				i++
			}
			flush(i)
			if i+1 < len(cmd) && (cmd[i+1] == ' ' || cmd[i+1] == '\t') {
				i++
			}
			start = i + 1
		case c == ';' || c == '\n':
			flush(i)
			start = i + 1
		}
	}
	flush(len(cmd))
	return units
}

// fieldWords splits a unit into its words on whitespace outside quotes, dropping the quotes. Backslashes are kept.
func fieldWords(unit string) []string {
	words := parseUnitWords(unit)
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.value
	}
	return out
}

// unitWord is one shell word: its source span, its value after quote removal, and whether the shell may rewrite it.
type unitWord struct {
	text  string
	value string
	start int
	end   int
}

func parseUnitWords(unit string) []unitWord {
	var words []unitWord
	var b strings.Builder
	inSingle, inDouble := false, false
	start := -1
	flush := func(end int) {
		if start != -1 {
			words = append(words, unitWord{text: unit[start:end], value: b.String(), start: start, end: end})
			b.Reset()
			start = -1
		}
	}
	for i := 0; i < len(unit); i++ {
		c := unit[i]
		switch {
		case c == '\'' && !inDouble:
			if start == -1 {
				start = i
			}
			inSingle = !inSingle
		case c == '"' && !inSingle:
			if start == -1 {
				start = i
			}
			inDouble = !inDouble
		case (c == ' ' || c == '\t') && !inSingle && !inDouble:
			flush(i)
		default:
			if start == -1 {
				start = i
			}
			b.WriteByte(c)
		}
	}
	flush(len(unit))
	return words
}

// commandBasename is the final path segment of a command name (/bin/bash is bash).
func commandBasename(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// shortFlagCIndex is the index in args of a short-flag cluster holding c (-c, -ec, -xc) before any --, or -1.
func shortFlagCIndex(args []string) int {
	for i, a := range args {
		if a == "--" {
			return -1
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			return i
		}
	}
	return -1
}

// classifyWrapperWords reports why a command unit's allow is floored to ask: "opaque-payload" (eval, or a shell with a -c flag
// cluster), "indirection" (a wrapper that always runs a following command, or find/fd with an exec flag), or "" for an ordinary
// command. words[0] is the command name, matched on its basename.
func classifyWrapperWords(words []string) string {
	if len(words) == 0 {
		return ""
	}
	name, args := commandBasename(words[0]), words[1:]
	switch {
	case name == "eval":
		return "opaque-payload"
	case shellWrapperNames[name] && shortFlagCIndex(args) != -1:
		return "opaque-payload"
	case indirectionWrapperNames[name]:
		return "indirection"
	}
	if flags := execConditionalWrappers[name]; flags != nil {
		for _, a := range args {
			if flags[a] {
				return "indirection"
			}
		}
	}
	return ""
}

// bashUnits splits a command into its units when it is simple commands joined by &&, ||, ;, | or a newline: the units the
// original's parse gives such a command. ok is false for anything else, which the port cannot read without a parser.
func bashUnits(cmd string) (units []string, ok bool) {
	start := 0
	cut := func(end int) bool {
		u := strings.Trim(cmd[start:end], " ")
		if !isSimpleCommand(u) {
			return false
		}
		units = append(units, u)
		return true
	}
	for i := 0; i < len(cmd); i++ {
		switch c := cmd[i]; {
		case (c == '&' || c == '|') && i+1 < len(cmd) && cmd[i+1] == c:
			if !cut(i) {
				return nil, false
			}
			i++
			start = i + 1
		case c == '|' || c == ';' || c == '\n':
			if !cut(i) {
				return nil, false
			}
			start = i + 1
		}
	}
	if !cut(len(cmd)) {
		return nil, false
	}
	return units, true
}

// ── command spellings ───────────────────────────────────────────────────────

// wordComputed reports whether the shell may rewrite a word: expansions, globs, braces, escapes, and `$`
// other than the plain $HOME / ${HOME} prefix.
func wordComputed(w unitWord) bool {
	v := w.value
	if strings.HasPrefix(v, "$HOME") {
		rest := v[len("$HOME"):]
		if rest == "" || strings.HasPrefix(rest, "/") {
			v = rest
		}
	} else if strings.HasPrefix(v, "${HOME}") {
		rest := v[len("${HOME}"):]
		if rest == "" || strings.HasPrefix(rest, "/") {
			v = rest
		}
	}
	return strings.ContainsAny(v, "$`*?[{\\")
}

// bashPathArgCandidate reports whether a word's value is path-shaped enough to spell out as an absolute path.
func bashPathArgCandidate(value, cwd string) bool {
	if value == "" || strings.HasPrefix(value, "-") {
		return false
	}
	if strings.ContainsAny(value, "*?[") {
		return false
	}
	if isRulePathToken(value) || hasHomeToken(value) {
		return true
	}
	if strings.HasPrefix(value, "@") && !strings.HasPrefix(value, "@/") {
		return false
	}
	// A bare token is promoted only when the filesystem confirms it names something real.
	if cwd == "" {
		return false
	}
	if _, err := os.Lstat(filepath.Join(cwd, value)); err == nil {
		return true
	}
	return false
}

// bashSpellings returns the other spellings of a unit's text the shell runs identically: its home-expanded form
// and the argument spelling (each path-shaped argument replaced by its absolute path).
func bashSpellings(text, cwd string) []string {
	if text == "" {
		return nil
	}
	var out []string
	add := func(s string) {
		if s == "" || s == text {
			return
		}
		for _, x := range out {
			if x == s {
				return
			}
		}
		out = append(out, s)
	}
	if rest, ok := splitHomePrefix(text); ok && !strings.HasPrefix(rest, `\`) {
		add(homeDir() + rest)
	}
	words := parseUnitWords(text)
	spelled := ""
	from := 0
	changed := false
	for i, w := range words {
		if i == 0 || wordComputed(w) || !bashPathArgCandidate(w.value, cwd) {
			continue
		}
		literal := normalizePathPolicyLiteral(w.value)
		if literal == "" {
			continue
		}
		abs := literal
		if !isAbsolutePolicyValue(abs) {
			if cwd == "" {
				continue
			}
			abs = filepath.Join(cwd, abs)
		}
		abs = filepath.Clean(abs)
		if abs == w.value || abs == w.text {
			continue
		}
		spelled += text[from:w.start] + abs
		from = w.end
		changed = true
	}
	if changed {
		add(spelled + text[from:])
	}
	return out
}

// ── bash decision ────────────────────────────────────────────────────────────

// resolveBashRule resolves a command unit and its spellings as aliases of one invocation against the composed
// rules and the session layer (a composed deny is final).
func (p *Policy) resolveBashRule(command string, spellings []string, session Ruleset) Found {
	text := stripBashCommentLines(command)
	if text == "" {
		text = command
	}
	values := make([]string, 0, len(spellings)+1)
	seen := map[string]bool{text: true}
	values = append(values, text)
	for _, sp := range spellings {
		if sp != "" && !seen[sp] {
			seen[sp] = true
			values = append(values, sp)
		}
	}
	return evaluateWithSessionLayer("bash", values, p.rules, session, PosixPathFlavor)
}

// executedDeny returns the first deny a rule gives a command a wrapper unit runs, or ok false when none does.
func (p *Policy) executedDeny(unitText string, words []unitWord, cwd string, session Ruleset) (Rule, bool) {
	values := make([]string, len(words))
	for i, w := range words {
		values[i] = w.value
	}
	kind := classifyWrapperWords(values)
	if kind == "" {
		return Rule{}, false
	}
	if kind == "opaque-payload" {
		return p.payloadDeny(opaquePayloadOfWords(values), cwd, session)
	}
	// Indirection: peel indirection layers; a payload at the end is an opaque program too.
	innerText, innerWords, payload := peelUnitText(unitText, words)
	if payload != "" {
		if r, ok := p.payloadDeny(payload, cwd, session); ok {
			return r, true
		}
	}
	if innerText == "" {
		return Rule{}, false
	}
	r := p.resolveBashRule(innerText, bashSpellings(innerText, cwd), session)
	if r.Rule.Action == "deny" {
		return r.Rule, true
	}
	if r2, ok := p.executedDeny(innerText, innerWords, cwd, session); ok {
		return r2, true
	}
	return Rule{}, false
}

// payloadDeny checks the commands an inline shell or eval runs for a deny.
func (p *Policy) payloadDeny(payload, cwd string, session Ruleset) (Rule, bool) {
	if payload == "" {
		return Rule{}, false
	}
	for _, unit := range splitChainUnits(payload) {
		words := parseUnitWords(unit)
		r := p.resolveBashRule(unit, nil, session)
		if r.Rule.Action == "deny" {
			return r.Rule, true
		}
		if r2, ok := p.executedDeny(unit, words, cwd, session); ok {
			return r2, true
		}
	}
	return Rule{}, false
}

// peelUnitText peels indirection layers off a unit's parsed words and returns the inner command text and words,
// plus an opaque payload when the peel ends at an inline shell.
func peelUnitText(unitText string, words []unitWord) (string, []unitWord, string) {
	cur := words
	for depth := 0; depth < 4; depth++ {
		vals := make([]string, len(cur))
		for i, w := range cur {
			vals[i] = w.value
		}
		kind := classifyWrapperWords(vals)
		if kind == "" {
			if len(cur) == 0 || len(cur) == len(words) {
				return "", nil, ""
			}
			return unitText[cur[0].start:cur[len(cur)-1].end], cur, ""
		}
		if kind == "opaque-payload" {
			return "", nil, opaquePayloadOfWords(vals)
		}
		start := innerCommandIndex(vals)
		if start <= 0 || start >= len(cur) {
			return "", nil, ""
		}
		end := execTerminatorIndex(vals, start)
		cur = cur[start:end]
	}
	return "", nil, ""
}

// askingUnit is one bash chain unit that asks, kept so a chain's session option grants one pattern per unit.
type askingUnit struct {
	command string
	rule    Rule
}

// denyAwareBashPattern returns the session pattern for a command: the exact stripped command when its suggested
// pattern would cover a config deny, else the arity suggestion, plus the deny patterns it named.
func (p *Policy) denyAwareBashPattern(command string) (pattern string, denies []string) {
	suggestion := suggestBashPattern(command)
	if suggestion == "" {
		return "", nil
	}
	denies = denyPatternsCoveredBy("bash", []string{suggestion}, p.rules, PosixPathFlavor)
	if len(denies) > 0 {
		return exactBashCommand(command), denies
	}
	return suggestion, nil
}

func bashSessionLabel(patterns, denies []string) string {
	label := `Yes, allow bash "` + strings.Join(patterns, `", "`) + `" for this session`
	if len(denies) > 0 {
		quoted := make([]string, len(denies))
		for i, d := range denies {
			quoted[i] = `"` + d + `"`
		}
		label += " (config denies " + strings.Join(quoted, ", ") + ")"
	}
	return label
}

// decideBash is the bash surface's decision for one command. The permission map's `bash_unchecked: "allow"`
// directive (a port directive; the original reads it as an ordinary surface rule and leaves the gate and the
// floors on) makes the surface unchecked: the external-directory word scan is skipped and every ask the surface
// raises — a rule's ask or a wrapper unit's floored allow — is granted, so the approval dialog never appears for
// a bash command. A deny still denies, and a command the port cannot read while bash has value patterns is still
// refused: the directive removes the prompts, not the checks that answer without one.
func (p *Policy) decideBash(command string, session Ruleset, cwd string) Verdict {
	v := p.decideBashChecked(command, session, cwd)
	if p.bashUnchecked && v.Ask != nil {
		return Verdict{}
	}
	return v
}

// decideBashChecked is the bash surface's decision for one command (resolveBashCommandCheck): each unit is resolved on its
// own — its own text and spellings against the composed config and session rules — and the most restrictive result wins
// (deny, then ask). A wrapper unit's allow is floored to ask unless the floor has no reason left to hold (a proven
// core reader, an execution modifier, or a bare env); a deny on the command a wrapper runs denies the wrapper whatever
// its own rule or a session grant says. When the surface allows, each unit's path tokens are judged by the
// cross-cutting path and external-directory gates, unless `bash_unchecked: "allow"` skips that scan.
func (p *Policy) decideBashChecked(command string, session Ruleset, cwd string) Verdict {
	cmd := jsTrim(command)
	patterns := p.valuePatterns("bash")
	units, simple := bashUnits(cmd)
	if !simple {
		if patterns {
			return unsupported("matching this bash command against bash patterns (only simple commands joined by &&, ||, ;, | or " +
				"newlines are supported)")
		}
		units = splitChainUnits(cmd)
	}
	if len(units) == 0 {
		r := p.resolveBashRule(cmd, nil, session)
		return p.outcome(r.Rule, bashAsk(cmd, r.Rule))
	}
	best, rank := Verdict{}, 0
	var asking []askingUnit
	base := cwd
	for _, u := range units {
		if u == "" {
			continue
		}
		words := parseUnitWords(u)
		vals := make([]string, len(words))
		for i, w := range words {
			vals[i] = w.value
		}
		spellings := bashSpellings(u, base)
		r := p.resolveBashRule(u, spellings, session)
		unitVerdict := func(rr Rule) (Verdict, int, bool) {
			switch rr.Action {
			case "deny":
				return Verdict{Block: true, Reason: tagged(denySentence("bash", rr))}, 3, false
			case "ask":
				return Verdict{Ask: new(bashAsk(u, rr))}, 1, true
			}
			return Verdict{}, 0, false
		}
		var v Verdict
		var k int
		asked := false
		wrapperKind := classifyWrapperWords(vals)
		if r.Rule.Action == "deny" {
			v, k, _ = unitVerdict(r.Rule)
		} else {
			// A deny on the command a wrapper runs denies the wrapper, whatever the wrapper's own rule or a
			// session grant says (only a deny is read here, so the check can tighten and never relieve).
			var denied Rule
			hasDenied := false
			if wrapperKind != "" {
				denied, hasDenied = p.executedDeny(u, words, base, session)
			}
			switch {
			case hasDenied:
				v, k, _ = unitVerdict(denied)
				k = 3
			case r.Rule.Action == "ask":
				v, k, asked = unitVerdict(r.Rule)
			case r.Rule.Origin.isSession():
				// A session grant the human gave for this exact unit keeps its allow: the floor must not
				// re-ask what the session already approved.
				v, k = Verdict{}, 0
			case wrapperKind != "":
				exemption := floorExemption(vals, hasWriteRedirect(vals))
				switch exemption {
				case "no-command":
					v, k = Verdict{}, 0
				case "core-reader", "execution-modifier":
					innerText, innerWords, _ := peelUnitText(u, words)
					if innerText == "" {
						a := bashAsk(u, r.Rule)
						a.Pattern = wrapperSentinel(wrapperKind)
						v, k, asked = Verdict{Ask: &a}, 1, true
						break
					}
					ir := p.resolveBashRule(innerText, bashSpellings(innerText, base), session)
					// An executed deny can also surface through the inner rule.
					if ir.Rule.Action == "deny" {
						v, k, _ = unitVerdict(ir.Rule)
						k = 3
					} else if ir.Rule.Action == "ask" {
						a := bashAsk(u, ir.Rule)
						v, k, asked = Verdict{Ask: &a}, 1, true
					} else if r2, ok := p.executedDeny(innerText, innerWords, base, session); ok {
						v, k, _ = unitVerdict(r2)
						k = 3
					}
				default:
					a := bashAsk(u, r.Rule)
					a.Pattern = wrapperSentinel(wrapperKind)
					v, k, asked = Verdict{Ask: &a}, 1, true
				}
			default:
				v, k = Verdict{}, 0
			}
		}
		if k > rank {
			best, rank = v, k
			if k == 1 && asked {
				asking = append(asking, askingUnit{command: u, rule: r.Rule})
			}
		} else if k == 1 && asked && rank == 1 {
			asking = append(asking, askingUnit{command: u, rule: r.Rule})
		}
		if next, isCd := foldCdTarget(base, u); isCd {
			base = next
		}
	}
	if best.Block {
		return best
	}
	if best.Ask != nil {
		if !p.bashUnchecked {
			if gate := p.bashExternalGate(cmd, cwd, session); gate.Block {
				return gate
			}
		}
		if len(asking) > 0 {
			p.attachBashSessionGrants(best.Ask, asking)
		}
		return best
	}
	if p.bashUnchecked {
		return best
	}
	return worstVerdict(best, p.bashExternalGate(cmd, cwd, session))
}

// wrapperSentinel is the synthetic matched pattern a wrapper floor records.
func wrapperSentinel(kind string) string {
	if kind == "opaque-payload" {
		return "<opaque-bash-wrapper>"
	}
	return "<indirection-bash-wrapper>"
}

// attachBashSessionGrants builds the session option for a bash ask: one pattern per asking unit of a chain, and
// the deny-aware exact command where a suggested pattern would cover a config deny.
func (p *Policy) attachBashSessionGrants(a *Ask, asking []askingUnit) {
	var patterns []string
	var denies []string
	seenDenies := map[string]bool{}
	for _, unit := range asking {
		pattern, covered := p.denyAwareBashPattern(unit.command)
		if pattern == "" {
			continue
		}
		found := false
		for _, x := range patterns {
			if x == pattern {
				found = true
				break
			}
		}
		if !found {
			patterns = append(patterns, pattern)
		}
		for _, d := range covered {
			if !seenDenies[d] {
				seenDenies[d] = true
				denies = append(denies, d)
			}
		}
	}
	if len(patterns) == 0 {
		return
	}
	a.Session = AskSession{Surface: "bash", Pattern: patterns[0], Patterns: patterns, Label: bashSessionLabel(patterns, denies)}
}
