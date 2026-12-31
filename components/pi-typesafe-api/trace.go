package pitypesafe

import (
	"strings"

	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
)

// Trace carries OpenRouter's trace keys for one request, forwarded to the observability destinations
// configured in its Broadcast settings. Sent only to the openrouter backend, in the request body's trace.
type Trace struct {
	// TraceID is the trace the request belongs to, sent as trace_id.
	TraceID string
	// TraceName is the trace's display name, sent as trace_name.
	TraceName string
	// SpanName is the span the request runs in, sent as span_name.
	SpanName string
	// GenerationName is the request's own name in the trace, sent as generation_name.
	GenerationName string
	// ParentSpanID is the span the request is nested under, sent as parent_span_id.
	ParentSpanID string
}

// EvaluationOptions are per-evaluation options: the session and trace OpenRouter logs, validated on every
// backend and sent only to openrouter. Cancellation travels through the context.
type EvaluationOptions struct {
	// SessionID groups related requests in OpenRouter's logs and Broadcast; at most 256 characters.
	SessionID string
	// Trace is OpenRouter's trace keys for this request.
	Trace *Trace
}

const traceMaxLength = 256

const (
	sessionMessage = "sessionId must be a nonempty string of at most 256 characters."
	traceMessage   = "trace must be an object with only traceId, traceName, spanName, generationName, and parentSpanId."
)

type traceField struct {
	goName  string
	wire    string
	value   string
	present bool
}

func validTraceText(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= traceMaxLength
}

// traceFields builds the body fields for a request's SessionID and Trace: session_id, and trace with each
// field in OpenRouter's snake_case name. A field left out, or a trace with no fields, adds nothing. Messages
// never quote a caller value, because an id can name a user or carry submitted content.
func traceFields(sessionID string, trace *Trace) (map[string]any, error) {
	if sessionID != "" && !validTraceText(sessionID) {
		return nil, newError(CodeValidation, sessionMessage)
	}
	out := map[string]any{}
	if sessionID != "" {
		out["session_id"] = sessionID
	}
	if trace != nil {
		fields := []traceField{
			{"traceId", "trace_id", trace.TraceID, trace.TraceID != ""},
			{"traceName", "trace_name", trace.TraceName, trace.TraceName != ""},
			{"spanName", "span_name", trace.SpanName, trace.SpanName != ""},
			{"generationName", "generation_name", trace.GenerationName, trace.GenerationName != ""},
			{"parentSpanId", "parent_span_id", trace.ParentSpanID, trace.ParentSpanID != ""},
		}
		sent := map[string]any{}
		for _, f := range fields {
			if !f.present {
				continue
			}
			if !validTraceText(f.value) {
				return nil, errorf(CodeValidation, "Trace %s must be a nonempty string of at most %d characters.", f.goName, traceMaxLength)
			}
			sent[f.wire] = f.value
		}
		if len(sent) > 0 {
			out["trace"] = sent
		}
	}
	return out, nil
}

// withRequestExtras returns a typed request carrying the OpenRouter session and trace fields.
func withRequestExtras(req typesafe.SystemOneRequest, extras map[string]any) typesafe.SystemOneRequest {
	if len(extras) == 0 {
		return req
	}
	if req.Extra == nil {
		req.Extra = map[string]any{}
	}
	for k, v := range extras {
		req.Extra[k] = v
	}
	return req
}
