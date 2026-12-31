package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Port of the routing half of gemini-search.ts: provider selection, configured routing, the
// auto order, "all", provider arrays, custom providers and the error classification that drives
// fallback. Providers that are not ported stay in the table so selection, availability and
// configuration behave like the original; searching with one fails with an explicit error.

// ResolvedProviders is RESOLVED_SEARCH_PROVIDERS of 0.49.0, in the original's order.
var ResolvedProviders = []string{"openai", "brave", "parallel", "parallel-mcp", "tinyfish", "searchinfinity", "querit", "tavily", "you", "firecrawl", "jina", "searxng", "degoog", "duckduckgo", "perplexity", "gemini", "kimi", "exa", "kagi", "ollama", "anysearch", "xai", "mistral", "valyu", "bocha", "baizhi", "zai", "keenable", "ceramic", "deepseek", "linkup", "ninerouter", "cloudflare", "tabstack"}

// AllSearchProviders is ALL_SEARCH_PROVIDERS: what provider "all" fans out to. Explicit-only
// providers are deliberately absent, as are custom providers.
var AllSearchProviders = []string{"searxng", "openai", "exa", "brave", "parallel", "tinyfish", "searchinfinity", "querit", "tavily", "firecrawl", "jina", "kagi", "ollama", "perplexity", "gemini", "bocha"}

// ProviderSelection is a provider name ("auto", "all", or one provider) or a list of providers.
// The zero value means "not specified".
type ProviderSelection struct {
	Name string
	List []string
}

// Auto selects the configured default, else the automatic order.
var Auto = ProviderSelection{Name: "auto"}

// IsList reports whether the selection is a provider array.
func (s ProviderSelection) IsList() bool { return s.List != nil }

// FullSearchOptions are SearchOptions plus the provider selection.
type FullSearchOptions struct {
	SearchOptions
	Provider ProviderSelection
}

// ProviderSearchResponse is one provider's answer within an aggregate response.
type ProviderSearchResponse struct {
	SearchResponse
	Provider string `json:"provider"`
}

// ProviderSearchFailure is one provider's failure within an aggregate response.
type ProviderSearchFailure struct {
	Provider string `json:"provider"`
	Error    string `json:"error"`
}

// AttributedSearchResponse names the provider that answered ("all" for aggregates).
type AttributedSearchResponse struct {
	SearchResponse
	Provider          string                   `json:"provider"`
	ProviderResponses []ProviderSearchResponse `json:"providerResponses,omitempty"`
	ProviderErrors    []ProviderSearchFailure  `json:"providerErrors,omitempty"`
}

// SearchProviderError is a classified provider failure.
type SearchProviderError struct {
	Provider string
	Kind     string
	Status   int
	Message  string
	Cause    error
}

func (e *SearchProviderError) Error() string {
	return fmt.Sprintf("%s search failed (%s): %s", e.Provider, e.Kind, e.Message)
}
func (e *SearchProviderError) Unwrap() error { return e.Cause }

// SearchRouting is the configured ordered routing.
type SearchRouting struct {
	Providers       []string
	UseCurrentModel *bool
	FallbackOn      []string
	TimeoutMs       int64
}

const maxRoutingTimeoutMs = 600_000

var validRoutingKinds = []string{"transient", "quota", "network", "invalid-response", "unsupported", "empty", "domain-miss"}

type providerDef struct {
	name, label string
	available   func() bool
	search      func(ctx context.Context, q string, o SearchOptions) (*SearchResponse, error)
}

func credAvail(provider, cfgKey, env string) func() bool {
	return func() bool { return hasProviderCredential(provider, cfgKey, env) }
}

var providerTable = map[string]*providerDef{}

var providerLabels = map[string]string{
	"openai": "OpenAI", "brave": "Brave", "parallel": "Parallel", "parallel-mcp": "Parallel MCP",
	"tinyfish": "TinyFish", "searchinfinity": "Searchinfinity", "querit": "Querit", "tavily": "Tavily",
	"you": "You.com", "firecrawl": "Firecrawl", "jina": "Jina", "searxng": "SearXNG", "degoog": "degoog",
	"duckduckgo": "DuckDuckGo", "perplexity": "Perplexity", "gemini": "Gemini", "kimi": "Kimi",
	"exa": "Exa", "kagi": "Kagi", "ollama": "Ollama", "anysearch": "Anysearch", "xai": "xAI",
	"mistral": "Mistral", "valyu": "Valyu", "bocha": "Bocha", "baizhi": "Baizhi", "zai": "Z.ai",
	"keenable": "Keenable", "ceramic": "Ceramic", "deepseek": "DeepSeek", "linkup": "Linkup",
	"ninerouter": "9router", "cloudflare": "Cloudflare", "tabstack": "Tabstack",
}

