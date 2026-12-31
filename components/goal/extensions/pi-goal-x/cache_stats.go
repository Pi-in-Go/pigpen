package pi_goal_x

import (
	"fmt"
	"strconv"
	"strings"
)

// ported from goal-cache-stats.ts and goal-request-trace.ts (0.35.5+).

const cacheMinPromptTokens = 2000

type goalCacheStats struct {
	requests   int
	prompt     float64
	read       float64
	lastRatio  float64
	hasLast    bool
	lastPrompt float64
	lastRead   float64
	hadGoodHit bool
	badStreak  int
	warned     bool
	key        string
	hasKey     bool
}

func cacheUsageTokens(v any) float64 {
	f, ok := v.(float64)
	if !ok || !finiteNumber(f) || f <= 0 {
		return 0
	}
	return truncFloat(f)
}

func truncFloat(f float64) float64 {
	if f < 0 {
		return 0
	}
	return float64(int64(f))
}

// record records one assistant usage and returns a one-time warning when hits collapse after working well.
func (s *goalCacheStats) record(usage *jsObject, key string) string {
	if usage == nil {
		return ""
	}
	if !s.hasKey || key != s.key {
		s.key, s.hasKey = key, true
		s.hadGoodHit = false
		s.badStreak = 0
		s.warned = false
	}
	read := cacheUsageTokens(usage.vals["cacheRead"])
	prompt := cacheUsageTokens(usage.vals["input"]) + read + cacheUsageTokens(usage.vals["cacheWrite"])
	if prompt < cacheMinPromptTokens {
		return ""
	}
	s.requests++
	s.prompt += prompt
	s.read += read
	ratio := read / prompt
	s.lastRatio, s.lastPrompt, s.lastRead, s.hasLast = ratio, prompt, read, true
	if ratio >= 0.5 {
		s.hadGoodHit = true
		s.badStreak = 0
		s.warned = false
		return ""
	}
	if !s.hadGoodHit || ratio >= 0.05 {
		s.badStreak = 0
		return ""
	}
	s.badStreak++
	if s.badStreak < 2 || s.warned {
		return ""
	}
	s.warned = true
	pct := jsRound(ratio * 100)
	return "Prompt cache hits fell to " + jsNumber(pct) + "% on two requests in a row, after working well. Something early in the prompt changed: another extension, a model or provider switch, compaction, or the cache expired."
}

func (s *goalCacheStats) lastMiss() (pct, prompt, read float64) {
	ratio := 0.0
	if s.hasLast {
		ratio = s.lastRatio
	}
	return jsRound(ratio * 100), s.lastPrompt, s.lastRead
}

func (s *goalCacheStats) line() string {
	if s.requests == 0 {
		return ""
	}
	overall := jsRound((s.read / s.prompt) * 100)
	last := 0.0
	if s.hasLast {
		last = jsRound(s.lastRatio * 100)
	}
	return "Prompt cache this session: " + jsNumber(overall) + "% of input read from cache over " + strconv.Itoa(s.requests) + " requests (last request " + jsNumber(last) + "%)"
}

// ── request trace ───────────────────────────────────────────────────────────

type requestSnapshot struct {
	tools    string
	system   string
	messages []string
	roles    []string
}

func requestHash(value any) string {
	text := marshalJSON(requestWithoutMarkers(value), "")
	h := uint32(0x811c9dc5)
	for _, u := range utf16Units(text) {
		h ^= uint32(u)
		h *= 0x01000193
	}
	return fmt.Sprintf("%d:%x", len(utf16Units(text)), h)
}

func utf16Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for _, r := range s {
		if r > 0xffff {
			r -= 0x10000
			out = append(out, uint16(0xd800+(r>>10)), uint16(0xdc00+(r&0x3ff)))
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

// requestWithoutMarkers clones value dropping cache_control and cachePoint keys (JSON.stringify replacer).
func requestWithoutMarkers(value any) any {
	switch v := value.(type) {
	case *jsObject:
		if v == nil {
			return nil
		}
		out := newObject()
		for _, k := range v.order() {
			if k == "cache_control" || k == "cachePoint" {
				continue
			}
			out.set(k, requestWithoutMarkers(v.vals[k]))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = requestWithoutMarkers(e)
		}
		return out
	}
	return value
}

func requestSnapshotOf(payload any) *requestSnapshot {
	root := asRecord(payload)
	if root == nil {
		return nil
	}
	var list []any
	if m, ok := root.vals["messages"].([]any); ok {
		list = m
	} else if m, ok := root.vals["input"].([]any); ok {
		list = m
	} else if m, ok := root.vals["contents"].([]any); ok {
		list = m
	}
	if list == nil {
		return nil
	}
	var sys any
	for _, k := range []string{"system", "instructions", "system_instruction", "systemInstruction"} {
		if v, ok := root.vals[k]; ok && v != nil {
			sys = v
			break
		}
	}
	snap := &requestSnapshot{tools: requestHash(root.vals["tools"]), system: requestHash(sys)}
	for _, msg := range list {
		snap.messages = append(snap.messages, requestHash(msg))
		role := "message"
		if rec := asRecord(msg); rec != nil {
			if r, ok := rec.str("role"); ok && r != "" {
				role = r
			}
		}
		snap.roles = append(snap.roles, role)
	}
	return snap
}

func requestDifference(before, after *requestSnapshot) string {
	if before.tools != after.tools {
		return "the tool list changed"
	}
	if before.system != after.system {
		return "the system prompt changed"
	}
	settled := len(before.messages) - 1
	for i := 0; i < settled; i++ {
		if i >= len(after.messages) {
			return "history got shorter (message " + strconv.Itoa(i+1) + " is gone)"
		}
		if before.messages[i] != after.messages[i] {
			return "message " + strconv.Itoa(i+1) + " (" + before.roles[i] + ") was edited"
		}
	}
	return ""
}

type goalRequestTrace struct {
	previous map[string]*requestSnapshot
	order    []string
	requests int
	changes  int
	lastReq  int
	lastWhat string
}

func newGoalRequestTrace() *goalRequestTrace {
	return &goalRequestTrace{previous: map[string]*requestSnapshot{}}
}

func (t *goalRequestTrace) observe(sessionKey string, payload any) {
	now := requestSnapshotOf(payload)
	if now == nil {
		return
	}
	before := t.previous[sessionKey]
	delete(t.previous, sessionKey)
	for i, k := range t.order {
		if k == sessionKey {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
	t.previous[sessionKey] = now
	t.order = append(t.order, sessionKey)
	if len(t.order) > 20 {
		delete(t.previous, t.order[0])
		t.order = t.order[1:]
	}
	t.requests++
	if before != nil {
		if what := requestDifference(before, now); what != "" {
			t.changes++
			t.lastReq, t.lastWhat = t.requests, what
		}
	}
}

func (t *goalRequestTrace) note() string {
	if t.requests == 0 {
		return ""
	}
	if t.lastWhat == "" {
		return "Request prefix unchanged for all " + strconv.Itoa(t.requests) + " requests"
	}
	plural := "s"
	if t.changes == 1 {
		plural = ""
	}
	return "Request prefix changed " + strconv.Itoa(t.changes) + " time" + plural + " in " + strconv.Itoa(t.requests) + " requests; last on request " + strconv.Itoa(t.lastReq) + ": " + t.lastWhat
}

var _ = strings.TrimSpace
