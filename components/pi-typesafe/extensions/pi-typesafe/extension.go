// Package pi_typesafe is a Go port of pi-typesafe's extension half
// (https://github.com/DevMortimer/pi-typesafe, MIT, Ryan Gapac): the typesafe_evaluate tool that hands
// batched Choice, Score and Noul questions to Jev, the /typesafe command (login, consent, usage, sample
// test, JSON playground, local model status), and the result renderers. The typed API other extensions build
// on is the library package components/pi-typesafe.
//
// The tool is off until the operator runs /typesafe enable or sets PI_TYPESAFE_ENABLED=1. Content submitted
// goes to the host PI_TYPESAFE_BACKEND names (api.typesafe.ai by default), unless the own-model backend is
// selected (PI_TYPESAFE_BACKEND=ownmodel or /typesafe backend ownmodel): then it goes to the provider of the
// model PiG is configured with.
package pi_typesafe

import (
	"context"
	"os"
	"sync"

	pitypesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe-api"
	"github.com/MichaelKinsy/pigpen/components/pi-typesafe-api/hostmodel"
	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/ownmodel"
	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	toolName    = "typesafe_evaluate"
	entryType   = "typesafe-result"
	statusType  = "typesafe-status"
	envEnabled  = "PI_TYPESAFE_ENABLED"
	envBackend  = "PI_TYPESAFE_BACKEND"
	typesafeMsg = "Submitted state and questions will be sent to api.typesafe.ai and may incur charges. Do not include secrets. The extension does not collect files or conversation history. Results are model judgments, not proof or authorization."
)

// Options inject the parts a test or an embedder replaces; the zero value is the production extension.
type Options struct {
	// HTTPClient is the transport for the TypeSafe API.
	HTTPClient typesafe.HTTPDoer
	// Ledger is the usage ledger; nil uses the store next to the key.
	Ledger pitypesafe.UsageLedger
	// Evaluator replaces the own-model evaluator (which reads PiG's configured model).
	Evaluator typesafe.Evaluator
}

// Extension returns the extension.
func Extension() *sdk.Extension { return New(Options{}) }

// sessionRoute is the backend, model, and consent sentence a session resolved from the environment. An
// invalid route carries the error message and no backend, so it can never fall back to api.typesafe.ai.
type sessionRoute struct {
	valid      bool
	err        string
	backend    string
	config     pitypesafe.ResolvedBackend
	model      string // the caller's override, empty when none
	sentModel  string
	consent    string
	namesModel bool
}

func consentFor(backend, model string) (string, bool) {
	namesModel := backend != pitypesafe.DefaultBackend || model != ""
	if !namesModel {
		return typesafeMsg, false
	}
	config, err := pitypesafe.ResolveBackend(backend)
	if err != nil {
		return typesafeMsg, false
	}
	sentModel := pitypesafe.SentModelID(backend, model)
	if config.Local {
		if backend == pitypesafe.BackendOwnModel {
			return ownModelMsg, false
		}
		host, _ := pitypesafe.BackendHost(backend)
		return "Submitted state and questions stay on " + host + " (" + config.Label + " local daemon) as model " + jsonString(sentModel) +
			" with $0 spend, no API key, and no external data transmission. The extension does not collect files or conversation history. Results are model judgments, not proof or authorization.", true
	}
	host, _ := pitypesafe.BackendHost(backend)
	return "Submitted state and questions will be sent to " + host + " (" + config.Label + ") as model " + jsonString(sentModel) +
		" and may incur charges. Do not include secrets. The extension does not collect files or conversation history. Results are model judgments, not proof or authorization.", true
}

func resolveSessionRoute() sessionRoute {
	backend, err := pitypesafe.BackendFromEnvironment(nil)
	if err != nil {
		return sessionRoute{valid: false, err: pitypesafe.SafeError(err, nil).Message}
	}
	model := pitypesafe.ModelFromEnvironment(nil)
	config, err := pitypesafe.ResolveBackend(backend)
	if err != nil {
		return sessionRoute{valid: false, err: pitypesafe.SafeError(err, nil).Message}
	}
	consent, namesModel := consentFor(backend, model)
	return sessionRoute{
		valid:      true,
		backend:    backend,
		config:     config,
		model:      model,
		sentModel:  pitypesafe.SentModelID(backend, model),
		consent:    consent,
		namesModel: namesModel,
	}
}

func routeFor(backend string) sessionRoute {
	config, err := pitypesafe.ResolveBackend(backend)
	if err != nil {
		return sessionRoute{valid: false, err: pitypesafe.SafeError(err, nil).Message}
	}
	consent, namesModel := consentFor(backend, "")
	return sessionRoute{
		valid:      true,
		backend:    backend,
		config:     config,
		sentModel:  pitypesafe.SentModelID(backend, ""),
		consent:    consent,
		namesModel: namesModel,
	}
}

// state is one session's mutable configuration.
type state struct {
	mu        sync.Mutex
	opts      Options
	ext       *sdk.Extension
	enabled   bool
	route     sessionRoute
	client    *pitypesafe.TypeSafe
	calledOut string
	hintShown bool
	// consent counts backend switches. Consent is per destination: a call or a dialog that was admitted under
	// one value must not be sent after it changed.
	consent int
}

