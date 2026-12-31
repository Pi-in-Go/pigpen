package ui

import (
	"context"
	"os"
	"strings"
	"time"

	pitypesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe-api"
	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// LoginResult is a completed login.
type LoginResult struct {
	// Path is where the verified key was saved.
	Path string
	// Models is the number of models the key can access when the model list proves the key; -1 when one judge
	// request proved it instead.
	Models int
}

// LoginOptions configure the login helpers.
type LoginOptions struct {
	// Backend is the backend whose key is verified and stored; nil means the default TypeSafe backend.
	Backend any
	// HTTPClient is a transport injection for offline tests.
	HTTPClient typesafe.HTTPDoer
}

// probeLedger isolates login probes so key verification neither mutates usage.json nor trips daily spend caps.
type probeLedger struct{}

func (probeLedger) Path() string        { return "" }
func (probeLedger) UsdPerMTok() float64 { return 0 }
func (probeLedger) Today() pitypesafe.UsageReport {
	return pitypesafe.UsageReport{Day: pitypesafe.LocalDay(time.Now())}
}
func (probeLedger) RecordStart()                                        {}
func (probeLedger) RecordSuccess(int, int, ...float64)                  {}
func (probeLedger) RecordFailure()                                      {}
func (probeLedger) Blocked(pitypesafe.SpendCaps) *pitypesafe.BlockedCap { return nil }
func (probeLedger) Describe(pitypesafe.SpendCaps) string                { return "login probe" }
func (probeLedger) Flush()                                              {}

type fileSnapshot struct {
	present bool
	known   bool
	content []byte
}

func snapshotFile(path string) fileSnapshot {
	data, err := os.ReadFile(path)
	if err == nil {
		return fileSnapshot{present: true, known: true, content: data}
	}
	if os.IsNotExist(err) {
		return fileSnapshot{known: true}
	}
	return fileSnapshot{}
}

func restoreFile(path string, snap fileSnapshot) {
	if !snap.known {
		return
	}
	if !snap.present {
		_ = os.Remove(path)
		return
	}
	_ = os.WriteFile(path, snap.content, 0o600)
	_ = os.Chmod(path, 0o600)
}

// LoginWithPrompt asks for a backend's key (hidden input), proves it before saving, and stores it for every
// consumer of this package. A backend whose model list is public is proved with one judge question instead,
// because that list accepts any key. It returns nil when the user cancels and a *pitypesafe.IntegrationError
// for an invalid or unverifiable key. It refuses when the backend's environment variable is set, because the
// environment would shadow the stored key.
func LoginWithPrompt(ctx sdk.Context, opts LoginOptions) (*LoginResult, error) {
	config, err := pitypesafe.ResolveBackend(opts.Backend)
	if err != nil {
		return nil, err
	}
	if config.Local {
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: config.Label + " runs locally on 127.0.0.1 and does not use an API key. Run /typesafe model download to install local weights."}
	}
	if strings.TrimSpace(os.Getenv(config.KeyEnv)) != "" {
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: config.KeyEnv + " is set in the environment and takes precedence over a stored key. Unset it before logging in interactively."}
	}
	if !ctx.HasUI() {
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: "Logging in needs an interactive session. Set " + config.KeyEnv + " in the environment instead."}
	}
	entered, ok, err := PromptForAPIKey(ctx, config.Label)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	key, err := pitypesafe.NormalizeAPIKey(entered)
	if err != nil {
		return nil, err
	}
	authFile := pitypesafe.AuthStatePath()
	authSnapshot := snapshotFile(authFile)
	var result *LoginResult
	func() {
		defer func() {
			if err != nil {
				restoreFile(authFile, authSnapshot)
			}
		}()
		client, cerr := pitypesafe.New(pitypesafe.Options{
			APIKey:     key,
			Backend:    opts.Backend,
			HTTPClient: opts.HTTPClient,
			Ledger:     probeLedger{},
		})
		if cerr != nil {
			err = cerr
			return
		}
		models := -1
		if config.ModelsVerifyKey {
			names, lerr := client.ListModels(context.Background())
			if lerr != nil {
				err = lerr
				return
			}
			models = len(names)
		} else {
			// A public model list accepts any key; one judge question proves this one without touching usage.json.
			request := typesafe.SystemOneRequest{
				State:     typesafe.Text("login"),
				Questions: typesafe.Questions{typesafe.Ask("key", typesafe.Noul("Is this key accepted?"))},
			}
			if _, eerr := client.Evaluate(context.Background(), request); eerr != nil {
				err = eerr
				return
			}
		}
		path, serr := pitypesafe.StoreAPIKey(key, opts.Backend)
		if serr != nil {
			err = serr
			return
		}
		result = &LoginResult{Path: path, Models: models}
	}()
	if err != nil {
		return nil, err
	}
	return result, nil
}

// EnsureResult is the outcome of EnsureAPIKey: the source of the key in use, and the login when one ran.
type EnsureResult struct {
	Source pitypesafe.KeySource
	Login  *LoginResult
}

// EnsureAPIKey uses the configured key for the backend if there is one; otherwise it runs the login prompt. A
// nil result means the user cancelled. A store that must not be read returns a configuration error with the
// reason instead of prompting, so a permissions problem stays visible. Every backend has a login store, so the
// prompt proves the key against the backend it was asked for and saves it under that backend. backend nil
// means the default.
func EnsureAPIKey(ctx sdk.Context, backend any, opts LoginOptions) (*EnsureResult, error) {
	if backend == nil {
		backend = pitypesafe.DefaultBackend
	}
	config, err := pitypesafe.ResolveBackend(backend)
	if err != nil {
		return nil, err
	}
	if config.Local {
		if config.Name == pitypesafe.BackendOwnModel {
			return &EnsureResult{}, nil
		}
		state, err := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: backend})
		if err != nil {
			return nil, err
		}
		if state.Usable {
			return &EnsureResult{Source: pitypesafe.SourceLocal}, nil
		}
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: config.Label + " local weights are not installed. Run /typesafe model download first."}
	}
	situation, err := pitypesafe.KeySituationFor(backend)
	if err != nil {
		return nil, err
	}
	switch situation.Kind {
	case pitypesafe.KeyEnvironment:
		return &EnsureResult{Source: pitypesafe.SourceEnvironment}, nil
	case pitypesafe.KeyStored:
		return &EnsureResult{Source: pitypesafe.SourceStored}, nil
	case pitypesafe.KeyUnusable:
		return nil, &pitypesafe.IntegrationError{Code: pitypesafe.CodeConfiguration, Message: situation.Reason}
	}
	login, err := LoginWithPrompt(ctx, LoginOptions{Backend: backend, HTTPClient: opts.HTTPClient})
	if err != nil || login == nil {
		return nil, err
	}
	return &EnsureResult{Source: pitypesafe.SourceStored, Login: login}, nil
}
