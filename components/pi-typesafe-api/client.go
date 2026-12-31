package pitypesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
)

const (
	sdkPath       = "/v1/systemone"
	sdkModelsPath = "/v1/models"
	// DefaultMaxRequests is the default number of attempts per client instance; the extension quotes the same number in its consent copy.
	DefaultMaxRequests = 20
	// DefaultTimeout is the default per-request timeout.
	DefaultTimeout = 15 * time.Second
	// LocalDefaultTimeout is the default per-request timeout for a local backend (warden-s1 cold start).
	LocalDefaultTimeout = 30 * time.Second
)

// backendDoer sends the SDK's fixed paths to the backend's own, preserving any caller-supplied transport. A
// backend that serves its model list under another path also gets that list renamed to the field the SDK reads.
type backendDoer struct {
	inner   typesafe.HTTPDoer
	backend ResolvedBackend
}

func (d backendDoer) Do(req *http.Request) (*http.Response, error) {
	inner := d.inner
	if inner == nil {
		inner = http.DefaultClient
	}
	models := (d.backend.ModelsPath != "" || d.backend.ModelsField != "") && strings.Contains(req.URL.Path, sdkModelsPath)
	rewrite := d.backend.Path
	from := sdkPath
	if models {
		rewrite, from = d.backend.ModelsPath, sdkModelsPath
	}
	if rewrite != "" {
		clone := req.Clone(req.Context())
		u := *req.URL
		pathPart, rawQuery, hasQuery := strings.Cut(rewrite, "?")
		u.Path = strings.Replace(u.Path, from, pathPart, 1)
		u.RawPath = ""
		if hasQuery {
			u.RawQuery = rawQuery
		}
		clone.URL = &u
		req = clone
	}
	resp, err := inner.Do(req)
	if err != nil || !models || d.backend.ModelsField == "" {
		return resp, err
	}
	return translateModels(resp, d.backend)
}

// translateModels hands the SDK the list it expects: the field it reads, and the entry value callers pass as
// model when the backend labels models differently. Status and headers survive; a body without the declared
// field is passed through unchanged, so the SDK still reports its own shape error.
func translateModels(resp *http.Response, backend ResolvedBackend) (*http.Response, error) {
	text, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	send := func(body []byte) *http.Response {
		out := *resp
		out.Header = resp.Header.Clone()
		// The body is replaced, so a copied length would describe the old one.
		out.Header.Del("Content-Length")
		out.Header.Del("Content-Encoding")
		out.ContentLength = int64(len(body))
		out.Body = io.NopCloser(bytes.NewReader(body))
		return &out
	}
	wire, perr := ParseJSON(text)
	obj, isObj := wire.(*Object)
	if perr != nil || !isObj {
		return send(text), nil
	}
	list, _ := obj.Get(backend.ModelsField)
	entries, isList := list.([]any)
	if !isList {
		return send(text), nil
	}
	models := make([]any, len(entries))
	for i, e := range entries {
		entry, ok := e.(*Object)
		if backend.ModelsIDField == "" || !ok {
			models[i] = e
			continue
		}
		id, _ := entry.Get(backend.ModelsIDField)
		if s, ok := id.(string); ok && s != "" {
			c := entry.Clone()
			c.Set("name", s)
			models[i] = c
		} else {
			models[i] = e
		}
	}
	wrapper := NewObject()
	wrapper.Set("models", models)
	body, err := EncodeJSON(wrapper)
	if err != nil {
		return nil, err
	}
	return send(body), nil
}

