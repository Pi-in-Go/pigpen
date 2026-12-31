package powerline_footer

import (
	"fmt"
	"math"
)

// Token and cost totals of a session branch. upstream: token-stats.ts.

type tokenStats struct {
	Input, Output, CacheRead, CacheWrite, Cost, SubagentCost float64
	LastAssistant                                            map[string]any
	// LastRequestCache is the latest completed request on this branch; cleared by compaction and model switches.
	LastRequestCache         *RequestCacheUsage
	ThinkingLevelFromSession *string
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// fnum reads a finite number, as Number.isFinite does.
func fnum(m map[string]any, k string) (float64, bool) {
	f, ok := m[k].(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// sessionUsage reports whether u carries finite input/output/cache counts and a finite cost total.
func sessionUsage(u map[string]any) (map[string]any, bool) {
	if u == nil {
		return nil, false
	}
	for _, k := range []string{"input", "output", "cacheRead", "cacheWrite"} {
		if _, ok := fnum(u, k); !ok {
			return nil, false
		}
	}
	if _, ok := fnum(asMap(u["cost"]), "total"); !ok {
		return nil, false
	}
	return u, true
}

// sessionAssistantUsage reports whether message is an assistant message carrying usage and cost totals.
func sessionAssistantUsage(message map[string]any) (usage map[string]any, ok bool) {
	if message == nil || message["role"] != "assistant" {
		return nil, false
	}
	if sr, has := message["stopReason"]; has {
		if _, isStr := sr.(string); !isStr {
			return nil, false
		}
	}
	u, ok := sessionUsage(asMap(message["usage"]))
	if !ok {
		return nil, false
	}
	return u, true
}

func usageTokenTotal(u map[string]any) float64 {
	if t, ok := fnum(u, "totalTokens"); ok && t != 0 {
		return t
	}
	in, _ := fnum(u, "input")
	out, _ := fnum(u, "output")
	cr, _ := fnum(u, "cacheRead")
	cw, _ := fnum(u, "cacheWrite")
	return in + out + cr + cw
}

// nativeUsage returns the usage a session entry bills natively, independent of context usability.
func nativeUsage(e map[string]any) map[string]any {
	var usage any
	if e["type"] == "message" {
		if msg := asMap(e["message"]); msg != nil && (msg["role"] == "assistant" || msg["role"] == "toolResult") {
			usage = msg["usage"]
		}
	} else if e["type"] == "usage" || e["type"] == "compaction" || e["type"] == "branch_summary" {
		usage = e["usage"]
	}
	u, ok := sessionUsage(asMap(usage))
	if !ok {
		return nil
	}
	return u
}

// subagentResults returns the child results of a subagent tool result or slash-result entry.
func subagentResults(e map[string]any) ([]any, bool) {
	if e["type"] == "custom_message" && e["customType"] == "subagent-slash-result" {
		inner := asMap(asMap(asMap(e["details"])["result"])["details"])
		r, ok := inner["results"].([]any)
		return r, ok
	}
	if e["type"] == "message" {
		if msg := asMap(e["message"]); msg != nil && msg["role"] == "toolResult" && msg["toolName"] == "subagent" {
			r, ok := asMap(msg["details"])["results"].([]any)
			return r, ok
		}
	}
	return nil, false
}

func extractSubagentResultCost(e map[string]any) float64 {
	if nativeUsage(e) != nil {
		return 0
	}
	results, ok := subagentResults(e)
	if !ok {
		return 0
	}
	total := 0.0
	for _, r := range results {
		if c, ok := fnum(asMap(asMap(r)["usage"]), "cost"); ok {
			total += c
		}
	}
	return total
}

func accumulateSessionEvent(st *tokenStats, e map[string]any) {
	if e == nil {
		return
	}
	if e["type"] == "thinking_level_change" {
		if lv, ok := e["thinkingLevel"].(string); ok {
			st.ThinkingLevelFromSession = &lv
		}
	}
	// The cache hit rate describes requests sent since the prompt last changed shape.
	if e["type"] == "compaction" || e["type"] == "model_change" {
		st.LastRequestCache = nil
	}
	st.SubagentCost += extractSubagentResultCost(e)
	if u := nativeUsage(e); u != nil {
		in, _ := fnum(u, "input")
		out, _ := fnum(u, "output")
		cr, _ := fnum(u, "cacheRead")
		cw, _ := fnum(u, "cacheWrite")
		total, _ := fnum(asMap(u["cost"]), "total")
		st.Input += in
		st.Output += out
		st.CacheRead += cr
		st.CacheWrite += cw
		st.Cost += total
	}
	if e["type"] != "message" {
		return
	}
	message := asMap(e["message"])
	u, ok := sessionAssistantUsage(message)
	if !ok {
		return
	}
	if sr := message["stopReason"]; sr == "error" || sr == "aborted" {
		return
	}
	if usageTokenTotal(u) > 0 {
		st.LastAssistant = message
		in, _ := fnum(u, "input")
		cr, _ := fnum(u, "cacheRead")
		cw, _ := fnum(u, "cacheWrite")
		st.LastRequestCache = &RequestCacheUsage{Input: in, CacheRead: cr, CacheWrite: cw}
	}
}

func computeSessionTokenStats(events []map[string]any) tokenStats {
	var st tokenStats
	for _, e := range events {
		accumulateSessionEvent(&st, e)
	}
	return st
}

// branchProvider is the part of the host's session manager the branch cache reads.
type branchProvider interface {
	GetLeafID() (*string, error)
	GetBranch(fromID *string) ([]map[string]any, error)
}

// ledgerProvider is the full session ledger the host exposes beside the active branch.
type ledgerProvider interface {
	GetEntries() ([]map[string]any, error)
}

type entryCountProvider interface {
	GetEntryCount() (int, error)
}

// sessionBranchCache keeps the branch of one leaf, so repeated renders do not ask the host again.
type sessionBranchCache struct {
	provider branchProvider
	leaf     *string
	branch   []map[string]any
	loaded   bool
}

func (c *sessionBranchCache) get(p branchProvider) []map[string]any {
	if p == nil {
		return []map[string]any{}
	}
	leaf, err := p.GetLeafID()
	if err != nil {
		return []map[string]any{}
	}
	if !c.loaded || c.provider != p || !sameString(c.leaf, leaf) {
		branch, err := p.GetBranch(nil)
		if err != nil {
			return []map[string]any{}
		}
		c.provider, c.leaf, c.branch, c.loaded = p, copyString(leaf), branch, true
	}
	return c.branch
}

func (c *sessionBranchCache) reset() { *c = sessionBranchCache{} }

func sameString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// copyString detaches a pointer from the string it points at, so a later change of that string is seen as a change.
func copyString(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// eventStatsSignature summarizes the stats-relevant fields of an event, so an in-place tail update is noticed.
func eventStatsSignature(e map[string]any) string {
	if e == nil {
		return "nil"
	}
	if e["type"] == "thinking_level_change" {
		lv, _ := e["thinkingLevel"].(string)
		return "t:" + lv
	}
	msg := asMap(e["message"])
	usage := nativeUsage(e)
	totalTokens := 0.0
	if usage != nil {
		totalTokens = usageTokenTotal(usage)
	}
	stopReason := ""
	if msg != nil {
		stopReason, _ = msg["stopReason"].(string)
	}
	role, _ := msg["role"].(string)
	_, assistant := sessionAssistantUsage(msg)
	sig := fmt.Sprintf("%v:%s:%s:%v:%v:", e["type"], role, stopReason, assistant, totalTokens)
	if usage != nil {
		in, _ := fnum(usage, "input")
		out, _ := fnum(usage, "output")
		cr, _ := fnum(usage, "cacheRead")
		cw, _ := fnum(usage, "cacheWrite")
		cost, _ := fnum(asMap(usage["cost"]), "total")
		sig += fmt.Sprintf("%v/%v/%v/%v/%v", in, out, cr, cw, cost)
	}
	return sig + fmt.Sprintf(":s:%v", extractSubagentResultCost(e))
}

// sessionUsageCache bills the full ledger while keeping context and thinking state on the active branch.
type sessionUsageCache struct {
	branch     sessionBranchCache
	provider   branchProvider
	leaf       *string
	entryCount *int
	entries    []map[string]any
	entryLen   int
	ledger     tokenStats
	tailSig    string
	loaded     bool
}

func lastEvent(entries []map[string]any) map[string]any {
	if len(entries) == 0 {
		return nil
	}
	return entries[len(entries)-1]
}

func (c *sessionUsageCache) countedEntries() int { return c.entryLen }

func (c *sessionUsageCache) get(source branchProvider) tokenStats {
	branch := c.branch.get(source)
	active := computeSessionTokenStats(branch)
	lp, ok := source.(ledgerProvider)
	if !ok || source == nil {
		return active
	}
	leaf, err := source.GetLeafID()
	if err != nil {
		return active
	}
	var count *int
	if cp, ok := source.(entryCountProvider); ok {
		if n, err := cp.GetEntryCount(); err == nil {
			count = &n
		}
	}
	if !c.loaded || c.provider != source || !sameString(c.leaf, leaf) || !sameIntPtr(c.entryCount, count) {
		entries, err := lp.GetEntries()
		if err != nil {
			return active
		}
		c.provider, c.leaf, c.entryCount, c.entries = source, copyString(leaf), copyIntPtr(count), entries
		c.loaded = false
	}
	if !c.loaded || len(c.entries) != c.entryLen || eventStatsSignature(lastEvent(c.entries)) != c.tailSig {
		c.ledger = computeSessionTokenStats(c.entries)
		c.entryLen = len(c.entries)
		c.tailSig = eventStatsSignature(lastEvent(c.entries))
		c.loaded = true
	}
	stats := c.ledger
	stats.LastAssistant = active.LastAssistant
	stats.LastRequestCache = active.LastRequestCache
	stats.ThinkingLevelFromSession = active.ThinkingLevelFromSession
	return stats
}

func (c *sessionUsageCache) reset() { *c = sessionUsageCache{} }
