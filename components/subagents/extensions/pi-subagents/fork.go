package pi_subagents

// `context: "fork"`: the original's createForkContextResolver (src/shared/fork-context.ts) over PiG's
// SessionManager.createBranchedSession — the parent's transcript up to its current leaf becomes a new session file in
// the run's session directory, and the child continues that branch. The branch is opened on a separate manager over
// the parent's file, never on the live one, so the parent's active log stays where the user left it (the original
// opens the source the same way). The error texts are the original's, wrapped exactly where it wraps them.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// forkParentSession creates the branched session for one `context: "fork"` launch and returns the branch's session
// id, which pins the child instead of a fresh id. childDir is the run's session directory (childSessionDirFor).
func forkParentSession(ctx sdk.Context, childDir string) (string, error) {
	file, err := ctx.GetSessionFile()
	if err != nil || file == nil || *file == "" {
		return "", errors.New("Forked subagent context requires a persisted parent session.")
	}
	if childDir == "" {
		// the port pins a child's session only where the parent's own session gave it a directory; without one there
		// is nowhere for a branch to live that the child would continue
		return "", errors.New("Forked subagent context requires a persisted parent session.")
	}
	// the wrapped region: everything below the two precondition checks is the original's resolveFork
	wrap := func(cause error) error {
		return fmt.Errorf("Failed to create forked subagent session: %s", cause.Error())
	}
	if _, statErr := os.Stat(*file); statErr != nil {
		return "", wrap(fmt.Errorf("Parent session file does not exist: %s. Pi has not persisted enough history to fork yet.", *file))
	}
	opened, err := sdk.SessionManagerOpen(ctx, *file, &childDir, nil)
	if err != nil {
		return "", wrap(err)
	}
	leaf, err := opened.GetLeafID()
	if err != nil {
		return "", wrap(err)
	}
	if leaf == nil || *leaf == "" {
		return "", errors.New("Forked subagent context requires a current leaf to fork from.")
	}
	branch, err := opened.CreateBranchedSession(*leaf)
	if err != nil {
		return "", wrap(err)
	}
	if branch == nil || *branch == "" {
		return "", wrap(errors.New("Session manager did not return a forked session file."))
	}
	if _, statErr := os.Stat(*branch); statErr != nil {
		// the manager kept the branch in memory: rebuild the file from its header and entries, as the original's
		// fallback write does
		header, err := opened.GetHeader()
		if err != nil {
			return "", wrap(err)
		}
		entries, err := opened.GetEntries()
		if err != nil {
			return "", wrap(err)
		}
		if header == nil {
			return "", wrap(errors.New("Session manager returned a forked session file that does not exist and cannot be persisted by fallback: " + *branch))
		}
		sanitizeUnsafeThinkingBlocks(entries, false)
		entries, _ = dropUnansweredTrailingToolCalls(entries)
		var b strings.Builder
		writeLine(&b, header)
		for _, e := range entries {
			writeLine(&b, e)
		}
		if err := os.MkdirAll(childDir, 0o755); err != nil {
			return "", wrap(err)
		}
		if err := os.WriteFile(*branch, []byte(b.String()), 0o644); err != nil {
			return "", wrap(err)
		}
	} else if err := rewriteForkSanitized(*branch); err != nil {
		return "", wrap(err)
	}
	id, err := opened.GetSessionID()
	if err != nil || id == "" {
		// the branch's id is the file's own: <prefix>_<id>.jsonl in the run's session directory
		base := strings.TrimSuffix(*branch, ".jsonl")
		if i := strings.LastIndex(base, "_"); i >= 0 && i+1 < len(base) {
			return base[i+1:], nil
		}
		return "", wrap(errors.New("Session manager did not return a forked session file."))
	}
	return id, nil
}

// rewriteForkSanitized drops the unsafe thinking blocks and unanswered trailing tool calls a branch may not carry
// from the written file (the original reads the created file back, sanitizes, and rewrites it only when something
// changed).
func rewriteForkSanitized(path string) error {
	entries, changed, err := readForkEntries(path)
	if err != nil {
		return err
	}
	entries, dropped := dropUnansweredTrailingToolCalls(entries)
	if !changed && !dropped {
		return nil
	}
	var b strings.Builder
	for _, e := range entries {
		writeLine(&b, e)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// readForkEntries parses a session file's JSONL and reports whether sanitizeUnsafeThinkingBlocks changed anything.
func readForkEntries(path string) ([]map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var entries []map[string]any
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, false, fmt.Errorf("Unable to inspect forked session %s: invalid JSONL on line %d: %v", path, i+1, err)
		}
		if entry == nil {
			return nil, false, fmt.Errorf("Unable to inspect forked session %s: invalid JSONL on line %d: not a JSON object", path, i+1)
		}
		entries = append(entries, entry)
	}
	changed := sanitizeUnsafeThinkingBlocks(entries, false)
	return entries, changed, nil
}