// Options configure New.
type Options struct {
	// APIKey defaults to the backend's key (its own environment variable, then the key saved by /typesafe login
	// for that backend); it is never returned.
	APIKey string
	// Backend is the judgment backend: a registry name or a caller-supplied endpoint. Nil routes to the default TypeSafe host.
	Backend any
	// Model defaults to the backend's own default (jev-latest, typesafe/jev-1.13 on OpenRouter); a bare Jev id is
	// mapped to the backend's id form before sending. No model is inferred from submitted content.
	Model string
	// Timeout is per request. Default: 15 seconds (30 on a local backend). There are no automatic retries.
	Timeout time.Duration
	// MaxInputBytes is the UTF-8 JSON bytes including model and questions. Default: 64 KiB (2 MiB on a local backend). Not a token limit.
	MaxInputBytes int
	// MaxRequests is the attempts per client instance, including failed network requests. Default: 20.
	MaxRequests int
	// MaxRequestsPerDay is requests per local day, counted across processes and restarts. Unlimited by default.
	MaxRequestsPerDay int
	// MaxInputTokensPerDay is input tokens per local day. Unlimited by default.
	MaxInputTokensPerDay int
	// MaxUSDPerDay is estimated spend per local day, in US dollars. Unlimited by default.
	MaxUSDPerDay float64
	// UsdPerMTok is USD per million input tokens used for a request's cost and the USD cap when the backend
	// reports no cost; nil means the backend's price for the model sent, else DefaultUSDPerMTok. A pointer to 0
	// means free.
	UsdPerMTok *float64
	// Ledger is the usage ledger; it defaults to the store next to the key. Injected by tests.
	Ledger UsageLedger
	// HTTPClient is a transport injection for extension authors and offline tests.
	HTTPClient typesafe.HTTPDoer
	// Evaluator answers the questions instead of a TypeSafe client. The own-model backend requires one (an
	// ownmodel.Backend on the model PiG is configured with); on any other backend it replaces the HTTP client.
	Evaluator typesafe.Evaluator
	// Attribution names the app in OpenRouter's app-attribution headers; sent only to the openrouter backend.
	// Nil uses pi-typesafe's own attribution. Validated on every backend.
	Attribution *Attribution
}

// Evaluation is a typed result plus the time it took and the question ids in request order.
type Evaluation struct {
	*typesafe.SystemOneResult
	ElapsedMs int64
	// Order lists the answer ids in the order the questions were asked; Go maps have none.
	Order []string
	// ID is the backend's id for this response, when it reported a valid one.
	ID string
	// Provider is the provider that served the request, when the backend reported a valid one.
	Provider string
	// RawUsage is the usage object as the backend sent it, preserving fields such as cost.
	RawUsage *Object
}

// UsageSnapshot holds session counters for one client instance, plus the cost they add up to.
type UsageSnapshot struct {
	RequestsStarted   int
	RequestsSucceeded int
	RequestsFailed    int
	InputTokens       int
	OutputTokens      int
	EstimatedUSD      float64
}

// BudgetStatus is the explicit budget machine status.
type BudgetStatus string

// The budget states.
const (
	BudgetWithin     BudgetStatus = "within_budget"
	BudgetSessionCap BudgetStatus = "session_cap_reached"
	BudgetDailyCap   BudgetStatus = "daily_cap_reached"
)

// BudgetState says whether the next request fits the remaining budget. A daily cap takes precedence over a
// session cap because it persists across client instances.
type BudgetState struct {
	Status            BudgetStatus
	RemainingRequests int
	Used              int
	Limit             int
	Blocked           *BlockedCap
}

// SpendReport holds session counters, today's persisted counters, the caps in force, and the cap that is currently reached.
type SpendReport struct {
	Session    UsageSnapshot
	Today      UsageReport
	Caps       SpendCaps
	UsdPerMTok float64
	Blocked    *BlockedCap
	Budget     BudgetState
}

// TypeSafe is a bounded client independent of PiG's runtime.
type TypeSafe struct {
	backend       ResolvedBackend
	evaluator     typesafe.Evaluator
	client        *typesafe.Client
	local         bool
	ownModel      bool
	model         string
	timeout       time.Duration
	maxInputBytes int
	maxRequests   int
	callerRate    *float64
	usdPerMTok    float64
	caps          SpendCaps
	ledger        UsageLedger
	authBackend   any
	authSync      string

	mu             sync.Mutex
	usage          UsageSnapshot
	sessionCostUSD float64
}

