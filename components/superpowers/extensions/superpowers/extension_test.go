package superpowers

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The twins of upstream's tests/pi/test-pi-extension.mjs (obra/superpowers v7.1.0). Each carries the
// upstream title unchanged; the first file argument is the upstream test file.

// contextReply is what the host receives from a context handler: the message list and whether it is the
// list the host sent (the SDK's _pigContextUnchanged, the Go form of a handler returning undefined).
type contextReply struct {
	Messages  []map[string]any `json:"messages"`
	Unchanged bool             `json:"_pigContextUnchanged"`
}

func fireContext(t *testing.T, h *Host, messages []any) contextReply {
	t.Helper()
	raw := h.Fire("context", map[string]any{"messages": messages})
	var reply contextReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("context reply %s: %v", raw, err)
	}
	return reply
}

func textOf(message map[string]any) string {
	if s, ok := message["content"].(string); ok {
		return s
	}
	var out []string
	parts, _ := message["content"].([]any)
	for _, part := range parts {
		p, _ := part.(map[string]any)
		if p["type"] == "text" {
			out = append(out, p["text"].(string))
		}
	}
	return strings.Join(out, "\n")
}

func startExt(t *testing.T) *Host {
	t.Helper()
	return StartHost(t, Extension(), HostOptions{})
}

func userMessage(text string, timestamp int) map[string]any {
	return map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}, "timestamp": timestamp}
}

func sameJSON(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("got %s, want %s", g, w)
	}
}