func init() {
	def := func(name, label string, avail func() bool, search func(context.Context, string, SearchOptions) (*SearchResponse, error)) {
		providerTable[name] = &providerDef{name: name, label: label, available: avail, search: search}
	}
	def("brave", "Brave", IsBraveAvailable, SearchWithBrave)
	def("tavily", "Tavily", IsTavilyAvailable, SearchWithTavily)
	def("perplexity", "Perplexity", IsPerplexityAvailable, SearchWithPerplexity)
	def("exa", "Exa", IsExaAvailable, func(ctx context.Context, q string, o SearchOptions) (*SearchResponse, error) {
		r, err := SearchWithExa(ctx, q, o)
		if err == nil && r == nil {
			return nil, errors.New("Exa search returned no results.")
		}
		return r, err
	})
	def("duckduckgo", "DuckDuckGo", IsDuckDuckGoAvailable, SearchWithDuckDuckGo)
	def("kagi", "Kagi", IsKagiAvailable, SearchWithKagi)
	// Not ported yet: label and credential names as in the original.
	for _, p := range []struct{ name, label, cfg, env string }{
		{"openai", "OpenAI", "openaiApiKey", "OPENAI_API_KEY"},
		{"parallel", "Parallel", "parallelApiKey", "PARALLEL_API_KEY"},
		{"parallel-mcp", "Parallel MCP", "", ""},
		{"tinyfish", "TinyFish", "tinyfishApiKey", "TINYFISH_API_KEY"},
		{"searchinfinity", "Searchinfinity", "searchinfinityApiKey", "SEARCHINFINITY_API_KEY"},
		{"querit", "Querit", "queritApiKey", "QUERIT_API_KEY"},
		{"you", "You.com", "youApiKey", "YOU_API_KEY"},
		{"firecrawl", "Firecrawl", "firecrawlApiKey", "FIRECRAWL_API_KEY"},
		{"jina", "Jina", "jinaApiKey", "JINA_API_KEY"},
		{"searxng", "SearXNG", "searxngBaseUrl", "SEARXNG_BASE_URL"},
		{"degoog", "degoog", "degoogBaseUrl", "DEGOOG_URL"},
		{"gemini", "Gemini", "geminiApiKey", "GEMINI_API_KEY"},
		{"kimi", "Kimi", "kimiApiKey", "KIMI_API_KEY"},
		{"ollama", "Ollama", "ollamaApiKey", "OLLAMA_API_KEY"},
		{"anysearch", "Anysearch", "", ""},
		{"xai", "xAI", "xaiApiKey", "XAI_API_KEY"},
		{"mistral", "Mistral", "mistralApiKey", "MISTRAL_API_KEY"},
		{"valyu", "Valyu", "valyuApiKey", "VALYU_API_KEY"},
		{"bocha", "Bocha", "bochaApiKey", "BOCHA_API_KEY"},
		{"baizhi", "Baizhi", "baizhiApiKey", "BAIZHI_API_KEY"},
		{"zai", "Z.ai", "zaiApiKey", "ZAI_API_KEY"},
		{"keenable", "Keenable", "keenableApiKey", "KEENABLE_API_KEY"},
		{"ceramic", "Ceramic", "ceramicApiKey", "CERAMIC_API_KEY"},
		{"deepseek", "DeepSeek", "deepseekApiKey", "DEEPSEEK_API_KEY"},
		{"linkup", "Linkup", "linkupApiKey", "LINKUP_API_KEY"},
		{"ninerouter", "9router", "ninerouterApiKey", "NINEROUTER_API_KEY"},
		{"cloudflare", "Cloudflare", "cloudflareApiKey", "CLOUDFLARE_API_KEY"},
		{"tabstack", "Tabstack", "tabstackApiKey", "TABSTACK_API_KEY"},
	} {
		avail := func() bool { return false }
		if p.cfg != "" {
			avail = credAvail(p.label, p.cfg, p.env)
		}
		def(p.name, p.label, avail, nil)
	}
}

// ProviderLabel is providerLabel(); custom provider names keep their configured name.
func ProviderLabel(provider string) string {
	if label, ok := providerLabels[provider]; ok {
		return label
	}
	return provider
}

func isResolvedProvider(name string) bool      { return sliceHas(ResolvedProviders, name) }
func isRemovedSearchProvider(name string) bool { return sliceHas(RemovedSearchProviders, name) }

func knownSearchProvider(name string, custom map[string]*customSearchProvider, label string) (string, error) {
	if isResolvedProvider(name) {
		return name, nil
	}
	if _, ok := custom[name]; ok {
		return name, nil
	}
	if isRemovedSearchProvider(name) {
		msg := removedSearchProviderMessage(name)
		if label != "" {
			return "", errors.New(label + ": " + msg)
		}
		return "", errors.New(msg)
	}
	return "", nil
}

func normalizeResolvedProviderList(value []any, label string, custom map[string]*customSearchProvider) ([]string, error) {
	if len(value) == 0 {
		return nil, fmt.Errorf("%s must be a non-empty array", label)
	}
	var out []string
	for _, p := range value {
		s, _ := p.(string)
		n := strings.ToLower(jsTrim(s))
		known, err := knownSearchProvider(n, custom, "")
		if err != nil {
			return nil, err
		}
		if known == "" {
			return nil, fmt.Errorf("%s contains an invalid provider: %v", label, jsString(p))
		}
		if sliceHas(out, known) {
			return nil, fmt.Errorf("%s must not contain duplicates: %s", label, known)
		}
		out = append(out, known)
	}
	return out, nil
}