func positiveInt(v int, def int, label string) (int, error) {
	if v == 0 {
		return def, nil
	}
	if v < 0 {
		return 0, errorf(CodeConfiguration, "%s must be a positive safe integer.", label)
	}
	return v, nil
}

func positiveNumber(v, def float64, label string) (float64, error) {
	if v == 0 {
		return def, nil
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, errorf(CodeConfiguration, "%s must be a positive number.", label)
	}
	return v, nil
}

func durationOrDefault(v, def time.Duration, label string) (time.Duration, error) {
	if v == 0 {
		return def, nil
	}
	if v < 0 {
		return 0, errorf(CodeConfiguration, "%s must be a positive safe integer.", label)
	}
	return v, nil
}

// New builds a client. It reads the key, validates every option, and never sends anything.
func New(opts Options) (*TypeSafe, error) {
	backend, err := ResolveBackend(opts.Backend)
	if err != nil {
		return nil, err
	}
	c := &TypeSafe{backend: backend, local: backend.Local, ownModel: backend.Local && backend.Host == "", evaluator: opts.Evaluator, authSync: "unsynced"}
	if opts.Backend != nil {
		c.authBackend = opts.Backend
	}
	apiKey := strings.TrimSpace(opts.APIKey)
	if c.local {
		if c.ownModel {
			if opts.Evaluator == nil {
				return nil, newError(CodeConfiguration, `The "ownmodel" backend answers with the model PiG is configured with; pass Evaluator (an ownmodel.Backend).`)
			}
		} else if apiKey == "" {
			apiKey = "warden-s1-local"
		}
	} else {
		if apiKey == "" {
			// The same resolution that GetAuthState reports, so the status line and the request agree.
			situation, err := KeySituationFor(opts.Backend)
			if err != nil {
				return nil, err
			}
			switch situation.Kind {
			case KeyUnusable:
				return nil, newError(CodeConfiguration, situation.Reason)
			case KeyEnvironment, KeyStored:
				apiKey = situation.Key
			}
		}
		if apiKey == "" {
			login := "/typesafe login"
			if backend.Name != "" {
				login += " " + backend.Name
			}
			return nil, errorf(CodeConfiguration, "No API key. Run %s in PiG, or set %s in the environment.", login, backend.KeyEnv)
		}
	}
	defaultTimeout := DefaultTimeout
	defaultMaxInputBytes := DefaultMaxInputBytes
	if c.local {
		defaultTimeout = LocalDefaultTimeout
		defaultMaxInputBytes = LocalMaxInputBytes
	}
	if c.timeout, err = durationOrDefault(opts.Timeout, defaultTimeout, "timeoutMs"); err != nil {
		return nil, err
	}
	if c.maxInputBytes, err = positiveInt(opts.MaxInputBytes, defaultMaxInputBytes, "maxInputBytes"); err != nil {
		return nil, err
	}
	if c.maxRequests, err = positiveInt(opts.MaxRequests, DefaultMaxRequests, "maxRequests"); err != nil {
		return nil, err
	}
	if opts.UsdPerMTok != nil {
		if math.IsNaN(*opts.UsdPerMTok) || math.IsInf(*opts.UsdPerMTok, 0) || *opts.UsdPerMTok < 0 {
			return nil, newError(CodeConfiguration, "usdPerMTok must be a non-negative number.")
		}
		rate := *opts.UsdPerMTok
		c.callerRate = &rate
	}
	explicit := SpendCaps{MaxRequests: c.maxRequests}
	if explicit.MaxRequestsPerDay, err = positiveInt(opts.MaxRequestsPerDay, 0, "maxRequestsPerDay"); err != nil {
		return nil, err
	}
	if explicit.MaxInputTokensPerDay, err = positiveInt(opts.MaxInputTokensPerDay, 0, "maxInputTokensPerDay"); err != nil {
		return nil, err
	}
	if explicit.MaxUSDPerDay, err = positiveNumber(opts.MaxUSDPerDay, 0, "maxUsdPerDay"); err != nil {
		return nil, err
	}
	c.caps = MergeCaps(explicit, CapsFromEnvironment(nil))
	// The caller's input is validated as written, then mapped to the backend's id form; omitting it sends the
	// backend's own default, which the mapping leaves unchanged.
	requested := opts.Model
	if requested == "" {
		requested = backend.DefaultModel
	}
	if requested == "" && !c.local {
		return nil, errorf(CodeConfiguration, "Backend %q names no defaultModel; pass Model to New.", backend.Label)
	}
	if utf16Len(requested) > 100 || (requested != "" && strings.TrimSpace(requested) == "") {
		return nil, newError(CodeConfiguration, "model must be a nonempty string of at most 100 characters.")
	}
	c.model = c.mapModel(requested)
	// Checked on every backend, so a bad value fails where it is written rather than only once a user picks OpenRouter.
	attributionHeaders, err := checkAttribution(opts.Attribution)
	if err != nil {
		return nil, err
	}
	c.usdPerMTok = c.rateFor(c.model)
	c.ledger = opts.Ledger
	if c.ledger == nil {
		c.ledger = OpenUsageLedger(LedgerOptions{UsdPerMTok: c.callerRate})
	}
	if c.evaluator == nil && !c.ownModel {
		transport := opts.HTTPClient
		if backend.Path != "" || backend.ModelsPath != "" || backend.ModelsField != "" {
			transport = backendDoer{inner: opts.HTTPClient, backend: backend}
		}
		config := typesafe.Config{
			APIKey:       apiKey,
			BaseURL:      backend.Host,
			DefaultModel: c.model,
			LogLevel:     typesafe.LogOff,
			Retry:        typesafe.RetryOverrides{MaxRetries: new(0)},
			Timeout:      c.timeout,
			HTTPClient:   transport,
			Getenv:       func(string) string { return "" },
		}
		if backend.Name == BackendOpenRouter {
			config.DefaultHeaders = attributionHeaders
		}
		client, err := typesafe.NewClient(config)
		if err != nil {
			return nil, SafeError(err, opts.Backend)
		}
		c.client, c.evaluator = client, client
	}
	return c, nil
}

