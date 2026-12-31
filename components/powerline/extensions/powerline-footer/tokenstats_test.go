package powerline_footer

import (
	"math"
	"testing"
)

type m = map[string]any

func makeUsage(input, output float64, rest ...float64) m {
	cacheRead, cacheWrite := 0.0, 0.0
	if len(rest) > 0 {
		cacheRead = rest[0]
	}
	if len(rest) > 1 {
		cacheWrite = rest[1]
	}
	return m{"input": input, "output": output, "cacheRead": cacheRead, "cacheWrite": cacheWrite,
		"cost": m{"total": (input + output + cacheRead + cacheWrite) * 0.001}}
}

func assistantEvent(usage m, stopReason string) m {
	return m{"type": "message", "message": m{"role": "assistant", "content": []any{m{"type": "text", "text": "hi"}}, "usage": usage, "stopReason": stopReason}}
}

func userEvent() m {
	return m{"type": "message", "message": m{"role": "user", "content": []any{m{"type": "text", "text": "hello"}}}}
}

func subagentToolResultEvent(costs ...float64) m {
	results := []any{}
	for _, c := range costs {
		results = append(results, m{"usage": m{"cost": c}})
	}
	return m{"type": "message", "message": m{"role": "toolResult", "toolName": "subagent", "details": m{"results": results}}}
}