func jsString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "null"
	default:
		return fmt.Sprint(x)
	}
}

func normalizeProviderSelectionWithCustom(value any, label string, custom map[string]*customSearchProvider, allowedForError []string) (ProviderSelection, error) {
	if list, ok := value.([]any); ok {
		names, err := normalizeResolvedProviderList(list, label, custom)
		return ProviderSelection{List: names}, err
	}
	if list, ok := value.([]string); ok {
		anyList := make([]any, len(list))
		for i, s := range list {
			anyList[i] = s
		}
		names, err := normalizeResolvedProviderList(anyList, label, custom)
		return ProviderSelection{List: names}, err
	}
	s, ok := value.(string)
	if !ok {
		return Auto, nil
	}
	n := strings.ToLower(jsTrim(s))
	if n == "" || n == "auto" || n == "all" {
		return ProviderSelection{Name: n}, nil
	}
	known, err := knownSearchProvider(n, custom, label)
	if err != nil {
		return Auto, err
	}
	if known != "" {
		return ProviderSelection{Name: known}, nil
	}
	valid := allowedForError
	if valid == nil {
		valid = append(append([]string{}, ResolvedProviders...), mapKeys(custom)...)
	}
	return Auto, unknownProviderError(n, valid)
}

// NormalizeSearchProviderSelection accepts an array of provider names or one of "auto", "all" or
// a provider name. Unknown and removed names fail instead of silently becoming "auto".
func NormalizeSearchProviderSelection(value any, label string) (ProviderSelection, error) {
	return normalizeProviderSelectionWithCustom(value, label, nil, nil)
}

func unknownProviderError(name string, valid []string) error {
	return fmt.Errorf(`Unknown search provider "%s". Use auto, all, or one or more comma-separated names: %s`, name, strings.Join(valid, ", "))
}

// parseProviderArgument is the strict parser for tool-call `provider` arguments.
func parseProviderArgument(value any, custom map[string]*customSearchProvider, valid []string) (ProviderSelection, bool, error) {
	if value == nil {
		return Auto, false, nil
	}
	if list, ok := value.([]any); ok {
		names, err := normalizeResolvedProviderList(list, "provider", custom)
		if err != nil {
			return Auto, false, err
		}
		return ProviderSelection{List: names}, true, nil
	}
	if list, ok := value.([]string); ok {
		anyList := make([]any, len(list))
		for i, s := range list {
			anyList[i] = s
		}
		names, err := normalizeResolvedProviderList(anyList, "provider", custom)
		if err != nil {
			return Auto, false, err
		}
		return ProviderSelection{List: names}, true, nil
	}
	s, ok := value.(string)
	if !ok {
		return Auto, false, unknownProviderError(fmt.Sprint(value), valid)
	}
	normalized := strings.ToLower(strings.TrimSpace(s))
	if normalized == "" {
		return Auto, false, nil
	}
	var names []string
	if strings.HasPrefix(normalized, "[") {
		var parsed []any
		if err := json.Unmarshal([]byte(normalized), &parsed); err != nil {
			return Auto, false, errors.New("provider must be a provider name or comma-separated names; the given value is not valid JSON")
		}
		for _, entry := range parsed {
			names = append(names, strings.TrimSpace(fmt.Sprint(entry)))
		}
	} else {
		for _, name := range strings.Split(normalized, ",") {
			if t := strings.TrimSpace(name); t != "" {
				names = append(names, t)
			}
		}
		if len(names) < 2 {
			if len(names) == 0 {
				return Auto, false, unknownProviderError(s, valid)
			}
			if names[0] == "auto" || names[0] == "all" {
				return ProviderSelection{Name: names[0]}, true, nil
			}
			single, err := knownSearchProvider(names[0], custom, "")
			if err != nil {
				return Auto, false, err
			}
			if single == "" {
				return Auto, false, unknownProviderError(names[0], valid)
			}
			return ProviderSelection{Name: single}, true, nil
		}
	}
	if sliceHas(names, "auto") || sliceHas(names, "all") {
		return Auto, false, errors.New(`"auto" and "all" cannot be combined with provider names`)
	}
	for _, name := range names {
		known, err := knownSearchProvider(name, custom, "")
		if err != nil {
			return Auto, false, err
		}
		if known == "" {
			return Auto, false, unknownProviderError(name, valid)
		}
	}
	anyNames := make([]any, len(names))
	for i, n := range names {
		anyNames[i] = n
	}
	normalizedList, err := normalizeResolvedProviderList(anyNames, "provider", custom)
	if err != nil {
		return Auto, false, err
	}
	return ProviderSelection{List: normalizedList}, true, nil
}