func TestUpstreamTwins(t *testing.T) {
	tskip(t, "test-pi-extension", "package.json declares a pi package with skills and extension resources",
		"asserts upstream's own package.json (name, keywords, pi.skills, pi.extensions); this Package's manifest lists its 15 renamed Skills and extensions/superpowers, and npm run check and pig package validate verify them")

	tw(t, "test-pi-extension", "extension leaves package skill discovery to Pi and registers lifecycle hooks", func(t *testing.T) {
		h := startExt(t)
		if h.Registered("resources_discover") {
			t.Error("the extension must not bypass package skill filters")
		}
		for _, event := range []string{"session_start", "session_compact", "context"} {
			if !h.Registered(event) {
				t.Errorf("missing %s handler", event)
			}
		}
		if h.Registered("session_before_compact") {
			t.Error("session_before_compact must not be registered")
		}
		if h.Registered("agent_end") {
			t.Error("agent_end must not be registered")
		}
		// One handler per event: upstream's firstHandler asserts exactly one.
		for _, event := range []string{"session_start", "session_compact", "context"} {
			if n := len(h.allHandlers[event]); n != 1 {
				t.Errorf("%s: %d handlers, want 1", event, n)
			}
		}
	})

	tw(t, "test-pi-extension", "startup context injects the bootstrap as one user message", func(t *testing.T) {
		h := startExt(t)
		h.Fire("session_start", map[string]any{"reason": "startup"})

		original := userMessage("Let us make a react todo list", 1)
		result := fireContext(t, h, []any{original})
		if len(result.Messages) != 2 {
			t.Fatalf("got %d messages, want 2", len(result.Messages))
		}
		if result.Messages[0]["role"] != "user" {
			t.Errorf("role = %v", result.Messages[0]["role"])
		}
		for _, want := range []string{"You have superpowers", "Pi tool mapping"} {
			if !strings.Contains(textOf(result.Messages[0]), want) {
				t.Errorf("bootstrap lacks %q", want)
			}
		}
		sameJSON(t, result.Messages[1], original)

		repeated := fireContext(t, h, []any{original})
		if len(repeated.Messages) != 2 {
			t.Fatalf("repeated request: %d messages, want 2", len(repeated.Messages))
		}
		if !strings.Contains(textOf(repeated.Messages[0]), "You have superpowers") {
			t.Error("repeated request lacks the bootstrap")
		}

		already := make([]any, len(result.Messages))
		for i, m := range result.Messages {
			already[i] = m
		}
		if got := fireContext(t, h, already); !got.Unchanged {
			t.Error("bootstrap should not duplicate when already present")
		}
	})

	tw(t, "test-pi-extension", "every provider request of every prompt in a session carries the bootstrap", func(t *testing.T) {
		h := startExt(t)
		h.Fire("session_start", map[string]any{"reason": "startup"})

		var history []any
		prompts := []struct {
			text             string
			providerRequests int
		}{
			{"first prompt", 1},
			{"second prompt with a tool call", 2},
			{"third prompt", 1},
		}
		for promptIndex, prompt := range prompts {
			history = append(history, userMessage(prompt.text, promptIndex))
			h.Fire("agent_start", map[string]any{})
			for request := 1; request <= prompt.providerRequests; request++ {
				h.Fire("turn_start", map[string]any{})
				result := fireContext(t, h, append([]any(nil), history...))
				label := fmt.Sprintf("prompt %d, provider request %d", promptIndex+1, request)
				if result.Unchanged {
					t.Fatalf("%s: bootstrap missing", label)
				}
				if len(result.Messages) != len(history)+1 {
					t.Fatalf("%s: expected exactly one bootstrap message, got %d messages", label, len(result.Messages))
				}
				if !strings.Contains(textOf(result.Messages[0]), "You have superpowers") {
					t.Fatalf("%s: bootstrap not first", label)
				}
				history = append(history, map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "ok"}}, "timestamp": promptIndex})
				h.Fire("turn_end", map[string]any{})
			}
			h.Fire("agent_end", map[string]any{"messages": []any{}})
			h.Fire("agent_settled", map[string]any{})
		}
	})

	tw(t, "test-pi-extension", "session_compact injects bootstrap after compaction summaries, not before compaction", func(t *testing.T) {
		h := startExt(t)
		h.Fire("session_compact", map[string]any{"compactionEntry": map[string]any{}, "fromExtension": false})

		summary := map[string]any{"role": "compactionSummary", "summary": "Prior work summary", "tokensBefore": 123, "timestamp": 1}
		user := userMessage("Continue", 2)
		result := fireContext(t, h, []any{summary, user})
		if len(result.Messages) != 3 {
			t.Fatalf("got %d messages, want 3", len(result.Messages))
		}
		sameJSON(t, result.Messages[0], summary)
		if result.Messages[1]["role"] != "user" {
			t.Errorf("role = %v", result.Messages[1]["role"])
		}
		if !strings.Contains(textOf(result.Messages[1]), "You have superpowers") {
			t.Error("bootstrap missing after the summary")
		}
		sameJSON(t, result.Messages[2], user)
	})

	tskip(t, "test-pi-extension", "pi tools reference documents pi-specific mappings",
		"reads upstream's skills/using-superpowers/references/pi-tools.md, a Skill file outside this module; the shipped copy is checked byte for byte against the original (plus the recorded renames) by port/adapt.py and the Skill gate")

	tw(t, "test-pi-extension", "bootstrap message keeps one timestamp per session and refreshes on session_compact and session_start", func(t *testing.T) {
		h := startExt(t)
		h.Fire("session_start", map[string]any{"reason": "startup"})

		messages := []any{userMessage("First prompt", 1)}
		res1 := bootstrapTimestampOf(t, h, messages)

		time.Sleep(15 * time.Millisecond)
		res2 := bootstrapTimestampOf(t, h, messages)
		if res2 != res1 {
			t.Fatal("timestamp must stay stable across requests in one session")
		}

		time.Sleep(15 * time.Millisecond)
		h.Fire("session_compact", map[string]any{"compactionEntry": map[string]any{}, "fromExtension": false})
		resAfterCompact := bootstrapTimestampOf(t, h, messages)
		if !(resAfterCompact > res1) {
			t.Fatal("timestamp must refresh on session_compact")
		}

		time.Sleep(15 * time.Millisecond)
		resAfterCompact2 := bootstrapTimestampOf(t, h, messages)
		if resAfterCompact2 != resAfterCompact {
			t.Fatal("post-compact timestamp must stay stable within the compacted session segment")
		}

		time.Sleep(15 * time.Millisecond)
		h.Fire("session_start", map[string]any{"reason": "new"})
		resAfterRestart := bootstrapTimestampOf(t, h, messages)
		if !(resAfterRestart > resAfterCompact) {
			t.Fatal("timestamp must refresh on session_start")
		}

		time.Sleep(15 * time.Millisecond)
		second := startExt(t)
		second.Fire("session_start", map[string]any{"reason": "startup"})
		resSecond := bootstrapTimestampOf(t, second, messages)
		resFirstCheck := bootstrapTimestampOf(t, h, messages)
		if resFirstCheck != resAfterRestart {
			t.Fatal("first extension instance timestamp must remain independent of a second instance")
		}
		if !(resSecond > resFirstCheck) {
			t.Fatal("independent extension instances must maintain independent timestamps")
		}
	})

	tw(t, "test-pi-extension", "context before session_start still emits a stable finite numeric timestamp", func(t *testing.T) {
		h := startExt(t)

		messages := []any{userMessage("Hot-loaded extension prompt", 1)}
		result := fireContext(t, h, messages)
		if result.Unchanged || len(result.Messages) == 0 {
			t.Fatal("bootstrap should inject even before session_start fires")
		}
		first, ok := result.Messages[0]["timestamp"].(float64)
		if !ok || math.IsNaN(first) || math.IsInf(first, 0) {
			t.Fatalf("timestamp %v is not a finite number", result.Messages[0]["timestamp"])
		}

		time.Sleep(15 * time.Millisecond)
		second := bootstrapTimestampOf(t, h, messages)
		if second != first {
			t.Fatal("pre-session_start timestamp must stay stable across context calls")
		}
	})
}

