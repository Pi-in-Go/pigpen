package sessionmarkdownlog_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func notifications(h *Host) []struct{ level, message string } {
	var out []struct{ level, message string }
	for _, c := range h.CallsTo("ui.notify") {
		lvl, _ := c.Args["level"].(string)
		msg, _ := c.Args["message"].(string)
		out = append(out, struct{ level, message string }{level: lvl, message: msg})
	}
	return out
}

func TestRegistersMdlogCommandOnly(t *testing.T) {
	t.Setenv("PIG_MD_LOG", "")
	fs := newFakeSessionHost("sess-reg")
	h := startMdlogHost(t, t.TempDir(), fs)

	if !h.cmds["mdlog"] {
		t.Fatal("command /mdlog is not registered")
	}
	if len(h.tools) != 0 {
		t.Fatalf("tools = %v, want none", h.tools)
	}
}

func TestDisabledZeroCostNoOp(t *testing.T) {
	for _, val := range []string{"", "off", "0", "false", "OFF"} {
		t.Run("env="+val, func(t *testing.T) {
			t.Setenv("PIG_MD_LOG", val)
			cwd := t.TempDir()
			fs := newFakeSessionHost("sess-noop")
			h := startMdlogHost(t, cwd, fs)

			h.Fire("session_start", map[string]any{"reason": "startup"})
			fs.appendAndPush(h,
				userMsgEntry("Hello"),
				assistantMsgEntry("thinking", "World"),
			)
			h.Fire("turn_end", nil)
			h.Fire("agent_end", nil)

			if calls := h.Calls(); len(calls) != 0 {
				t.Fatalf("disabled mode made %d host calls %+v, want 0", len(calls), calls)
			}
			entries, err := os.ReadDir(cwd)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("disabled mode wrote files in cwd: %v", entries)
			}
		})
	}
}

func TestIncrementalAppendOnlyMultiTurn(t *testing.T) {
	cwd := t.TempDir()
	logPath := filepath.Join(cwd, "nested", "session.md")
	t.Setenv("PIG_MD_LOG", logPath)

	fs := newFakeSessionHost("sess-multi-12345")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	// Turn 1: user + assistant thinking + tool call + tool result + assistant answer.
	fs.appendAndPush(h,
		userMsgEntry("Inspect main.go"),
		assistantMsgEntry("Checking main.go first", "", toolCallBlock("tc-1", "read", map[string]any{"path": "main.go"})),
		toolResultMsgEntry("tc-1", "read", "package main\nfunc main() {}", false),
		assistantMsgEntry("", "Looked at `main.go`."),
	)
	h.Fire("turn_end", nil)
	// Second event for the same completed entries must be a zero-rewrite no-op.
	h.Fire("agent_end", nil)

	data1, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log after turn 1: %v", err)
	}
	text1 := string(data1)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("log permissions = %04o, want 0600", perm)
		}
	}

	for _, want := range []string{
		"# Session Log",
		"sess-multi-12345",
		"## User\n\nInspect main.go",
		"<details><summary>Thinking</summary>\n\nChecking main.go first\n\n</details>",
		"### Tool: read",
		`"path": "main.go"`,
		"**Result:**",
		"package main\nfunc main() {}",
		"## Assistant\n\nLooked at `main.go`.",
	} {
		if !strings.Contains(text1, want) {
			t.Errorf("turn 1 log missing %q:\n%s", want, text1)
		}
	}

	// Prove earlier turns are never re-written on turn 2:
	// mutate entry 0 in the fake host's stored branch; because the extension
	// tracks its cursor, turn 2 will only read and append branch[4:].
	fs.mu.Lock()
	fs.entries[0]["message"] = map[string]any{
		"role":    "user",
		"content": []any{map[string]any{"type": "text", "text": "MUTATED TURN 1"}},
	}
	fs.mu.Unlock()

	// Turn 2: no thinking, no tool call.
	fs.appendAndPush(h,
		userMsgEntry("Now summarize"),
		assistantMsgEntry("", "All good."),
	)
	h.Fire("turn_end", nil)

	data2, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log after turn 2: %v", err)
	}
	text2 := string(data2)

	if !strings.HasPrefix(text2, text1) {
		t.Fatalf("turn 2 did not append strictly onto turn 1 bytes!\n--- before ---\n%s\n--- after ---\n%s", text1, text2)
	}
	if strings.Contains(text2, "MUTATED TURN 1") {
		t.Fatalf("earlier turn was re-read/re-written on turn 2:\n%s", text2)
	}
	if strings.Count(text2, "# Session Log") != 1 {
		t.Fatalf("session header written %d times, want 1", strings.Count(text2, "# Session Log"))
	}
	suffix := strings.TrimPrefix(text2, text1)
	if !strings.Contains(suffix, "## User\n\nNow summarize") || !strings.Contains(suffix, "## Assistant\n\nAll good.") {
		t.Errorf("turn 2 suffix missing expected content:\n%s", suffix)
	}
	if strings.Contains(suffix, "<details><summary>Thinking</summary>") {
		t.Errorf("turn 2 had no thinking but emitted Thinking block:\n%s", suffix)
	}
}

