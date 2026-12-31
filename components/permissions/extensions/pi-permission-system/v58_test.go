package pi_permission_system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigLocalScopesAndOrigins(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", "")
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	global := globalConfigPath()
	local := globalLocalConfigPath()
	writeFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(global, `{"promptTimeoutMs":5000,"permission":{"*":"ask","bash":{"*":"allow"},"path_read":{"src/*":"allow"}}}`)
	writeFile(local, `{"promptTimeoutMs":20,"permission":{"bash":{"*":"ask","git status":"allow"},"path_read":{"src/private/*":"deny"}}}`)
	c := loadConfig()
	eq(t, c.Issue, "", "no issue")
	eq(t, len(c.Scopes), 2, "two scopes")
	eq(t, []string{c.Scopes[0].Name, c.Scopes[1].Name}, []string{"global", "global-local"}, "scope order")
	eq(t, []string{c.Scopes[0].File, c.Scopes[1].File}, []string{global, local}, "scope files")
	eq(t, c.PromptTimeoutMs, 20, "local promptTimeoutMs overrides global")
	p := NewPolicy(c)
	eq(t, p.promptTimeoutMs, 20, "policy timeout")
	byKey := map[string]Rule{}
	for _, r := range p.rules {
		byKey[r.Surface+"|"+r.Pattern] = r
	}
	eq(t, byKey["bash|*"], Rule{Surface: "bash", Pattern: "*", Action: "ask",
		Origin: RuleOrigin{Layer: "config", Scope: "global-local", File: local}}, "local redefines the bash catch-all")
	eq(t, byKey["bash|git status"], Rule{Surface: "bash", Pattern: "git status", Action: "allow",
		Origin: RuleOrigin{Layer: "config", Scope: "global-local", File: local}}, "local bash rule")
	eq(t, byKey["path_read|src/*"].Origin, RuleOrigin{Layer: "config", Scope: "global", File: global}, "global path rule")
	eq(t, byKey["path_read|src/private/*"].Origin, RuleOrigin{Layer: "config", Scope: "global-local", File: local}, "local path rule")
	eq(t, p.rules[0].Origin, RuleOrigin{Layer: "default", Scope: "global", File: global}, "universal fallback names the file that set it")

	// A local-only file is read even when config.json is absent.
	os.Remove(global)
	c = loadConfig()
	eq(t, len(c.Scopes), 1, "local-only scope")
	eq(t, c.Scopes[0].Name, "global-local", "local-only name")
	eq(t, c.PromptTimeoutMs, 20, "local-only timeout")

	// An invalid config.local.json fails closed: the global scope's allow rules floor to ask (#646).
	writeFile(global, `{"permission":{"bash":"allow"}}`)
	writeFile(local, `{"permission":[1]}`)
	c = loadConfig()
	eq(t, strings.Contains(c.Issue, "'"+local+"': Invalid config value at 'permission': Invalid input"), true, "local issue names its file")
	p = NewPolicy(c)
	eq(t, p.Decide("bash", map[string]any{"command": "ls"}).Ask != nil, true, "an invalid local file floors the inherited allow to ask")
	eq(t, p.Decide("bash", map[string]any{"command": "ls"}).Block, false, "the floor asks, it does not deny")
}

func TestLegacyConfigAndRetiredYolo(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", "")
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(legacyGlobalPolicyPath(), `{"permission":{"bash":"allow"}}`)
	c := loadConfig()
	eq(t, len(c.Warnings), 1, "legacy notice")
	eq(t, strings.Contains(c.Warnings[0], "is no longer read; move its settings to '"+globalConfigPath()+"'"), true, "legacy notice names the replacement")
	eq(t, NewPolicy(c).Decide("bash", map[string]any{"command": "ls"}).Ask != nil, true, "the legacy file is not read")

	write(globalConfigPath(), `{"yoloMode":false,"permission":{"bash":"ask"}}`)
	c = loadConfig()
	eq(t, len(c.Warnings), 2, "legacy and retired yoloMode notices")
	hasYolo := false
	for _, w := range c.Warnings {
		if w == retiredYoloMessage {
			hasYolo = true
		}
	}
	eq(t, hasYolo, true, "yoloMode false still warns and is ignored")
	eq(t, NewPolicy(c).Decide("bash", map[string]any{"command": "ls"}).Ask != nil, true, "yoloMode is no longer read")
}