func mapKeys(m map[string]*customSearchProvider) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

type searchConfig struct {
	provider            ProviderSelection
	configured          bool
	routing             *SearchRouting
	searchModel         string
	allowed             []string
	allowedBeforePolicy []string
	custom              map[string]*customSearchProvider
	retrievalOnly       RetrievalOnlyPolicy
}

func hasKey(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func combinedProviders(custom map[string]*customSearchProvider) []string {
	out := append([]string{}, ResolvedProviders...)
	out = append(out, mapKeys(custom)...)
	return out
}

func loadSearchConfig() (*searchConfig, error) {
	root, err := ReadConfigRoot()
	if err != nil {
		return nil, err
	}
	path := ConfigPath()
	policy, err := LoadRetrievalOnlyPolicy()
	if err != nil {
		return nil, err
	}
	cfg := &searchConfig{provider: Auto, custom: map[string]*customSearchProvider{}, retrievalOnly: policy}
	if root == nil {
		cfg.allowedBeforePolicy = combinedProviders(cfg.custom)
		if policy.Enabled {
			cfg.allowed = withoutModelSearchProviders(cfg.allowedBeforePolicy)
		} else {
			cfg.allowed = cfg.allowedBeforePolicy
		}
		return cfg, nil
	}
	if m, ok := root["searchModel"].(string); ok {
		cfg.searchModel = jsTrim(m)
	}
	cfg.custom, err = parseCustomSearchProviders(root["customSearchProviders"], path)
	if err != nil {
		return nil, err
	}
	combined := combinedProviders(cfg.custom)
	if ws, present := root["webSearch"]; present {
		obj, ok := ws.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("webSearch in %s must be an object", path)
		}
		if hasKey(obj, "allowedProviders") {
			list, _ := obj["allowedProviders"].([]any)
			cfg.allowedBeforePolicy, err = normalizeResolvedProviderList(list, "webSearch.allowedProviders in "+path, cfg.custom)
			if err != nil {
				return nil, err
			}
		}
	}
	if cfg.allowedBeforePolicy == nil {
		cfg.allowedBeforePolicy = combined
	}
	cfg.allowed = cfg.allowedBeforePolicy
	if policy.Enabled {
		var skipped []string
		for _, p := range cfg.allowedBeforePolicy {
			if isModelSearchProvider(p) {
				skipped = append(skipped, p)
			}
		}
		cfg.allowed = withoutModelSearchProviders(cfg.allowedBeforePolicy)
		if len(cfg.allowed) == 0 {
			return nil, retrievalOnlyExhaustedError("search", skipped, policy)
		}
	}
	cfg.configured = hasKey(root, "searchProvider") || hasKey(root, "provider")
	raw := root["searchProvider"]
	if raw == nil {
		raw = root["provider"]
	}
	cfg.provider, err = normalizeProviderSelectionWithCustom(raw, "provider in "+path, cfg.custom, cfg.allowed)
	if err != nil {
		return nil, err
	}
	if policy.Enabled {
		for _, key := range []string{"searchProvider", "provider"} {
			if hasKey(root, key) {
				sel, err := normalizeProviderSelectionWithCustom(root[key], "provider in "+path, cfg.custom, cfg.allowed)
				if err != nil {
					return nil, err
				}
				if err := assertNoModelSearchProviders(sel, key+" in "+path, policy); err != nil {
					return nil, err
				}
			}
		}
	}
	if hasKey(root, "searchRouting") {
		cfg.routing, err = normalizeSearchRouting(root["searchRouting"], path, cfg.custom, cfg.allowed)
		if err != nil {
			return nil, err
		}
		if policy.Enabled {
			var skipped []string
			for _, p := range cfg.routing.Providers {
				if isModelSearchProvider(p) {
					skipped = append(skipped, p)
				}
			}
			kept := withoutModelSearchProviders(cfg.routing.Providers)
			if len(kept) == 0 {
				return nil, retrievalOnlyExhaustedError("search", skipped, policy)
			}
			cfg.routing.Providers = kept
		}
	}
	if cfg.allowedBeforePolicy != nil {
		for _, key := range []string{"searchProvider", "provider"} {
			if hasKey(root, key) {
				sel, _ := normalizeProviderSelectionWithCustom(root[key], "provider in "+path, cfg.custom, cfg.allowed)
				if err := AssertProviderSelectionAllowed(sel, key+" in "+path, cfg.allowed); err != nil {
					return nil, err
				}
			}
		}
		if cfg.routing != nil {
			if err := AssertProviderSelectionAllowed(ProviderSelection{List: cfg.routing.Providers}, "searchRouting.providers in "+path, cfg.allowed); err != nil {
				return nil, err
			}
		}
	}
	return cfg, nil
}

