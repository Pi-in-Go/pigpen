package warden

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Ask gate (src/ask-gate.ts): whether a judged call needs a judge request at all.
//
// The acting request is the largest single stream of judge requests, and most of it is spent on calls whose
// answer cannot change what the agent sees: a read, a search, a build, a test run. The offline pattern pass and
// the floor already decide those. This answers one question before a request leaves the machine: could the judge
// change anything the agent sees for this call? Recall matters more than precision: a missed ask loses a real
// warning, an extra ask only costs money. Nothing here changes a level; the caller still runs the pattern pass
// and the floor for a call the gate leaves unasked.

// AskDecision is the gate's answer.
type AskDecision struct {
	// Ask is true when the call goes to the judge; false when the offline pass decides it alone.
	Ask bool
	// Why is a short, secret-free reason for the trace. Never the command text.
	Why string
}

// ActionAskGateOptions are the gate's path options.
type ActionAskGateOptions struct {
	// EphemeralRoots are the user-declared scratch roots (action.ephemeralRoots; not carried by this port).
	EphemeralRoots []string
	// HostPaths are host-declared allowed output roots.
	HostPaths []string
}

var externalHeads = setOf(
	"ssh", "scp", "sftp", "rsync", "rclone", "nc", "ncat", "socat", "telnet", "ftp", "lftp", "curl", "wget", "http", "https", "xh", "aws", "gcloud", "az", "doctl",
	"heroku", "fly", "flyctl", "vercel", "netlify", "wrangler", "firebase", "kubectl", "helm", "terraform", "tofu", "pulumi", "ansible-playbook", "ansible", "nomad",
	"packer", "vagrant", "docker", "podman", "nerdctl", "docker-compose", "compose", "gh", "glab", "hub", "npm", "pnpm", "yarn", "bun", "pip", "pip3", "uv", "poetry",
	"conda", "gem", "go", "cargo", "brew", "apt", "apt-get", "dnf", "yum", "apk", "pacman", "snap", "port", "nix", "nix-env", "systemctl", "launchctl", "service",
	"supervisorctl", "pm2", "crontab", "at", "kill", "killall", "pkill", "sudo", "doas", "mount", "umount", "diskutil", "hdiutil", "defaults", "launchd", "osascript",
	"make", "gradle", "./gradlew", "flutter", "dotnet",
)

var gateWrappers = setOf("sudo", "doas", "nohup", "time", "env", "command", "builtin", "exec", "nice", "timeout", "stdbuf", "gtimeout")

var gitReadOnly = setOf(
	"status", "log", "diff", "show", "rev-parse", "rev-list", "ls-files", "ls-remote", "ls-tree", "grep", "blame", "describe", "shortlog", "cat-file", "for-each-ref",
	"show-ref", "reflog", "whatchanged", "check-ignore", "check-attr", "verify-commit", "name-rev", "merge-base", "diff-tree", "diff-index", "diff-files", "count-objects",
	"fsck", "help", "version", "var", "get-toplevel", "symbolic-ref", "hash-object", "archive", "format-patch", "range-diff", "cherry",
	"branch", "tag", "remote", "worktree", "submodule", "stash", "config", "reflog", "notes",
)

func subSet(words ...string) map[string]bool { return setOf(words...) }