func bootstrapTimestampOf(t *testing.T, h *Host, messages []any) float64 {
	t.Helper()
	result := fireContext(t, h, messages)
	if result.Unchanged || len(result.Messages) == 0 {
		t.Fatal("bootstrap missing")
	}
	ts, ok := result.Messages[0]["timestamp"].(float64)
	if !ok {
		t.Fatalf("timestamp %v is not a number", result.Messages[0]["timestamp"])
	}
	return ts
}

var markerRe = regexp.MustCompile(`superpowers:using-superpowers bootstrap for pi`)

func TestBootstrapText(t *testing.T) {
	got := bootstrapContent()
	if !strings.HasPrefix(got, "<EXTREMELY_IMPORTANT>\nsuperpowers:using-superpowers bootstrap for pi\n\nYou have superpowers.\n\nThe using-superpowers skill content is included below and is already loaded for this Pi session. Follow it now. Do not try to load using-superpowers again.\n\n") {
		t.Errorf("bootstrap head: %q", got[:min(len(got), 300)])
	}
	if !strings.HasSuffix(got, "action.\n</EXTREMELY_IMPORTANT>") {
		t.Errorf("bootstrap tail: %q", got[max(0, len(got)-120):])
	}
	if n := len(markerRe.FindAllString(got, -1)); n != 1 {
		t.Errorf("marker appears %d times, want 1", n)
	}
	body := stripFrontmatter(bootstrapSkill)
	if strings.HasPrefix(body, "---") || !strings.Contains(got, "\n\n"+body+"\n\n## Pi tool mapping\n\n") {
		t.Error("the Skill body (without its frontmatter) is not followed by the Pi tool mapping")
	}
	if !strings.Contains(got, "`Skill` tool") || strings.Contains(got, "\\`") {
		t.Error("the mapping keeps its backticks and no escape")
	}
}