func normalizeSearchRouting(value any, path string, custom map[string]*customSearchProvider, allowed []string) (*SearchRouting, error) {
	raw, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("searchRouting in %s must be an object", path)
	}
	list, _ := raw["providers"].([]any)
	providers, err := normalizeResolvedProviderList(list, "searchRouting.providers in "+path, custom)
	if err != nil {
		return nil, err
	}
	r := &SearchRouting{Providers: providers}
	if v, present := raw["useCurrentModel"]; present {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("searchRouting.useCurrentModel in %s must be a boolean", path)
		}
		r.UseCurrentModel = &b
	}
	kinds, ok := raw["fallbackOn"].([]any)
	if !ok || len(kinds) == 0 {
		return nil, fmt.Errorf("searchRouting.fallbackOn in %s must be a non-empty array", path)
	}
	for _, k := range kinds {
		s, ok := k.(string)
		if !ok || !sliceHas(validRoutingKinds, s) {
			return nil, fmt.Errorf("searchRouting.fallbackOn in %s may only contain transient, quota, network, invalid-response, unsupported, empty, or domain-miss", path)
		}
		if !sliceHas(r.FallbackOn, s) {
			r.FallbackOn = append(r.FallbackOn, s)
		}
	}
	if v, present := raw["timeoutMs"]; present {
		f, ok := v.(float64)
		if !ok || f != float64(int64(f)) || f < 1 || f > maxRoutingTimeoutMs {
			return nil, fmt.Errorf("searchRouting.timeoutMs in %s must be an integer from 1 through %d", path, maxRoutingTimeoutMs)
		}
		r.TimeoutMs = int64(f)
	}
	return r, nil
}

// AssertProviderSelectionAllowed rejects a selection that names a provider outside
// webSearch.allowedProviders. A nil allowed list allows everything.
func AssertProviderSelectionAllowed(sel ProviderSelection, label string, allowed []string) error {
	if allowed == nil {
		return nil
	}
	var requested []string
	if sel.IsList() {
		requested = sel.List
	} else if sel.Name != "auto" && sel.Name != "all" && sel.Name != "" {
		requested = []string{sel.Name}
	}
	var disabled []string
	for _, p := range requested {
		if !sliceHas(allowed, p) {
			disabled = append(disabled, p)
		}
	}
	if len(disabled) == 0 {
		return nil
	}
	what := fmt.Sprintf(`references disabled provider "%s"`, disabled[0])
	if len(disabled) > 1 {
		what = "references disabled providers: " + strings.Join(disabled, ", ")
	}
	return fmt.Errorf("%s %s; allowed by webSearch.allowedProviders: %s", label, what, strings.Join(allowed, ", "))
}

// AllowedSearchProviders is the allowlist, or every built-in provider plus configured custom ones.
func AllowedSearchProviders() ([]string, error) {
	cfg, err := loadSearchConfig()
	if err != nil {
		return nil, err
	}
	return cfg.allowed, nil
}

func errNotPorted(provider string) *UnsupportedError {
	return unsupported(ProviderLabel(provider) + " search provider")
}

var (
	statusRE            = regexp.MustCompile(`(?i)\b(?:error|status|http)\s+(\d{3})\b`)
	unsupportedSearchRE = regexp.MustCompile(`(?i)(?:web[_ -]?search|web[_ -]?search_preview|(?:the )?tool)\b.*\b(?:unsupported|not supported|does not support|doesn't support|unknown|unrecognized|unavailable|not found)|\b(?:unsupported|not supported|does not support|doesn't support|unknown|unrecognized|unavailable|not found)\b.*\b(?:web[_ -]?search|web[_ -]?search_preview|(?:the )?tool)`)
	credentialRE        = regexp.MustCompile(`(?:api )?key (?:not found|missing)|credential resolution`)
	xaiQuotaRE          = regexp.MustCompile(`spending[- ]limit|(?:no|out of) credits?|insufficient quota|quota (?:exceeded|exhausted)|credits? (?:exhausted|depleted|used up)`)
	rateLimitRE         = regexp.MustCompile(`rate limit|quota|too many requests`)
	authTextRE          = regexp.MustCompile(`unauthorized|forbidden|permission denied`)
	badRequestRE        = regexp.MustCompile(`bad request|invalid request`)
	invalidResponseRE   = regexp.MustCompile(`invalid json|no parseable response|no parseable results|invalid response|returned empty response|no web_search_call`)
	transientTextRE     = regexp.MustCompile(`temporar|service unavailable|server error`)
	networkTextRE       = regexp.MustCompile(`fetch failed|network|econnreset|econnrefused|enotfound|etimedout|timed out|socket`)
	configTextRE        = regexp.MustCompile(`invalid or missing|invalid config|failed to parse|must be an? |configuration`)
)

