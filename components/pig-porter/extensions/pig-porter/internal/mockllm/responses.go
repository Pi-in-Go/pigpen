package mockllm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type responsesRequest struct {
	Model        string          `json:"model"`
	Stream       bool            `json:"stream"`
	Instructions string          `json:"instructions"`
	Input        json.RawMessage `json:"input"`
	Tools        []responsesTool `json:"tools"`
}

type responsesTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Function    *struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type responsesInputItem struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	Content any    `json:"content"`
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Output  any    `json:"output"`
	IsError bool   `json:"is_error"`
}

func parseResponsesMeta(raw []byte) (parsedMeta, error) {
	var req responsesRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return parsedMeta{}, err
		}
	}

	toolNames := make([]string, 0, len(req.Tools))
	tools := make([]RecordedTool, 0, len(req.Tools))
	for _, t := range req.Tools {
		rt := RecordedTool{
			Type:        t.Type,
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Parameters,
		}
		if t.Function != nil {
			if t.Function.Name != "" {
				rt.Name = t.Function.Name
			}
			if t.Function.Description != "" {
				rt.Description = t.Function.Description
			}
			if len(t.Function.Parameters) > 0 {
				rt.Parameters = t.Function.Parameters
			}
		}
		if rt.Name == "" && rt.Type != "" {
			rt.Name = rt.Type
		}
		if rt.Name != "" {
			toolNames = append(toolNames, rt.Name)
			tools = append(tools, rt)
		}
	}

	var sysParts []string
	if strings.TrimSpace(req.Instructions) != "" {
		sysParts = append(sysParts, req.Instructions)
	}
	var userTexts []string
	var lastUser string
	var msgCount int
	var toolResults []RecordedToolResult

	trimmedInput := strings.TrimSpace(string(req.Input))
	if trimmedInput != "" && trimmedInput != "null" {
		if strings.HasPrefix(trimmedInput, "\"") {
			var s string
			if err := json.Unmarshal(req.Input, &s); err == nil {
				msgCount = 1
				userTexts = append(userTexts, s)
				lastUser = s
			}
		} else if strings.HasPrefix(trimmedInput, "[") {
			var items []responsesInputItem
			if err := json.Unmarshal(req.Input, &items); err == nil {
				msgCount = len(items)
				callIDToName := make(map[string]string)
				for _, it := range items {
					switch it.Type {
					case "function_call", "custom_tool_call":
						if it.CallID != "" && it.Name != "" {
							callIDToName[it.CallID] = it.Name
						}
					}
				}
				for _, it := range items {
					switch it.Type {
					case "function_call_output", "custom_tool_call_output":
						toolResults = append(toolResults, RecordedToolResult{
							CallID:  it.CallID,
							Tool:    callIDToName[it.CallID],
							Content: extractContentText(it.Output),
							IsError: it.IsError,
						})
					case "message", "":
						txt := extractContentText(it.Content)
						switch it.Role {
						case "system", "developer":
							if txt != "" {
								sysParts = append(sysParts, txt)
							}
						case "user":
							userTexts = append(userTexts, txt)
							lastUser = txt
						}
					}
				}
				if lastUser == "" && len(items) > 0 {
					last := items[len(items)-1]
					if last.Content != nil {
						lastUser = extractContentText(last.Content)
					} else if last.Output != nil {
						lastUser = extractContentText(last.Output)
					}
				}
			}
		}
	}

	return parsedMeta{
		model:         req.Model,
		stream:        req.Stream,
		toolNames:     toolNames,
		tools:         tools,
		toolResults:   toolResults,
		systemPrompt:  strings.Join(sysParts, "\n\n"),
		userTexts:     userTexts,
		lastUserText:  lastUser,
		messagesCount: msgCount,
	}, nil
}

func (s *Server) handleOpenAIResponses(w http.ResponseWriter, r *http.Request, rawBytes []byte) {
	meta, err := parseResponsesMeta(rawBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": fmt.Sprintf("invalid json: %v", err)},
		})
		return
	}

	routed, done := s.routeAndBegin(r.URL.Path, string(rawBytes), meta)
	defer done()

	applyTurnDelay(r.Context(), routed.turn.DelayMs)

	if routed.turn.StatusCode >= 400 {
		writeInjectedError(w, routed.turn.StatusCode, routed.turn.ErrorBody)
		return
	}

	respID := fmt.Sprintf("resp_%s_%d", routed.role, routed.turnSeq)
	if meta.stream {
		writeResponsesSSE(w, respID, routed)
		return
	}
	writeResponsesJSON(w, respID, routed)
}

