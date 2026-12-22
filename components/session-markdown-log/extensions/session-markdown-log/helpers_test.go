package sessionmarkdownlog_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	sessionmarkdownlog "github.com/MichaelKinsy/pigpen/session-markdown-log"
)

type fakeSessionHost struct {
	mu        sync.Mutex
	sessionID string
	entries   []map[string]any
	nextSeq   int
}

func newFakeSessionHost(sessionID string) *fakeSessionHost {
	return &fakeSessionHost{sessionID: sessionID}
}

func (f *fakeSessionHost) onCall(method string, args map[string]any) (map[string]any, string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	switch method {
	case "getSessionID":
		return map[string]any{"sessionId": f.sessionID}, ""
	case "watchSessionLog":
		cursor, _ := args["cursor"].(float64)
		start := int(cursor)
		if start < 0 {
			start = 0
		}
		if start > len(f.entries) {
			start = len(f.entries)
		}
		leaf := ""
		if n := len(f.entries); n > 0 {
			leaf, _ = f.entries[n-1]["id"].(string)
		}
		return map[string]any{
			"entries":    f.entries[start:],
			"entryCount": len(f.entries),
			"hasMore":    false,
			"leafId":     leaf,
		}, ""
	}
	return nil, ""
}

func (f *fakeSessionHost) nextID() string {
	f.nextSeq++
	return fmt.Sprintf("e%d", f.nextSeq)
}

func (f *fakeSessionHost) appendAndPush(h *Host, entries ...map[string]any) {
	h.t.Helper()
	f.mu.Lock()
	parent := ""
	if n := len(f.entries); n > 0 {
		parent, _ = f.entries[n-1]["id"].(string)
	}
	appended := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		clone := make(map[string]any, len(e)+2)
		for k, v := range e {
			clone[k] = v
		}
		if _, hasID := clone["id"]; !hasID {
			clone["id"] = f.nextID()
		}
		if _, hasParent := clone["parentId"]; !hasParent && parent != "" {
			clone["parentId"] = parent
		}
		parent, _ = clone["id"].(string)
		f.entries = append(f.entries, clone)
		appended = append(appended, clone)
	}
	count := len(f.entries)
	leaf := parent
	sid := f.sessionID
	f.mu.Unlock()

	// Only push state_update if the extension has subscribed (has called watchSessionLog).
	// Pushing anyway is safe in SDK: sessionMirror ignores state_update session deltas
	// before subscribed is true, and watchSessionLog reads f.entries on first subscribe.
	payload, _ := json.Marshal(map[string]any{
		"sessionId":       sid,
		"leafId":          leaf,
		"entriesAppended": appended,
		"entryCount":      count,
	})
	h.write(map[string]any{
		"type": "notify",
		"notify": map[string]any{
			"method": "state_update",
			"args": map[string]any{
				"state": map[string]any{
					"session": json.RawMessage(payload),
				},
			},
		},
	})
}

// replaceBranch resets the fake host's entries (e.g., to simulate compaction)
// and notifies the extension via state_update with a mismatched entryCount.
func (f *fakeSessionHost) replaceBranch(h *Host, entries []map[string]any) {
	h.t.Helper()
	f.mu.Lock()
	f.entries = append([]map[string]any(nil), entries...)
	count := len(f.entries)
	leaf := ""
	if count > 0 {
		leaf, _ = f.entries[count-1]["id"].(string)
	}
	sid := f.sessionID
	f.mu.Unlock()

	// Send a different sessionId or force resync via entriesAppended covering the full branch.
	payload, _ := json.Marshal(map[string]any{
		"sessionId":       sid,
		"leafId":          leaf,
		"entriesAppended": entries,
		"entryCount":      count,
	})
	h.write(map[string]any{
		"type": "notify",
		"notify": map[string]any{
			"method": "state_update",
			"args": map[string]any{
				"state": map[string]any{
					"session": json.RawMessage(payload),
				},
			},
		},
	})
}

func userMsgEntry(text string) map[string]any {
	return map[string]any{
		"type": "message",
		"message": map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": text},
			},
		},
	}
}

func assistantMsgEntry(thinking, text string, toolCalls ...map[string]any) map[string]any {
	var blocks []any
	if thinking != "" {
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": thinking})
	}
	for _, tc := range toolCalls {
		blocks = append(blocks, tc)
	}
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	return map[string]any{
		"type": "message",
		"message": map[string]any{
			"role":    "assistant",
			"content": blocks,
		},
	}
}

func toolCallBlock(id, name string, args map[string]any) map[string]any {
	return map[string]any{
		"type":      "toolCall",
		"id":        id,
		"name":      name,
		"arguments": args,
	}
}

func toolResultMsgEntry(callID, toolName, text string, isError bool) map[string]any {
	return map[string]any{
		"type": "message",
		"message": map[string]any{
			"role":       "toolResult",
			"toolCallId": callID,
			"toolName":   toolName,
			"isError":    isError,
			"content": []any{
				map[string]any{"type": "text", "text": text},
			},
		},
	}
}

func startMdlogHost(t *testing.T, cwd string, fs *fakeSessionHost) *Host {
	t.Helper()
	return StartHost(t, sessionmarkdownlog.Extension(), HostOptions{
		Cwd:    cwd,
		OnCall: fs.onCall,
	})
}
