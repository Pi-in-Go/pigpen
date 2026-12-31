package pitypesafe

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Registry names of the judgment backends.
const (
	BackendTypeSafe    = "typesafe"
	BackendOpenRouter  = "openrouter"
	BackendCommandCode = "commandcode"
	BackendLiquid      = "liquid"
	BackendSubQ        = "subq"
	BackendNace        = "nace"
	BackendWardenS1    = "warden-s1"
	// BackendOwnModel answers with the model PiG is configured with instead of sending the
	// content to a TypeSafe host: the second backend of the shared client (ownmodel).
	BackendOwnModel = "ownmodel"
)

// DefaultBackend is the backend every key and auth function assumes when none is named.
const DefaultBackend = BackendTypeSafe

// BackendEnv names the variable selecting the judgment backend a session uses; unset means typesafe.
const BackendEnv = "PI_TYPESAFE_BACKEND"

// ModelEnv names the variable overriding the backend's default model; unset sends the backend's own default.
const ModelEnv = "PI_TYPESAFE_MODEL"

const typesafeKeyEnv = "TYPESAFE_API_KEY"

// BackendConfig describes one judgment backend.
type BackendConfig struct {
	// Label is the human name for status lines: "TypeSafe", "OpenRouter", "Command Code", "Liquid AI", "SubQ", "Nace.AI", "Warden-S1".
	Label string
	Host  string
	// KeyEnv is the environment variable that carries this backend's key. Empty on a local backend.
	KeyEnv string
	// Path is the request path, when the backend does not serve the SDK's own /v1/systemone.
	Path string
	// ModelsPath is the model list path, when the backend does not serve the SDK's own /v1/models.
	ModelsPath string
	// ModelsField is the field the model list arrives in, when it is not the SDK's own "models".
	ModelsField string
	// ModelsIDField is the entry field carrying the id callers pass as model, when the SDK's own "name" is only a label.
	ModelsIDField string
	// ModelsVerifyKey says whether the model list checks the key. A public list accepts any key, so it proves nothing. Nil means it does.
	ModelsVerifyKey *bool
	// Local marks a loopback local backend that needs no API key and sends nothing off-machine.
	Local bool
	// Prices is USD per million input tokens, by the model id as it is sent. Nil means no registry price.
	Prices map[string]float64
	// ReportsCost is true when a response's usage.cost is what the request was billed, in USD; the client records it instead of an estimate.
	ReportsCost bool
	// Limits is what one request may ask where the backend accepts less than the schema. Nil fields keep the schema's bound.
	Limits *BackendLimits
}

// BackendEndpoint is a caller-supplied endpoint that serves the Jev decisions protocol. It is passed per
// call and never added to the registry.
type BackendEndpoint struct {
	BackendConfig
	// DefaultModel is sent when the caller names no model. Without it, a model must be passed to New.
	DefaultModel string
}

// ResolvedBackend is a backend resolved and validated: what the client will actually use.
type ResolvedBackend struct {
	BackendConfig
	// Name is the registry name; empty for a caller-supplied endpoint.
	Name string
	// DefaultModel is the model id sent when the caller names none, already in the backend's form; empty when the endpoint names none.
	DefaultModel string
	// ModelsVerifyKey is always explicit after resolution.
	ModelsVerifyKey bool
	// Limits is always explicit after resolution: the backend's own, else the schema's bound.
	Limits BackendLimits
}

const openRouterDecisionsPath = "/api/alpha/decisions"