// mapModel maps a model to the backend's id form. Only a registry backend maps ids; a caller-supplied
// endpoint's model is sent as the caller wrote it.
func (c *TypeSafe) mapModel(model string) string {
	if c.backend.Name == "" {
		return model
	}
	return BackendModelID(c.backend.Name, model)
}

// rateFor is the per-million-input-token price for a model sent on this client: the caller's price wins, else
// the backend's price for the model, else the default.
func (c *TypeSafe) rateFor(sent string) float64 {
	if c.callerRate != nil {
		return *c.callerRate
	}
	if price, ok := BackendPrice(c.backend, sent); ok {
		return price
	}
	return DefaultUSDPerMTok
}

// subject is the backend's label for messages about its requests.
func (c *TypeSafe) subject() string {
	if c.ownModel {
		return "The configured model"
	}
	return c.backend.Label
}

// Backend is the resolved backend this client sends to.
func (c *TypeSafe) Backend() ResolvedBackend { return c.backend }

// Model is the model id sent when a request names none.
func (c *TypeSafe) Model() string { return c.model }

// Limits is what one request may ask on this client's backend, known without a request.
func (c *TypeSafe) Limits() BackendLimits { return c.backend.Limits }

func (c *TypeSafe) snapshotLocked() UsageSnapshot {
	s := c.usage
	s.EstimatedUSD = math.Round(c.sessionCostUSD*1e6) / 1e6
	return s
}