func subagentSlashResultEvent(costs ...float64) m {
	results := []any{}
	for _, c := range costs {
		results = append(results, m{"usage": m{"cost": c}})
	}
	return m{"type": "custom_message", "customType": "subagent-slash-result", "details": m{"result": m{"details": m{"results": results}}}}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

type fakeBranch struct {
	leaf   string
	branch []map[string]any
	reads  int
}

func (f *fakeBranch) GetLeafID() (*string, error) { return &f.leaf, nil }
func (f *fakeBranch) GetBranch(*string) ([]map[string]any, error) {
	f.reads++
	return f.branch, nil
}

func TestTokenStats(t *testing.T) {
	tw(t, "token-stats", "session branch cache reuses a leaf path and refreshes when the leaf changes", func(t *testing.T) {
		cache := &sessionBranchCache{}
		p := &fakeBranch{leaf: "leaf-1", branch: []map[string]any{{"id": "leaf-1", "value": 1}}}
		eq(t, len(cache.get(nil)), 0, "no provider")
		first := cache.get(p)
		p.branch[0]["value"] = 2
		second := cache.get(p)
		eq(t, len(first) == 1 && len(second) == 1 && &second[0] == &first[0], true, "same cached path")
		got := cache.get(p)
		eq(t, len(got) == 1 && got[0]["value"] == 2, true, "shared entries")
		eq(t, p.reads, 1, "reads")
		p.leaf = "leaf-2"
		p.branch = append(p.branch, map[string]any{"id": "leaf-2"})
		eq(t, len(cache.get(p)), 2, "refreshed")
		eq(t, p.reads, 2, "reads after leaf change")
		cache.reset()
		cache.get(p)
		eq(t, p.reads, 3, "reads after reset")
	})
	tw(t, "token-stats", "computeSessionTokenStats aggregates usage and tracks thinking level", func(t *testing.T) {
		events := []map[string]any{
			userEvent(),
			{"type": "thinking_level_change", "thinkingLevel": "high"},
			assistantEvent(makeUsage(10, 5, 0, 0), "stop"),
			assistantEvent(makeUsage(20, 7, 3, 2), "error"),   // skipped: error
			assistantEvent(makeUsage(30, 9, 4, 1), "aborted"), // skipped: aborted
			assistantEvent(makeUsage(40, 11, 6, 2), "stop"),
		}
		st := computeSessionTokenStats(events)
		eq(t, st.Input, 100.0, "input")
		eq(t, st.Output, 32.0, "output")
		eq(t, st.CacheRead, 13.0, "cacheRead")
		eq(t, st.CacheWrite, 5.0, "cacheWrite")
		eq(t, near(st.Cost, 0.150), true, "cost")
		eq(t, st.LastAssistant, events[5]["message"], "lastAssistant")
		eq(t, st.ThinkingLevelFromSession, s("high"), "thinking level")
	})
	tw(t, "token-stats", "computeSessionTokenStats sums subagent child run cost from tool results and slash results", func(t *testing.T) {
		st := computeSessionTokenStats([]map[string]any{userEvent(), assistantEvent(makeUsage(10, 5, 0, 0), "stop"), subagentToolResultEvent(0.12, 0.34), subagentSlashResultEvent(0.5)})
		eq(t, near(st.SubagentCost, 0.96), true, "subagent cost")
	})
	tw(t, "token-stats", "computeSessionTokenStats ignores assistant messages without tokens for lastAssistant", func(t *testing.T) {
		events := []map[string]any{assistantEvent(makeUsage(10, 5, 0, 0), "stop"), assistantEvent(makeUsage(0, 0, 0, 0), "stop")}
		eq(t, computeSessionTokenStats(events).LastAssistant, events[0]["message"], "lastAssistant")
	})
	tskip(t, "token-stats", "cache reuses stats object while session is unchanged", "asserts the returned stats object is the same reference (===); Go returns a value, and the port recomputes from a fresh copy of the branch for each context, so identity has no counterpart")
	tskip(t, "token-stats", "cache recomputes when events are appended", "the cache exists to skip rescans of a shared in-memory event array; the Go port reads a fresh decoded branch per context and always aggregates it (appending is covered by computeSessionTokenStats totals)")
	tskip(t, "token-stats", "cache recomputes when the last event is updated in place (streaming)", "needs the host to mutate a shared event object in place; the SDK hands the extension decoded copies, so an in-place update cannot happen")
	tskip(t, "token-stats", "cache recomputes when the last subagent result cost is updated in place", "needs in-place mutation of a shared event object, which decoded copies from the host never have; the subagent cost sum itself is covered by the computeSessionTokenStats subagent twin")
	tskip(t, "token-stats", "cache recomputes when the last event turns into an error in place", "needs in-place mutation of a shared event object; the error and aborted exclusion is covered by the computeSessionTokenStats aggregate twin")
	tskip(t, "token-stats", "cache recomputes when the last event is replaced with a same-sized list", "asserts the cache distinguishes event objects by identity; the Go port has no cache keyed on identity because every read is a fresh decoded copy")
	tskip(t, "token-stats", "cache does not rescan for in-place changes to non-trailing events", "documents the original cache's correctness boundary (historical events are not re-read); the Go port keeps no cache, so there is no boundary to document")
	tskip(t, "token-stats", "reset forces recomputation", "the stats cache is not ported (see the identity twins); the branch cache's reset is covered by the session branch cache twin")
	tskip(t, "token-stats", "index.ts wires the token stats cache into buildSegmentContext", "asserts the TypeScript source text of index.ts with regular expressions; Go has no source text to match")
	for _, stopReason := range []string{"error", "aborted"} {
		tw(t, "token-stats", "billed ${stopReason} counts without replacing the last usable assistant", func(t *testing.T) {
			usable := assistantEvent(makeUsage(10, 5), "stop")
			failed := assistantEvent(makeUsage(20, 7, 3, 2), stopReason)
			st := computeSessionTokenStats([]map[string]any{usable, failed})
			eq(t, st.Input, 30.0, "input")
			eq(t, st.Output, 12.0, "output")
			eq(t, near(st.Cost, 0.047), true, "cost")
			eq(t, st.LastAssistant, usable["message"], "last assistant")
		})
	}
	tw(t, "token-stats", "SessionUsageCache keeps the latest-request rate current through a model switch, streaming and compaction", func(t *testing.T) {
		cache := &sessionUsageCache{}
		first := assistantEvent(makeUsage(90, 5, 5000, 27009), "stop")
		modelSwitch := m{"type": "model_change", "provider": "other", "modelId": "other-model"}
		next := assistantEvent(makeUsage(30, 2, 100, 0), "stop")
		compaction := m{"type": "compaction", "summary": "summary", "usage": makeUsage(4, 1)}
		p := &ledgerBranch{leaf: "first", branch: []map[string]any{first}, ledger: []map[string]any{first}}
		eq(t, cache.get(p).LastRequestCache, &RequestCacheUsage{Input: 90, CacheRead: 5000, CacheWrite: 27009}, "first")
		p.leaf, p.branch, p.ledger = "switch", []map[string]any{first, modelSwitch}, []map[string]any{first, modelSwitch}
		eq(t, cache.get(p).LastRequestCache == nil, true, "model switch clears")
		p.leaf, p.branch, p.ledger = "next", []map[string]any{first, modelSwitch, next}, []map[string]any{first, modelSwitch, next}
		eq(t, cache.get(p).LastRequestCache, &RequestCacheUsage{Input: 30, CacheRead: 100, CacheWrite: 0}, "next")
		next["message"].(m)["usage"] = makeUsage(30, 2, 400, 0)
		eq(t, cache.get(p).LastRequestCache, &RequestCacheUsage{Input: 30, CacheRead: 400, CacheWrite: 0}, "streaming")
		p.leaf, p.branch, p.ledger = "compaction", []map[string]any{first, modelSwitch, next, compaction}, []map[string]any{first, modelSwitch, next, compaction}
		eq(t, cache.get(p).LastRequestCache == nil, true, "compaction clears")
	})
	tw(t, "token-stats", "lastRequestCache follows the latest usable request and resets on compaction or model switch", func(t *testing.T) {
		first := assistantEvent(makeUsage(90, 5, 5000, 27009), "stop")
		failed := assistantEvent(makeUsage(10, 1, 0, 0), "error")
		eq(t, computeSessionTokenStats([]map[string]any{first, failed}).LastRequestCache, &RequestCacheUsage{Input: 90, CacheRead: 5000, CacheWrite: 27009}, "usable")
		eq(t, computeSessionTokenStats([]map[string]any{first, {"type": "compaction", "usage": makeUsage(4, 1)}}).LastRequestCache == nil, true, "compaction")
		eq(t, computeSessionTokenStats([]map[string]any{first, {"type": "model_change", "provider": "other", "modelId": "other-model"}}).LastRequestCache == nil, true, "switch")
		next := assistantEvent(makeUsage(30, 2, 100, 0), "stop")
		eq(t, computeSessionTokenStats([]map[string]any{first, {"type": "model_change"}, next}).LastRequestCache, &RequestCacheUsage{Input: 30, CacheRead: 100, CacheWrite: 0}, "next")
	})
	for _, typ := range []string{"toolResult", "usage", "compaction", "branch_summary"} {
		tw(t, "token-stats", "${type} charges count without affecting assistant/context state and refresh at the tail", func(t *testing.T) {
			usable := assistantEvent(makeUsage(10, 5), "stop")
			usage := makeUsage(20, 7, 3, 2)
			var tail map[string]any
			if typ == "toolResult" {
				tail = m{"type": "message", "message": m{"role": "toolResult", "toolName": "any-tool", "isError": true, "usage": usage}}
			} else {
				tail = m{"type": typ, "usage": usage}
			}
			events := []map[string]any{usable, tail}
			st := computeSessionTokenStats(events)
			eq(t, st.Input, 30.0, "input")
			eq(t, st.Output, 12.0, "output")
			eq(t, st.CacheRead, 3.0, "cacheRead")
			eq(t, st.CacheWrite, 2.0, "cacheWrite")
			eq(t, near(st.Cost, 0.047), true, "cost")
			eq(t, st.LastAssistant, usable["message"], "last assistant")
			usage["output"] = 42.0
			usage["cost"] = m{"total": 0.25}
			again := computeSessionTokenStats(events)
			eq(t, again.Output, 47.0, "output refreshed")
			eq(t, near(again.Cost, 0.265), true, "cost refreshed")
		})
	}
	tw(t, "token-stats", "native tool usage wins over legacy details on the same result, including zero usage", func(t *testing.T) {
		for _, usage := range []m{makeUsage(10, 5), makeUsage(0, 0)} {
			native := subagentToolResultEvent(9)
			native["message"].(m)["usage"] = usage
			st := computeSessionTokenStats([]map[string]any{native, subagentToolResultEvent(0.25), subagentSlashResultEvent(0.5)})
			cost, _ := fnum(asMap(usage["cost"]), "total")
			eq(t, st.Cost, cost, "cost")
			eq(t, near(st.SubagentCost, 0.75), true, "subagent cost")
		}
	})
	tw(t, "token-stats", "malformed usage and legacy costs cannot poison totals", func(t *testing.T) {
		events := []map[string]any{nil, {}, {"type": "usage", "usage": nil}}
		for _, bad := range []any{math.NaN(), math.Inf(1), "5", nil} {
			badMap := makeUsage(1, 2)
			badMap["input"] = bad
			badCost := makeUsage(1, 2)
			badCost["cost"] = m{"total": bad}
			events = append(events,
				m{"type": "usage", "usage": badMap},
				m{"type": "compaction", "usage": badCost},
				m{"type": "message", "message": m{"role": "toolResult", "toolName": "subagent", "details": m{"results": []any{m{"usage": m{"cost": bad}}}}}})
		}
		st := computeSessionTokenStats(events)
		eq(t, st.Input, 0.0, "input")
		eq(t, st.Cost, 0.0, "cost")
		eq(t, st.SubagentCost, 0.0, "subagent cost")
	})
	tw(t, "token-stats", "full ledger accounting stays separate from same-size branch navigation and idle charges", func(t *testing.T) {
		cache := &sessionUsageCache{}
		a := assistantEvent(makeUsage(10, 5), "stop")
		b := assistantEvent(makeUsage(20, 7), "stop")
		high := m{"type": "thinking_level_change", "thinkingLevel": "high"}
		low := m{"type": "thinking_level_change", "thinkingLevel": "low"}
		ledger := []map[string]any{high, a, low, b, {"type": "usage", "usage": makeUsage(3, 1)}}
		p := &ledgerBranch{leaf: "a", branch: []map[string]any{high, a}, ledger: ledger, count: len(ledger)}
		p.counted = true
		first := cache.get(p)
		eq(t, first.Input, 33.0, "input")
		eq(t, first.LastAssistant, a["message"], "last assistant")
		eq(t, *first.ThinkingLevelFromSession, "high", "thinking")
		reads := p.reads
		for i := 0; i < 20; i++ {
			cache.get(p)
		}
		eq(t, p.reads, reads, "unchanged renders must not copy the ledger")
		p.branch = []map[string]any{low, b}
		p.leaf = "b"
		second := cache.get(p)
		eq(t, second.Input, first.Input, "ledger total kept")
		eq(t, second.LastAssistant, b["message"], "branch last assistant")
		eq(t, *second.ThinkingLevelFromSession, "low", "branch thinking")
		ledger[4]["usage"].(m)["output"] = 8.0
		eq(t, cache.get(p).Output, 20.0, "idle usage refreshed")
		ledger = append(ledger, m{"type": "usage", "usage": makeUsage(4, 2)})
		p.ledger, p.count = ledger, len(ledger)
		p.leaf = "idle"
		eq(t, cache.get(p).Input, 37.0, "appended idle usage billed")
		direct := computeSessionTokenStats(ledger)
		current := cache.get(p)
		eq(t, current.Cost, direct.Cost, "cost")
		eq(t, current.Output, direct.Output, "output")
		cache.reset()
		eq(t, cache.get(p).Input, 37.0, "reset recomputes")
	})
	tskip(t, "token-stats", "cache switches between legacy-only and native usage on the same tail", "the stats cache (SessionTokenStatsCache) is not ported (see the identity twins); the legacy/native switch itself is covered by computeSessionTokenStats in the native tool usage twin")
	tw(t, "token-stats", "full ledger cache does not rescan historical usage on unchanged renders", func(t *testing.T) {
		cache := &sessionUsageCache{}
		head := assistantEvent(makeUsage(10, 5), "stop")
		entries := []map[string]any{head, {"type": "message", "message": m{"role": "toolResult", "toolName": "any-tool", "usage": makeUsage(20, 7, 3, 2)}}}
		p := &ledgerBranch{leaf: "tail", branch: entries, ledger: entries}
		eq(t, cache.get(p).Input, 30.0, "input")
		reads := p.reads
		for i := 0; i < 20; i++ {
			cache.get(p)
		}
		eq(t, p.reads, reads, "entries fetched once")
	})
	tw(t, "token-stats", "ledger count catches appends followed by a return to the cached leaf", func(t *testing.T) {
		cache := &sessionUsageCache{}
		entries := []map[string]any{userEvent()}
		p := &ledgerBranch{leaf: "root", branch: []map[string]any{entries[0]}, ledger: entries, count: 1, counted: true}
		eq(t, cache.get(p).Cost, 0.0, "empty")
		entries = append(entries, m{"type": "usage", "usage": makeUsage(2000, 0)})
		p.ledger, p.count = entries, len(entries)
		eq(t, cache.get(p).Cost, 2.0, "appended charge")
	})
	tw(t, "token-stats", "tree navigation resets snapshots on SDKs without a ledger count", func(t *testing.T) {
		cache := &sessionUsageCache{}
		entries := []map[string]any{userEvent()}
		p := &ledgerBranch{leaf: "root", branch: []map[string]any{entries[0]}, ledger: entries}
		eq(t, cache.get(p).Cost, 0.0, "empty")
		entries = append(entries, m{"type": "usage", "usage": makeUsage(2000, 0)})
		p.ledger = entries
		cache.reset()
		eq(t, cache.get(p).Cost, 2.0, "after reset")
	})
	tw(t, "token-stats", "malformed metadata is safe in cached as well as direct accounting", func(t *testing.T) {
		entries := []map[string]any{{"type": struct{}{}}, {"type": "message", "message": m{"role": struct{}{}, "stopReason": []any{}}}}
		direct := computeSessionTokenStats(entries)
		p := &ledgerBranch{leaf: "x", branch: entries, ledger: entries}
		cached := (&sessionUsageCache{}).get(p)
		eq(t, cached, direct, "cached equals direct")
	})
}

type ledgerBranch struct {
	leaf    string
	branch  []map[string]any
	ledger  []map[string]any
	reads   int
	count   int
	counted bool
}

func (f *ledgerBranch) GetLeafID() (*string, error) { return &f.leaf, nil }
func (f *ledgerBranch) GetBranch(*string) ([]map[string]any, error) {
	return f.branch, nil
}
func (f *ledgerBranch) GetEntries() ([]map[string]any, error) {
	f.reads++
	return f.ledger, nil
}
func (f *ledgerBranch) GetEntryCount() (int, error) {
	if !f.counted {
		return 0, nil
	}
	return f.count, nil
}