// New returns the extension with injected parts.
func New(opts Options) *sdk.Extension {
	s := &state{opts: opts, ext: sdk.New("pi-typesafe")}
	s.enabled = os.Getenv(envEnabled) == "1"
	s.route = resolveSessionRoute()
	s.registerTool()
	s.ext.EntryRenderer(entryType, s.renderEntry)
	s.ext.OnSessionStart(s.onSessionStart)
	s.registerCommand()
	return s.ext
}

func (s *state) isEnabled() bool   { s.mu.Lock(); defer s.mu.Unlock(); return s.enabled }
func (s *state) setEnabled(v bool) { s.mu.Lock(); s.enabled = v; s.mu.Unlock() }

func (s *state) currentRoute() sessionRoute { s.mu.Lock(); defer s.mu.Unlock(); return s.route }

func (s *state) currentBackend() string { s.mu.Lock(); defer s.mu.Unlock(); return s.route.backend }

// admit reads the consent gate and the destination it was given for under one lock.
func (s *state) admit() (enabled bool, consent int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled, s.consent
}

// consentNow is the current destination's consent generation.
func (s *state) consentNow() int { s.mu.Lock(); defer s.mu.Unlock(); return s.consent }

// errDestinationChanged stops a call or a dialog whose destination changed after it was admitted.
var errDestinationChanged = &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: "The judgment backend changed after this request was admitted; nothing was sent. Run /typesafe enable to consent to the new destination."}

// clientFor is getClient for a request admitted under consent generation consent: it fails with
// errDestinationChanged when a backend switch happened since, so the request cannot reach a destination
// nobody consented to. A switch after it returns does not affect the request (in-flight requests continue).
func (s *state) clientFor(consent int) (*pitypesafe.TypeSafe, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.consent != consent {
		return nil, errDestinationChanged
	}
	return s.clientLocked()
}

// clientLocked builds the client on first use (s.mu held); a new session, login, or logout clears it.
func (s *state) clientLocked() (*pitypesafe.TypeSafe, error) {
	if !s.route.valid {
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: s.route.err}
	}
	if s.client != nil {
		return s.client, nil
	}
	options := pitypesafe.Options{Backend: s.route.backend, HTTPClient: s.opts.HTTPClient, Ledger: s.opts.Ledger}
	if s.route.model != "" {
		options.Model = s.route.model
	}
	if s.route.backend == pitypesafe.BackendOwnModel {
		options.Evaluator = s.opts.Evaluator
		if options.Evaluator == nil {
			options.Evaluator = hostmodel.New(hostmodel.Options{AnswerMode: ownmodel.Probabilities, MalformedRetries: 1})
		}
	}
	client, err := pitypesafe.New(options)
	if err != nil {
		return nil, err
	}
	s.client = client
	return client, nil
}

func (s *state) resetClient() { s.mu.Lock(); s.client = nil; s.mu.Unlock() }

func (s *state) peekClient() *pitypesafe.TypeSafe { s.mu.Lock(); defer s.mu.Unlock(); return s.client }

func (s *state) resetCallout() { s.mu.Lock(); s.calledOut = ""; s.mu.Unlock() }

// callOut says something once per distinct degradation per session: a long run must not bury the reason in
// repeated notices. A successful evaluation or active login re-arms it.
func (s *state) callOut(ctx sdk.Context, key, text string) {
	s.mu.Lock()
	if s.calledOut == key {
		s.mu.Unlock()
		return
	}
	s.calledOut = key
	s.mu.Unlock()
	// Reporting must never replace the failure it describes, and a headless run may have no message channel.
	if ctx.HasUI() {
		ctx.Notify(text, "warning")
		return
	}
	_ = ctx.SendMessage(statusType, text, true, sdk.SendMessageOptions{})
}

func (s *state) onSessionStart(ctx sdk.Context, _ map[string]any) (any, error) {
	s.mu.Lock()
	s.enabled = os.Getenv(envEnabled) == "1"
	previous := s.route
	next := resolveSessionRoute()
	if next.backend != previous.backend || next.valid != previous.valid {
		s.consent++
	}
	s.route = next
	s.client = nil
	s.calledOut = ""
	enabled := s.enabled
	route := s.route
	s.mu.Unlock()
	if !route.valid {
		s.callOut(ctx, "start:backend", route.err+" Judgments will fail until "+envBackend+" names a valid backend or is unset.")
		return nil, nil
	}
	if !enabled {
		return nil, nil
	}
	// An enabled extension with no usable key used to look exactly like a working one. Say it at startup; an
	// unverified-but-present key stays quiet, because the first request is what proves it.
	state, err := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: route.backend})
	if err != nil {
		return nil, nil
	}
	report, err := pitypesafe.DescribeAuth(state)
	if err != nil || report.Level != pitypesafe.LevelError {
		return nil, nil
	}
	hint := ""
	if !route.config.Local && state.Kind == pitypesafe.KeyMissing {
		hint = s.consumeHint(hintMissingCloudKey)
	}
	s.callOut(ctx, "start:"+string(report.Level), withOptionalLines("TypeSafe is enabled but judgments will fail. "+report.Text, hint))
	return nil, nil
}

// goContext adapts a request Context to a context.Context that ends when the request is cancelled and carries
// the Context for the own-model backend.
func goContext(ctx sdk.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(hostmodel.WithContext(context.Background(), ctx))
	done := ctx.Done()
	go func() {
		select {
		case <-done:
			cancel()
		case <-c.Done():
		}
	}()
	return c, cancel
}