// GetUsage returns this client's session counters.
func (c *TypeSafe) GetUsage() UsageSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func evaluateBudget(requestsStarted, maxRequests int, dailyBlocked *BlockedCap) BudgetState {
	if dailyBlocked != nil {
		return BudgetState{Status: BudgetDailyCap, Blocked: dailyBlocked}
	}
	if requestsStarted >= maxRequests {
		return BudgetState{Status: BudgetSessionCap, Used: requestsStarted, Limit: maxRequests}
	}
	return BudgetState{Status: BudgetWithin, RemainingRequests: maxRequests - requestsStarted}
}

// GetSpend returns session counters, today's persisted totals, and the caps that stop the next request.
func (c *TypeSafe) GetSpend() SpendReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	reached := c.ledger.Blocked(c.caps)
	return SpendReport{
		Session:    c.snapshotLocked(),
		Today:      c.ledger.Today(),
		Caps:       c.caps,
		UsdPerMTok: c.usdPerMTok,
		Blocked:    reached,
		Budget:     evaluateBudget(c.usage.RequestsStarted, c.maxRequests, reached),
	}
}

var capLabels = map[BlockedCapName]string{
	CapRequestsPerDay:    "daily request cap",
	CapInputTokensPerDay: "daily input-token cap",
	CapUSDPerDay:         "daily spend cap",
}

func capsDescription(caps SpendCaps) string {
	var parts []string
	if caps.MaxRequests > 0 {
		parts = append(parts, fmt.Sprintf("%d per session", caps.MaxRequests))
	}
	if caps.MaxRequestsPerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d requests per day", caps.MaxRequestsPerDay))
	}
	if caps.MaxInputTokensPerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d input tokens per day", caps.MaxInputTokensPerDay))
	}
	if caps.MaxUSDPerDay > 0 {
		parts = append(parts, "$"+jsNumber(caps.MaxUSDPerDay)+" per day")
	}
	if len(parts) == 0 {
		return "No request or spend caps are set."
	}
	return "Caps: " + strings.Join(parts, ", ") + "."
}

// ListModels returns the model names available to the account. It verifies the key and does not count toward
// MaxRequests. The own-model backend has no list: its model is the one PiG is configured with.
func (c *TypeSafe) ListModels(ctx context.Context) ([]string, error) {
	if c.client == nil {
		return nil, newError(CodeConfiguration, "This backend has no model list: the model is the one PiG is configured with.")
	}
	// The list is read leniently, as the original does: an entry without a usable name is skipped, not an error.
	raw, err := c.client.Models().ListRaw(ctx, nil)
	if err != nil {
		return nil, SafeError(err, c.specForErrors())
	}
	tree, perr := ParseJSON(raw.Body)
	wire, _ := tree.(*Object)
	var list any
	if perr == nil && wire != nil {
		v, _ := wire.Get("models")
		list = v
	}
	entries, isList := list.([]any)
	if !isList {
		return nil, errorf(CodeResponse, "%s returned an unexpected model list.", c.subject())
	}
	// A backend that serves its list publicly accepts any key, so a success there proves nothing about one.
	if c.backend.ModelsVerifyKey {
		c.syncAuth("verified", nil)
	}
	names := []string{}
	for _, e := range entries {
		card, _ := e.(*Object)
		if card == nil {
			continue
		}
		if name, ok := card.vals["name"].(string); ok && name != "" && utf16Len(name) <= 100 {
			names = append(names, name)
		}
	}
	return names, nil
}

// specForErrors is the backend as SafeError wants it: the registry name when there is one, else the resolved endpoint.
func (c *TypeSafe) specForErrors() any {
	if c.backend.Name != "" {
		return c.backend.Name
	}
	return map[string]any{"label": c.backend.Label, "host": c.backend.Host, "keyEnv": c.backend.KeyEnv}
}

// syncAuth records verification or failure for this client's backend. A verification skip is safe only while
// already verified; every failure writes because its timestamp anchors the rejection window.
func (c *TypeSafe) syncAuth(event string, failure *IntegrationError) {
	c.mu.Lock()
	state := c.authSync
	c.authSync = event
	c.mu.Unlock()
	if event == "verified" && state == "verified" {
		return
	}
	opts := AuthWriteOptions{Backend: c.authBackend}
	if event == "verified" {
		RecordAuthVerified(time.Now(), opts)
	} else if failure != nil {
		RecordAuthFailure(failure, time.Now(), opts)
	}
}