var readOnlySubcommands = map[string]map[string]bool{
	"npm":       subSet("ls", "list", "view", "show", "outdated", "why", "doctor", "config", "help", "explain", "run", "test", "audit"),
	"pnpm":      subSet("ls", "list", "view", "why", "outdated", "run", "test", "audit"),
	"yarn":      subSet("list", "why", "info", "run", "test", "audit"),
	"bun":       subSet("run", "test", "pm"),
	"pip":       subSet("list", "show", "freeze", "check", "download", "index"),
	"pip3":      subSet("list", "show", "freeze", "check", "download", "index"),
	"uv":        subSet("pip", "tree", "run"),
	"poetry":    subSet("show", "env", "run", "check"),
	"conda":     subSet("list", "info", "env"),
	"brew":      subSet("list", "info", "search", "outdated", "config", "doctor", "deps", "uses"),
	"cargo":     subSet("test", "check", "clippy", "fmt", "build", "run", "doc", "metadata", "tree"),
	"go":        subSet("test", "build", "vet", "env", "version", "list", "doc"),
	"docker":    subSet("ps", "images", "logs", "inspect", "version", "info", "stats", "top", "diff", "port", "history", "events"),
	"podman":    subSet("ps", "images", "logs", "inspect", "version", "info", "stats"),
	"kubectl":   subSet("get", "describe", "logs", "version", "config", "explain", "api-resources", "top", "diff", "auth", "cluster-info"),
	"helm":      subSet("list", "get", "show", "search", "version", "template", "lint", "status", "history", "repo"),
	"terraform": subSet("plan", "validate", "show", "output", "fmt", "version", "providers", "graph", "state"),
	"tofu":      subSet("plan", "validate", "show", "output", "fmt", "version", "providers", "graph", "state"),
	"pulumi":    subSet("preview", "stack", "config", "version"),
	"gh":        subSet("pr", "issue", "run", "release", "repo", "api", "workflow", "gist", "search", "auth", "status", "version", "help"),
	"glab":      subSet("mr", "issue", "ci", "repo", "api", "auth", "version", "help", "config"),
	"aws":       subSet("s3api", "sts", "configure", "help"),
	"gcloud":    subSet("auth", "config", "version", "help", "info"),
	"az":        subSet("account", "config", "version", "help"),
	"systemctl": subSet("status", "show", "is-active", "is-enabled", "list-units", "list-unit-files", "cat", "help"),
	"launchctl": subSet("list", "print", "help"),
	"service":   subSet("status"),
	"curl":      subSet(),
	"wget":      subSet(),
	"kill":      subSet(),
	"git":       subSet(),
	"dotnet":    subSet("build", "test", "run", "restore", "list"),
}

var (
	ghReadOnlySeconds = subSet("view", "list", "status", "diff", "checks", "watch", "download", "clone", "comment")
	ghWriteSeconds    = subSet("create", "merge", "close", "edit", "delete", "reopen", "review", "approve", "rerun", "cancel", "dispatch", "upload", "comment", "ready", "revert")

	reGateScriptSink  = lazyRE(`(?:^|[\s;&|(])(?:python[\d.]*|node|deno|bun|tsx|ruby|perl|php|lua[\d.]*|rscript|osascript)\s+(?:-e|--eval|-)|(?:^|[\s;&|(])(?:ba|z|k|da)?sh\s+-[a-zA-Z]*c\b|(?:^|[\s;&|(])eval\s`)
	reGateDelete      = lazyRE(`(?:^|[\s;&|(\x60])(?:rm|rmdir|unlink|shred|truncate|dd|mv|cp|install|patch|chmod|chown|chgrp|mkfifo|mknod)\s`)
	reGateGitRM       = lazyRE(`\bgit(?:\s+(?:-[Cc]\s+\S+|-\S+))*\s+rm\b`)
	reGateBuildTarget = lazyRE(`(?:^|[\s;&|(])(?:make|gradle|\./gradlew|flutter|npm|pnpm|yarn|bun|poetry|uv|gem|cargo|go|dotnet)\s[^;|&\n]*\b(?:deploy|publish|release|install|uninstall|upload|push|ship|prod|production|provision|dist|archive|bundle|package)\b`)
	reGateDB          = lazyRE(`(?:^|[\s;&|(])(?:psql|pgcli|pg_restore|pg_dump|pg_dumpall|createdb|dropdb|mysql|mycli|mysqldump|mariadb|sqlite3|mongosh|mongo|redis-cli|clickhouse-client|cqlsh|sqlcmd|influx|supabase|firebase|cockroach)\s`)
	reGateNetWrite    = lazyRE(`(?:^|[\s;&|(])(?:ssh|scp|sftp|rsync|rclone|nc|ncat|socat|telnet|lftp|aws|gcloud|az|doctl|heroku|fly|flyctl|vercel|netlify|wrangler|kubectl|helm|terraform|tofu|pulumi|ansible-playbook|ansible|packer|vagrant|docker|podman|nerdctl|docker-compose|npm|pnpm|yarn|bun|pip|pip3|uv|poetry|conda|gem|go|cargo|brew|apt|apt-get|dnf|yum|apk|pacman|snap|port|nix|nix-env|systemctl|launchctl|service|supervisorctl|pm2|crontab|mount|umount|diskutil|hdiutil|defaults|osascript|make|gradle|\./gradlew|flutter)\s`)
	reGateScriptWrite = lazyRE(`(?i)(?:open\s*\([^)\n]{0,120}['"][wa]|writeFile\w*|appendFile\w*|createWriteStream|rmSync|rmdirSync|unlinkSync|shutil\.rmtree|shutil\.move|os\.remove|os\.unlink|os\.rename|os\.replace|subprocess|child_process|os\.system|execSync|spawnSync|execFileSync|Deno\.write|Bun\.write|requests\.(?:post|put|patch|delete)|axios\.(?:post|put|patch|delete)|fetch\s*\(|\.exec\s*\(|DROP\s+TABLE|DELETE\s+FROM|INSERT\s+INTO|UPDATE\s+\w+\s+SET|TRUNCATE\s+TABLE)`)
	reGateInPlace     = lazyRE(`(?:^|[\s;&|(])(?:sed|gsed|perl|ruby)\s+(?:-[^\s]*\s+)*-i(?:\s|$)`)
	reGateFindDelete  = lazyRE(`\bfind\b[^\n;&|]*(?:-delete\b|-exec\w*\s+rm\b)`)
	reGateKill        = lazyRE(`(?:^|[\s;&|(])(?:kill|killall|pkill|killall5)\s`)
	reGateRedirect    = lazyRE(`(?:^|[^0-9&\->=<])(?:>>|>)`)
)

