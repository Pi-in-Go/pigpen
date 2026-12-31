# pi-typesafe-api (typed Go API)

The library half of the [pi-typesafe](../pi-typesafe/README.md) port (upstream 0.19.2): what an extension author imports to ask
Jev typed questions safely. Go module `github.com/MichaelKinsy/pigpen/components/pi-typesafe-api`, package `pitypesafe`, over
the shared client `components/typesafe`. A consumer extension's `go.mod` requires it at `v0.0.0` (no `replace`) and its
directory has a `go.work` with `use ( . ../../../pi-typesafe-api ../../../typesafe )`.

```go
client, err := pitypesafe.New(pitypesafe.Options{MaxRequests: 5, MaxUSDPerDay: 1}) // key: TYPESAFE_API_KEY, else the login store
answer := pitypesafe.Ask(ctx, client, typesafe.SystemOneRequest{
	State: typesafe.Text("I was charged twice."),
	Questions: typesafe.Questions{typesafe.Ask("billing", typesafe.Noul("Is this about billing?"))},
}, pitypesafe.AskOptions{Timeout: 5 * time.Second})
if !answer.OK { /* answer.ErrorCode == pitypesafe.CodeBudget: stop asking; never an error value */ }
```

| Piece | Where |
|---|---|
| Admission (`PrepareEvaluationRequest`: normalize model near-misses, validate, backend limits, byte budget), `BackendLimits`, `EvaluationSchema` | `schema.go`, `evaluation_schema.json` |
| Client with request budget, day caps, locked per-request usage ledger, `BudgetState`, auth recording, OpenRouter attribution/trace/cost/identity (`New`, `Evaluate`, `EvaluateOptions`, `EvaluateRaw`, `ListModels`, `GetSpend`) | `client.go`, `usage.go`, `auth.go`, `attribution.go`, `trace.go` |
| Backends: `typesafe`, `openrouter`, `commandcode`, `liquid`, `subq`, `nace`, `warden-s1`, a caller-supplied endpoint, and this port's `ownmodel` | `backends.go`, `localmodel.go` |
| Per-backend key store (legacy `apiKey` migrated on read/write), key situations, `AgentDir` (PiG's directory) | `credentials.go` |
| Per-backend auth records, 401 rejection window (15 min), `AuthStatus` | `auth.go` |
| `Ask` (with `SessionID`/`Trace` and response `ID`/`Provider`), `EvaluateMany`, `EvaluateAll`, `ChunkEvaluationRequest`, `FanOut` | `ask.go`, `batch.go` |
| Error dispositions (`ClassifyError`, `ErrorDisposition`) and backend-labelled safe errors | `errors.go` |
| Calibration kit (`Calibrate`, `Replay`, `AUC`, ...) | `calibrate.go` |
| Own model on the PiG SDK's model access | `hostmodel/` |
| Hidden-input key prompt, per-backend `LoginWithPrompt`, `EnsureAPIKey` | `ui/` |

**Where content goes.** TypeSafe, OpenRouter, Command Code, Liquid AI, SubQ, Nace.AI and custom-endpoint backends send it to
that host (`BackendHost` names it for consent text); `warden-s1` stays on `http://127.0.0.1`; the `ownmodel` backend sends it to
the provider of the model PiG is configured with. Each backend keeps its own key and its own `auth-state.json` record, and a key
for one backend is never sent to another. `usdPerMTok` accepts `0` for a free model (a pointer to `0`; nil means the backend's
price or `DefaultUSDPerMTok`). Credit and license: [CREDITS.md](CREDITS.md). Mapping: [port/PORT.md](port/PORT.md).