// Evaluate sends one typed request through the admission rule and the caps.
func (c *TypeSafe) Evaluate(ctx context.Context, request typesafe.SystemOneRequest) (*Evaluation, error) {
	return c.EvaluateOptions(ctx, request, EvaluationOptions{})
}

// EvaluateOptions is Evaluate with per-evaluation options (OpenRouter's session and trace).
func (c *TypeSafe) EvaluateOptions(ctx context.Context, request typesafe.SystemOneRequest, opts EvaluationOptions) (*Evaluation, error) {
	return c.EvaluateRawOptions(ctx, request, opts)
}

// EvaluateRaw is Evaluate for a request that arrives as untyped JSON (a decoded map, an *Object, a
// json.RawMessage): the tool call and the playground. It admits the same near-miss aliases as the tool.
func (c *TypeSafe) EvaluateRaw(ctx context.Context, input any) (*Evaluation, error) {
	return c.EvaluateRawOptions(ctx, input, EvaluationOptions{})
}

// EvaluateRawOptions is EvaluateRaw with per-evaluation options.
func (c *TypeSafe) EvaluateRawOptions(ctx context.Context, input any, opts EvaluationOptions) (*Evaluation, error) {
	limits := c.backend.Limits
	validated, err := PrepareEvaluationRequest(input, PrepareOptions{MaxInputBytes: c.maxInputBytes, Limits: &limits})
	if err != nil {
		return nil, err
	}
	// Checked on every backend, and sent only to OpenRouter, whose request defines them.
	extras, err := traceFields(opts.SessionID, opts.Trace)
	if err != nil {
		return nil, err
	}
	// A per-request model meets the same mapping as the client default; the schema already limited the caller's own id.
	model := c.model
	if validated.Model != "" {
		model = c.mapModel(validated.Model)
	}
	sent := validated.WithModel(model)
	body, err := sent.MarshalJSON()
	if err != nil {
		return nil, errorf(CodeValidation, "Invalid evaluation request: %s", jsonSafetyMessage)
	}
	if c.backend.Name == BackendOpenRouter && len(extras) > 0 {
		tree, _ := ParseJSON(body)
		if obj, ok := tree.(*Object); ok {
			if sid, ok := extras["session_id"]; ok {
				obj.Set("session_id", sid)
			}
			if tr, ok := extras["trace"]; ok {
				obj.Set("trace", traceObject(tr))
			}
			if encoded, err := EncodeJSON(obj); err == nil {
				body = encoded
			}
		}
	}
	if err := AssertWithinByteLimit(body, c.maxInputBytes); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, errorf(CodeAborted, "%s request cancelled before submission.", c.subject())
	}
	// Snapshot before awaiting so later mutations cannot change the request or validation.
	typed, err := sent.Typed()
	if err != nil {
		return nil, errorf(CodeValidation, "Invalid evaluation request: %s", jsonSafetyMessage)
	}
	if c.backend.Name == BackendOpenRouter && len(extras) > 0 {
		typed = withRequestExtras(typed, extras)
	}
	c.mu.Lock()
	budget := evaluateBudget(c.usage.RequestsStarted, c.maxRequests, c.ledger.Blocked(c.caps))
	if budget.Status == BudgetDailyCap {
		c.mu.Unlock()
		reached := budget.Blocked
		// Name the cap, the used amount, and the day, so a long run stops loudly instead of burning tokens unnoticed.
		return nil, errorf(CodeBudget, "%s %s reached (%s of %s on %s); no request was submitted. Requests resume after the local day rolls over, or raise the cap deliberately.",
			c.subject(), capLabels[reached.Cap], jsNumber(reached.Used), jsNumber(reached.Limit), reached.Day)
	}
	if budget.Status == BudgetSessionCap {
		c.mu.Unlock()
		return nil, errorf(CodeBudget, "%s request limit reached (%d attempts per client instance). %s", c.subject(), budget.Limit, capsDescription(c.caps))
	}
	c.usage.RequestsStarted++
	c.ledger.RecordStart()
	c.mu.Unlock()

	start := time.Now()
	callCtx := ctx
	if c.client == nil || c.evaluator != typesafe.Evaluator(c.client) {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	result, rawBody, err := c.call(callCtx, typed)
	if err == nil {
		order := sent.Questions.Keys()
		if !validResult(result, sent.Questions) {
			err = errorf(CodeResponse, "%s returned an unexpected answer or usage format.", c.subject())
		} else {
			rawUsage, id, provider := parseRawEvaluation(rawBody)
			inputTokens := max(result.Usage.InputTokens, 0)
			outputTokens := max(result.Usage.OutputTokens, 0)
			var cost float64
			recorded := false
			if c.backend.ReportsCost {
				if reported, ok := reportedUSD(rawUsage); ok {
					cost = reported
					recorded = true
				}
			}
			if !recorded {
				cost = float64(inputTokens) * c.rateFor(model) / 1e6
			}
			c.mu.Lock()
			c.usage.RequestsSucceeded++
			c.usage.InputTokens += inputTokens
			c.usage.OutputTokens += outputTokens
			c.sessionCostUSD += cost
			c.ledger.RecordSuccess(inputTokens, outputTokens, cost)
			c.mu.Unlock()
			c.syncAuth("verified", nil)
			return &Evaluation{SystemOneResult: result, ElapsedMs: time.Since(start).Milliseconds(), Order: order, ID: id, Provider: provider, RawUsage: rawUsage}, nil
		}
	}
	if callCtx != ctx && callCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		err = context.DeadlineExceeded
	}
	safe := SafeError(err, c.specForErrors())
	// The request was submitted, so it counts even when it fails; the reason stays visible in GetAuthState.
	c.mu.Lock()
	c.usage.RequestsFailed++
	c.ledger.RecordFailure()
	c.mu.Unlock()
	c.syncAuth("degraded", safe)
	return nil, safe
}

