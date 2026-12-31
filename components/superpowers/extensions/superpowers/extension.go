// Package superpowers is a Go port of obra/superpowers' Pi extension
// (.pi/extensions/superpowers.ts, release v7.1.0): it injects the using-superpowers bootstrap as a user
// message into every model request of a session, and again after each compaction.
package superpowers

import (
	"sync/atomic"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Extension returns the bootstrap extension.
func Extension() *sdk.Extension {
	e := sdk.New("superpowers")

	// let injectBootstrap = true; let bootstrapTimestamp = Date.now(): one flag and one timestamp per
	// loaded extension. The timestamp stays the same across requests of a session and refreshes on
	// session_start and session_compact, so the injected message does not invalidate the prompt cache.
	var injectBootstrap atomic.Bool
	injectBootstrap.Store(true)
	var bootstrapTimestamp atomic.Int64
	bootstrapTimestamp.Store(time.Now().UnixMilli())

	// pi.on("session_start" | "session_compact", ...): inject again and refresh the timestamp.
	e.OnEvent(sdk.EventSessionStart, func(_ sdk.Context, _ map[string]any) (any, error) {
		injectBootstrap.Store(true)
		bootstrapTimestamp.Store(time.Now().UnixMilli())
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompact, func(_ sdk.Context, _ map[string]any) (any, error) {
		injectBootstrap.Store(true)
		bootstrapTimestamp.Store(time.Now().UnixMilli())
		return nil, nil
	})

	// Messages returned from a context handler are sent to the provider but never written to session
	// history, so the bootstrap has to be injected into every provider request, on every prompt, for the
	// whole session.
	e.OnEvent(sdk.EventContext, func(_ sdk.Context, data map[string]any) (any, error) {
		if !injectBootstrap.Load() {
			return nil, nil
		}
		messages, _ := data["messages"].([]any)
		out := withBootstrap(messages, bootstrapTimestamp.Load())
		if out == nil {
			return nil, nil
		}
		return map[string]any{"messages": out}, nil
	})
	return e
}

// withBootstrap is the original's context handler once the flag is known to be set: the messages with the bootstrap
// inserted after the leading compaction summaries, or nil when a message already holds it or there is no bootstrap.
func withBootstrap(messages []any, timestamp int64) []any {
	for _, message := range messages {
		if messageContainsBootstrap(message) {
			return nil
		}
	}
	bootstrap := bootstrapContent()
	if bootstrap == "" {
		return nil
	}
	bootstrapMessage := map[string]any{
		"role":      "user",
		"content":   []any{map[string]any{"type": "text", "text": bootstrap}},
		"timestamp": timestamp,
	}
	insertAt := firstNonCompactionSummaryIndex(messages)
	out := make([]any, 0, len(messages)+1)
	out = append(out, messages[:insertAt]...)
	out = append(out, bootstrapMessage)
	out = append(out, messages[insertAt:]...)
	return out
}