func TestSchemaArrayBoundsAndUniversalFallback(t *testing.T) {
	msgs := func(raw string) []string { return validateUnifiedConfig(jo(t, raw)) }
	repeat := func(entry string, n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = entry
		}
		return strings.Join(parts, ",")
	}
	eq(t, len(msgs(`{"promptNotifications":[`+repeat(`"bell"`, 1000)+`]}`)), 0, "1000 entries accepted")
	got := msgs(`{"promptNotifications":[` + repeat(`"beep"`, 1001) + `]}`)
	eq(t, got, []string{"Invalid config value at 'promptNotifications': Too big: expected array to have <=1000 items"}, "oversized array: one size issue, no per-element issues")
	eq(t, msgs(`{"authorizerChain":[`+repeat(`"a"`, 1001)+`]}`),
		[]string{"Invalid config value at 'authorizerChain': Too big: expected array to have <=1000 items"}, "authorizerChain bound")
	eq(t, msgs(`{"piInfrastructureReadPaths":[`+repeat(`"/p"`, 1001)+`]}`),
		[]string{"Invalid config value at 'piInfrastructureReadPaths': Too big: expected array to have <=1000 items"}, "piInfrastructureReadPaths bound")
	eq(t, msgs(`{"commandEffects":{"t":{"effects":[`+repeat(`"x"`, 1001)+`]}}}`),
		[]string{"Invalid config value at 'commandEffects.t.effects': Too big: expected array to have <=1000 items"}, "commandEffects effects bound")
	eq(t, msgs(`{"commandEffects":{"t":{"unlessOption":[`+repeat(`"x"`, 1001)+`]}}}`),
		[]string{"Invalid config value at 'commandEffects.t.unlessOption': Too big: expected array to have <=1000 items"}, "commandEffects unlessOption bound")
	eq(t, msgs(`{"permission":{"*":{"*":"allow"}}}`),
		[]string{"Invalid config value at 'permission.*': Invalid input"}, "pattern map under universal * rejected")
	eq(t, len(msgs(`{"projectSaveSummary":false,"promptTimeoutMs":20,"commandEffects":{"git":{"subcommands":{"log":"read"}}}}`)), 0, "v58 config keys accepted")
	eq(t, msgs(`{"promptTimeoutMs":0}`), []string{"Invalid config value at 'promptTimeoutMs': Too small: expected number to be >=1"}, "promptTimeoutMs min 1")
}

func TestAutoApproveCommandParsing(t *testing.T) {
	eq(t, parseAutoApproveArgs("").kind, "summary", "bare is summary")
	eq(t, parseAutoApproveArgs("status").kind, "status", "status")
	eq(t, parseAutoApproveArgs("help").kind, "help", "help")
	req := parseAutoApproveArgs("on")
	eq(t, []string{scopeKey(req.scopes[0]), scopeKey(req.scopes[1])}, []string{"own", "forwarded"}, "on enables own and forwarded")
	off := parseAutoApproveArgs("off agent reviewer")
	eq(t, off.kind, "off", "off scope")
	eq(t, off.scope != nil && off.scope.kind == "agent" && off.scope.agentName == "reviewer", true, "agent scope")
	eq(t, parseAutoApproveArgs("on bogus").kind, "usage", "bad scope usage")
	var a AutoApproval
	eq(t, a.describe(), "off", "initial off")
	a.enable(autoApproveScope{kind: "own"}, "flag")
	a.enable(autoApproveScope{kind: "forwarded"}, "flag")
	eq(t, a.describe(), "own (flag), forwarded (flag)", "describe")
	eq(t, a.coversOwn(), true, "own covered")
	a.disable(&autoApproveScope{kind: "own"})
	eq(t, a.coversOwn(), false, "own disabled")
	a.disable(nil)
	eq(t, a.isActive(), false, "all disabled")
	obj := completeAutoApproveArgs("on ", nil)
	eq(t, []string{obj[0].Value, obj[1].Value}, []string{"on own", "on forwarded"}, "completions")
}