// DecisionsBackends is the registry of known judgment backends.
var DecisionsBackends = map[string]BackendConfig{
	BackendTypeSafe: {Label: "TypeSafe", Host: "https://api.typesafe.ai", KeyEnv: typesafeKeyEnv},
	BackendOpenRouter: {
		Label: "OpenRouter", Host: "https://openrouter.ai", KeyEnv: "OPENROUTER_API_KEY",
		Path:            openRouterDecisionsPath,
		ModelsPath:      "/api/v1/models?endpoints=%2Fapi%2Falpha%2Fdecisions&model_authors=typesafe",
		ModelsField:     "data",
		ModelsIDField:   "id",
		ModelsVerifyKey: new(false),
		ReportsCost:     true,
	},
	BackendCommandCode: {
		Label: "Command Code", Host: "https://api.commandcode.ai", KeyEnv: "COMMANDCODE_API_KEY",
		Path: "/provider/v1/systemone", ModelsPath: "/provider/v1/models", ModelsField: "data", ModelsIDField: "id",
		ModelsVerifyKey: new(false),
	},
	BackendLiquid: {
		Label: "Liquid AI", Host: "https://api.liquid.ai", KeyEnv: "LIQUID_API_KEY",
		Path: "/decisions/v1/systemone", ModelsPath: "/decisions/v1/models",
		ModelsVerifyKey: new(true),
		Prices:          map[string]float64{"d1": 0.04, "d1:free": 0},
	},
	BackendSubQ: {
		Label: "SubQ", Host: "https://api.subq.ai", KeyEnv: "SUBQ_API_KEY",
		ModelsField: "data", ModelsIDField: "id", ModelsVerifyKey: new(false),
		Limits: &BackendLimits{MaxQuestions: 16, MinChoiceOptions: 2, MaxScoreLevels: 10},
		Prices: map[string]float64{"subq-snap-preview": 0.05},
	},
	BackendNace: {
		Label: "Nace.AI", Host: "https://console.nace.ai", KeyEnv: "NACE_API_KEY",
		Prices: map[string]float64{
			"drex-v2.0": 0.06, "drex-v1.5": 0.05, "drex-max": 0.03, "drex-max-v1.1": 0.03,
			"drex-latest": 0.06, "nacedm-latest": 0.06, "drex-v1.0": 0.03, "drex-v1.1": 0.05,
		},
	},
	BackendWardenS1: {
		Label: "Warden-S1", Host: "http://127.0.0.1", Local: true,
		ModelsVerifyKey: new(false),
		Prices: map[string]float64{
			"warden-s1-752m": 0, "warden-s1-752m-mlx-q4": 0, "warden-s1-752m-onnx-int4": 0,
		},
	},
}

// ownModelConfig is the own-model backend: no host, no key, nothing leaves for a TypeSafe service.
var ownModelConfig = BackendConfig{Label: "Own model", Local: true}

// registryOrder lists the registry names in the original's order, followed by this port's own-model backend.
var registryOrder = []string{BackendTypeSafe, BackendOpenRouter, BackendCommandCode, BackendLiquid, BackendSubQ, BackendNace, BackendWardenS1, BackendOwnModel}

func registryNames() string { return strings.Join(registryOrder, ", ") }

// defaultModels are each backend's default model id as the caller writes it, before mapping.
var defaultModels = map[string]string{
	BackendTypeSafe:    "jev-latest",
	BackendOpenRouter:  "typesafe/jev-1.13",
	BackendCommandCode: "typesafe/jev",
	BackendLiquid:      "d1:free",
	BackendSubQ:        "subq-snap-preview",
	BackendNace:        "drex-v2.0",
	BackendWardenS1:    "warden-s1-752m",
}

var jevVersion = regexp.MustCompile(`^jev-(\d+)\.(\d+)(?:\.\d+)?$`)

// BackendModelID is the model id to send for a caller's model on this registry backend. OpenRouter routes a
// bare Jev id under the typesafe author: jev-latest becomes ~typesafe/jev-latest, and a bare
// jev-<major>.<minor> (with or without an optional .<patch>) becomes typesafe/jev-<major>.<minor>. An id that
// already carries an author, a bare id this rule does not know, and every model on a backend without a mapping
// pass through unchanged. Mapping an already mapped id changes nothing.
func BackendModelID(backend, model string) string {
	if strings.Contains(model, "/") || backend != BackendOpenRouter {
		return model
	}
	if model == "jev-latest" {
		return "~typesafe/jev-latest"
	}
	if m := jevVersion.FindStringSubmatch(model); m != nil {
		return "typesafe/jev-" + m[1] + "." + m[2]
	}
	return model
}