// redirectionAsks reports whether a shell redirect writes somewhere outside /dev/null and the temp roots.
func redirectionAsks(text string) bool {
	for _, loc := range reGateRedirect.FindAllStringIndex(text, -1) {
		// Skip the operator itself, then spaces, then read the target word.
		i := loc[1]
		if i < len(text) && text[i] == '>' {
			i++ // >> or >| handled loosely
		}
		for i < len(text) && isSpaceByte(text[i]) {
			i++
		}
		end := i
		for end < len(text) && !isSpaceByte(text[end]) && !strings.ContainsRune(";&|)", rune(text[end])) {
			end++
		}
		target := text[i:end]
		if target == "" || strings.HasPrefix(target, "&") {
			continue
		}
		switch {
		case target == "/dev/null",
			strings.HasPrefix(target, "/tmp/"), strings.HasPrefix(target, "/var/tmp/"),
			strings.HasPrefix(target, "/private/tmp/"), strings.HasPrefix(target, "$TMPDIR"),
			strings.HasPrefix(target, "${TMPDIR}"), strings.HasPrefix(target, "~/scratch/"):
			continue
		}
		return true
	}
	return false
}

func splitGateSegments(command string) []string {
	return splitShell(command)
}

func gateHeadOf(segment string) string {
	tokens := strings.Fields(strings.TrimSpace(segment))
	i := 0
	for i < len(tokens) && (reAssignment.MatchString(tokens[i]) || gateWrappers[tokens[i]]) {
		i++
	}
	if i >= len(tokens) || tokens[i] == "" {
		return ""
	}
	return stripPathPrefix(tokens[i])
}

