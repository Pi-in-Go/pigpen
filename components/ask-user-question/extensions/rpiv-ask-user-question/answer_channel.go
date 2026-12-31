package ask_user_question

import (
	"fmt"
	"sync"
)

// Inbound `rpiv:ask-user:answer` channel. One questionnaire is open from the moment its prompt event is
// emitted until execute closes it; both the dialog and the event go through settle so the first wins.
// upstream: answer-channel.ts.

// openQuestionnaire is one questionnaire an inbound answer may resolve. host is "tui" or "rpc".
type openQuestionnaire struct {
	toolCallId string
	questions  []question
	host       string

	mu      sync.Mutex
	result  *questionnaireResult
	deliver func(questionnaireResult)
	// early receives an answer accepted while no dialog has taken it, waking the mount race.
	early chan questionnaireResult
}

func newOpenQuestionnaire(toolCallId string, questions []question, host string) *openQuestionnaire {
	return &openQuestionnaire{toolCallId: toolCallId, questions: questions, host: host, early: make(chan questionnaireResult, 1)}
}

func (o *openQuestionnaire) settledResult() *questionnaireResult {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.result == nil {
		return nil
	}
	r := *o.result
	return &r
}

func (o *openQuestionnaire) attach(deliver func(questionnaireResult)) {
	o.mu.Lock()
	o.deliver = deliver
	r := o.result
	o.mu.Unlock()
	if r != nil {
		deliver(*r)
	}
}

// settle applies the first answer; later ones return false.
func (o *openQuestionnaire) settle(result questionnaireResult) bool {
	o.mu.Lock()
	if o.result != nil {
		o.mu.Unlock()
		return false
	}
	o.result = &result
	deliver := o.deliver
	o.mu.Unlock()
	select {
	case o.early <- result:
	default:
	}
	if deliver != nil {
		deliver(result)
	}
	return true
}

type answerChannel struct {
	mu   sync.Mutex
	open map[string]*openQuestionnaire
}

func newAnswerChannel() *answerChannel {
	return &answerChannel{open: map[string]*openQuestionnaire{}}
}

func (c *answerChannel) openQuestionnaire(toolCallId string, typed questionParams, host string) *openQuestionnaire {
	o := newOpenQuestionnaire(toolCallId, typed.Questions, host)
	c.mu.Lock()
	c.open[toolCallId] = o
	c.mu.Unlock()
	return o
}

func (c *answerChannel) closeQuestionnaire(o *openQuestionnaire) {
	if o == nil {
		return
	}
	c.mu.Lock()
	if c.open[o.toolCallId] == o {
		delete(c.open, o.toolCallId)
	}
	c.mu.Unlock()
}

// handle is the listener for rpiv:ask-user:answer; emit sends the verdict on rpiv:ask-user:answer-result.
func (c *answerChannel) handle(data any, emit func(channel string, payload any)) {
	payload, isRecord := data.(map[string]any)
	requestId, hasRequestId := "", false
	toolCallId, hasToolCallId := "", false
	if isRecord {
		if v, exists := payload["requestId"]; exists {
			if s, ok := v.(string); ok {
				requestId, hasRequestId = s, true
			}
		}
		if s, ok := payload["toolCallId"].(string); ok {
			toolCallId, hasToolCallId = s, true
		}
	}
	reply := func(code, reason string) {
		verdict := map[string]any{"ok": code == ""}
		if code != "" {
			verdict["code"] = code
			verdict["reason"] = reason
		}
		if hasRequestId {
			verdict["requestId"] = requestId
		}
		if hasToolCallId {
			verdict["toolCallId"] = toolCallId
		}
		emit(answerResultEvent, verdict)
	}

	if !isRecord {
		reply(rejectInvalidPayload, "payload must be an object")
		return
	}
	if v, exists := payload["requestId"]; exists {
		if _, ok := v.(string); !ok {
			reply(rejectInvalidPayload, "requestId must be a string")
			return
		}
	}
	if !hasToolCallId {
		reply(rejectInvalidPayload, "toolCallId must be a string")
		return
	}
	c.mu.Lock()
	target := c.open[toolCallId]
	c.mu.Unlock()
	if target == nil || target.settledResult() != nil {
		reply(rejectNotFound, fmt.Sprintf("no open questionnaire for tool call %s", toolCallId))
		return
	}
	if target.host == "rpc" {
		reply(rejectUnsupportedHost, "this host shows the questions in its own dialogs")
		return
	}
	result, rejection := resolveExternalAnswer(target.questions, payload)
	if rejection != nil {
		reply(rejection.Code, rejection.Reason)
		return
	}
	if !target.settle(result) {
		reply(rejectNotFound, fmt.Sprintf("tool call %s is already answered", toolCallId))
		return
	}
	reply("", "")
}