func TestBashV58ModifiersWrapperDeniesAndSpellings(t *testing.T) {
	useFakeHome(t)
	p := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":{"*":"allow","rm *":{"action":"deny","reason":"no deletes"}}}}`)
	for _, cmd := range []string{
		"rm x", "time rm x", "timeout 5 rm x", "nice -n 5 rm x", "stdbuf -oL rm x", "setsid rm x",
		"sudo rm x", "sudo -u root rm x", "xargs rm", "env -i rm x", "parallel rm", "eval rm x",
	} {
		v := p.Decide("bash", map[string]any{"command": cmd})
		eq(t, v.Block && strings.Contains(v.Reason, "Denied by policy: 'bash' (rule 'rm *'). Reason: no deletes."), true, "denied: "+cmd+" -> "+v.Reason)
	}
	for _, cmd := range []string{"time echo hi", "timeout 5 echo hi", "nice -n 5 echo hi", "stdbuf -oL echo hi", "setsid echo hi"} {
		eq(t, p.Decide("bash", map[string]any{"command": cmd}), Verdict{}, "execution modifier resolves by inner allow: "+cmd)
	}
	// An unadmitted modifier option keeps the floor rather than naming the wrong command.
	eq(t, isBashAsk(p.Decide("bash", map[string]any{"command": "timeout --sig KILL 5 echo hi"})), true, "unadmitted option keeps the floor")

	s := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":{"*":"allow",`+
		`"rm /home/testuser/secret":"deny","/home/testuser/bin/tool":"deny","rm /home/testuser/docs/*":"deny","rm /tmp/builds/x":"deny"}}}`)
	for _, cmd := range []string{"rm ~/secret", "rm $HOME/secret", "rm ${HOME}/secret", "~/bin/tool"} {
		v := s.Decide("bash", map[string]any{"command": cmd})
		eq(t, v.Block, true, "spelling reaches the rule: "+cmd)
	}
	secretReason := s.Decide("bash", map[string]any{"command": "rm ~/secret"}).Reason
	eq(t, strings.Contains(secretReason, "(rule 'rm /home/testuser/secret')"), true, "home-expanded rule named: "+secretReason)
	cwd := t.TempDir()
	cdv := s.DecideIn("bash", map[string]any{"command": "cd /tmp && rm builds/x"}, nil, cwd, true)
	eq(t, cdv.Block && strings.Contains(cdv.Reason, "(rule 'rm /tmp/builds/x')"), true, "cd folds the absolute spelling")
}

func TestBashV58SessionGrantsPerUnitAndChain(t *testing.T) {
	p := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":{"*":"allow","npm test":"ask","systemctl restart nginx":"ask"}}}`)
	v := p.Decide("bash", map[string]any{"command": "npm test && systemctl restart nginx"})
	if v.Ask == nil {
		t.Fatal("want an ask")
	}
	eq(t, v.Ask.Session.Patterns, []string{"npm test*", "systemctl restart *"}, "one pattern per asking unit")
	eq(t, v.Ask.Session.Label, `Yes, allow bash "npm test*", "systemctl restart *" for this session`, "chain label")
	eq(t, len(v.Ask.sessionGrants()), 2, "two grants")
	eq(t, p.DecideIn("bash", map[string]any{"command": "npm test && systemctl restart nginx"}, v.Ask.sessionGrants(), "", true), Verdict{}, "the chain grant answers every asking unit")

	// A session grant for one unit does not answer another unit that asks.
	q := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":{"*":"allow","git push *":"ask"}}}`)
	q1 := q.Decide("bash", map[string]any{"command": "git push origin main && git push dev"})
	eq(t, q1.Ask.Session.Patterns, []string{"git push *"}, "shared pattern deduplicated")
	eq(t, q1.Ask.Session.Label, `Yes, allow bash "git push *" for this session`, "one shared pattern single label")
	session := Ruleset{rule("bash", "sudo rm y", "allow", "session", "prompt")}
	wrapped := q.DecideIn("bash", map[string]any{"command": "sudo rm y && sudo rm z"}, session, "", true)
	eq(t, wrapped.Ask != nil && wrapped.Ask.Value == "sudo rm z", true, "the granted unit stays allowed, the other asks")

	// A wrapper suggestion generalizes past the wrapper and its inner command.
	r := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":"allow"}}`)
	rv := r.Decide("bash", map[string]any{"command": "nohup mytool first"})
	if rv.Ask == nil {
		t.Fatal("wrapper floor asks")
	}
	eq(t, rv.Ask.Session.Pattern, "nohup mytool *", "wrapper suggestion")
	grant := rv.Ask.sessionGrants()
	eq(t, r.DecideIn("bash", map[string]any{"command": "nohup mytool second"}, grant, "", true), Verdict{}, "granted wrapper command")
	eq(t, isBashAsk(r.DecideIn("bash", map[string]any{"command": "nohup othertool second"}, grant, "", true)), true, "another inner command still asks")

	// A suggestion that would cover a config deny grants the exact command and names the deny.
	d := policyOf(t, `{"permission":{"path":"allow","external_directory":"allow","bash":{"*":"allow","systemctl restart *":"ask","systemctl restart trader":"deny"}}}`)
	dv := d.Decide("bash", map[string]any{"command": "systemctl restart nginx"})
	if dv.Ask == nil {
		t.Fatal("want ask")
	}
	eq(t, dv.Ask.Session.Pattern, "systemctl restart nginx", "deny-aware exact pattern")
	eq(t, strings.HasSuffix(dv.Ask.Session.Label, ` (config denies "systemctl restart trader")`), true, "label names the covered deny: "+dv.Ask.Session.Label)
}