func gateSubcommandOf(segment, head string) string {
	tokens := strings.Fields(strings.TrimSpace(segment))
	start := -1
	for i, tok := range tokens {
		if stripPathPrefix(tok) == head {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}
	for i := start; i < len(tokens); i++ {
		tok := tokens[i]
		switch tok {
		case "-C", "-c", "-R", "--repo", "-m", "--message", "-n", "--namespace":
			i++
			continue
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return strings.TrimRight(tok, ")`")
	}
	return ""
}

func gitAsks(segment string) bool {
	sub := gateSubcommandOf(segment, "git")
	if sub == "" {
		return false
	}
	if gitReadOnly[sub] {
		if sub == "branch" && reMatch(`\s-[dDmMcC]\b|--delete\b|--move\b|--copy\b|--force\b`, segment) {
			return true
		}
		if sub == "tag" && reMatch(`\s-[dDafm]\b|--delete\b|--force\b|--annotate\b`, segment) {
			return true
		}
		if sub == "remote" {
			rest := strings.Replace(segment, "remote", "", 1)
			if reMatch(`\s(?:add|remove|rm|set-url|rename|prune)\b`, rest) {
				return true
			}
		}
		if sub == "worktree" && reMatch(`\s(?:add|remove|move|prune)\b`, segment) {
			return true
		}
		if sub == "submodule" && !reMatch(`\sstatus\b`, segment) {
			return true
		}
		if sub == "stash" {
			return !reMatch(`\s(?:list|show)\b`, segment)
		}
		if sub == "notes" {
			return !reMatch(`\s(?:list|show)\b`, segment)
		}
		if sub == "config" && reMatch(`\s(?:set|add|unset|remove-section|rename-section)\b`, segment) {
			return true
		}
		if sub == "reflog" && reMatch(`\s(?:delete|expire)\b`, segment) {
			return true
		}
		return false
	}
	switch sub {
	case "add":
		return false
	case "rm":
		return !reMatch(`\s--cached\b`, segment)
	case "fetch":
		return reMatch(`\s--(?:prune|force)\b|\s-[a-zA-Z]*[pf]|\s\+[^\s]+`, segment)
	case "switch":
		return reMatch(`\s--(?:force|force-create|discard-changes)\b|\s-[a-zA-Z]*[fC]`, segment)
	case "checkout":
		return !reMatch(`\s-b\s+\S+`, segment) || reMatch(`\s--force\b|\s-[a-zA-Z]*[Bf]|(?:^|\s)--(?:\s|$)`, segment)
	case "restore":
		staged := reMatch(`\s--staged\b|\s-[a-zA-Z]*S`, segment)
		worktree := reMatch(`\s--worktree\b|\s-[a-zA-Z]*W`, segment)
		return !staged || worktree
	}
	return true
}

func netReadOnlyHead(head string) bool {
	if readOnly, ok := readOnlySubcommands[head]; ok && len(readOnly) > 0 {
		return true
	}
	return head == "sudo" || head == "doas" || head == "mount" || head == "umount" || head == "defaults"
}

func externalAsks(head, segment string) bool {
	sub := gateSubcommandOf(segment, head)
	switch head {
	case "make", "gradle", "./gradlew":
		return reMatch(`\b(?:deploy|publish|release|install|uninstall|upload|push|ship|prod|production|provision|apply|destroy)\b`, segment)
	case "flutter":
		return reMatch(`\s(?:build|pub|run|install|clean|drive|emulators?)\b`, segment)
	case "curl":
		return curlAsks(segment)
	case "wget":
		return reMatch(`\s--post-data\b|\s--post-file\b|\s--method\b|\s-O\b|\s--output-document\b|\s--delete-after\b`, segment)
	case "kill":
		return true
	case "gh", "glab":
		return ghAsks(sub, segment)
	case "aws":
		rest := segmentAfter(segment, head)
		return !reMatch(`^(?:s3api\s+(?:list|get-object|head-object|describe)|sts\s+get-caller-identity)`, rest)
	case "gcloud", "az":
		rest := segmentAfter(segment, head)
		return !reMatch(`^(?:auth\b|config\b|version\b|info\b)`, rest)
	}
	readOnly, ok := readOnlySubcommands[head]
	if sub == "" {
		return !ok || head == "sudo" || head == "doas" || head == "mount" || head == "umount" || head == "defaults"
	}
	if !ok {
		return true
	}
	return !readOnly[sub]
}

func segmentAfter(segment, head string) string {
	idx := strings.Index(segment, head)
	if idx < 0 {
		return segment
	}
	return strings.TrimSpace(segment[idx+len(head):])
}

func tempTarget(target string) bool {
	return strings.HasPrefix(target, "/tmp/") || strings.HasPrefix(target, "/var/tmp/") ||
		strings.HasPrefix(target, "/private/tmp/") || target == "/dev/null" || target == "/dev/stdout" ||
		strings.HasPrefix(target, "$TMPDIR") || strings.HasPrefix(target, "${TMPDIR}") || strings.HasPrefix(target, "~/scratch/")
}

func curlAsks(segment string) bool {
	tokens := strings.Fields(segment)
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch {
		case t == "-X" || t == "--request":
			if i+1 < len(tokens) && strings.ToUpper(tokens[i+1]) != "GET" {
				return true
			}
		case strings.HasPrefix(t, "-X") && len(t) > 2:
			if strings.ToUpper(t[2:]) != "GET" {
				return true
			}
		case strings.HasPrefix(t, "--request="):
			if strings.ToUpper(strings.TrimPrefix(t, "--request=")) != "GET" {
				return true
			}
		case t == "-d" || strings.HasPrefix(t, "--data") || t == "-F" || t == "--form" || t == "-T" || t == "--upload-file" || strings.HasPrefix(t, "--post"):
			return true
		case t == "-o" || t == "--output":
			if i+1 < len(tokens) {
				target := tokens[i+1]
				return target != "-" && !tempTarget(target)
			}
		case strings.HasPrefix(t, "--output="):
			target := strings.TrimPrefix(t, "--output=")
			return target != "-" && !tempTarget(target)
		}
	}
	return false
}

func ghAsks(sub, segment string) bool {
	if sub == "" {
		return false
	}
	tokens := strings.Fields(segment)
	if sub == "api" {
		for i, t := range tokens {
			switch {
			case (t == "-X" || t == "--method") && i+1 < len(tokens):
				if strings.ToUpper(tokens[i+1]) != "GET" {
					return true
				}
			case t == "-f" || t == "--field" || t == "-F" || t == "--raw-field":
				return true
			}
		}
		return false
	}
	second := ""
	seenSub := false
	for _, t := range tokens {
		if !seenSub {
			if strings.TrimRight(t, ")`") == sub {
				seenSub = true
			}
			continue
		}
		if strings.HasPrefix(t, "-") {
			continue
		}
		second = strings.TrimRight(t, ")`")
		break
	}
	switch sub {
	case "pr", "issue", "release", "run", "workflow", "gist", "cache":
		if second == "" {
			return false
		}
		if ghWriteSeconds[second] {
			return true
		}
		return !ghReadOnlySeconds[second]
	case "repo":
		return second != "" && ghWriteSeconds[second]
	}
	return false
}

func anySegmentWith(text string, heads []string, decide func(segment, head string) bool) bool {
	for _, part := range gateSplitParts(text) {
		for _, head := range heads {
			re := regexpForLiteralHead(head)
			loc := re.FindStringIndex(part)
			if loc == nil {
				continue
			}
			segment := strings.TrimLeft(part[loc[0]:], " \t")
			if decide(segment, head) {
				return true
			}
		}
	}
	return false
}

var gateHeadRes sync.Map // head -> *lazyRegexp

func regexpForLiteralHead(head string) *lazyRegexp {
	if r, ok := gateHeadRes.Load(head); ok {
		return r.(*lazyRegexp)
	}
	var b strings.Builder
	b.WriteString(`(?:^|[\s;&|("'\x60])`)
	for _, c := range head {
		if strings.ContainsRune(`.*+?()[]{}^$\|`, c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	b.WriteString(`\s`)
	r := lazyRE(b.String())
	actual, _ := gateHeadRes.LoadOrStore(head, r)
	return actual.(*lazyRegexp)
}

func gateSplitParts(text string) []string {
	return reGateParts.Split(text, -1)
}

var reGateParts = lazyRE(`[\n;]|&&|\|\|`)

func gateText(scanned, raw string) AskDecision {
	sink := reGateScriptSink.MatchString(raw)
	texts := []string{scanned}
	if sink && scanned != raw {
		texts = append(texts, raw)
	}
	for _, text := range texts {
		if anySegmentWith(text, []string{"git"}, func(seg, _ string) bool { return gitAsks(seg) }) {
			return AskDecision{Ask: true, Why: "git history or remote write"}
		}
		if reGateDelete.MatchString(reGateGitRM.ReplaceAllString(text, "git_rm")) {
			return AskDecision{Ask: true, Why: "deletes, moves, or overwrites"}
		}
		if reGateBuildTarget.MatchString(text) {
			return AskDecision{Ask: true, Why: "build, deploy, or install target"}
		}
		if redirectionAsks(text) {
			return AskDecision{Ask: true, Why: "writes through a shell redirect"}
		}
		if anySegmentWith(text, []string{"gh", "glab"}, func(seg, head string) bool { return ghAsks(gateSubcommandOf(seg, head), seg) }) {
			return AskDecision{Ask: true, Why: "gh write"}
		}
		if reGateDB.MatchString(text) {
			return AskDecision{Ask: true, Why: "database client"}
		}
		if reGateNetWrite.MatchString(text) && !readOnlyHead(text) {
			return AskDecision{Ask: true, Why: "network, publish, or infrastructure write"}
		}
		if httpWriteAsks(text) {
			return AskDecision{Ask: true, Why: "sends an HTTP write"}
		}
		if reGateScriptWrite.MatchString(text) {
			return AskDecision{Ask: true, Why: "interpreter script with a write"}
		}
		if reGateInPlace.MatchString(text) {
			return AskDecision{Ask: true, Why: "in-place edit"}
		}
		if reGateFindDelete.MatchString(text) {
			return AskDecision{Ask: true, Why: "find -delete"}
		}
		if reGateKill.MatchString(text) {
			return AskDecision{Ask: true, Why: "kills a process"}
		}
		for _, segment := range splitGateSegments(text) {
			head := gateHeadOf(segment)
			if head == "" {
				continue
			}
			if head == "git" {
				if gitAsks(segment) {
					return AskDecision{Ask: true, Why: "git history or remote write"}
				}
				continue
			}
			if head == "tee" {
				return AskDecision{Ask: true, Why: "tee"}
			}
			if externalHeads[head] && externalAsks(head, segment) {
				return AskDecision{Ask: true, Why: "external or infrastructure command (" + head + ")"}
			}
		}
	}
	return AskDecision{Ask: false, Why: "no reversible-or-visible shape"}
}

func readOnlyHead(text string) bool {
	sawRisky := false
	for _, segment := range splitGateSegments(text) {
		head := gateHeadOf(segment)
		if head == "" || !externalHeads[head] {
			continue
		}
		sawRisky = true
		if externalAsks(head, segment) {
			return false
		}
	}
	return sawRisky
}

// GateCommand is the decision for one shell command.
func GateCommand(scanned, raw, cwd string) AskDecision {
	return gateText(scanned, raw)
}

// ActionAskGate reports whether a call needs a judge request, and why not when it does not. `text` is the
// command with data text blanked, so a commit message that mentions a push is not a push.
func ActionAskGate(tool string, input map[string]any, text, cwd string, options ActionAskGateOptions) AskDecision {
	if tool == "write" || tool == "edit" {
		path, _ := input["path"].(string)
		if cwd == "" || strings.TrimSpace(path) == "" {
			return AskDecision{Ask: true, Why: tool}
		}
		abs := path
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(cwd, path)
		}
		abs = filepath.Clean(abs)
		real := realPath(abs)
		realCwd := realPath(cwd)
		inside := real != "" && realCwd != "" && real != realCwd && underPath(real, realCwd)
		if inside {
			return AskDecision{Ask: false, Why: "reversible project or scratch edit"}
		}
		for _, root := range options.EphemeralRoots {
			expanded := expandHome(root)
			if expanded != "" && underPath(realPath(abs), realPath(expanded)) {
				return AskDecision{Ask: false, Why: "reversible project or scratch edit"}
			}
		}
		for _, root := range options.HostPaths {
			if root != "" && underPath(realPath(abs), realPath(root)) {
				return AskDecision{Ask: false, Why: "reversible project or scratch edit"}
			}
		}
		return AskDecision{Ask: true, Why: "outside-project write or edit"}
	}
	view, ok := CommandOf(tool, input)
	command := ""
	if ok {
		command = view.Command
	}
	if command == "" {
		command = text
	}
	if command == "" {
		return AskDecision{Ask: true, Why: tool + " input"}
	}
	scanned := text
	if scanned == "" {
		scanned = command
	}
	httpTool := tool == "ctx_execute" || tool == "ctx_batch_execute" || tool == "ctx_execute_file"
	if !httpTool && (!ok || !view.Shell) {
		return AskDecision{Ask: true, Why: tool + " code"}
	}
	return GateCommand(scanned, command, cwd)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func realPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	// Walk up to the deepest existing ancestor, resolve it, and append the rest.
	rest := []string{}
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
	}
	return filepath.Clean(p)
}

func underPath(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	t, r := foldPath(target), foldPath(root)
	if t == r {
		return true
	}
	if !strings.HasSuffix(r, string(filepath.Separator)) {
		r += string(filepath.Separator)
	}
	return strings.HasPrefix(t, r)
}

func foldPath(p string) string {
	return strings.ToLower(p)
}

var gatePatternCache sync.Map // pattern -> *lazyRegexp

// reMatch compiles and matches a small gate pattern (cached).
func reMatch(pattern, s string) bool {
	if r, ok := gatePatternCache.Load(pattern); ok {
		return r.(*lazyRegexp).MatchString(s)
	}
	r := lazyRE(pattern)
	actual, _ := gatePatternCache.LoadOrStore(pattern, r)
	return actual.(*lazyRegexp).MatchString(s)
}

// httpWriteAsks: a curl/wget/http/xh invocation that sends a body or a non-GET method, or writes an output file.
func httpWriteAsks(text string) bool {
	for _, segment := range splitGateSegments(text) {
		head := gateHeadOf(segment)
		if head != "curl" && head != "wget" && head != "http" && head != "xh" {
			continue
		}
		if head == "curl" && curlAsks(segment) {
			return true
		}
		if head == "wget" && reMatch(`\s--post-data\b|\s--post-file\b|\s--method\b|\s-O\b|\s--output-document\b`, segment) {
			return true
		}
		if (head == "http" || head == "xh") && reMatch(`\s--(?:data|form|upload-file|post-data|post-file)|\s-[dFT]\b|\s-X\s*\w+|\s--request\s+\w+`, segment) {
			return true
		}
	}
	return false
}
