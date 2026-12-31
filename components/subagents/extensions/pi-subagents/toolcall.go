package pi_subagents

import (
	"bytes"
	"encoding/json"
	"strings"
)

// toolArg is one field of a written tool call, in the order the original's toolCall() writes them.
type toolArg struct {
	key   string
	value any
}

// bareArg marks a field the model fills in itself: the original prints `{message}`, no value.
type bareField struct{}

// toolCall is the original's shared/tool-call.ts formatting: `subagent_status({id:"a1b2c3d4"})`.
func formatToolCall(name string, args ...toolArg) string {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if _, bare := arg.value.(bareField); bare {
			parts = append(parts, arg.key)
			continue
		}
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(arg.value)
		parts = append(parts, arg.key+":"+strings.TrimSuffix(buffer.String(), "\n"))
	}
	return name + "({" + strings.Join(parts, ", ") + "})"
}