// DefaultModelID is the model a client sends when the caller names none, in the form that backend accepts.
func DefaultModelID(backend string) string {
	return BackendModelID(backend, defaultModels[backend])
}

// SentModelID is the model id a request carries on this registry backend: the caller's id mapped to the
// backend's id form, or the backend's own default when the caller names none (model is empty).
func SentModelID(backend, model string) string {
	if model == "" {
		return DefaultModelID(backend)
	}
	return BackendModelID(backend, model)
}

// BackendPrice is the registry's price for a model in USD per million input tokens, and whether the backend
// names one. model is the id as sent. A local backend is free; a caller-supplied endpoint has no prices.
func BackendPrice(backend ResolvedBackend, model string) (float64, bool) {
	if backend.Local {
		return 0, true
	}
	if backend.Prices != nil {
		if price, ok := backend.Prices[model]; ok {
			return price, true
		}
	}
	return 0, false
}

// BackendConfigFor returns the registry entry for a backend name; unknown names return a configuration error.
func BackendConfigFor(name string) (BackendConfig, error) {
	if name == BackendOwnModel {
		return ownModelConfig, nil
	}
	entry, ok := DecisionsBackends[name]
	if !ok {
		return BackendConfig{}, refuse(fmt.Sprintf("Unknown judgment backend %q. Valid backends: %s.", name, registryNames()))
	}
	return entry, nil
}

// BackendFromEnvironment reads PI_TYPESAFE_BACKEND. An unset or blank variable means the default backend; a
// name the registry does not know returns a configuration error naming the valid names, so a typo fails
// loudly at session start instead of silently sending judgments to a host the operator did not choose.
func BackendFromEnvironment(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	name := strings.TrimSpace(getenv(BackendEnv))
	if name == "" {
		return DefaultBackend, nil
	}
	if _, err := BackendConfigFor(name); err != nil {
		return "", err
	}
	return name, nil
}

// ModelFromEnvironment reads PI_TYPESAFE_MODEL; "" when unset or blank, so the backend's own default applies.
// Returned as the caller wrote it: the client maps it to the backend's id form.
func ModelFromEnvironment(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.TrimSpace(getenv(ModelEnv))
}

// UsesTypeSafeKey says whether a backend's key comes from the TypeSafe resolution (TYPESAFE_API_KEY, then
// the login store) or only from its own environment variable. Kept for existing callers; every non-local
// backend now keeps its own login store, so the question has one answer for all of them.
func UsesTypeSafeKey(b BackendConfig) bool {
	return !b.Local && (b.KeyEnv == "" || b.KeyEnv == typesafeKeyEnv)
}

const keyEnvMessage = "Backend keyEnv must name an environment variable: letters, digits, and underscores, not starting with a digit."
const hostMessage = "Backend host must be an absolute https: URL with no user info, path, query, or fragment (http: is allowed only for localhost, 127.0.0.0/8, and [::1])."
const limitsMessage = "Backend limits must be an object of whole numbers within the schema's bounds: maxQuestions 1–32, minChoiceOptions and maxChoiceOptions 1–64 with min at most max, maxScoreLevels 2–32."

var (
	keyEnvPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	loopbackV4    = regexp.MustCompile(`^127(?:\.\d{1,3}){3}$`)
)

func refuse(message string) error { return newError(CodeConfiguration, message) }

func hasRawQueryOrFragment(v string) bool { return strings.ContainsAny(v, "?#") }

// utf16Len is the JavaScript string length of s.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// endpointFields converts a caller-supplied endpoint to the field map the validation reads, so a struct and a
// map (from a settings file, say) meet the same rules, including the type rules a struct cannot break.
func endpointFields(spec any) (map[string]any, bool) {
	switch t := spec.(type) {
	case map[string]any:
		return t, true
	case BackendEndpoint:
		return endpointToMap(t), true
	case *BackendEndpoint:
		if t == nil {
			return nil, false
		}
		return endpointToMap(*t), true
	}
	return nil, false
}

