package pitypesafe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
)

// ErrorCode classifies an IntegrationError.
type ErrorCode string

// The error codes.
const (
	CodeConfiguration ErrorCode = "configuration"
	CodeValidation    ErrorCode = "validation"
	CodeBudget        ErrorCode = "budget"
	CodeAborted       ErrorCode = "aborted"
	CodeTimeout       ErrorCode = "timeout"
	CodeHTTP          ErrorCode = "http"
	CodeConnection    ErrorCode = "connection"
	CodeResponse      ErrorCode = "response"
)

// ErrorTarget names the remediation target of a permanent error.
type ErrorTarget string

// The error targets.
const (
	TargetConfiguration ErrorTarget = "configuration"
	TargetValidation    ErrorTarget = "validation"
	TargetCredentials   ErrorTarget = "credentials"
	TargetBilling       ErrorTarget = "billing"
	TargetPermission    ErrorTarget = "permission"
	TargetBudget        ErrorTarget = "budget"
	TargetCancelled     ErrorTarget = "cancelled"
	TargetResponse      ErrorTarget = "response"
)

// ErrorDisposition is machine-readable retryability and remediation so callers never parse error prose.
type ErrorDisposition struct {
	// Status is "transient" or "permanent".
	Status     string
	Retryable  bool
	RetryAfter *int
	Target     ErrorTarget
}

// IntegrationError is safe to display: it never contains upstream bodies, keys, or submitted
// state. The only header value a message can quote is a numeric Retry-After count in seconds,
// which cannot carry a secret.
type IntegrationError struct {
	Code    ErrorCode
	Message string
	// Status is the HTTP status for CodeHTTP errors, else 0.
	Status int

	retryAfter   *int
	contextLimit bool
}

// Error returns the safe message.
func (e *IntegrationError) Error() string { return e.Message }

// Disposition returns the error's retryability and remediation.
func (e *IntegrationError) Disposition() ErrorDisposition { return ClassifyError(e) }

// Retryable reports whether the error is transient.
func (e *IntegrationError) Retryable() bool { return ClassifyError(e).Retryable }

// IsContextLimitError reports whether the error came from an upstream context-limit refusal or the byte budget.
func IsContextLimitError(err error) bool {
	var ie *IntegrationError
	return errors.As(err, &ie) && ie.contextLimit
}

func markContextLimitError(err *IntegrationError) *IntegrationError {
	err.contextLimit = true
	return err
}

var contextLimitRE = regexp.MustCompile(`(?i)\b(context[_\s-]*(length|window|size|limit)|max(imum)?[_\s-]*(context|input|prompt)?[_\s-]*(length|tokens?)|token[_\s-]*limit|too many tokens|prompt (?:is )?too long|input (?:is )?too long|exceeds?.{0,40}\b(tokens?|context|32\s*k|33\s*k|32768|33000))\b`)

func isUpstreamContextLimitError(api *typesafe.APIError) bool {
	if api.Status != 400 {
		return false
	}
	text := api.Message
	if len(text) > 4000 {
		text = text[:4000]
	}
	switch body := api.Body.(type) {
	case string:
		if len(body) > 4000 {
			body = body[:4000]
		}
		text += " " + body
	case nil:
	default:
		if raw, err := json.Marshal(body); err == nil {
			if len(raw) > 4000 {
				raw = raw[:4000]
			}
			text += " " + string(raw)
		}
	}
	return contextLimitRE.MatchString(text)
}

func newError(code ErrorCode, message string) *IntegrationError {
	return &IntegrationError{Code: code, Message: message}
}

func errorf(code ErrorCode, format string, args ...any) *IntegrationError {
	return newError(code, fmt.Sprintf(format, args...))
}

var retryAfterMessageRE = regexp.MustCompile(`\bRetry after (\d+) seconds\.`)
var httpStatusMessageRE = regexp.MustCompile(`\bHTTP (\d{3})\b`)