// ClassifyProviderError maps a provider failure to a SearchProviderError kind, which decides
// whether configured routing falls through to the next provider.
func ClassifyProviderError(provider string, err error) *SearchProviderError {
	var already *SearchProviderError
	if errors.As(err, &already) {
		return already
	}
	message := err.Error()
	lower := strings.ToLower(message)
	status := 0
	if m := statusRE.FindStringSubmatch(message); m != nil {
		status, _ = strconv.Atoi(m[1])
	}
	kind := "unknown"
	var credErr *CredentialResolutionError
	var netErr interface{ Timeout() bool }
	switch {
	case errors.As(err, &credErr) || credentialRE.MatchString(lower):
		kind = "credential"
	case isAbortError(err):
		kind = "aborted"
	case provider == "xai" && status == 403 && xaiQuotaRE.MatchString(lower):
		kind = "quota"
	case status == 401 || status == 403:
		kind = "auth"
	case provider == "openai" && (status == 400 || status == 422) && unsupportedSearchRE.MatchString(lower):
		kind = "unsupported"
	case status == 400 || status == 422:
		kind = "invalid-request"
	case status == 402 || status == 429 || (provider == "tavily" && status == 432):
		kind = "quota"
	case status == 408 || status == 425 || status >= 500 && status != 0:
		kind = "transient"
	case rateLimitRE.MatchString(lower):
		kind = "quota"
	case authTextRE.MatchString(lower):
		kind = "auth"
	case badRequestRE.MatchString(lower):
		kind = "invalid-request"
	case invalidResponseRE.MatchString(lower):
		kind = "invalid-response"
	case transientTextRE.MatchString(lower):
		kind = "transient"
	case errors.As(err, &netErr) || networkTextRE.MatchString(lower):
		kind = "network"
	case configTextRE.MatchString(lower):
		kind = "config"
	}
	return &SearchProviderError{Provider: provider, Kind: kind, Status: status, Message: message, Cause: err}
}

func isProviderAvailable(provider string, cfg *searchConfig) bool {
	if custom, ok := cfg.custom[provider]; ok {
		return isCustomSearchProviderAvailable(provider, custom)
	}
	d := providerTable[provider]
	return d != nil && d.available()
}

func searchWithResolvedProvider(ctx context.Context, provider, query string, o FullSearchOptions, cfg *searchConfig) (*ProviderSearchResponse, error) {
	if custom, ok := cfg.custom[provider]; ok {
		r, err := searchWithCustomProvider(ctx, provider, custom, query, o.SearchOptions)
		if err != nil {
			return nil, err
		}
		return &ProviderSearchResponse{SearchResponse: *r, Provider: provider}, nil
	}
	d := providerTable[provider]
	if d == nil {
		if isRemovedSearchProvider(provider) {
			return nil, errors.New(removedSearchProviderMessage(provider))
		}
		return nil, unknownProviderError(provider, cfg.allowed)
	}
	if d.search == nil {
		return nil, errNotPorted(provider)
	}
	r, err := d.search(ctx, query, o.SearchOptions)
	if err != nil {
		return nil, err
	}
	return &ProviderSearchResponse{SearchResponse: *r, Provider: provider}, nil
}

func searchWithProviders(ctx context.Context, query string, o FullSearchOptions, selected []string, cfg *searchConfig) (*AttributedSearchResponse, error) {
	allowed := cfg.allowed
	providers := selected
	if providers == nil {
		for _, p := range AllSearchProviders {
			if !sliceHas(RemovedSearchProviders, p) && sliceHas(allowed, p) && isProviderAvailable(p, cfg) {
				providers = append(providers, p)
			}
		}
	}
	if len(providers) == 0 {
		if cfg.retrievalOnly.Enabled {
			skipped := modelProvidersSkippedByPolicy(AllSearchProviders, cfg.allowedBeforePolicy)
			if len(skipped) > 0 {
				return nil, retrievalOnlyExhaustedError("search", skipped, cfg.retrievalOnly)
			}
		}
		return nil, errors.New(`No configured search provider available for provider "all". Parallel MCP, degoog, DuckDuckGo, Kimi, AnySearch, xAI, Mistral, You.com, Valyu, Baizhi, Z.ai, Keenable, Ceramic, DeepSeek, Linkup, 9router, Cloudflare, Tabstack, and custom providers are excluded.`)
	}
	// A provider this port lacks refuses the whole call before any provider is contacted:
	// answering from the others would pass for the original's aggregate.
	for _, p := range providers {
		if _, custom := cfg.custom[p]; custom {
			continue
		}
		if d := providerTable[p]; d == nil || d.search == nil {
			if d == nil {
				return nil, errors.New(removedSearchProviderMessage(p))
			}
			return nil, errNotPorted(p)
		}
	}
	responses := make([]*ProviderSearchResponse, len(providers))
	errs := make([]error, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			defer recoverInto(ProviderLabel(p)+" search", func(err error) { responses[i], errs[i] = nil, err })
			responses[i], errs[i] = searchWithResolvedProvider(ctx, p, query, o, cfg)
		}(i, p)
	}
	wg.Wait()
	if ctx.Err() != nil || isAbortError(ctx.Err()) {
		return nil, errors.New("Aborted")
	}
	var successes []ProviderSearchResponse
	var failures []ProviderSearchFailure
	for i := range providers {
		if errs[i] != nil {
			failures = append(failures, ProviderSearchFailure{providers[i], errs[i].Error()})
		} else {
			successes = append(successes, *responses[i])
		}
	}
	if len(successes) == 0 {
		label := "All-provider"
		if selected != nil {
			label = "Selected-provider"
		}
		lines := make([]string, len(failures))
		for i, f := range failures {
			lines[i] = ProviderLabel(f.Provider) + ": " + f.Error
		}
		return nil, fmt.Errorf("%s search failed:\n  - %s", label, strings.Join(lines, "\n  - "))
	}
	out := &AttributedSearchResponse{Provider: "all", ProviderResponses: successes, ProviderErrors: failures}
	out.Results = []SearchResult{}
	seenResults, seenInline := map[string]bool{}, map[string]bool{}
	for _, r := range successes {
		for _, x := range r.Results {
			if !seenResults[x.URL] {
				seenResults[x.URL] = true
				out.Results = append(out.Results, x)
			}
		}
		for _, c := range r.InlineContent {
			if !seenInline[c.URL] {
				seenInline[c.URL] = true
				out.InlineContent = append(out.InlineContent, c)
			}
		}
	}
	var sections []string
	for _, r := range successes {
		answer := r.Answer
		if answer == "" {
			answer = "(No answer text returned.)"
		}
		sections = append(sections, "## "+ProviderLabel(r.Provider)+"\n\n"+answer)
	}
	if len(failures) > 0 {
		lines := make([]string, len(failures))
		for i, f := range failures {
			lines[i] = "- **" + ProviderLabel(f.Provider) + ":** " + f.Error
		}
		sections = append(sections, "## Provider errors\n\n"+strings.Join(lines, "\n"))
	}
	out.Answer = strings.Join(sections, "\n\n")
	return out, nil
}

