package acp

import (
	"errors"
	"strings"
	"testing"
)

func TestPromptToSessionTitle(t *testing.T) {
	title := PromptToSessionTitle([]ContentBlock{
		{"type": "text", "text": "  Fix\n\tthe "},
		{"type": "resource_link", "uri": "file:///tmp/foo.txt"},
		{"type": "text", "text": " thread  title "},
	})
	if title == nil || *title != "Fix the thread title" {
		t.Fatalf("title = %v", title)
	}
	long := "😀" + strings.Repeat("🚀", 100)
	got := PromptToSessionTitle([]ContentBlock{{"type": "text", "text": " " + long + " "}})
	if got == nil || len([]rune(*got)) != 80 || *got != string([]rune(long)[:80]) {
		t.Fatalf("long title = %q", deref(got))
	}
	if PromptToSessionTitle([]ContentBlock{{"type": "resource_link", "uri": "x"}}) != nil {
		t.Error("non-text prompt got a title")
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestCustomMessageHelpers(t *testing.T) {
	if got := DisplayedCustomMessageText(map[string]any{"role": "custom", "display": true, "content": "welcome"}); got != "\n\nwelcome\n\n" {
		t.Errorf("displayed = %q", got)
	}
	if got := DisplayedCustomMessageText(map[string]any{"role": "custom", "display": false, "content": "hidden"}); got != "" {
		t.Errorf("hidden displayed = %q", got)
	}
	if got := DisplayedCustomMessageText(map[string]any{"role": "custom", "display": true, "content": []any{map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "image"}}}); got != "\n\na\n\n" {
		t.Errorf("blocks displayed = %q", got)
	}
	live := map[string]any{"role": "custom", "customType": "hi", "content": "welcome", "timestamp": 100.0}
	if !IsSavedCustomMessage(map[string]any{"role": "custom", "customType": "hi", "content": "welcome", "timestamp": 101.0}, live) {
		t.Error("saved copy after live message did not match")
	}
	if IsSavedCustomMessage(map[string]any{"role": "custom", "customType": "hi", "content": "welcome", "timestamp": 50.0}, live) {
		t.Error("older saved message matched")
	}
}

func TestToPromptErrorClassification(t *testing.T) {
	for _, reason := range []string{"401 Your authentication token is invalid.", "Unauthorized", "Authentication failed", "Invalid API key", "No API key found for provider", "Missing credentials"} {
		re := ToPromptError(errors.New(reason))
		if re.Code != -32000 || !strings.Contains(re.Message, "Authentication required: "+reason) {
			t.Errorf("%q: %+v", reason, re)
		}
		data, _ := re.Data.(map[string]any)
		if data == nil || len(data["authMethods"].([]map[string]any)) == 0 {
			t.Errorf("%q: no auth methods", reason)
		}
	}
	for _, reason := range []string{"API key monthly quota exceeded", "429: API key rate limit reached", "403 Forbidden", "Permission denied", "Provider is not configured"} {
		if re := ToPromptError(errors.New(reason)); re.Code != -32603 {
			t.Errorf("%q is auth: %+v", reason, re)
		}
	}
	re := ToPromptError(errors.New(`429: {"type":"GoUsageLimitError","message":"Monthly usage limit reached.","headers":{"Authorization":"private"}}`))
	if re.Code != -32603 || re.Message != "Internal error: 429: Monthly usage limit reached." {
		t.Errorf("json error = %+v", re)
	}
	if strings.Contains(re.Message, "private") {
		t.Error("provider fields leaked")
	}
	long := ToPromptError(errors.New(strings.Repeat("x", 8000)))
	if len(long.Message) >= 4100 {
		t.Errorf("message length = %d", len(long.Message))
	}
	invalid := ErrInvalidParams(nil, "missing session")
	if ToPromptError(invalid) != invalid {
		t.Error("RequestError was wrapped")
	}
	// No advertised sign-in flow: the client cannot act on -32000 (D17).
	if re := promptErrorFor(errors.New("Invalid API key"), AuthSupport{}); re.Code != -32603 {
		t.Errorf("no-capability error = %+v", re)
	}
}

func TestExpandHomeAndSessionDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PIG_USE_PI_DIRS", "1")
	t.Setenv("PI_CODING_AGENT_DIR", "~/.pi-work")
	if got, want := AgentDir(), home+"/.pi-work"; got != want {
		t.Errorf("AgentDir = %q, want %q", got, want)
	}
	agent := home + "/.pi-work"
	write(t, agent+"/settings.json", `{"sessionDir":"~/pi-sessions"}`)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PIG_CODING_AGENT_SESSION_DIR", "")
	if got, want := PiSessionsDir(), home+"/pi-sessions"; got != want {
		t.Errorf("PiSessionsDir = %q, want %q", got, want)
	}
}

func TestUpdateCheckEnvRules(t *testing.T) {
	for _, k := range []string{"PI_SKIP_VERSION_CHECK", "PI_OFFLINE", "PIG_OFFLINE"} {
		t.Setenv(k, "")
	}
	if !UpdateCheckEnabled() {
		t.Error("on by default")
	}
	for _, v := range []string{"1", "anything"} {
		t.Setenv("PI_SKIP_VERSION_CHECK", v)
		if UpdateCheckEnabled() {
			t.Errorf("PI_SKIP_VERSION_CHECK=%q left lookup on", v)
		}
	}
	t.Setenv("PI_SKIP_VERSION_CHECK", "")
	for _, v := range []string{"1", "true", "TRUE", "yes"} {
		t.Setenv("PI_OFFLINE", v)
		if UpdateCheckEnabled() {
			t.Errorf("PI_OFFLINE=%q left lookup on", v)
		}
	}
	for _, v := range []string{"0", "false", ""} {
		t.Setenv("PI_OFFLINE", v)
		if !UpdateCheckEnabled() {
			t.Errorf("PI_OFFLINE=%q turned lookup off", v)
		}
	}
}
