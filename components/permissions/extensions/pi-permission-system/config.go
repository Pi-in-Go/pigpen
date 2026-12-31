package pi_permission_system

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Port of the global config scopes of src/config: config.json and its machine-local config.local.json under the
// agent directory, their `permission` map and runtime knobs.

const extensionID = "pi-permission-system"

// agentDir is the agent directory the config lives in. First the host's own answer: PiG starts every extension
// process with PIG_EXT_HOST_INFO carrying the directory the session runs with (its own tree, or Pi's when it shares
// it), which is the fact the original read through the coding-agent's getAgentDir(). Reading it here is what makes
// the port find the config file the original found — guessing from PI_CODING_AGENT_DIR does not, because in the
// default mode PiG sets no such variable (it is a shared-mode variable only) and the guess falls back to
// ~/.pi/agent, where no config exists: every call then falls to the universal ask and the whole allow list is lost.
// Without a host (tests, a standalone run) the directory is resolved with PiG's own rule (divergence D2, the same
// order pi-typesafe-api's AgentDir uses), then Pi's variable for compatibility with the original's environment.
func agentDir() string {
	if d, err := sdk.AgentDir(); err == nil {
		if d = jsTrim(d); d != "" {
			return d
		}
	}
	if os.Getenv("PIG_USE_PI_DIRS") == "1" {
		if o := jsTrim(os.Getenv("PI_CODING_AGENT_DIR")); o != "" {
			return expandAgentHome(o)
		}
		return filepath.Join(homeDir(), ".pi", "agent")
	}
	for _, name := range []string{"PIG_CODING_AGENT_DIR", "PI_CODING_AGENT_DIR"} {
		if o := jsTrim(os.Getenv(name)); o != "" {
			return expandAgentHome(o)
		}
	}
	if h := jsTrim(os.Getenv("PIG_HOME")); h != "" {
		return filepath.Join(expandAgentHome(h), "agent")
	}
	if x := jsTrim(os.Getenv("XDG_CONFIG_HOME")); x != "" {
		return filepath.Join(expandAgentHome(x), "pig", "agent")
	}
	return filepath.Join(homeDir(), ".pig", "agent")
}

