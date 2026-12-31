package ask_user_question

import (
	"fmt"

	"github.com/MichaelKinsy/pigpen/components/pitui/jsstring"
)

// The inbound `rpiv:ask-user:answer` payload is untrusted: resolve it strictly and all-or-nothing into the
// QuestionnaireResult the dialog would have produced. upstream: tool/external-answer.ts.

type answerRejection struct {
	Code   string
	Reason string
}

const (
	rejectNotFound        = "not_found"
	rejectInvalidPayload  = "invalid_payload"
	rejectInvalidAnswer   = "invalid_answer"
	rejectUnsupportedHost = "unsupported_host"
)

func reject(code, reason string) (questionnaireResult, *answerRejection) {
	return questionnaireResult{}, &answerRejection{Code: code, Reason: reason}
}

// noteOf trims a note as the TUI stores it and treats blank as absent.
func noteOf(v string) string { return jsstring.Trim(v) }

func asInteger(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		i := int(n)
		return i, float64(i) == n
	case int:
		return n, true
	case int64:
		return int(n), int64(int(n)) == n
	}
	return 0, false
}

func isObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// resolveExternalAnswer turns a payload into a result against the questions. upstream: resolveExternalAnswer.
func resolveExternalAnswer(questions []question, payload map[string]any) (questionnaireResult, *answerRejection) {
	if v, exists := payload["cancel"]; exists {
		if _, ok := v.(bool); !ok {
			return reject(rejectInvalidPayload, "cancel must be a boolean")
		}
	}
	if v, exists := payload["globalNote"]; exists {
		if _, ok := v.(string); !ok {
			return reject(rejectInvalidPayload, "globalNote must be a string")
		}
	}
	note := ""
	if s, ok := payload["globalNote"].(string); ok {
		note = noteOf(s)
	}

	if cancel, _ := payload["cancel"].(bool); cancel {
		if raw, exists := payload["answers"]; exists {
			arr, ok := raw.([]any)
			if !ok || len(arr) > 0 {
				return reject(rejectInvalidPayload, "cancel takes no answers")
			}
		}
		out := questionnaireResult{Answers: []questionAnswer{}, Cancelled: true}
		if note != "" {
			out.GlobalNote = note
		}
		return out, nil
	}

	rawAnswers, exists := payload["answers"]
	if !exists {
		return reject(rejectInvalidPayload, "answers must be an array")
	}
	answers, ok := rawAnswers.([]any)
	if !ok {
		return reject(rejectInvalidPayload, "answers must be an array")
	}
	byQuestion := map[int]map[string]any{}
	for _, raw := range answers {
		entry, ok := isObject(raw)
		if !ok {
			return reject(rejectInvalidPayload, "each answer must be an object")
		}
		rawIndex, ok := entry["questionIndex"]
		if !ok {
			return reject(rejectInvalidPayload, "questionIndex must be an integer")
		}
		i, ok := asInteger(rawIndex)
		if !ok {
			return reject(rejectInvalidPayload, "questionIndex must be an integer")
		}
		if i < 0 || i >= len(questions) {
			return reject(rejectInvalidAnswer, fmt.Sprintf("questionIndex %d out of range (0..%d)", i, len(questions)-1))
		}
		if _, dup := byQuestion[i]; dup {
			return reject(rejectInvalidAnswer, fmt.Sprintf("question %d answered twice", i))
		}
		byQuestion[i] = entry
	}
	resolved := make([]questionAnswer, 0, len(questions))
	for i := range questions {
		entry, ok := byQuestion[i]
		if !ok {
			return reject(rejectInvalidAnswer, fmt.Sprintf("no answer for question %d (\"%s\")", i, questions[i].Header))
		}
		answer, rej := resolveEntry(questions[i], i, entry)
		if rej != nil {
			return questionnaireResult{}, rej
		}
		resolved = append(resolved, answer)
	}
	out := questionnaireResult{Answers: resolved, Cancelled: false}
	if note != "" {
		out.GlobalNote = note
	}
	return out, nil
}

func resolveEntry(q question, i int, entry map[string]any) (questionAnswer, *answerRejection) {
	var picked []int
	if v, exists := entry["optionIndexes"]; exists {
		arr, ok := v.([]any)
		if !ok {
			return questionAnswer{}, &answerRejection{rejectInvalidPayload, fmt.Sprintf("question %d: optionIndexes must be an array of integers", i)}
		}
		for _, raw := range arr {
			n, ok := asInteger(raw)
			if !ok {
				return questionAnswer{}, &answerRejection{rejectInvalidPayload, fmt.Sprintf("question %d: optionIndexes must be an array of integers", i)}
			}
			picked = append(picked, n)
		}
	}
	var text *string
	if v, exists := entry["text"]; exists {
		s, ok := v.(string)
		if !ok {
			return questionAnswer{}, &answerRejection{rejectInvalidPayload, fmt.Sprintf("question %d: text must be a string", i)}
		}
		text = &s
	}
	notes := ""
	if v, exists := entry["notes"]; exists {
		s, ok := v.(string)
		if !ok {
			return questionAnswer{}, &answerRejection{rejectInvalidPayload, fmt.Sprintf("question %d: notes must be a string", i)}
		}
		notes = noteOf(s)
	}
	invalid := func(reason string) (questionAnswer, *answerRejection) {
		return questionAnswer{}, &answerRejection{rejectInvalidAnswer, fmt.Sprintf("question %d: %s", i, reason)}
	}
	for _, n := range picked {
		if n < 0 || n >= len(q.Options) {
			return invalid(fmt.Sprintf("option index %d out of range (0..%d)", n, len(q.Options)-1))
		}
	}
	seen := map[int]bool{}
	for _, n := range picked {
		if seen[n] {
			return invalid("option index repeated")
		}
		seen[n] = true
	}
	if text != nil && jsstring.Trim(*text) == "" {
		return invalid("text is blank")
	}
	if len(picked) == 0 && text == nil {
		return invalid("needs optionIndexes or text")
	}
	base := questionAnswer{QuestionIndex: i, Question: q.Question, Notes: notes}
	if q.MultiSelect {
		selected := []string{}
		for n, o := range q.Options {
			if seen[n] {
				selected = append(selected, o.Label)
			}
		}
		base.Kind = "multi"
		base.Selected = selected
		base.HasSelected = true
		base.Answer = text
		return base, nil
	}
	if len(picked) > 0 && text != nil {
		return invalid("single-select takes optionIndexes or text, not both")
	}
	if len(picked) > 1 {
		return invalid(fmt.Sprintf("single-select takes one option, got %d", len(picked)))
	}
	if text != nil {
		base.Kind = "custom"
		base.Answer = text
		return base, nil
	}
	option := q.Options[picked[0]]
	base.Kind = "option"
	label := option.Label
	base.Answer = &label
	if option.Preview != "" {
		base.Preview = option.Preview
	}
	return base, nil
}