// writeLine appends one JSONL entry.
func writeLine(b *strings.Builder, entry map[string]any) {
	if line, err := json.Marshal(entry); err == nil {
		b.Write(line)
		b.WriteByte('\n')
	}
}

// dropUnansweredTrailingToolCalls ends a fork at its last fully answered assistant message: the parent's leaf is
// normally its in-flight `subagent` tool call, so a fork can inherit an assistant message whose tool calls have no
// results (fork-context.ts: dropUnansweredTrailingToolCalls). Notices, labels and usage entries between the message
// and its results chain from it, so they go with it.
func dropUnansweredTrailingToolCalls(entries []map[string]any) ([]map[string]any, bool) {
	dropped := false
	for len(entries) > 0 {
		answered := map[string]bool{}
		droppedHere := false
		for index := len(entries) - 1; index >= 0; index-- {
			entry := entries[index]
			if entry["type"] != "message" {
				continue
			}
			message, _ := entry["message"].(map[string]any)
			role, _ := message["role"].(string)
			if role == "toolResult" {
				if id, ok := message["toolCallId"].(string); ok && id != "" {
					answered[id] = true
				}
				continue
			}
			if role != "assistant" {
				return entries, dropped
			}
			content, ok := message["content"].([]any)
			if !ok {
				return entries, dropped
			}
			var callIDs []string
			for _, raw := range content {
				block, ok := raw.(map[string]any)
				if !ok || block["type"] != "toolCall" {
					continue
				}
				if id, ok := block["id"].(string); ok {
					callIDs = append(callIDs, id)
				}
			}
			allAnswered := true
			for _, id := range callIDs {
				if !answered[id] {
					allAnswered = false
					break
				}
			}
			if allAnswered {
				return entries, dropped
			}
			entries = entries[:index]
			dropped, droppedHere = true, true
			break
		}
		if !droppedHere {
			return entries, dropped
		}
	}
	return entries, dropped
}

// sanitizeUnsafeThinkingBlocks is the original's: a verbatim fork (no pruning) keeps signed Anthropic thinking, whose
// signature is bound to its content and lets the child reuse the parent's prompt cache; raw redacted_thinking blocks
// are still dropped, and a context_edit replacement (whose content changed) drops signed and redacted blocks too. A
// pruned fork (rewritten) drops every signed or redacted Anthropic thinking block. It reports whether any entry changed.
func sanitizeUnsafeThinkingBlocks(entries []map[string]any, rewritten bool) bool {
	byID := map[string]map[string]any{}
	for _, e := range entries {
		if id, ok := e["id"].(string); ok && id != "" {
			byID[id] = e
		}
	}
	changed := false
	for _, entry := range entries {
		isContextEdit := entry["type"] == "context_edit"
		verbatim := !rewritten && !isContextEdit
		var target map[string]any
		if isContextEdit {
			if tid, ok := entry["targetId"].(string); ok && tid != "" {
				target = byID[tid]
			}
		} else {
			target = entry
		}
		var targetMessage map[string]any
		if target != nil {
			targetMessage, _ = target["message"].(map[string]any)
		}
		var owner map[string]any
		if isContextEdit {
			owner, _ = entry["replacement"].(map[string]any)
		} else {
			owner = targetMessage
		}
		if targetMessage == nil || targetMessage["role"] != "assistant" || owner == nil {
			continue
		}
		content, ok := owner["content"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(content))
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if ok && unsafeThinkingBlock(targetMessage, block, verbatim) {
				changed = true
				continue
			}
			kept = append(kept, raw)
		}
		if len(kept) != len(content) {
			owner["content"] = kept
		}
	}
	return changed
}

// unsafeThinkingBlock is the original's isUnsafeAnthropicThinkingBlock: a verbatim message drops only raw
// redacted_thinking blocks; a rewritten message (a context edit, or a pruned fork) also drops signed thinking.
func unsafeThinkingBlock(message, block map[string]any, verbatim bool) bool {
	if message == nil || block == nil {
		return false
	}
	if verbatim {
		return block["type"] == "redacted_thinking"
	}
	provider, _ := message["provider"].(string)
	api, _ := message["api"].(string)
	model, _ := message["model"].(string)
	isAnthropic := strings.EqualFold(provider, "anthropic") || strings.EqualFold(api, "anthropic-messages") ||
		strings.HasPrefix(strings.ToLower(model), "anthropic/")
	blockType, _ := block["type"].(string)
	if blockType == "redacted_thinking" {
		return true
	}
	if blockType != "thinking" || !isAnthropic {
		return false
	}
	signature, ok := block["thinkingSignature"].(string)
	if !ok {
		signature, _ = block["signature"].(string)
	}
	redacted, _ := block["redacted"].(bool)
	return redacted || signature != ""
}
