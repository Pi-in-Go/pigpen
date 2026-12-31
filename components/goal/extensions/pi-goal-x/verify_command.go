package pi_goal_x

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ported from goal-verify-command.ts: the `Verify command:` contract, the
// per-user trust list and the shell runner.

const (
	verifyTimeoutMs   = 5 * 60_000
	verifyOutputTail  = 2000
	verifyTrustFileName = "pi-goal-x-trusted-verify.json"
)

var verifyCommandRE = regexp.MustCompile("(?i)verify command:\\s*`([^`\\n]+)`")

type verifyResult struct {
	ok       bool
	exitCode *int
	timedOut bool
	output   string
}

// extractVerifyCommand reads the command named in a verification contract.
func extractVerifyCommand(contract string) string {
	m := verifyCommandRE.FindStringSubmatch(contract)
	if m == nil {
		return ""
	}
	return jsTrim(m[1])
}

func verifyTrustFile(env map[string]string) string {
	return filepath.Join(resolveAgentDir(env, homeDir()), verifyTrustFileName)
}

func verifyTrustKey(cwd, command string) string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	sum := sha256.Sum256([]byte(abs + "\x00" + command))
	return hex.EncodeToString(sum[:])
}

func readTrustedVerify(env map[string]string) []string {
	data, err := os.ReadFile(verifyTrustFile(env))
	if err != nil {
		return nil
	}
	parsed, err := parseJSON(data)
	if err != nil {
		return nil
	}
	arr, ok := parsed.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// isVerifyCommandTrusted reports whether the user confirmed this command for this project.
func isVerifyCommandTrusted(cwd, command string) bool {
	key := verifyTrustKey(cwd, command)
	for _, k := range readTrustedVerify(nil) {
		if k == key {
			return true
		}
	}
	return false
}

func trustVerifyCommands(cwd string, commands []string) {
	trusted := readTrustedVerify(nil)
	seen := map[string]bool{}
	for _, k := range trusted {
		seen[k] = true
	}
	added := []string{}
	for _, command := range commands {
		key := verifyTrustKey(cwd, command)
		if !seen[key] {
			seen[key] = true
			added = append(added, key)
		}
	}
	if len(added) == 0 {
		return
	}
	all := append(trusted, added...)
	if len(all) > 200 {
		all = all[len(all)-200:]
	}
	file := verifyTrustFile(nil)
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		return
	}
	payload := newObject()
	_ = payload
	arr := make([]any, len(all))
	for i, k := range all {
		arr[i] = k
	}
	_ = os.WriteFile(file, []byte(marshalJSON(arr, "")+"\n"), 0o600)
}

// settingsVerify is the `verify` setting: its commands, which file they came from, and whether they may run.
func settingsVerify(cwd string) (commands []string, from string, trusted bool, ok bool) {
	snapshot := loadSettingsSnapshot(cwd)
	if snapshot.value.verify == nil {
		return nil, "", false, false
	}
	commands = append([]string{}, snapshot.value.verify...)
	source := ""
	if r := snapshot.provenance["verify"]; r != nil {
		source = r.source
	}
	from = "global"
	if source == "project" {
		from = "project"
	} else if source == "profile" && snapshot.value.profile != "" {
		if p, _ := layerLeaf(snapshot.project.layer, "profiles", snapshot.value.profile).(*jsObject); p != nil {
			from = "project"
		}
	}
	trusted = from == "global"
	if !trusted {
		trusted = true
		for _, c := range commands {
			if !isVerifyCommandTrusted(cwd, c) {
				trusted = false
				break
			}
		}
	}
	return commands, from, trusted, true
}

// trustVerifyCommand remembers that the user saw a goal's verify command and the project's verify list.
func trustVerifyCommand(cwd, contract string, notify func(string)) {
	if command := extractVerifyCommand(contract); command != "" {
		trustVerifyCommands(cwd, []string{command})
	}
	commands, from, trusted, ok := settingsVerify(cwd)
	if !ok || from != "project" || trusted {
		return
	}
	trustVerifyCommands(cwd, commands)
	if notify != nil {
		notify("Trusted the verify commands in the project settings: " + strings.Join(commands, ", "))
	}
}

// runVerifyCommand runs the command in the project folder, keeping only the output tail.
func runVerifyCommand(cwd, command string, timeout time.Duration, signal context.Context) verifyResult {
	if timeout <= 0 {
		timeout = time.Duration(verifyTimeoutMs) * time.Millisecond
	}
	ctx := context.Background()
	if signal != nil {
		ctx = signal
	}
	shell, shellArgs := verifyShell(command)
	cmd := exec.Command(shell, shellArgs...)
	cmd.Dir = cwd
	configureAuditChild(cmd)
	cmd.Env = os.Environ()
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return verifyResult{output: err.Error()}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timedOut := false
	select {
	case err := <-done:
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		text := tailString(out.String(), verifyOutputTail*2)
		text = tailString(strings.TrimSpace(text), verifyOutputTail)
		return verifyResult{ok: code == 0, exitCode: intPtr(code), output: text}
	case <-timer.C:
		timedOut = true
		killVerifyChild(cmd)
		<-done
	case <-ctx.Done():
		killVerifyChild(cmd)
		<-done
		text := tailString(out.String(), verifyOutputTail*2)
		text = tailString(strings.TrimSpace(text), verifyOutputTail)
		return verifyResult{ok: false, timedOut: false, output: text}
	}
	text := tailString(out.String(), verifyOutputTail*2)
	text = tailString(strings.TrimSpace(text), verifyOutputTail)
	return verifyResult{ok: false, timedOut: timedOut, output: text}
}

func tailString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}