func buildResponsesOutputItems(routed routedTurn) []map[string]any {
	items := make([]map[string]any, 0, 1+len(routed.turn.ToolCalls))
	if routed.turn.Text != "" || len(routed.turn.ToolCalls) == 0 {
		msgID := fmt.Sprintf("msg_%s_%d", routed.role, routed.turnSeq)
		items = append(items, map[string]any{
			"id":     msgID,
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []map[string]any{
				{
					"type":        "output_text",
					"text":        routed.turn.Text,
					"annotations": []any{},
				},
			},
		})
	}
	for i, tc := range routed.turn.ToolCalls {
		fcID := fmt.Sprintf("fc_%s_%d_%d", routed.role, routed.turnSeq, i)
		items = append(items, map[string]any{
			"id":        fcID,
			"type":      "function_call",
			"status":    "completed",
			"call_id":   tc.ID,
			"name":      tc.Name,
			"arguments": marshalArgsJSON(tc.Arguments),
		})
	}
	return items
}

func writeResponsesJSON(w http.ResponseWriter, respID string, routed routedTurn) {
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         respID,
		"object":     "response",
		"created_at": 1,
		"status":     "completed",
		"model":      routed.model,
		"output":     buildResponsesOutputItems(routed),
		"usage": map[string]any{
			"input_tokens":  64,
			"output_tokens": 16,
			"total_tokens":  80,
		},
	})
}

func writeResponsesSSE(w http.ResponseWriter, respID string, routed routedTurn) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)

	emit := func(eventName string, payload map[string]any) bool {
		raw, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, raw); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	if !emit("response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":         respID,
			"object":     "response",
			"created_at": 1,
			"status":     "in_progress",
			"model":      routed.model,
			"output":     []any{},
		},
	}) {
		return
	}

	outputItems := make([]map[string]any, 0, 1+len(routed.turn.ToolCalls))
	outIdx := 0

	if routed.turn.Text != "" || len(routed.turn.ToolCalls) == 0 {
		msgID := fmt.Sprintf("msg_%s_%d", routed.role, routed.turnSeq)
		if !emit("response.output_item.added", map[string]any{
			"type":         "response.output_item.added",
			"output_index": outIdx,
			"item": map[string]any{
				"id":      msgID,
				"type":    "message",
				"status":  "in_progress",
				"role":    "assistant",
				"content": []any{},
			},
		}) {
			return
		}
		if !emit("response.output_text.delta", map[string]any{
			"type":          "response.output_text.delta",
			"item_id":       msgID,
			"output_index":  outIdx,
			"content_index": 0,
			"delta":         routed.turn.Text,
		}) {
			return
		}
		if !emit("response.output_text.done", map[string]any{
			"type":          "response.output_text.done",
			"item_id":       msgID,
			"output_index":  outIdx,
			"content_index": 0,
			"text":          routed.turn.Text,
		}) {
			return
		}
		completedMsg := map[string]any{
			"id":     msgID,
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []map[string]any{
				{
					"type":        "output_text",
					"text":        routed.turn.Text,
					"annotations": []any{},
				},
			},
		}
		if !emit("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": outIdx,
			"item":         completedMsg,
		}) {
			return
		}
		outputItems = append(outputItems, completedMsg)
		outIdx++
	}

	for i, tc := range routed.turn.ToolCalls {
		fcID := fmt.Sprintf("fc_%s_%d_%d", routed.role, routed.turnSeq, i)
		argsStr := marshalArgsJSON(tc.Arguments)
		if !emit("response.output_item.added", map[string]any{
			"type":         "response.output_item.added",
			"output_index": outIdx,
			"item": map[string]any{
				"id":        fcID,
				"type":      "function_call",
				"status":    "in_progress",
				"call_id":   tc.ID,
				"name":      tc.Name,
				"arguments": "",
			},
		}) {
			return
		}
		if !emit("response.function_call_arguments.delta", map[string]any{
			"type":         "response.function_call_arguments.delta",
			"item_id":      fcID,
			"output_index": outIdx,
			"delta":        argsStr,
		}) {
			return
		}
		if !emit("response.function_call_arguments.done", map[string]any{
			"type":         "response.function_call_arguments.done",
			"item_id":      fcID,
			"output_index": outIdx,
			"arguments":    argsStr,
		}) {
			return
		}
		completedFC := map[string]any{
			"id":        fcID,
			"type":      "function_call",
			"status":    "completed",
			"call_id":   tc.ID,
			"name":      tc.Name,
			"arguments": argsStr,
		}
		if !emit("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": outIdx,
			"item":         completedFC,
		}) {
			return
		}
		outputItems = append(outputItems, completedFC)
		outIdx++
	}

	_ = emit("response.completed", map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":         respID,
			"object":     "response",
			"created_at": 1,
			"status":     "completed",
			"model":      routed.model,
			"output":     outputItems,
			"usage": map[string]any{
				"input_tokens":  64,
				"output_tokens": 16,
				"total_tokens":  80,
			},
		},
	})
}