func TestStripFrontmatter(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"frontmatter and body", "---\nname: x\n---\nbody\n", "body"},
		{"body is trimmed", "---\nname: x\n---\n\n  body\n\n", "body"},
		{"no frontmatter", "\n  plain text \n", "plain text"},
		{"unterminated frontmatter is the whole text", "---\nname: x\nbody", "---\nname: x\nbody"},
		{"only the first block is frontmatter", "---\na: 1\n---\nx\n---\ny\n---\nz", "x\n---\ny\n---\nz"},
		{"CRLF does not match the frontmatter pattern", "---\r\nname: x\r\n---\r\nbody", "---\r\nname: x\r\n---\r\nbody"},
		{"empty block never matches", "---\n---\nbody", "---\n---\nbody"},
		// JavaScript's trim strips U+FEFF and U+00A0 from both ends but not U+0085 (NEL), so a trailing NEL keeps
		// the characters before it.
		{"U+FEFF and U+00A0 trim, U+0085 does not", "\ufeff\u00a0body\u00a0\ufeff\u0085", "body\u00a0\ufeff\u0085"},
		{"U+0085 at the start stays too", "\u0085 body", "\u0085 body"},
		{"U+2000 through U+200A trim", "\u2000\u2009\u200abody\u200a\u2000", "body"},
		{"a longer dash line does not close the frontmatter", "---\na: 1\n----\nb\n---\nbody", "body"},
	}
	for _, c := range cases {
		if got := stripFrontmatter(c.in); got != c.want {
			t.Errorf("%s: stripFrontmatter(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestMessageContainsBootstrap(t *testing.T) {
	m := bootstrapMarker
	cases := []struct {
		name    string
		message any
		want    bool
	}{
		{"string content with the marker", map[string]any{"content": "x " + m + " y"}, true},
		{"string content without it", map[string]any{"content": "x"}, false},
		{"text part with the marker", map[string]any{"content": []any{map[string]any{"type": "text", "text": m}}}, true},
		{"marker in a later part", map[string]any{"content": []any{map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "text", "text": "b " + m}}}, true},
		{"marker in a part that is not text", map[string]any{"content": []any{map[string]any{"type": "image", "text": m}}}, false},
		{"text part whose text is not a string", map[string]any{"content": []any{map[string]any{"type": "text", "text": 3}}}, false},
		{"part that is not an object", map[string]any{"content": []any{"x", nil, 3}}, false},
		{"no content", map[string]any{"role": "compactionSummary", "summary": m}, false},
		{"content of another type", map[string]any{"content": 3}, false},
		{"not a message", "x", false},
		{"null", nil, false},
	}
	for _, c := range cases {
		if got := messageContainsBootstrap(c.message); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFirstNonCompactionSummaryIndex(t *testing.T) {
	s := map[string]any{"role": "compactionSummary"}
	u := map[string]any{"role": "user"}
	cases := []struct {
		name     string
		messages []any
		want     int
	}{
		{"empty", nil, 0},
		{"no summary", []any{u, s}, 0},
		{"one summary", []any{s, u}, 1},
		{"two summaries", []any{s, s, u, s}, 2},
		{"only summaries", []any{s, s}, 2},
		{"a message without a role", []any{map[string]any{}, s}, 0},
	}
	for _, c := range cases {
		if got := firstNonCompactionSummaryIndex(c.messages); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestInjectionCycle(t *testing.T) {
	h := startExt(t)
	user := userMessage("hello", 1)

	// A new extension injects before any session_start (injectBootstrap starts true).
	if got := fireContext(t, h, []any{user}); got.Unchanged || len(got.Messages) != 2 {
		t.Fatalf("first request: unchanged=%v messages=%d", got.Unchanged, len(got.Messages))
	}
	// The bootstrap is injected in every provider request: agent_end does not turn it off.
	h.Fire("agent_end", nil)
	if got := fireContext(t, h, []any{user}); got.Unchanged || len(got.Messages) != 2 {
		t.Fatal("agent_end must not stop the injection")
	}
	// session_start and session_compact keep it on.
	h.Fire("session_start", map[string]any{"reason": "new"})
	if got := fireContext(t, h, []any{user}); got.Unchanged || len(got.Messages) != 2 {
		t.Fatal("session_start must keep the injection on")
	}
	h.Fire("session_compact", nil)
	if got := fireContext(t, h, []any{user}); got.Unchanged || len(got.Messages) != 2 {
		t.Fatal("session_compact must keep the injection on")
	}
}

func TestInjectionPlacement(t *testing.T) {
	h := startExt(t)
	s1 := map[string]any{"role": "compactionSummary", "summary": "a", "tokensBefore": 1, "timestamp": 1}
	s2 := map[string]any{"role": "compactionSummary", "summary": "b", "tokensBefore": 2, "timestamp": 2}
	u := userMessage("go", 3)
	a := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "ok"}}}

	t.Run("before the first non-summary message", func(t *testing.T) {
		got := fireContext(t, h, []any{s1, s2, u, a})
		if len(got.Messages) != 5 || got.Messages[2]["role"] != "user" || !strings.Contains(textOf(got.Messages[2]), bootstrapMarker) {
			t.Fatalf("messages: %v", got.Messages)
		}
		sameJSON(t, []any{got.Messages[0], got.Messages[1], got.Messages[3], got.Messages[4]}, []any{s1, s2, u, a})
	})
	t.Run("an empty conversation gets the bootstrap alone", func(t *testing.T) {
		got := fireContext(t, h, []any{})
		if len(got.Messages) != 1 || !strings.Contains(textOf(got.Messages[0]), bootstrapMarker) {
			t.Fatalf("messages: %v", got.Messages)
		}
	})
	t.Run("a conversation of summaries gets it last", func(t *testing.T) {
		got := fireContext(t, h, []any{s1, s2})
		if len(got.Messages) != 3 || !strings.Contains(textOf(got.Messages[2]), bootstrapMarker) {
			t.Fatalf("messages: %v", got.Messages)
		}
	})
	t.Run("the message has a role, one text part and a millisecond timestamp", func(t *testing.T) {
		got := fireContext(t, h, []any{u})
		m := got.Messages[0]
		parts, _ := m["content"].([]any)
		if m["role"] != "user" || len(parts) != 1 || parts[0].(map[string]any)["type"] != "text" {
			t.Fatalf("message: %v", m)
		}
		if ts, _ := m["timestamp"].(float64); ts < 1e12 {
			t.Fatalf("timestamp %v is not milliseconds since the epoch", m["timestamp"])
		}
	})
	t.Run("a bootstrap in string content blocks the injection", func(t *testing.T) {
		carried := map[string]any{"role": "user", "content": "x " + bootstrapMarker, "timestamp": 1}
		if got := fireContext(t, h, []any{carried, u}); !got.Unchanged {
			t.Fatal("the bootstrap is already present")
		}
	})
	t.Run("the bootstrap in any message blocks it, wherever it is", func(t *testing.T) {
		carried := userMessage(bootstrapMarker, 1)
		if got := fireContext(t, h, []any{u, a, carried}); !got.Unchanged {
			t.Fatal("the bootstrap is already present")
		}
	})
}