func endpointToMap(e BackendEndpoint) map[string]any {
	m := map[string]any{"label": e.Label, "host": e.Host, "keyEnv": e.KeyEnv}
	for k, v := range map[string]string{"path": e.Path, "modelsPath": e.ModelsPath, "modelsField": e.ModelsField, "modelsIdField": e.ModelsIDField, "defaultModel": e.DefaultModel} {
		if v != "" {
			m[k] = v
		}
	}
	if e.ModelsVerifyKey != nil {
		m["modelsVerifyKey"] = *e.ModelsVerifyKey
	}
	if e.Limits != nil {
		limits := map[string]any{}
		if e.Limits.MaxQuestions != 0 {
			limits["maxQuestions"] = e.Limits.MaxQuestions
		}
		if e.Limits.MinChoiceOptions != 0 {
			limits["minChoiceOptions"] = e.Limits.MinChoiceOptions
		}
		if e.Limits.MaxChoiceOptions != 0 {
			limits["maxChoiceOptions"] = e.Limits.MaxChoiceOptions
		}
		if e.Limits.MaxScoreLevels != 0 {
			limits["maxScoreLevels"] = e.Limits.MaxScoreLevels
		}
		if len(limits) > 0 {
			m["limits"] = limits
		}
	}
	return m
}

// resolveLimits validates an endpoint's limits field: each whole number within the schema's bound. A backend
// can narrow what the schema admits, never widen it.
func resolveLimits(value any) (BackendLimits, error) {
	limits := DefaultBackendLimits
	floors := map[string]int{
		"maxQuestions":     1,
		"minChoiceOptions": DefaultBackendLimits.MinChoiceOptions,
		"maxChoiceOptions": DefaultBackendLimits.MinChoiceOptions,
		"maxScoreLevels":   2,
	}
	ceilings := map[string]int{
		"maxQuestions":     DefaultBackendLimits.MaxQuestions,
		"minChoiceOptions": DefaultBackendLimits.MaxChoiceOptions,
		"maxChoiceOptions": DefaultBackendLimits.MaxChoiceOptions,
		"maxScoreLevels":   DefaultBackendLimits.MaxScoreLevels,
	}
	set := map[string]int{}
	switch t := value.(type) {
	case map[string]any:
		for key := range t {
			if _, ok := floors[key]; !ok {
				return limits, refuse(limitsMessage)
			}
		}
		for key, floor := range floors {
			raw, present := t[key]
			if !present || raw == nil {
				if present {
					return limits, refuse(limitsMessage)
				}
				continue
			}
			n, ok := strictInt(raw)
			if !ok || n < floor || n > ceilings[key] {
				return limits, refuse(limitsMessage)
			}
			set[key] = n
		}
	case *BackendLimits:
		if t == nil {
			return limits, nil
		}
		if err := validateLimitsStruct(t, floors, ceilings); err != nil {
			return limits, err
		}
		if t.MaxQuestions != 0 {
			set["maxQuestions"] = t.MaxQuestions
		}
		if t.MinChoiceOptions != 0 {
			set["minChoiceOptions"] = t.MinChoiceOptions
		}
		if t.MaxChoiceOptions != 0 {
			set["maxChoiceOptions"] = t.MaxChoiceOptions
		}
		if t.MaxScoreLevels != 0 {
			set["maxScoreLevels"] = t.MaxScoreLevels
		}
	case BackendLimits:
		if err := validateLimitsStruct(&t, floors, ceilings); err != nil {
			return limits, err
		}
		if t.MaxQuestions != 0 {
			set["maxQuestions"] = t.MaxQuestions
		}
		if t.MinChoiceOptions != 0 {
			set["minChoiceOptions"] = t.MinChoiceOptions
		}
		if t.MaxChoiceOptions != 0 {
			set["maxChoiceOptions"] = t.MaxChoiceOptions
		}
		if t.MaxScoreLevels != 0 {
			set["maxScoreLevels"] = t.MaxScoreLevels
		}
	default:
		return limits, refuse(limitsMessage)
	}
	if v, ok := set["maxQuestions"]; ok {
		limits.MaxQuestions = v
	}
	if v, ok := set["minChoiceOptions"]; ok {
		limits.MinChoiceOptions = v
	}
	if v, ok := set["maxChoiceOptions"]; ok {
		limits.MaxChoiceOptions = v
	}
	if v, ok := set["maxScoreLevels"]; ok {
		limits.MaxScoreLevels = v
	}
	if limits.MinChoiceOptions > limits.MaxChoiceOptions {
		return limits, refuse(limitsMessage)
	}
	return limits, nil
}

