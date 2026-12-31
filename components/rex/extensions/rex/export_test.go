// SPDX-License-Identifier: MIT

package rex

import (
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// NewForTest builds the rex extension with injectable environment, PATH lookup,
// and whoami timeout for unit tests.
func NewForTest(getenv func(string) string, lookPath func(string) (string, error), timeout time.Duration) *sdk.Extension {
	return newExtension(options{
		getenv:   getenv,
		lookPath: lookPath,
		timeout:  timeout,
	})
}

// NewForTestWithWait builds the rex extension with an explicit before_agent_start
// wait cap for testing async probe completion across runs.
func NewForTestWithWait(getenv func(string) string, lookPath func(string) (string, error), timeout, beforeAgentWait time.Duration) *sdk.Extension {
	return newExtension(options{
		getenv:          getenv,
		lookPath:        lookPath,
		timeout:         timeout,
		beforeAgentWait: beforeAgentWait,
	})
}

// NewForTestWithRetry builds the rex extension with an explicit retry cooldown
// for testing probe retries after initial failure.
func NewForTestWithRetry(getenv func(string) string, lookPath func(string) (string, error), timeout, retryCooldown time.Duration) *sdk.Extension {
	return newExtension(options{
		getenv:        getenv,
		lookPath:      lookPath,
		timeout:       timeout,
		retryCooldown: retryCooldown,
	})
}

// Constants exposed for test assertions.
const (
	RexContextSection       = rexContextSection
	UnknownPaneFallbackLine = unknownPaneFallbackLine
	NoAnswerFallbackLine    = noAnswerFallbackLine
)

// SetContextSectionForTest exposes the before_agent_start section helper so
// unit tests can exercise missing/malformed systemPromptOptions directly.
func SetContextSectionForTest(line string, data map[string]any) (any, error) {
	return setContextSection(line, data)
}
