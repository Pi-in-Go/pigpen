package acp

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

const promptErrorFallback = "The agent could not complete the request. No error details were provided."

var authFailurePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b401\b|\bunauthorized\b|\bauthentication(?:_error|\s+(?:failed|required))\b`),
	regexp.MustCompile(`(?i)\b(?:invalid|incorrect|expired|missing|revoked)\s+(?:api[ _-]?key|(?:(?:authentication|access|refresh|auth)\s+)?token|credentials?)\b`),
	regexp.MustCompile(`(?i)\b(?:api[ _-]?key|token|credentials?)\s+(?:(?:is|has|was)\s+)?(?:invalid|incorrect|expired|missing|revoked|required|not (?:valid|found|configured|set|provided))\b`),
	regexp.MustCompile(`(?i)\bno\s+(?:api[ _-]?key|credentials?)\b`),
}

var providerJSONMessage = regexp.MustCompile(`(?s)^(?:(\d{3}):?\s+)?(\{.*\})$`)

func promptMessageOf(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return jsTrim(v)
	case error:
		return jsTrim(v.Error())
	case map[string]any:
		if s, ok := v["message"].(string); ok {
			return jsTrim(s)
		}
	}
	return ""
}

// IsPromptAuthFailure reports whether a provider message names missing or rejected credentials.
func IsPromptAuthFailure(message string) bool {
	for _, pattern := range authFailurePatterns {
		if pattern.MatchString(message) {
			return true
		}
	}
	return false
}

// ToPromptError turns a provider or RPC failure into an ACP RequestError, surfacing the provider's
// message (bounded) and classifying terminal authentication failures as AUTH_REQUIRED.
func ToPromptError(err error) *RequestError {
	var re *RequestError
	if errors.As(err, &re) {
		return re
	}
	message := promptMessageOf(err)
	if message == "" {
		message = promptErrorFallback
	}
	if m := providerJSONMessage.FindStringSubmatch(message); m != nil {
		status, body := m[1], m[2]
		var parsed any
		if json.Unmarshal([]byte(body), &parsed) == nil {
			var nested any
			if obj, ok := parsed.(map[string]any); ok {
				if v, has := obj["error"]; has {
					nested = v
				} else {
					nested = obj
				}
			} else {
				nested = parsed
			}
			if detail := promptMessageOf(nested); detail != "" {
				if status != "" {
					message = status + ": " + detail
				} else {
					message = detail
				}
			} else if status != "" {
				message = status + ": " + promptErrorFallback
			} else {
				message = promptErrorFallback
			}
		}
	}
	authRequired := IsPromptAuthFailure(message)
	if r := []rune(message); len(r) > 4000 {
		message = string(r[:4000]) + "..."
	}
	if authRequired {
		methods := AuthMethods(AuthSupport{Terminal: true})
		return &RequestError{Code: -32000, Message: "Authentication required: " + message, Data: map[string]any{"authMethods": methods}}
	}
	return &RequestError{Code: -32603, Message: "Internal error: " + message}
}

// promptErrorFor adapts ToPromptError to the connected client's sign-in capabilities (D17).
func promptErrorFor(err error, support AuthSupport) *RequestError {
	re := ToPromptError(err)
	if re.Code != -32000 {
		return re
	}
	methods := AuthMethods(support)
	if len(methods) == 0 {
		return &RequestError{Code: -32603, Message: re.Message}
	}
	return &RequestError{Code: -32000, Message: re.Message, Data: map[string]any{"authMethods": methods}}
}

var _ = strings.TrimSpace