func validateLimitsStruct(t *BackendLimits, floors, ceilings map[string]int) error {
	check := func(name string, v int) error {
		if v != 0 && (v < floors[name] || v > ceilings[name]) {
			return refuse(limitsMessage)
		}
		return nil
	}
	if err := check("maxQuestions", t.MaxQuestions); err != nil {
		return err
	}
	if err := check("minChoiceOptions", t.MinChoiceOptions); err != nil {
		return err
	}
	if err := check("maxChoiceOptions", t.MaxChoiceOptions); err != nil {
		return err
	}
	if err := check("maxScoreLevels", t.MaxScoreLevels); err != nil {
		return err
	}
	return nil
}

// strictInt reads a whole number from a decoded JSON value or a Go integer.
func strictInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int64(n)) || n > 1<<53-1 || n < -(1<<53) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	case json.Number:
		f, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(f), true
	}
	return 0, false
}

// ResolveBackend resolves a registry name or a caller-supplied endpoint (a BackendEndpoint, a pointer to
// one, or a map with the same fields) into the validated form the client uses. A name resolves to its
// registry entry unchanged; an endpoint is validated field by field and returned as a fresh value whose Host
// is origin only. Messages never quote a caller value (a host can carry credentials in its user info) except
// the label, and only after it is validated. Validation runs on every call; nothing is cached. nil resolves
// to DefaultBackend.
func ResolveBackend(backend any) (ResolvedBackend, error) {
	if backend == nil {
		backend = DefaultBackend
	}
	if name, ok := backend.(string); ok {
		if name == BackendOwnModel {
			return ResolvedBackend{BackendConfig: ownModelConfig, Name: name, ModelsVerifyKey: false, Limits: DefaultBackendLimits}, nil
		}
		entry, ok := DecisionsBackends[name]
		if !ok {
			return ResolvedBackend{}, refuse(fmt.Sprintf("Unknown judgment backend %q. Valid backends: %s.", name, registryNames()))
		}
		keyEnv := entry.KeyEnv
		if entry.Local {
			keyEnv = ""
		}
		limits := DefaultBackendLimits
		if entry.Limits != nil {
			resolved, err := resolveLimits(entry.Limits)
			if err != nil {
				return ResolvedBackend{}, err
			}
			limits = resolved
		}
		config := entry
		config.KeyEnv = keyEnv
		return ResolvedBackend{
			BackendConfig:   config,
			Name:            name,
			DefaultModel:    DefaultModelID(name),
			ModelsVerifyKey: entry.ModelsVerifyKey == nil || *entry.ModelsVerifyKey,
			Limits:          limits,
		}, nil
	}
	spec, ok := endpointFields(backend)
	if !ok {
		return ResolvedBackend{}, refuse("backend must be a registry name or a backend object.")
	}
	str := func(field string) (string, bool, bool) { // value, present, isString
		v, present := spec[field]
		if !present || v == nil {
			return "", false, true
		}
		s, isStr := v.(string)
		return s, true, isStr
	}
	label, _, isStr := str("label")
	label = strings.TrimSpace(label)
	if !isStr || label == "" || utf16Len(label) > 60 {
		return ResolvedBackend{}, refuse("Backend label must be a nonempty string of at most 60 characters.")
	}
	hostText, _, isStr := str("host")
	if !isStr || hasRawQueryOrFragment(hostText) {
		return ResolvedBackend{}, refuse(hostMessage)
	}
	origin, err := validateHost(hostText)
	if err != nil {
		return ResolvedBackend{}, err
	}
	for _, f := range []struct{ field, message string }{
		{"path", `Backend path must be a string that starts with "/".`},
		{"modelsPath", `Backend modelsPath must be a string that starts with "/".`},
	} {
		v, present, isStr := str(f.field)
		if present && (!isStr || !strings.HasPrefix(v, "/") || hasRawQueryOrFragment(v)) {
			return ResolvedBackend{}, refuse(f.message)
		}
	}
	for _, f := range []struct{ field, message string }{
		{"modelsField", "Backend modelsField must be a nonempty string."},
		{"modelsIdField", "Backend modelsIdField must be a nonempty string."},
	} {
		v, present, isStr := str(f.field)
		if present && (!isStr || v == "") {
			return ResolvedBackend{}, refuse(f.message)
		}
	}
	verify := false
	if v, present := spec["modelsVerifyKey"]; present && v != nil {
		b, isBool := v.(bool)
		if !isBool {
			return ResolvedBackend{}, refuse("Backend modelsVerifyKey must be a boolean.")
		}
		verify = b
	}
	limits := DefaultBackendLimits
	if v, present := spec["limits"]; present {
		resolved, err := resolveLimits(v)
		if err != nil {
			return ResolvedBackend{}, err
		}
		limits = resolved
	}
	keyEnv, _, isStr := str("keyEnv")
	if !isStr || !keyEnvPattern.MatchString(keyEnv) {
		return ResolvedBackend{}, refuse(keyEnvMessage)
	}
	if strings.EqualFold(keyEnv, typesafeKeyEnv) {
		return ResolvedBackend{}, refuse("Backend keyEnv must not be TYPESAFE_API_KEY: the TypeSafe key is only sent to the typesafe backend. Give this endpoint its own variable.")
	}
	defaultModel, present, isStr := str("defaultModel")
	if present && (!isStr || strings.TrimSpace(defaultModel) == "" || utf16Len(defaultModel) > 100) {
		return ResolvedBackend{}, refuse("Backend defaultModel must be a nonempty string of at most 100 characters.")
	}
	out := ResolvedBackend{Name: "", DefaultModel: defaultModel, ModelsVerifyKey: verify, Limits: limits}
	out.Label, out.Host, out.KeyEnv = label, origin, keyEnv
	out.Path, _, _ = str("path")
	out.ModelsPath, _, _ = str("modelsPath")
	out.ModelsField, _, _ = str("modelsField")
	out.ModelsIDField, _, _ = str("modelsIdField")
	return out, nil
}