func TestToolResultBoundedAndBacktickSafe(t *testing.T) {
	cwd := t.TempDir()
	logPath := filepath.Join(cwd, "bounded.md")
	t.Setenv("PIG_MD_LOG", logPath)

	fs := newFakeSessionHost("sess-bound")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	big := strings.Repeat("```go\nline of output\n```\n", 300)
	fs.appendAndPush(h,
		userMsgEntry("Run big tool"),
		assistantMsgEntry("", "", toolCallBlock("tc-big", "bash", map[string]any{"command": "echo hi"})),
		toolResultMsgEntry("tc-big", "bash", big, true),
		assistantMsgEntry("", "Command failed."),
	)
	h.Fire("turn_end", nil)

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "**Result (error):**") {
		t.Errorf("missing error label:\n%s", text)
	}
	if !strings.Contains(text, "... (truncated,") {
		t.Errorf("expected truncation marker for oversized tool result:\n%s", text)
	}
	if !strings.Contains(text, "````text\n") {
		t.Errorf("expected 4-backtick fence around output containing triple backticks:\n%s", text)
	}
	if len(text) >= len(big) {
		t.Errorf("log size %d was not bounded below raw tool result %d", len(text), len(big))
	}
}

func TestMdlogToggleOnOffStatusAndPath(t *testing.T) {
	t.Setenv("PIG_MD_LOG", "")
	cwd := t.TempDir()
	fs := newFakeSessionHost("sess-toggle-99")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	// Turn 1 while off: nothing logged.
	fs.appendAndPush(h, userMsgEntry("Turn 1 off"), assistantMsgEntry("", "Reply 1 off"))
	h.Fire("turn_end", nil)

	if err := h.Command("mdlog", "status"); err != "" {
		t.Fatalf("/mdlog status failed: %s", err)
	}
	notes := notifications(h)
	if len(notes) == 0 || !strings.Contains(notes[len(notes)-1].message, "session-markdown-log: off") {
		t.Fatalf("status = %+v, want off", notes)
	}

	// Turn on with default path.
	if err := h.Command("mdlog", "on"); err != "" {
		t.Fatalf("/mdlog on failed: %s", err)
	}
	defaultPath := filepath.Join(cwd, "session-sess-toggle-.md")
	data, err := os.ReadFile(defaultPath)
	if err != nil {
		t.Fatalf("expected default log at %s: %v", defaultPath, err)
	}
	if !strings.Contains(string(data), "Turn 1 off") {
		t.Errorf("default log missing Turn 1:\n%s", string(data))
	}

	// Turn 2 while on.
	fs.appendAndPush(h, userMsgEntry("Turn 2 on"), assistantMsgEntry("", "Reply 2 on"))
	h.Fire("turn_end", nil)
	data, _ = os.ReadFile(defaultPath)
	if !strings.Contains(string(data), "Turn 2 on") {
		t.Errorf("default log missing Turn 2:\n%s", string(data))
	}

	// Turn off; Turn 3 must not be written to defaultPath.
	if err := h.Command("mdlog", "off"); err != "" {
		t.Fatalf("/mdlog off failed: %s", err)
	}
	fs.appendAndPush(h, userMsgEntry("Turn 3 off"), assistantMsgEntry("", "Reply 3 off"))
	h.Fire("turn_end", nil)
	data, _ = os.ReadFile(defaultPath)
	if strings.Contains(string(data), "Turn 3 off") {
		t.Errorf("Turn 3 was written while logging was off:\n%s", string(data))
	}

	// Switch to custom relative path; writes current branch and subsequent Turn 4.
	if err := h.Command("mdlog", "custom/chat.md"); err != "" {
		t.Fatalf("/mdlog custom/chat.md failed: %s", err)
	}
	customPath := filepath.Join(cwd, "custom", "chat.md")
	fs.appendAndPush(h, userMsgEntry("Turn 4 custom"), assistantMsgEntry("", "Reply 4 custom"))
	h.Fire("turn_end", nil)

	customData, err := os.ReadFile(customPath)
	if err != nil {
		t.Fatalf("read custom log: %v", err)
	}
	for _, want := range []string{"Turn 1 off", "Turn 2 on", "Turn 3 off", "Turn 4 custom"} {
		if !strings.Contains(string(customData), want) {
			t.Errorf("custom log missing %q:\n%s", want, string(customData))
		}
	}

	if err := h.Command("mdlog", "status"); err != "" {
		t.Fatalf("/mdlog status failed: %s", err)
	}
	notes = notifications(h)
	last := notes[len(notes)-1].message
	if !strings.Contains(last, "session-markdown-log: on") || !strings.Contains(last, customPath) {
		t.Errorf("unexpected status:\n%s", last)
	}
}