// call runs one evaluation through the shared client (using the raw body so id, provider, and usage.cost
// survive) or the injected evaluator.
func (c *TypeSafe) call(ctx context.Context, request typesafe.SystemOneRequest) (*typesafe.SystemOneResult, []byte, error) {
	if c.client != nil && c.evaluator == typesafe.Evaluator(c.client) {
		raw, err := c.client.SystemOneRaw(ctx, request, nil)
		if err != nil {
			return nil, nil, err
		}
		result := &typesafe.SystemOneResult{}
		if len(bytes.TrimSpace(raw.Body)) > 0 {
			if err := json.Unmarshal(raw.Body, result); err != nil {
				return nil, nil, newError(CodeResponse, "Unexpected response shape from POST /v1/systemone; expected { model, answers, usage }.")
			}
		}
		return result, raw.Body, nil
	}
	result, err := c.evaluator.SystemOne(ctx, request, nil)
	return result, nil, err
}

// traceObject converts trace wire values to an ordered object.
func traceObject(value any) any {
	if obj, ok := value.(*Object); ok {
		return obj
	}
	if m, ok := value.(map[string]any); ok {
		out := NewObject()
		for _, k := range []string{"trace_id", "trace_name", "span_name", "generation_name", "parent_span_id"} {
			if v, ok := m[k]; ok {
				out.Set(k, v)
			}
		}
		return out
	}
	return value
}

func parseRawEvaluation(rawBody []byte) (rawUsage *Object, id, provider string) {
	if len(rawBody) == 0 {
		return nil, "", ""
	}
	tree, err := ParseJSON(rawBody)
	if err != nil {
		return nil, "", ""
	}
	obj, ok := tree.(*Object)
	if !ok {
		return nil, "", ""
	}
	if v, ok := obj.vals["id"]; ok && validLabel(v) {
		id, _ = v.(string)
	}
	if v, ok := obj.vals["provider"]; ok && validLabel(v) {
		provider, _ = v.(string)
	}
	if usage, ok := obj.vals["usage"].(*Object); ok {
		rawUsage = usage
	}
	return rawUsage, id, provider
}