func parseRetryAfterMessage(message string) *int {
	m := retryAfterMessageRE.FindStringSubmatch(message)
	if m == nil {
		return nil
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func parseHTTPStatusMessage(message string) int {
	m := httpStatusMessageRE.FindStringSubmatch(message)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func classifyCode(code ErrorCode, status int, retryAfter *int) ErrorDisposition {
	switch code {
	case CodeTimeout, CodeConnection:
		return ErrorDisposition{Status: "transient", Retryable: true}
	case CodeConfiguration:
		return ErrorDisposition{Status: "permanent", Target: TargetConfiguration}
	case CodeValidation:
		return ErrorDisposition{Status: "permanent", Target: TargetValidation}
	case CodeBudget:
		return ErrorDisposition{Status: "permanent", Target: TargetBudget}
	case CodeAborted:
		return ErrorDisposition{Status: "permanent", Target: TargetCancelled}
	case CodeResponse:
		return ErrorDisposition{Status: "permanent", Target: TargetResponse}
	case CodeHTTP:
		if status == 408 || status == 429 || (status >= 500 && status <= 599) {
			return ErrorDisposition{Status: "transient", Retryable: true, RetryAfter: retryAfter}
		}
		switch status {
		case 401:
			return ErrorDisposition{Status: "permanent", Target: TargetCredentials}
		case 402:
			return ErrorDisposition{Status: "permanent", Target: TargetBilling}
		case 403:
			return ErrorDisposition{Status: "permanent", Target: TargetPermission}
		case 400, 404, 422:
			return ErrorDisposition{Status: "permanent", Target: TargetValidation}
		}
		return ErrorDisposition{Status: "permanent", Target: TargetResponse}
	}
	return ErrorDisposition{Status: "permanent", Target: TargetResponse}
}

// ClassifyError is the pure retryability classifier for IntegrationError, SDK errors, failed AskAnswer
// envelopes, or unknown throwables. It advises whether a workflow may retry or must address a fixed target.
func ClassifyError(err error) ErrorDisposition {
	var ie *IntegrationError
	if errors.As(err, &ie) {
		retry := ie.retryAfter
		if retry == nil {
			retry = parseRetryAfterMessage(ie.Message)
		}
		return classifyCode(ie.Code, ie.Status, retry)
	}
	var abort *typesafe.APIUserAbortError
	if errors.As(err, &abort) {
		return classifyCode(CodeAborted, 0, nil)
	}
	var timeout *typesafe.APITimeoutError
	if errors.As(err, &timeout) {
		return classifyCode(CodeTimeout, 0, nil)
	}
	var conn *typesafe.APIConnectionError
	if errors.As(err, &conn) {
		return classifyCode(CodeConnection, 0, nil)
	}
	var api *typesafe.APIError
	if errors.As(err, &api) {
		retry, _ := retryAfterSeconds(api.Header)
		var ptr *int
		if retry >= 0 {
			ptr = &retry
		}
		return classifyCode(CodeHTTP, api.Status, ptr)
	}
	return ErrorDisposition{Status: "permanent", Target: TargetResponse}
}

// SafeError classifies any error into a message safe to display. The subject of every message is the backend
// that answered — its label, or a caller's endpoint label — falling back to TypeSafe when no backend is passed.
// backend names the key variable the 401 advice tells the user to check and selects the 402 wording. An error
// that is already an *IntegrationError is returned as is.
func SafeError(err error, backend any) *IntegrationError {
	var own *IntegrationError
	if errors.As(err, &own) {
		return own
	}
	config := errorBackend(backend)
	subject := config.subject()
	local := config.local
	var abort *typesafe.APIUserAbortError
	if errors.As(err, &abort) || errors.Is(err, context.Canceled) {
		if local {
			return newError(CodeAborted, subject+" request cancelled.")
		}
		return newError(CodeAborted, subject+" request cancelled; an already submitted request may still be billed.")
	}
	var timeout *typesafe.APITimeoutError
	if errors.As(err, &timeout) || errors.Is(err, context.DeadlineExceeded) {
		if local {
			return newError(CodeTimeout, subject+" request timed out; it was not retried.")
		}
		return newError(CodeTimeout, subject+" request timed out; it was not retried and may still be billed.")
	}
	var api *typesafe.APIError
	if errors.As(err, &api) {
		advice := httpAdvice(api.Status, api.Header, config)
		e := errorf(CodeHTTP, "%s returned HTTP %d. %s No automatic retry was made.", subject, api.Status, advice)
		e.Status = api.Status
		if retry, ok := retryAfterSeconds(api.Header); ok {
			e.retryAfter = &retry
		}
		if isUpstreamContextLimitError(api) {
			markContextLimitError(e)
		}
		return e
	}
	var conn *typesafe.APIConnectionError
	if errors.As(err, &conn) {
		return newError(CodeConnection, "Could not complete the "+subject+" connection. No automatic retry was made.")
	}
	return newError(CodeResponse, subject+" returned an unreadable or unexpected response.")
}

// errorConfig is what error wording needs from a backend.
type errorConfig struct {
	label      string
	host       string
	keyEnv     string
	openrouter bool
	local      bool
}

func (c errorConfig) subject() string {
	if c.label != "" {
		return c.label
	}
	return "TypeSafe"
}

func errorBackend(backend any) errorConfig {
	if backend == nil {
		return errorConfig{label: "TypeSafe", keyEnv: typesafeKeyEnv}
	}
	resolved, err := ResolveBackend(backend)
	if err != nil {
		return errorConfig{label: "TypeSafe", keyEnv: typesafeKeyEnv}
	}
	label := resolved.Label
	if resolved.Local && resolved.Host == "" {
		label = "The configured model"
	}
	return errorConfig{
		label:      label,
		host:       resolved.Host,
		keyEnv:     resolved.KeyEnv,
		openrouter: resolved.Host == DecisionsBackends[BackendOpenRouter].Host,
		local:      resolved.Local,
	}
}

// retryAfterSeconds is a numeric Retry-After delay in seconds; dates, blanks, and anything else stay out of the message.
func retryAfterSeconds(h http.Header) (int, bool) {
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > 1<<53-1 {
		return 0, false
	}
	return int(n), true
}

func httpAdvice(status int, h http.Header, c errorConfig) string {
	switch status {
	case 401:
		if c.local {
			if c.label == "The configured model" {
				return "Check the credentials of the configured model."
			}
			return "Check the local Warden-S1 daemon or restart it."
		}
		return "Check " + c.keyEnv + "."
	case 402:
		if c.openrouter {
			return "Insufficient credits. Add credits at https://openrouter.ai/credits."
		}
		return "Check your account balance."
	case 403:
		return "Check your account access and model permissions."
	case 429:
		advice := "Check your account quota and try again later."
		if secs, ok := retryAfterSeconds(h); ok {
			advice += " Retry after " + strconv.Itoa(secs) + " seconds."
		}
		return advice
	case 400, 422:
		return "Check the question format and model limits."
	}
	return "Try again later or check the service status."
}
