package ask_user_question

import "encoding/json"

// prepareQuestionArguments is the host's prepareArguments hook: undo double-encoded tool arguments before
// schema validation. questions itself, its elements, options, and its elements may arrive as JSON strings;
// only strings at the expected array/object positions are decoded, and only when they parse to the right
// shape, so anything else stays for validation to report. upstream: tool/normalize-params.ts.
func prepareQuestionArguments(args map[string]any) (map[string]any, error) {
	if args == nil {
		return args, nil
	}
	rawQuestions, exists := args["questions"]
	if !exists || rawQuestions == nil {
		return args, nil
	}
	questions, changed := decodeJSONArray(rawQuestions)
	if questions == nil {
		return args, nil
	}
	decoded := make([]any, len(questions))
	for i, raw := range questions {
		q, itemChanged, ok := objectValue(raw)
		if !ok {
			decoded[i] = raw
			continue
		}
		if itemChanged {
			changed = true
		}
		qCopy := make(map[string]any, len(q)+1)
		for k, v := range q {
			qCopy[k] = v
		}
		if rawOptions, ok := q["options"]; ok {
			if options, arrayChanged := decodeJSONArray(rawOptions); options != nil {
				opts := make([]any, len(options))
				optionsChanged := arrayChanged
				for j, o := range options {
					if obj, objChanged, ok := objectValue(o); ok {
						opts[j] = obj
						if objChanged {
							optionsChanged = true
						}
					} else {
						opts[j] = o
					}
				}
				if optionsChanged {
					qCopy["options"] = opts
					changed = true
				}
			}
		}
		decoded[i] = qCopy
	}
	if !changed {
		return args, nil
	}
	out := make(map[string]any, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out["questions"] = decoded
	return out, nil
}

func decodeJSONArray(v any) ([]any, bool) {
	if s, ok := v.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(s), &parsed); err == nil {
			if arr, ok := parsed.([]any); ok {
				return arr, true
			}
		}
		return nil, false
	}
	if arr, ok := v.([]any); ok {
		return arr, false
	}
	return nil, false
}

// objectValue returns an object as-is, or decodes a JSON string holding one; changed is true when decoded.
func objectValue(v any) (map[string]any, bool, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, false, true
	}
	s, ok := v.(string)
	if !ok {
		return nil, false, false
	}
	var parsed any
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return nil, false, false
	}
	m, ok := parsed.(map[string]any)
	return m, ok, ok
}