// expandAgentHome makes an agent directory absolute: a path stays as it is, ~ and a relative segment resolve
// against the home directory. A leading separator counts as absolute the way Node's path.isAbsolute does on
// Windows, so a POSIX-spelled root is not joined onto the home directory a second time.
func expandAgentHome(v string) string {
	if filepath.IsAbs(v) || strings.HasPrefix(v, "/") || strings.HasPrefix(v, `\`) {
		return filepath.Clean(v)
	}
	if v == "~" {
		return homeDir()
	}
	if strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
		return filepath.Join(homeDir(), v[2:])
	}
	return filepath.Join(homeDir(), v)
}

func globalConfigPath() string {
	return filepath.Join(agentDir(), "extensions", extensionID, "config.json")
}

// globalLocalConfigPath is the machine-local file beside the global config.json, read after it (ADR 0016 §2).
func globalLocalConfigPath() string {
	return filepath.Join(filepath.Dir(globalConfigPath()), "config.local.json")
}

func legacyGlobalPolicyPath() string { return filepath.Join(agentDir(), "pi-permissions.jsonc") }

func legacyProjectPolicyPath(cwd string) string {
	return filepath.Join(cwd, ".pi", "agent", "pi-permissions.jsonc")
}

const legacyFilesGuide = "https://github.com/gotgenes/pi-packages/blob/main/packages/pi-permission-system/docs/migration/legacy-to-flat.md#legacy-file-locations"

const retiredYoloMessage = "Permission config sets 'yoloMode', which is no longer read. " +
	"Auto-approve is set per session: launch with 'pi --auto-approve' or run " +
	"'/permission-system:auto-approve on'; remove the setting."

// Config is what the port reads from the global config files.
type Config struct {
	Permission      *jsObject // the merged `permission` map, nil when absent or not an object
	Scopes          []Scope   // the valid policy scopes in precedence order (global, global-local)
	ShellTools      []string  // the tools `shellTools` routes through the bash surface
	PromptTimeoutMs int       // how long a shown prompt waits before it denies, 0 for no timer
	Issue           string    // the reason a file could not be used, "" when all could
	Warnings        []string  // non-fatal notices (retired yoloMode, legacy files)
	Unported        []string  // the options set in the files that the port accepts and does not read yet (unported.go)
	failClosed      bool      // the machine-local global file was invalid: floor every allow to ask (#646)
}

// globalScopes is the precedence order of the global scopes, lowest first.
type globalScope struct {
	name string
	path func() string
}

var globalScopes = []globalScope{
	{"global", globalConfigPath},
	{"global-local", globalLocalConfigPath},
}

// parseScopeFile reads and validates one config file. It returns the scope when the file is valid and holds a
// permission map, the runtime fields, the validation issues (unprefixed) and whether the retired yoloMode key is set.
func parseScopeFile(path string) (scope *Scope, shellTools []string, promptTimeoutMs int, unported []string, issues []string, hasYolo, exists bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, 0, nil, nil, false, false
		}
		return nil, nil, 0, nil, []string{"Failed to read config: " + err.Error()}, false, true
	}
	v, err := parseJSON([]byte(stripJSONComments(string(data))))
	if err != nil {
		return nil, nil, 0, nil, []string{"Failed to read config: " + err.Error()}, false, true
	}
	if issues := validateUnifiedConfig(v); len(issues) > 0 {
		return nil, nil, 0, nil, issues, false, true
	}
	root := v.(*jsObject)
	_, hasYolo = root.vals["yoloMode"]
	var perm *jsObject
	if p := root.obj("permission"); p != nil {
		perm = schemaPermission(p)
	}
	if tools := root.obj("shellTools"); tools != nil {
		shellTools = tools.order()
	}
	if f, ok := root.num("promptTimeoutMs"); ok {
		promptTimeoutMs = int(f)
	}
	unported = unportedOptions(root)
	if perm != nil {
		scope = &Scope{File: path, Permission: perm}
	}
	return scope, shellTools, promptTimeoutMs, unported, nil, hasYolo, true
}

// loadConfig reads the global config.json and its machine-local config.local.json and merges them. Each file's
// issues are prefixed with its path. A missing file is an empty config; a file that cannot be read, parsed or
// validated contributes no policy and its issue is reported.
func loadConfig() Config {
	var c Config
	var issues []string
	var shellTools []string
	seenTool := map[string]bool{}
	var unported []string
	seenUnported := map[string]bool{}
	hasYolo := false
	for _, sc := range globalScopes {
		path := sc.path()
		scope, tools, timeout, opts, fileIssues, yolo, exists := parseScopeFile(path)
		if !exists && len(fileIssues) == 0 {
			continue
		}
		for _, issue := range fileIssues {
			issues = append(issues, "'"+path+"': "+issue)
		}
		if hasYolo == false && yolo {
			hasYolo = true
		}
		for _, t := range tools {
			if !seenTool[t] {
				seenTool[t] = true
				shellTools = append(shellTools, t)
			}
		}
		for _, o := range opts {
			if !seenUnported[o] {
				seenUnported[o] = true
				unported = append(unported, o)
			}
		}
		if timeout > 0 {
			c.PromptTimeoutMs = timeout
		}
		if sc.name == "global-local" && len(fileIssues) > 0 {
			c.failClosed = true
		}
		if scope != nil {
			scope.Name = sc.name
			c.Scopes = append(c.Scopes, *scope)
			if c.Permission == nil {
				c.Permission = scope.Permission
			} else {
				c.Permission = MergeFlatPermissions(c.Permission, scope.Permission)
			}
		}
	}
	if len(shellTools) > 0 {
		c.ShellTools = shellTools
	}
	c.Unported = unported
	c.Issue = strings.Join(issues, "\n")
	if hasYolo {
		c.Warnings = append(c.Warnings, retiredYoloMessage)
	}
	if _, err := os.Stat(legacyGlobalPolicyPath()); err == nil {
		c.Warnings = append(c.Warnings, "'"+legacyGlobalPolicyPath()+"' is no longer read; move its settings to '"+globalConfigPath()+"' — see "+legacyFilesGuide)
	}
	return c
}

// parseConfig reads the contents of one config file at path: comments are stripped, and a file the schema rejects is not used.
func parseConfig(data []byte, path string) Config {
	v, err := parseJSON([]byte(stripJSONComments(string(data))))
	if err != nil {
		return Config{Issue: "Failed to read config at '" + path + "': " + err.Error()}
	}
	if issues := validateUnifiedConfig(v); len(issues) > 0 {
		return Config{Issue: strings.Join(issues, "\n")}
	}
	root := v.(*jsObject)
	c := Config{}
	if perm := root.obj("permission"); perm != nil {
		c.Permission = schemaPermission(perm)
		c.Scopes = []Scope{{Name: "global", File: path, Permission: c.Permission}}
	}
	if tools := root.obj("shellTools"); tools != nil {
		c.ShellTools = tools.order()
	}
	if f, ok := root.num("promptTimeoutMs"); ok {
		c.PromptTimeoutMs = int(f)
	}
	if _, has := root.vals["yoloMode"]; has {
		c.Warnings = append(c.Warnings, retiredYoloMessage)
	}
	c.Unported = unportedOptions(root)
	return c
}

// detectPermissiveBashFallback warns when a top-level `*: allow` leaves bash without a policy of its own.
func detectPermissiveBashFallback(permission *jsObject) string {
	if permission == nil {
		return ""
	}
	if s, _ := permission.vals["*"].(string); s != "allow" {
		return ""
	}
	switch bash := permission.vals["bash"].(type) {
	case string:
		return ""
	case *jsObject:
		if _, has := bash.vals["*"]; has {
			return ""
		}
	}
	return "Permission config sets a permissive top-level '*': 'allow' with no 'bash' '*' policy, " +
		"so bash commands silently inherit 'allow'. Set an explicit 'bash' policy " +
		`(e.g. "bash": { "*": "ask" }) to gate bash commands.`
}

// Policy is the composed ruleset of the global scopes: the universal fallback first, then the config rules.
type Policy struct {
	rules           Ruleset
	autoApprove     bool
	promptTimeoutMs int
	shellTools      map[string]bool
	// bashUnchecked is the permission map's `bash_unchecked: "allow"` directive: the bash surface is unchecked —
	// no external-directory gate over its words and no ask it raises; see NewPolicy.
	bashUnchecked bool
	// serversMu guards the configured MCP server names (mcp.go), cached on the mcp.json stamps.
	serversMu    sync.Mutex
	serversStamp string
	servers      []string
}

// NewPolicy composes the ruleset the way composeScopes + PermissionManager do: each scope's permission is
// expanded and normalized on its own so every rule carries the scope and file that wrote it, the universal `*`
// is the default rule, a redefined (surface, pattern) is kept only at its later position, and relocated Pi MCP
// tool keys follow their own scope's rules. auto-approve is session-only, never read from a file.
func NewPolicy(c Config) *Policy {
	scopes := c.Scopes
	if len(scopes) == 0 && c.Permission != nil {
		scopes = []Scope{{Name: "global", Permission: c.Permission}}
	}
	universal := "ask"
	universalOrigin := RuleOrigin{Layer: "default"}
	var rules Ruleset
	bashUnchecked := false
	for _, sc := range scopes {
		if sc.Permission == nil {
			continue
		}
		if s, ok := isPermissionState(sc.Permission.vals["*"]); ok {
			universal = s
			universalOrigin = RuleOrigin{Layer: "default", Scope: sc.Name, File: sc.File}
		}
		if v, has := sc.Permission.vals["bash_unchecked"].(string); has {
			bashUnchecked = v == "allow"
		}
		without := newObject()
		for _, k := range sc.Permission.order() {
			if k != "*" && k != "bash_unchecked" {
				without.set(k, sc.Permission.vals[k])
			}
		}
		scopeRules := NormalizeFlatConfig(ExpandDirectionalSugar(without))
		for i := range scopeRules {
			scopeRules[i].Origin = RuleOrigin{Layer: "config", Scope: sc.Name, File: sc.File}
		}
		relocation := RelocateMcpToolKeyRules(scopeRules)
		rules = append(rules, relocation.Rules...)
	}
	rules = withoutRedefined(rules)
	all := make(Ruleset, 0, len(rules)+1)
	all = append(all, Rule{Surface: "*", Pattern: "*", Action: universal, Origin: universalOrigin})
	all = append(all, rules...)
	if c.failClosed {
		all = FloorAllowsToAsk(all)
	}
	p := &Policy{rules: all, promptTimeoutMs: c.PromptTimeoutMs, shellTools: map[string]bool{}, bashUnchecked: bashUnchecked}
	for _, t := range c.ShellTools {
		p.shellTools[t] = true
	}
	return p
}

// withoutRedefined keeps each (surface, pattern) only at its last position; a later rule matches whenever an
// earlier identical one does, so the earlier one could never decide.
func withoutRedefined(rules Ruleset) Ruleset {
	seen := map[string]bool{}
	kept := make(Ruleset, 0, len(rules))
	for i := len(rules) - 1; i >= 0; i-- {
		key := rules[i].Surface + "\x00" + rules[i].Pattern
		if seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, rules[i])
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return kept
}

// SetAutoApprove turns this session's auto-approve on or off; it is never read from a file.
func (p *Policy) SetAutoApprove(on bool) *Policy { p.autoApprove = on; return p }

// ---- the tool_call gate ----

var pathBearingTools = map[string]bool{"read": true, "write": true, "edit": true, "find": true, "grep": true, "ls": true}

// simpleCommandChars are the characters a simple command's words may hold beyond letters and digits. On Windows a
// backslash is a path separator rather than (only) an escape, so it joins a word like a forward slash does.
var simpleCommandChars = func() string {
	c := "_./:=@%+,- "
	if runtime.GOOS == "windows" {
		c += `\`
	}
	return c
}()

// isSimpleCommand reports a command the port can treat as one unit: words of plain characters separated by spaces, no quoting,
// expansion, redirection or chaining, and not starting with a variable assignment. Wrappers are classified per unit (bash.go).
func isSimpleCommand(cmd string) bool {
	if cmd == "" || strings.HasPrefix(cmd, " ") || strings.HasSuffix(cmd, " ") || strings.ContainsAny(cmd, "\t\n\r") {
		return false
	}
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return false
	}
	for _, w := range words {
		if !isSimpleWord(w) {
			return false
		}
	}
	return !strings.Contains(words[0], "=")
}

// isSimpleWord accepts a word of plain characters, or a home-prefix word (~/path, $HOME/path, ${HOME}/path)
// whose rest is plain: the word shapes the bash spellings can resolve without a shell parse.
func isSimpleWord(w string) bool {
	if rest := strings.TrimPrefix(w, "$HOME"); rest != w {
		if rest == "" || strings.HasPrefix(rest, "/") {
			return isPlainRun(rest)
		}
	}
	if rest := strings.TrimPrefix(w, "${HOME}"); rest != w {
		if rest == "" || strings.HasPrefix(rest, "/") {
			return isPlainRun(rest)
		}
	}
	if strings.HasPrefix(w, "~") {
		return isPlainRun(w[1:])
	}
	return isPlainRun(w)
}

func isPlainRun(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(simpleCommandChars, r):
		default:
			return false
		}
	}
	return true
}

// Verdict is the outcome for one tool call: allow is the zero value, a deny carries its reason, and an ask carries
// everything the approval dialog needs. Ask is nil when the policy does not ask, so a verdict is comparable in tests.
type Verdict struct {
	Block  bool
	Reason string
	Ask    *Ask
}

func tagged(sentence string) string { return "[" + extensionID + "] " + sentence }

func (p *Policy) valuePatterns(surface string) bool {
	for _, r := range p.rules {
		if r.Origin.Layer == "config" && r.Pattern != "*" && WildcardMatch(r.Surface, surface, nil) {
			return true
		}
	}
	return false
}

func (p *Policy) constant(surface string) Rule {
	return Evaluate(surface, "*", p.rules, PosixPathFlavor, "")
}

func (p *Policy) constantIn(surface string, session Ruleset) Rule {
	return evaluateWithSessionLayer(surface, []string{"*"}, p.rules, session, PosixPathFlavor).Rule
}

// unsupported refuses a call the port cannot decide yet (refusal.go). The call is blocked, never allowed.
func unsupported(feature string) Verdict {
	return Verdict{Block: true, Reason: refusal(feature)}
}

// outcome is the verdict for a decided rule: an allow passes, an ask becomes the ask a was built for, and a deny
// is the original's denial text (agent-renderer.ts renderPolicyDenial, in the port's compact clause style).
func (p *Policy) outcome(r Rule, a Ask) Verdict {
	switch r.Action {
	case "allow":
		return Verdict{}
	case "ask":
		return Verdict{Ask: &a}
	}
	return Verdict{Block: true, Reason: tagged(denySentence(a.Surface, r))}
}

// worstVerdict is the most restrictive of the verdicts (deny, then ask, then allow; the first of equals wins), the
// way the original runs its gates deny-first and takes the first block (descriptor.ts orderDenyFirst).
func worstVerdict(verdicts ...Verdict) Verdict {
	rank := func(v Verdict) int {
		switch {
		case v.Block:
			return 2
		case v.Ask != nil:
			return 1
		}
		return 0
	}
	best, bestRank := Verdict{}, 0
	for _, v := range verdicts {
		if rank(v) > bestRank {
			best, bestRank = v, rank(v)
		}
	}
	return best
}

// Decide gates one tool call, with no session approvals and no path boundary (the session-free entry point the
// probes and unit tests use; the extension calls DecideIn).
func (p *Policy) Decide(tool string, input map[string]any) Verdict {
	return p.DecideIn(tool, input, nil, "", true)
}

// DecideIn gates one tool call: session approvals are appended after the config's rules (unless a config deny
// decides, which a session rule never overrides), and cwd is the working directory the path and external_directory
// gates judge paths against ("" leaves the boundary unevaluated). trusted is whether cwd's project is trusted
// (ctx.IsProjectTrusted): only a trusted project's mcp.json joins the configured server names (mcp.go).
func (p *Policy) DecideIn(tool string, input map[string]any, session Ruleset, cwd string, trusted bool) Verdict {
	name := jsTrim(tool)
	var v Verdict
	switch {
	case name == "bash":
		cmd, _ := input["command"].(string)
		v = p.decideBash(cmd, session, cwd)
	case p.shellTools[name]:
		v = unsupported("the 'shellTools' option (the '" + name + "' tool routed through the bash surface)")
	case name == "mcp":
		v = p.decideMcp(name, createMcpPermissionTargets(input, p.mcpServerNames(cwd, trusted)), session)
	case isPiMcpToolName(name):
		v = p.decideMcp(name, createPiMcpToolTargets(name, p.mcpServerNames(cwd, trusted)), session)
	case name == "skill":
		v = unsupported("permissions for the '" + name + "' tool (the skill surface)")
	case pathBearingTools[name]:
		if p.valuePatterns(name) {
			v = unsupported("path rules with value patterns for the '" + name + "' tool (path matching)")
		} else {
			v = p.decidePathTool(name, input, session, cwd)
		}
	default:
		v = p.decidePathTool(name, input, session, cwd)
	}
	if v.Ask != nil && p.autoApprove && !v.Ask.HumanOnly {
		return Verdict{}
	}
	return v
}

// decidePathTool is a tool call's decision: the tool surface's catch-all, then the cross-cutting path and
// external-directory gates over the call's `path` input (every tool carries one by convention), the most
// restrictive verdict winning.
func (p *Policy) decidePathTool(name string, input map[string]any, session Ruleset, cwd string) Verdict {
	r := p.constantIn(name, session)
	toolVerdict := p.outcome(r, toolAsk(name, r))
	path := extractToolPath(name, input)
	if path == "" {
		return toolVerdict
	}
	return worstVerdict(
		p.pathGate(name, path, cwd, session),
		p.externalDirectoryGate(name, path, cwd, session),
		toolVerdict,
	)
}

// IsToolFullyDenied reports whether every value of the tool's surface is denied, so the tool is withheld from the model.
// A Pi MCP tool's identity is its name, so its candidates decide (resolvePiMcpTool); every other surface is the
// surface's own deny-all probe. trusted gates the project's mcp.json as DecideIn does.
func (p *Policy) IsToolFullyDenied(tool, cwd string, trusted bool) bool {
	name := jsTrim(tool)
	if isPiMcpToolName(name) {
		_, _, values := mcpToolCandidates(name, p.mcpServerNames(cwd, trusted))
		return EvaluateAnyValue("mcp", values, p.rules, PosixPathFlavor).Rule.Action == "deny"
	}
	return IsSurfaceFullyDenied(name, p.rules, PosixPathFlavor)
}
