package tintinweb_subagents

import (
	"fmt"
	"strings"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Saved `subagents:record` entries: what a finished agent leaves in the session log so get_subagent_result and
// resume can still answer after its live record is evicted, reloaded or restarted.
// upstream: src/agent-record-entry.ts, src/subagent-info.ts.

// savedRecord is a persisted subagents:record entry.
type savedRecord struct {
	ID          string
	Type        string
	Description string
	Status      string
	Result      string
	Error       string
	StartedAt   int64
	CompletedAt int64
	SessionFile string
	Handle      string
	Alias       string
	StopReason  string
	Background  bool
}

func int64Of(v any) int64 {
	n, _ := numberValue(v)
	return n
}

func numberValue(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

func parseSavedRecord(data map[string]any) (savedRecord, bool) {
	id, _ := data["id"].(string)
	typ, _ := data["type"].(string)
	status, _ := data["status"].(string)
	startedAt, hasStarted := numberValue(data["startedAt"])
	if id == "" || typ == "" || status == "" || !hasStarted {
		return savedRecord{}, false
	}
	r := savedRecord{ID: id, Type: typ, Status: status, StartedAt: startedAt}
	r.Description, _ = data["description"].(string)
	r.Result, _ = data["result"].(string)
	r.Error, _ = data["error"].(string)
	r.SessionFile, _ = data["sessionFile"].(string)
	r.Handle, _ = data["handle"].(string)
	r.Alias, _ = data["alias"].(string)
	r.StopReason, _ = data["stopReason"].(string)
	r.CompletedAt, _ = numberValue(data["completedAt"])
	r.Background, _ = data["background"].(bool)
	return r, true
}

// savedEntryAsNow reads a saved entry as it reads now: a queued or running entry belongs to an agent the previous
// session lost before it settled, so it reads as stopped by the session ending. upstream: savedEntryAsNow.
func savedEntryAsNow(r savedRecord) savedRecord {
	if r.Status == statusQueued || r.Status == statusRunning {
		r.Status = statusStopped
		r.StopReason = stopReasonSessionEnd
	}
	return r
}

func readBranchEntries(ctx sdk.Context) []map[string]any {
	entries, err := ctx.SessionManager().GetBranch(nil)
	if err == nil && entries != nil {
		return entries
	}
	if entries, err := ctx.SessionManager().GetEntries(); err == nil {
		return entries
	}
	return nil
}

func savedRecordFromEntries(entries []map[string]any, ref string, matchHandle bool) (savedRecord, bool) {
	var named *savedRecord
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if typ, _ := entry["type"].(string); typ != "custom" {
			continue
		}
		if ct, _ := entry["customType"].(string); ct != agentRecordEntryType {
			continue
		}
		data, ok := entry["data"].(map[string]any)
		if !ok {
			continue
		}
		rec, ok := parseSavedRecord(data)
		if !ok {
			continue
		}
		if rec.ID == ref {
			return savedEntryAsNow(rec), true
		}
		if matchHandle && named == nil {
			if (rec.Handle != "" && strings.EqualFold(rec.Handle, ref)) || (rec.Alias != "" && strings.EqualFold(rec.Alias, ref)) {
				cp := rec
				named = &cp
			}
		}
	}
	if named != nil {
		return savedEntryAsNow(*named), true
	}
	return savedRecord{}, false
}

// findSavedRecord reads the latest saved subagents:record entry for id (and, when matchHandle is set, a handle or
// alias when no entry's id matches). upstream: findAgentRecordEntry.
func findSavedRecord(ctx sdk.Context, ref string, matchHandle bool) (savedRecord, bool) {
	if ref == "" {
		return savedRecord{}, false
	}
	return savedRecordFromEntries(readBranchEntries(ctx), ref, matchHandle)
}

// savedInfo renders a saved record as SubagentInfo, for subagents:rpc:get. upstream: subagent-info.ts savedSubagentInfo.
func savedInfo(r savedRecord) map[string]any {
	info := map[string]any{
		"id": r.ID, "type": r.Type, "description": r.Description, "status": r.Status, "depth": 1,
		"startedAt": r.StartedAt, "durationMs": int64(0), "toolUses": 0, "saved": true,
	}
	if r.CompletedAt != 0 {
		info["completedAt"] = r.CompletedAt
		info["durationMs"] = r.CompletedAt - r.StartedAt
	}
	if r.Result != "" {
		info["result"] = r.Result
	}
	if r.Error != "" {
		info["error"] = r.Error
	}
	if r.SessionFile != "" {
		info["sessionFile"] = r.SessionFile
	}
	if r.StopReason != "" {
		info["stopReason"] = r.StopReason
	}
	return info
}

// formatSavedAgentRecord is get_subagent_result's answer once the live record is gone. upstream: index.ts.
func formatSavedAgentRecord(a *app, r savedRecord, now int64) string {
	dur := "unknown"
	if r.CompletedAt != 0 {
		dur = formatElapsed(r.CompletedAt - r.StartedAt)
	}
	out := fmt.Sprintf("Agent: %s\nType: %s | Status: %s%s | Duration: %s\n",
		r.ID, displayName(a, r.Type), r.Status, statusNote(r.Status, r.StopReason), dur)
	if r.CompletedAt != 0 {
		finished := time.UnixMilli(r.CompletedAt).UTC().Format("2006-01-02T15:04") + "Z"
		out += fmt.Sprintf("Finished: %s (%s ago)\n", finished, formatAge(r.CompletedAt, now))
	}
	out += fmt.Sprintf("Description: %s\n", r.Description)
	out += "(From the session's saved record: the live record has been cleaned up, so its stats and conversation are gone.)\n\n"
	if r.Status == statusError {
		out += "Error: " + r.Error + partialOutputSuffix(r.Result)
	} else if t := strings.TrimSpace(r.Result); t != "" {
		out += t
	} else {
		out += "No output."
	}
	return out
}

// savedRecordDetails is the tool result details for a saved record. upstream: index.ts savedRecordDetails.
func (a *app) savedRecordDetails(r savedRecord) map[string]any {
	d := map[string]any{
		"displayName": displayName(a, r.Type), "description": r.Description, "subagentType": r.Type,
		"toolUses": 0, "tokens": "", "durationMs": int64(0), "status": r.Status,
		"agentId": r.ID, "id": r.ID,
	}
	if r.CompletedAt != 0 {
		d["durationMs"] = r.CompletedAt - r.StartedAt
	}
	if r.Error != "" {
		d["error"] = r.Error
	}
	return d
}

// liveRecordDetails is the tool result details for a live record. upstream: index.ts buildDetails.
func (a *app) liveRecordDetails(r *agentRecord) map[string]any {
	a.mgr.mu.Lock()
	id, typ, desc, status, errText := r.ID, r.Type, r.Description, r.Status, r.Error
	uses, tokens := r.ToolUses, r.Tokens
	start, end := r.StartedAt, r.CompletedAt
	a.mgr.mu.Unlock()
	dur := end.Sub(start).Milliseconds()
	if end.IsZero() {
		dur = time.Since(start).Milliseconds()
	}
	d := map[string]any{
		"displayName": displayName(a, typ), "description": desc, "subagentType": typ,
		"toolUses": uses, "tokens": formatTokens(tokens), "durationMs": dur, "status": status,
		"agentId": id, "id": id,
	}
	if errText != "" {
		d["error"] = errText
	}
	return d
}