// weakResult reports a successful response that a route may still move past: no results and
// no answer ("empty"), or no result on a requested domain ("domain-miss").
func weakResult(response *SearchResponse, domainFilter []string) (empty, domainMiss bool) {
	empty = len(response.Results) == 0 && strings.TrimSpace(response.Answer) == ""
	var wanted []string
	for _, d := range domainFilter {
		if strings.HasPrefix(strings.TrimSpace(d), "-") {
			continue
		}
		if n := NormalizeDomain(d); n != "" {
			wanted = append(wanted, n)
		}
	}
	domainMiss = len(wanted) > 0
	if domainMiss {
		for _, r := range response.Results {
			u, err := ParseURL(r.URL, nil)
			if err != nil {
				continue
			}
			host := strings.ToLower(JSHostname(u))
			for _, d := range wanted {
				if hostMatchesDomain(host, d) {
					domainMiss = false
					break
				}
			}
			if !domainMiss {
				break
			}
		}
	}
	return empty, domainMiss
}

func searchWithConfiguredRouting(ctx context.Context, query string, o FullSearchOptions, routing *SearchRouting, cfg *searchConfig) (*AttributedSearchResponse, error) {
	deadline := ctx
	var cancel context.CancelFunc = func() {}
	if routing.TimeoutMs > 0 {
		deadline, cancel = context.WithTimeout(ctx, time.Duration(routing.TimeoutMs)*time.Millisecond)
	}
	defer cancel()
	timedOut := func() bool { return deadline.Err() == context.DeadlineExceeded && ctx.Err() == nil }
	var diagnostics []string
	var firstWeak *AttributedSearchResponse
	for _, provider := range routing.Providers {
		if timedOut() {
			diagnostics = append(diagnostics, fmt.Sprintf("routing timeout after %dms", routing.TimeoutMs))
			break
		}
		if ctx.Err() != nil {
			return nil, abortError(ctx.Err())
		}
		if !isProviderAvailable(provider, cfg) {
			diagnostics = append(diagnostics, provider+": unavailable")
			continue
		}
		r, err := searchWithResolvedProvider(deadline, provider, query, o, cfg)
		if err == nil {
			empty, miss := weakResult(&r.SearchResponse, o.DomainFilter)
			kind := ""
			if empty && sliceHas(routing.FallbackOn, "empty") {
				kind = "empty"
			} else if miss && sliceHas(routing.FallbackOn, "domain-miss") {
				kind = "domain-miss"
			}
			if kind == "" {
				return &AttributedSearchResponse{SearchResponse: r.SearchResponse, Provider: provider}, nil
			}
			diagnostics = append(diagnostics, fmt.Sprintf("%s [%s]", provider, kind))
			if firstWeak == nil {
				firstWeak = &AttributedSearchResponse{SearchResponse: r.SearchResponse, Provider: provider}
			}
			continue
		}
		if timedOut() {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: routing timeout after %dms", provider, routing.TimeoutMs))
			break
		}
		if u := asUnsupported(err); u != nil {
			return nil, u
		}
		var credErr *CredentialResolutionError
		if errors.As(err, &credErr) && ctx.Err() == nil {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: unavailable (%s)", provider, err.Error()))
			continue
		}
		classified := ClassifyProviderError(provider, err)
		diagnostics = append(diagnostics, fmt.Sprintf("%s [%s]: %s", provider, classified.Kind, err.Error()))
		if !sliceHas(routing.FallbackOn, classified.Kind) {
			return nil, classified
		}
	}
	if firstWeak != nil {
		return firstWeak, nil
	}
	return nil, fmt.Errorf("Configured search routing exhausted:\n  - %s", strings.Join(diagnostics, "\n  - "))
}