func TestMdlogExportSnapshot(t *testing.T) {
	t.Setenv("PIG_MD_LOG", "")
	cwd := t.TempDir()
	fs := newFakeSessionHost("sess-export-1")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	fs.appendAndPush(h,
		userMsgEntry("Export me"),
		assistantMsgEntry("Reasoning here", "Final answer", toolCallBlock("tc-e", "read", map[string]any{"path": "a.txt"})),
		toolResultMsgEntry("tc-e", "read", "contents", false),
	)

	if err := h.Command("mdlog", "export snapshot.md"); err != "" {
		t.Fatalf("/mdlog export failed: %s", err)
	}

	snapPath := filepath.Join(cwd, "snapshot.md")
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(snapPath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("export permissions = %04o, want 0600", perm)
		}
	}

	text := string(raw)
	for _, want := range []string{
		"# Session Log",
		"## User\n\nExport me",
		"<details><summary>Thinking</summary>\n\nReasoning here\n\n</details>",
		"### Tool: read",
		"## Assistant\n\nFinal answer",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("export missing %q:\n%s", want, text)
		}
	}

	// Live logging must still be off after on-demand export.
	if err := h.Command("mdlog", "status"); err != "" {
		t.Fatal(err)
	}
	notes := notifications(h)
	if !strings.Contains(notes[len(notes)-1].message, "session-markdown-log: off") {
		t.Errorf("export unexpectedly enabled live logging: %s", notes[len(notes)-1].message)
	}
}

