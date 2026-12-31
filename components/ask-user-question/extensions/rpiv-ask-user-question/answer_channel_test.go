package ask_user_question

import (
	"testing"
)

type verdict struct {
	channel string
	payload map[string]any
}

func collectVerdicts(ch *answerChannel, data any) []verdict {
	var out []verdict
	ch.handle(data, func(channel string, payload any) {
		m, _ := payload.(map[string]any)
		out = append(out, verdict{channel, m})
	})
	return out
}

func TestAnswerChannel(t *testing.T) {
	singleQ := qn("Which?", "Pick", two()...)
	openChannel := func(host string) (*answerChannel, *openQuestionnaire) {
		ch := newAnswerChannel()
		o := ch.openQuestionnaire("call-1", params(singleQ), host)
		return ch, o
	}

	t.Run("answers an open questionnaire and emits one ok verdict", func(t *testing.T) {
		ch, o := openChannel("tui")
		vs := collectVerdicts(ch, map[string]any{
			"toolCallId": "call-1", "requestId": "r1",
			"answers": []any{map[string]any{"questionIndex": 0.0, "optionIndexes": []any{1.0}}},
		})
		eq(t, len(vs), 1, "verdicts")
		eq(t, vs[0].channel, answerResultEvent, "channel")
		eq(t, vs[0].payload["ok"], true, "ok")
		eq(t, vs[0].payload["requestId"], "r1", "requestId")
		eq(t, vs[0].payload["toolCallId"], "call-1", "toolCallId")
		r := o.settledResult()
		if r == nil || len(r.Answers) != 1 || *r.Answers[0].Answer != "B" || r.Answers[0].Kind != "option" {
			t.Fatalf("result = %#v", r)
		}
		ch.closeQuestionnaire(o)
		eq(t, o.settledResult() != nil, true, "settled")
	})

	t.Run("strict validation rejects bad payloads and leaves the questionnaire open", func(t *testing.T) {
		cases := []struct {
			name string
			data any
			code string
		}{
			{"non-object", "x", rejectInvalidPayload},
			{"requestId type", map[string]any{"requestId": 1.0, "toolCallId": "call-1"}, rejectInvalidPayload},
			{"toolCallId missing", map[string]any{}, rejectInvalidPayload},
			{"cancel type", map[string]any{"toolCallId": "call-1", "cancel": "yes"}, rejectInvalidPayload},
			{"globalNote type", map[string]any{"toolCallId": "call-1", "globalNote": 1.0}, rejectInvalidPayload},
			{"cancel with answers", map[string]any{"toolCallId": "call-1", "cancel": true, "answers": []any{map[string]any{"questionIndex": 0.0, "text": "x"}}}, rejectInvalidPayload},
			{"missing answers", map[string]any{"toolCallId": "call-1"}, rejectInvalidPayload},
			{"answer not object", map[string]any{"toolCallId": "call-1", "answers": []any{"x"}}, rejectInvalidPayload},
			{"index type", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": "0"}}}, rejectInvalidPayload},
			{"index out of range", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 1.0, "text": "x"}}}, rejectInvalidAnswer},
			{"missing question", map[string]any{"toolCallId": "call-1", "answers": []any{}}, rejectInvalidAnswer},
			{"duplicate question", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 0.0, "text": "a"}, map[string]any{"questionIndex": 0.0, "text": "b"}}}, rejectInvalidAnswer},
			{"blank text", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 0.0, "text": "  "}}}, rejectInvalidAnswer},
			{"neither option nor text", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 0.0}}}, rejectInvalidAnswer},
			{"option index out of range", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 0.0, "optionIndexes": []any{9.0}}}}, rejectInvalidAnswer},
			{"single-select both", map[string]any{"toolCallId": "call-1", "answers": []any{map[string]any{"questionIndex": 0.0, "optionIndexes": []any{0.0}, "text": "x"}}}, rejectInvalidAnswer},
		}
		for _, c := range cases {
			ch, o := openChannel("tui")
			vs := collectVerdicts(ch, c.data)
			if len(vs) != 1 || vs[0].payload["ok"] != false || vs[0].payload["code"] != c.code {
				t.Fatalf("%s: verdicts %#v", c.name, vs)
			}
			eq(t, o.settledResult() == nil, true, c.name+": still open")
		}
	})

	t.Run("not found, already answered, and rpc unsupported", func(t *testing.T) {
		ch := newAnswerChannel()
		vs := collectVerdicts(ch, map[string]any{"toolCallId": "nope", "answers": []any{}})
		eq(t, vs[0].payload["code"], rejectNotFound, "unknown")
		_, o := openChannel("rpc")
		ch.mu.Lock()
		ch.open["call-1"] = o
		ch.mu.Unlock()
		vs = collectVerdicts(ch, map[string]any{"toolCallId": "call-1", "answers": []any{}})
		eq(t, vs[0].payload["code"], rejectUnsupportedHost, "rpc")
		ch2, o2 := openChannel("tui")
		first := collectVerdicts(ch2, map[string]any{"toolCallId": "call-1", "cancel": true})
		eq(t, first[0].payload["ok"], true, "cancel")
		second := collectVerdicts(ch2, map[string]any{"toolCallId": "call-1", "cancel": true})
		eq(t, second[0].payload["code"], rejectNotFound, "already answered")
		eq(t, o2.settledResult().Cancelled, true, "cancelled")
	})

	t.Run("resolves multi-select with selected labels and custom text, notes trimmed", func(t *testing.T) {
		ch := newAnswerChannel()
		mq := multi(qn("Pick?", "Colors", opt("red", "r"), opt("blue", "b"), opt("green", "g")))
		o := ch.openQuestionnaire("m", params(mq), "tui")
		vs := collectVerdicts(ch, map[string]any{
			"toolCallId": "m", "globalNote": "  overall  ",
			"answers": []any{map[string]any{
				"questionIndex": 0.0, "optionIndexes": []any{2.0, 0.0},
				"text": "custom", "notes": "  my note  ",
			}},
		})
		eq(t, vs[0].payload["ok"], true, "ok")
		r := o.settledResult()
		eq(t, r.GlobalNote, "overall", "globalNote")
		eq(t, r.Answers[0].Kind, "multi", "kind")
		eq(t, r.Answers[0].Selected, []string{"red", "green"}, "selected in authored order")
		eq(t, *r.Answers[0].Answer, "custom", "answer")
		eq(t, r.Answers[0].Notes, "my note", "notes")
	})
}