// Search runs one query: an explicit provider, a list, "all", the configured provider or routing,
// or the automatic order.
func Search(ctx context.Context, query string, o FullSearchOptions) (*AttributedSearchResponse, error) {
	// A caller that is already gone gets an abort before any configuration or network work.
	if err := ctx.Err(); err != nil {
		return nil, abortError(err)
	}
	cfg, err := loadSearchConfig()
	if err != nil {
		return nil, err
	}
	provider := o.Provider
	if provider.IsList() {
		// keep
	} else if provider.Name == "" || provider.Name == "auto" {
		provider = cfg.provider
	}
	if cfg.retrievalOnly.Enabled {
		if err := assertNoModelSearchProviders(provider, "", cfg.retrievalOnly); err != nil {
			return nil, err
		}
	}
	if err := AssertProviderSelectionAllowed(provider, "Requested provider", cfg.allowed); err != nil {
		return nil, err
	}
	if provider.IsList() {
		anyList := make([]any, len(provider.List))
		for i, s := range provider.List {
			anyList[i] = s
		}
		names, err := normalizeResolvedProviderList(anyList, "provider", cfg.custom)
		if err != nil {
			return nil, err
		}
		return searchWithProviders(ctx, query, o, names, cfg)
	}
	if provider.Name == "all" {
		return searchWithProviders(ctx, query, o, nil, cfg)
	}
	if provider.Name != "auto" && provider.Name != "" {
		r, err := searchWithResolvedProvider(ctx, provider.Name, query, o, cfg)
		if err != nil {
			return nil, err
		}
		return &AttributedSearchResponse{SearchResponse: r.SearchResponse, Provider: provider.Name}, nil
	}
	if !cfg.configured && cfg.routing != nil {
		return searchWithConfiguredRouting(ctx, query, o, cfg.routing, cfg)
	}
	return searchAuto(ctx, query, o, cfg)
}

// autoOrder is the automatic provider order of the original.
var autoOrder = []string{"searxng", "openai", "exa", "brave", "parallel", "tinyfish", "searchinfinity", "querit", "tavily", "firecrawl", "jina", "kagi", "bocha", "ollama", "perplexity", "gemini"}

func searchAuto(ctx context.Context, query string, o FullSearchOptions, cfg *searchConfig) (*AttributedSearchResponse, error) {
	var fallbackErrors []string
	var firstEmpty *AttributedSearchResponse
	allowed := cfg.allowed
	if allowed == nil {
		allowed = ResolvedProviders
	}
	for _, p := range autoOrder {
		if cfg.retrievalOnly.Enabled && isModelSearchProvider(p) {
			continue
		}
		if !sliceHas(allowed, p) || !isProviderAvailable(p, cfg) {
			continue
		}
		r, err := searchWithResolvedProvider(ctx, p, query, o, cfg)
		if err != nil {
			var credErr *CredentialResolutionError
			if asUnsupported(err) != nil || errors.As(err, &credErr) && p == "exa" || isAbortError(err) {
				return nil, err
			}
			fallbackErrors = append(fallbackErrors, ProviderLabel(p)+": "+err.Error())
			continue
		}
		response := &AttributedSearchResponse{SearchResponse: r.SearchResponse, Provider: p}
		if empty, _ := weakResult(&r.SearchResponse, nil); empty {
			if firstEmpty == nil {
				firstEmpty = response
			}
			continue
		}
		return response, nil
	}
	if firstEmpty != nil {
		return firstEmpty, nil
	}
	if len(fallbackErrors) > 0 {
		return nil, fmt.Errorf("Auto provider search failed:\n  - %s", strings.Join(fallbackErrors, "\n  - "))
	}
	if cfg.retrievalOnly.Enabled {
		skipped := modelProvidersSkippedByPolicy([]string{"openai", "gemini"}, cfg.allowedBeforePolicy)
		if len(skipped) > 0 {
			return nil, retrievalOnlyExhaustedError("search", skipped, cfg.retrievalOnly)
		}
	}
	return nil, errors.New("No search provider available. Either:\n" +
		"  1. Set braveApiKey, tavilyApiKey, kagiApiKey, perplexityApiKey, or exaApiKey in " + ConfigPath() + "\n" +
		"  2. Set BRAVE_API_KEY, TAVILY_API_KEY, KAGI_API_KEY, PERPLEXITY_API_KEY, or EXA_API_KEY env vars\n" +
		"  3. Allow \"exa\" in webSearch.allowedProviders to use the keyless Exa MCP (queries go to mcp.exa.ai)\n" +
		"  4. Explicitly select provider: \"duckduckgo\" for keyless DuckDuckGo search, or a custom provider from customSearchProviders")
}