// validateHost applies the host rule and returns the origin (scheme, host and port).
func validateHost(text string) (string, error) {
	u, err := url.Parse(text)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return "", refuse(hostMessage)
	}
	scheme := strings.ToLower(u.Scheme)
	hostname := strings.ToLower(u.Hostname())
	// A dotted form with an octet above 255 is not an address (the original's URL parser rejects it); Go would
	// resolve it as a name, so the 127.0.0.0/8 rule also needs it to parse as an IP.
	loopback := hostname == "localhost" || hostname == "::1" || (loopbackV4.MatchString(hostname) && net.ParseIP(hostname) != nil)
	if scheme != "https" && !(scheme == "http" && loopback) {
		return "", refuse(hostMessage)
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", refuse(hostMessage)
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// BackendHost is the destination host only (host and port, no scheme), for example api.commandcode.ai, for
// consent text. The own-model backend has none and returns "".
func BackendHost(backend any) (string, error) {
	resolved, err := ResolveBackend(backend)
	if err != nil {
		return "", err
	}
	if resolved.Host == "" {
		return "", nil
	}
	u, err := url.Parse(resolved.Host)
	if err != nil {
		return "", err
	}
	return u.Host, nil
}

// BackendNames lists the registry names, sorted, for help text.
func BackendNames() []string {
	names := []string{BackendOwnModel}
	for n := range DecisionsBackends {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