func TestUnwritablePathGracefulWarning(t *testing.T) {
	cwd := t.TempDir()
	// A regular file as parent directory guarantees MkdirAll/OpenFile fails even as root.
	blocker := filepath.Join(cwd, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(blocker, "log.md")
	t.Setenv("PIG_MD_LOG", badPath)

	fs := newFakeSessionHost("sess-bad")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	fs.appendAndPush(h, userMsgEntry("Hello"), assistantMsgEntry("", "World"))
	// Must not return an error or crash the session.
	h.Fire("turn_end", nil)
	h.Fire("agent_end", nil)

	notes := notifications(h)
	warnCount := 0
	for _, n := range notes {
		if n.level == "warning" && strings.Contains(n.message, "session-markdown-log:") {
			warnCount++
		}
	}
	if warnCount != 1 {
		t.Fatalf("got %d warnings %+v, want exactly 1 deduplicated warning", warnCount, notes)
	}

	// Cursor must not have advanced on failed write.
	if err := h.Command("mdlog", "status"); err != "" {
		t.Fatal(err)
	}
	last := notifications(h)[len(notifications(h))-1].message
	if !strings.Contains(last, "Entries written: 0") {
		t.Errorf("written count advanced despite failed write:\n%s", last)
	}

	// Export to unwritable path must also warn gracefully without error return.
	if err := h.Command("mdlog", "export "+badPath); err != "" {
		t.Fatalf("/mdlog export returned error instead of graceful warning: %s", err)
	}
	notes = notifications(h)
	if lastNote := notes[len(notes)-1]; lastNote.level != "warning" || !strings.Contains(lastNote.message, "export failed") {
		t.Errorf("expected export warning, got %+v", lastNote)
	}

	// Symlink target must be refused cleanly.
	if runtime.GOOS != "windows" {
		target := filepath.Join(cwd, "real.txt")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(cwd, "link.md")
		if err := os.Symlink(target, link); err == nil {
			if err := h.Command("mdlog", link); err != "" {
				t.Fatalf("/mdlog symlink returned error: %s", err)
			}
			notes = notifications(h)
			if lastNote := notes[len(notes)-1]; lastNote.level != "warning" || !strings.Contains(lastNote.message, "symlink") {
				t.Errorf("expected symlink refusal warning, got %+v", lastNote)
			}
			kept, _ := os.ReadFile(target)
			if string(kept) != "keep" {
				t.Fatalf("symlink target was modified: %q", string(kept))
			}
		}
	}
}

func TestNoSecretsOrEnvLeaked(t *testing.T) {
	const secretVal = "sk-super-secret-token-987654"
	t.Setenv("SUPER_SECRET_API_KEY", secretVal)

	cwd := t.TempDir()
	logPath := filepath.Join(cwd, "clean.md")
	t.Setenv("PIG_MD_LOG", logPath)

	fs := newFakeSessionHost("sess-sec")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})
	fs.appendAndPush(h, userMsgEntry("Hi"), assistantMsgEntry("", "Hello"))
	h.Fire("turn_end", nil)
	_ = h.Command("mdlog", "status")
	_ = h.Command("mdlog", "export "+filepath.Join(cwd, "snap.md"))

	for _, p := range []string{logPath, filepath.Join(cwd, "snap.md")} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secretVal) || strings.Contains(string(b), "SUPER_SECRET_API_KEY") {
			t.Fatalf("secret leaked into %s", p)
		}
	}
	for _, n := range notifications(h) {
		if strings.Contains(n.message, secretVal) || strings.Contains(n.message, "SUPER_SECRET_API_KEY") {
			t.Fatalf("secret leaked into notification: %s", n.message)
		}
	}
}

func TestCompactionDoesNotRewriteEarlierTurns(t *testing.T) {
	cwd := t.TempDir()
	logPath := filepath.Join(cwd, "compact.md")
	t.Setenv("PIG_MD_LOG", logPath)

	fs := newFakeSessionHost("sess-compact")
	h := startMdlogHost(t, cwd, fs)
	h.Fire("session_start", map[string]any{"reason": "startup"})

	fs.appendAndPush(h,
		userMsgEntry("Turn 1 prompt"),
		assistantMsgEntry("", "Turn 1 reply"),
		userMsgEntry("Turn 2 prompt"),
		assistantMsgEntry("", "Turn 2 reply"),
	)
	h.Fire("turn_end", nil)

	// Simulate compaction: entries e1..e2 replaced by compaction summary, e3..e4 kept, plus new e5..e6.
	fs.mu.Lock()
	keptUser := map[string]any{
		"type":    "message",
		"id":      fs.entries[2]["id"],
		"message": fs.entries[2]["message"],
	}
	keptAsst := map[string]any{
		"type":     "message",
		"id":       fs.entries[3]["id"],
		"parentId": keptUser["id"],
		"message":  fs.entries[3]["message"],
	}
	fs.mu.Unlock()

	compEntry := map[string]any{
		"type":             "compaction",
		"id":               "c1",
		"parentId":         keptAsst["id"],
		"summary":          "Earlier turns summarized.",
		"firstKeptEntryId": keptUser["id"],
	}
	e5 := userMsgEntry("Turn 3 prompt")
	e5["id"] = "e5"
	e5["parentId"] = "c1"
	e6 := assistantMsgEntry("", "Turn 3 reply")
	e6["id"] = "e6"
	e6["parentId"] = "e5"

	fs.replaceBranch(h, []map[string]any{keptUser, keptAsst, compEntry, e5, e6})
	h.Fire("turn_end", nil)

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if count := strings.Count(text, "Turn 2 prompt"); count != 1 {
		t.Errorf("Turn 2 prompt appeared %d times, want 1:\n%s", count, text)
	}
	if !strings.Contains(text, "Turn 3 prompt") || !strings.Contains(text, "Turn 3 reply") {
		t.Errorf("Turn 3 missing after compaction:\n%s", text)
	}
}