// validLabel is printable ASCII with no leading or trailing space, 1 to 256 characters, so an upstream id or
// provider name carries no control character or terminal escape.
func validLabel(value any) bool {
	s, ok := value.(string)
	if !ok || s == "" || utf16Len(s) > 256 || strings.TrimSpace(s) != s || !printableASCII(s) {
		return false
	}
	return true
}

// reportedUSD is what a response says the request cost in USD: OpenRouter's usage.cost. On a BYOK request that
// cost is OpenRouter's fee alone, while the upstream provider bills the inference, so it does not stand for
// the request's cost. A missing, malformed, or BYOK cost is not reported, which leaves the request to the estimate.
func reportedUSD(usage *Object) (float64, bool) {
	if usage == nil {
		return 0, false
	}
	if byok, ok := usage.vals["is_byok"].(bool); ok && byok {
		return 0, false
	}
	cost, ok := usage.vals["cost"].(float64)
	if !ok || math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return 0, false
	}
	return cost, true
}

func statusText(status int) string {
	if status == 0 {
		return ""
	}
	return strconv.Itoa(status)
}

// EvaluateMany sends several requests with bounded concurrency; answers, usage, and model merged. It never fails.
func (c *TypeSafe) EvaluateMany(ctx context.Context, requests []typesafe.SystemOneRequest, opts BatchOptions) *BatchEvaluation {
	return EvaluateMany(ctx, c, requests, opts)
}

// EvaluateAll takes one state and any number of questions: chunk to the per-request limit, then fan out. It never fails.
func (c *TypeSafe) EvaluateAll(ctx context.Context, request typesafe.SystemOneRequest, opts BatchOptions) *BatchEvaluation {
	return EvaluateAll(ctx, c, request, opts)
}

var _ Judge = (*TypeSafe)(nil)
var _ Evaluator = (*TypeSafe)(nil)

// validResult checks a result against the questions that were asked.
func validResult(result *typesafe.SystemOneResult, questions *Object) bool {
	probability := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1 }
	if result == nil || result.Model == "" || result.Answers == nil {
		return false
	}
	if result.Usage.InputTokens < 0 || result.Usage.OutputTokens < 0 {
		return false
	}
	if len(result.Answers) != questions.Len() {
		return false
	}
	for _, id := range questions.keys {
		q, _ := questions.vals[id].(*Object)
		kind, _ := q.vals["type"].(string)
		answer, ok := result.Answers[id]
		if !ok || answer == nil || string(answer.AnswerType()) != kind {
			return false
		}
		criteria, _ := q.Get("criteria")
		switch a := answer.(type) {
		case typesafe.NoulAnswer:
			if !probability(a.Noul) {
				return false
			}
		case typesafe.ChoiceAnswer:
			labels, _ := criteria.(*Object)
			if labels == nil || !probability(a.Confidence) || a.Probabilities == nil || len(a.Probabilities) != labels.Len() {
				return false
			}
			for _, key := range labels.keys {
				p, ok := a.Probabilities[key]
				if !ok || !probability(p) {
					return false
				}
			}
			if !labels.Has(a.Choice) {
				return false
			}
		case typesafe.ScoreAnswer:
			levels, _ := criteria.([]any)
			if !probability(a.Confidence) || a.Probabilities == nil || len(a.Probabilities) != len(levels) {
				return false
			}
			for i := range levels {
				p, ok := a.Probabilities[i]
				if !ok || !probability(p) {
					return false
				}
			}
			if math.IsNaN(a.Score) || math.IsInf(a.Score, 0) || a.Score < 0 || a.Score > float64(len(levels)-1) || a.Legend == nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}
