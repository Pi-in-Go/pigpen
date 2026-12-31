package rpiv_todo

import "encoding/json"

// prepareTodoArguments is the host's prepareArguments hook: undo a double-encoded tasks[] (or its items)
// before schema validation. Only a string at an array/object position is decoded, and only when it parses
// to the expected shape; anything else passes through untouched so validation reports the real problem.
// upstream: tool/normalize-params.ts.
func prepareTodoArguments(args map[string]any) (map[string]any, error) {
	if args == nil {
		return args, nil
	}
	raw, exists := args["tasks"]
	if !exists || raw == nil {
		return args, nil
	}
	tasks, changed := decodeArrayValue(raw)
	if tasks == nil {
		return args, nil
	}
	decoded := make([]any, len(tasks))
	for i, item := range tasks {
		if obj, ok := decodeObjectValue(item); ok {
			decoded[i] = obj
			changed = true
		} else {
			decoded[i] = item
		}
	}
	if !changed {
		return args, nil
	}
	out := make(map[string]any, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out["tasks"] = decoded
	return out, nil
}

// decodeArrayValue returns the array and whether it differs from the input (a JSON string was parsed).
func decodeArrayValue(v any) ([]any, bool) {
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

func decodeObjectValue(v any) (map[string]any, bool) {
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	var parsed any
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return nil, false
	}
	m, ok := parsed.(map[string]any)
	return m, ok
}