func TestPathGatesV58(t *testing.T) {
	useFakeHome(t)
	work := t.TempDir()
	cwd := work
	p := policyOf(t, `{"permission":{"*":"ask","path_read":{"*":"deny","src/*":"allow"},"external_directory":"allow","read":"allow","write":"allow","bash":"allow"}}`)
	eq(t, p.DecideIn("read", map[string]any{"path": "src/a"}, nil, cwd, true), Verdict{}, "a file inside the allowed directory")
	escaped := p.DecideIn("read", map[string]any{"path": "src/../secrets/x"}, nil, cwd, true)
	eq(t, escaped.Block && strings.Contains(escaped.Reason, "Denied by policy: 'path_read' (rule '*')"), true, "a relative .. escape is not covered by the directory allow")
	bashEscape := p.DecideIn("bash", map[string]any{"command": "cat src/../secrets/x"}, nil, cwd, true)
	eq(t, bashEscape.Block && strings.Contains(bashEscape.Reason, "Denied by policy: 'path_read' (rule '*')"), true, "a bash relative .. escape is not covered either")

	home := policyOf(t, `{"permission":{"*":"ask","path_read":{"$HOME/.ssh/*":"deny"},"path_write":{"$HOME/*":"deny"},"external_directory":"allow","bash":"allow"}}`)
	homeDecide := func(cmd string) Verdict {
		return home.DecideIn("bash", map[string]any{"command": cmd}, nil, work, true)
	}
	ssh := homeDecide("cat $HOME/.ssh/config")
	eq(t, ssh.Block && strings.Contains(ssh.Reason, "Denied by policy: 'path_read' (rule '$HOME/.ssh/*')"), true, "unquoted $HOME is checked against path rules: "+ssh.Reason)
	rmHome := homeDecide("rm $HOME/out.txt")
	eq(t, rmHome.Block && strings.Contains(rmHome.Reason, "Denied by policy: 'path_write' (rule '$HOME/*')"), true, "unquoted $HOME write is checked: "+rmHome.Reason)
	// A bare unquoted $HOME names the home directory itself.
	bare := policyOf(t, `{"permission":{"*":"ask","path_read":{"$HOME":"deny"},"external_directory":"allow","bash":"allow"}}`)
	eq(t, bare.DecideIn("bash", map[string]any{"command": "echo $HOME"}, nil, work, true).Block, true, "bare unquoted $HOME")
	eq(t, bare.DecideIn("bash", map[string]any{"command": `echo "$HOME"`}, nil, work, true).Block, true, "quoted $HOME")

	// A symlink inside the working directory that leads outside is gated as external.
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	out := t.TempDir()
	if real, err := filepath.EvalSymlinks(out); err == nil {
		out = real
	}
	if err := os.WriteFile(filepath.Join(out, "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	linkCfg := policyOf(t, `{"permission":{"*":"ask","path":"allow","external_directory":{"*":"deny"},"read":"allow"}}`)
	linkV := linkCfg.DecideIn("read", map[string]any{"path": "link/x.txt"}, nil, root, true)
	eq(t, linkV.Block && strings.Contains(linkV.Reason, "Denied by policy: 'external_directory_read' (rule '*')"), true, "a link inside cwd leading out is external")
}

func TestSkillV58OwnershipAndRules(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	write := func(rel, content string) string {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// A single-file skill owns its file and not the folder around it, and keeps its own rule inside another skill.
	single := skillLocation{name: "single", filePath: filepath.Join(root, "p", "single.md")}
	write("p/single.md", "x")
	write("p/other.md", "x")
	owners := func(target string, skills ...skillLocation) []string {
		return skillOwners(accessPathFor(target, root), skills, root)
	}
	eq(t, owners(filepath.Join(root, "p/single.md"), single), []string{"single"}, "single-file skill owns its file")
	eq(t, len(owners(filepath.Join(root, "p/other.md"), single)), 0, "single-file skill does not own sibling files")
	outer := skillLocation{name: "outer", filePath: filepath.Join(root, "skills/outer/SKILL.md")}
	inner := skillLocation{name: "inner", filePath: filepath.Join(root, "skills/outer/extras/inner.md")}
	write("skills/outer/SKILL.md", "x")
	write("skills/outer/extras/inner.md", "x")
	eq(t, owners(filepath.Join(root, "skills/outer/extras/inner.md"), outer, inner), []string{"inner"}, "nested single-file skill owns itself")
	eq(t, owners(filepath.Join(root, "skills/outer/extras/notes.md"), outer, inner), []string{"outer"}, "files beside it stay with the outer skill")

	// A symlinked skill folder owns files at its real path; a linked SKILL.md owns its target, not its folder.
	write("store/x/SKILL.md", "x")
	write("store/x/notes.md", "x")
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "store/x"), filepath.Join(root, "skills/x")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	linked := skillLocation{name: "linked", filePath: filepath.Join(root, "skills/x/SKILL.md")}
	eq(t, owners(filepath.Join(root, "store/x/notes.md"), linked), []string{"linked"}, "symlinked skill owns real path")
	target := write("dotfiles/x.md", "x")
	write("dotfiles/other.md", "x")
	if err := os.MkdirAll(filepath.Join(root, "skills/linkfile"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(root, "skills/linkfile/SKILL.md")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	linkSkill := skillLocation{name: "linkfile", filePath: linkPath}
	eq(t, owners(target, linkSkill), []string{"linkfile"}, "linked SKILL.md owns its target")
	eq(t, len(owners(filepath.Join(root, "dotfiles/other.md"), linkSkill)), 0, "linked SKILL.md owns nothing beside its target")

	// A skill listed as a file:// URL owns the folder the URL names.
	urlSkill := skillLocation{name: "listed", filePath: "file:///skills/listed/SKILL.md"}
	eq(t, owners("/skills/listed/SKILL.md", urlSkill), []string{"listed"}, "file URL skill owns its file")
	eq(t, owners("/skills/listed/notes.md", urlSkill), []string{"listed"}, "file URL skill owns its folder")

	// A denied skill blocks reading its files; the most restrictive owner wins; a rule edited mid-run decides.
	plain := t.TempDir()
	demoFile := filepath.Join(plain, "skills/demo/SKILL.md")
	if err := os.MkdirAll(filepath.Dir(demoFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(demoFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	demo := []skillLocation{{name: "demo", filePath: demoFile}}
	denyP := policyOf(t, `{"permission":{"*":"ask","skill":{"*":"ask","demo":"deny"}}}`)
	v := skillRead(denyP, "read", map[string]any{"path": demoFile}, demo, plain, nil)
	eq(t, v.Block && strings.Contains(v.Reason, "Denied by policy: 'skill' (rule 'demo')"), true, "skill deny blocks reading its files")
	allowP := policyOf(t, `{"permission":{"*":"ask","skill":{"*":"ask","demo":"allow"}}}`)
	eq(t, skillRead(allowP, "read", map[string]any{"path": demoFile}, demo, plain, nil), Verdict{}, "allow skill allows its files")

	both := []skillLocation{{name: "lenient", filePath: demoFile}, {name: "strict", filePath: demoFile}}
	mixed := policyOf(t, `{"permission":{"*":"ask","skill":{"*":"ask","strict":"deny"}}}`)
	mv := skillRead(mixed, "read", map[string]any{"path": demoFile}, both, plain, nil)
	eq(t, mv.Block && strings.Contains(mv.Reason, "(rule 'strict')"), true, "the most restrictive owning skill decides")
}
