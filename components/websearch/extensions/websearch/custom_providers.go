package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Custom search and page-reader providers (custom-search.ts, custom-fetch.ts,
// custom-provider-request.ts). A provider is configured under customSearchProviders or
// customFetchProviders in web-search.json and consists of an HTTP request plus the JSON paths
// where the response carries its results. Custom search providers run only when named.

const customProviderDocs = "https://github.com/nicobailon/pi-web-access/blob/main/docs/custom-providers.md#"

var (
	customProviderNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	customPlaceholderRE  = regexp.MustCompile(`\{([a-z]+)\}`)
)

// REMOVED_SEARCH_PROVIDERS are the built-in search providers removed in 0.49.0.
var RemovedSearchProviders = []string{"serper", "serpapi", "serply", "searchapi", "serpbase", "autom", "cloro", "xcrawl", "serpdive", "search1api", "outcrawl", "sofya", "specstream", "brightdata"}

// removedSearchProviderMessage is the error for naming a removed built-in search provider.
func removedSearchProviderMessage(name string) string {
	unlocker := ""
	if name == "brightdata" {
		unlocker = " Bright Data Web Unlocker page fetches still work."
	}
	return fmt.Sprintf("%s was removed as a built-in provider. Add it as a custom provider: see %s%s; define it under customSearchProviders in web-search.json to use it.%s",
		name, customProviderDocs, name, unlocker)
}

// RemovedFetchProviders are the fetch providers removed in 0.49.0.
var removedFetchProviders = []string{"search1api", "specstream"}

type customProviderRequest struct {
	URL             string
	Method          string
	APIKey          string
	HasAPIKey       bool
	APIKeyHeader    string
	APIKeyPrefix    string
	HasAPIKeyPrefix bool
	APIKeyQuery     string
	Headers         map[string]string
	Query           map[string]string
	Body            map[string]any
	HasBody         bool
}

type customSearchFields struct {
	Title      string
	URL        string
	Snippet    string
	HasSnippet bool
}

type customSearchProvider struct {
	customProviderRequest
	Results string
	Fields  customSearchFields
}

type customFetchProvider struct {
	customProviderRequest
	Content  string
	Title    string
	HasTitle bool
	Error    string
	HasError bool
}

func customConfigErr(err error, path string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, path) {
		return err
	}
	return fmt.Errorf("%s (in %s)", msg, path)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// parseCustomProviders validates a customSearchProviders/customFetchProviders section.
func parseCustomProviders[T any](section string, value any, reserved []string, path string, parseEntry func(value any, label, path string) (T, error)) (map[string]T, error) {
	out := map[string]T{}
	if value == nil {
		return out, nil
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s in %s must be an object", section, path)
	}
	for _, name := range sortedKeys(obj) {
		label := section + "." + name
		if !customProviderNameRE.MatchString(name) {
			return nil, fmt.Errorf(`%s: a provider name may contain only lowercase letters, digits, and "-" (in %s)`, label, path)
		}
		if sliceHas(reserved, name) {
			return nil, fmt.Errorf(`%s: "%s" is already a built-in provider name (in %s)`, label, name, path)
		}
		entry, err := parseEntry(obj[name], label, path)
		if err != nil {
			return nil, customConfigErr(err, path)
		}
		out[name] = entry
	}
	return out, nil
}

func parseCustomSearchProviders(value any, path string) (map[string]*customSearchProvider, error) {
	reserved := append([]string{"auto", "all"}, ResolvedProviders...)
	return parseCustomProviders("customSearchProviders", value, reserved, path, parseCustomSearchEntry)
}

func parseCustomFetchProviders(value any, path string) (map[string]*customFetchProvider, error) {
	reserved := append(append([]string{}, fetchProviders...), removedFetchProviders...)
	return parseCustomProviders("customFetchProviders", value, reserved, path, parseCustomFetchEntry)
}

func parseCustomSearchEntry(value any, label, path string) (*customSearchProvider, error) {
	req, err := parseCustomProviderRequest(value, label, path, []string{"results", "fields"})
	if err != nil {
		return nil, err
	}
	entry, _ := value.(map[string]any)
	results := ""
	if raw, present := entry["results"]; present {
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s.results must be a string path", label)
		}
		results = s
	}
	rawFields, present := entry["fields"]
	if !present {
		return nil, fmt.Errorf("%s.fields must be an object with title and url", label)
	}
	fields, ok := rawFields.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.fields must be an object with title and url", label)
	}
	var unknown []string
	for k := range fields {
		if k != "title" && k != "url" && k != "snippet" {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		word := "field"
		if len(unknown) != 1 {
			word = "fields"
		}
		return nil, fmt.Errorf("%s.fields has unknown %s: %s", label, word, strings.Join(unknown, ", "))
	}
	title, titleOK, err := optionalCustomString(fields, "title", label+".fields")
	if err != nil {
		return nil, err
	}
	resultURL, urlOK, err := optionalCustomString(fields, "url", label+".fields")
	if err != nil {
		return nil, err
	}
	if !titleOK || !urlOK {
		return nil, fmt.Errorf("%s.fields needs title and url", label)
	}
	snippet, hasSnippet, err := optionalCustomString(fields, "snippet", label+".fields")
	if err != nil {
		return nil, err
	}
	return &customSearchProvider{
		customProviderRequest: *req,
		Results:               results,
		Fields:                customSearchFields{Title: title, URL: resultURL, Snippet: snippet, HasSnippet: hasSnippet},
	}, nil
}

func parseCustomFetchEntry(value any, label, path string) (*customFetchProvider, error) {
	req, err := parseCustomProviderRequest(value, label, path, []string{"content", "title", "error"})
	if err != nil {
		return nil, err
	}
	entry, _ := value.(map[string]any)
	content, hasContent, err := optionalCustomString(entry, "content", label)
	if err != nil {
		return nil, err
	}
	if !hasContent {
		return nil, fmt.Errorf("%s.content is required", label)
	}
	title, hasTitle, err := optionalCustomString(entry, "title", label)
	if err != nil {
		return nil, err
	}
	errField, hasError, err := optionalCustomString(entry, "error", label)
	if err != nil {
		return nil, err
	}
	return &customFetchProvider{customProviderRequest: *req, Content: content, Title: title, HasTitle: hasTitle, Error: errField, HasError: hasError}, nil
}

// optionalCustomString reads an optional non-empty string field. The bool reports presence.
func optionalCustomString(entry map[string]any, key, label string) (string, bool, error) {
	raw, present := entry[key]
	if !present {
		return "", false, nil
	}
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false, fmt.Errorf("%s.%s must be a non-empty string", label, key)
	}
	return s, true, nil
}

func parseCustomStringMap(entry map[string]any, key, label string) (map[string]string, error) {
	out := map[string]string{}
	raw, present := entry[key]
	if !present {
		return out, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s must be an object of strings", label, key)
	}
	for _, name := range sortedKeys(obj) {
		s, ok := obj[name].(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s.%s must be a string", label, key, name)
		}
		out[name] = s
	}
	return out, nil
}

var customRequestKeys = []string{"url", "method", "apiKey", "apiKeyHeader", "apiKeyPrefix", "apiKeyQuery", "headers", "query", "body"}

func parseCustomProviderRequest(value any, label, path string, resultKeys []string) (*customProviderRequest, error) {
	entry, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object", label)
	}
	var unknown []string
	for k := range entry {
		if !sliceHas(customRequestKeys, k) && !sliceHas(resultKeys, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		word := "field"
		if len(unknown) != 1 {
			word = "fields"
		}
		return nil, fmt.Errorf("%s has unknown %s: %s", label, word, strings.Join(unknown, ", "))
	}
	rawURL, hasURL, err := optionalCustomString(entry, "url", label)
	if err != nil {
		return nil, err
	}
	if !hasURL {
		return nil, fmt.Errorf("%s.url is required", label)
	}
	// Validated like a base URL, but sent as configured: a trailing slash may be part of the endpoint.
	if _, err := ResolveAPIBaseURL(APIBaseURLOptions{ConfigKey: label + ".url", ConfiguredValue: rawURL, DefaultValue: rawURL}); err != nil {
		return nil, err
	}
	req := &customProviderRequest{URL: strings.TrimSpace(rawURL), Method: "GET", Headers: map[string]string{}, Query: map[string]string{}}
	method := any("GET")
	if raw, present := entry["method"]; present {
		method = raw
	}
	if s, ok := method.(string); !ok || (s != "GET" && s != "POST") {
		return nil, fmt.Errorf(`%s.method must be "GET" or "POST"`, label)
	} else {
		req.Method = s
	}
	req.APIKey, req.HasAPIKey, err = optionalCustomString(entry, "apiKey", label)
	if err != nil {
		return nil, err
	}
	req.APIKeyHeader, _, err = optionalCustomString(entry, "apiKeyHeader", label)
	if err != nil {
		return nil, err
	}
	if raw, present := entry["apiKeyPrefix"]; present {
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s.apiKeyPrefix must be a string", label)
		}
		req.APIKeyPrefix, req.HasAPIKeyPrefix = s, true
	}
	req.APIKeyQuery, _, err = optionalCustomString(entry, "apiKeyQuery", label)
	if err != nil {
		return nil, err
	}
	if !req.HasAPIKey && (req.APIKeyHeader != "" || req.APIKeyQuery != "" || req.HasAPIKeyPrefix) {
		return nil, fmt.Errorf("%s sets where the API key goes but has no apiKey", label)
	}
	if req.HasAPIKey && (req.APIKeyHeader == "") == (req.APIKeyQuery == "") {
		return nil, fmt.Errorf("%s.apiKey needs exactly one of apiKeyHeader or apiKeyQuery", label)
	}
	if req.HasAPIKeyPrefix && req.APIKeyHeader == "" {
		return nil, fmt.Errorf("%s.apiKeyPrefix needs apiKeyHeader", label)
	}
	if raw, present := entry["body"]; present {
		if req.Method != "POST" {
			return nil, fmt.Errorf(`%s.body needs method "POST"`, label)
		}
		body, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s.body must be a JSON object", label)
		}
		req.Body, req.HasBody = body, true
	}
	if req.Headers, err = parseCustomStringMap(entry, "headers", label); err != nil {
		return nil, err
	}
	if req.Query, err = parseCustomStringMap(entry, "query", label); err != nil {
		return nil, err
	}
	return req, nil
}

// readPath reads a dot path such as "results.0.content"; a numeric segment indexes an array.
func readPath(value any, path string) any {
	if path == "" {
		return value
	}
	current := value
	for _, key := range strings.Split(path, ".") {
		switch c := current.(type) {
		case []any:
			if !digitsOnly.MatchString(key) {
				return nil
			}
			idx := 0
			for _, r := range key {
				idx = idx*10 + int(r-'0')
			}
			if idx < 0 || idx >= len(c) {
				return nil
			}
			current = c[idx]
		case map[string]any:
			v, ok := c[key]
			if !ok {
				return nil
			}
			current = v
		default:
			return nil
		}
	}
	return current
}

func fillPlaceholders(template string, placeholders map[string]any) string {
	return customPlaceholderRE.ReplaceAllStringFunc(template, func(match string) string {
		key := match[1 : len(match)-1]
		v, ok := placeholders[key]
		if !ok {
			return match
		}
		return fmt.Sprint(v)
	})
}

// fillBody replaces placeholders in a body value; an exact numeric placeholder stays a number.
func fillBody(value any, placeholders map[string]any) any {
	switch v := value.(type) {
	case string:
		if m := customPlaceholderRE.FindStringSubmatch(v); m != nil && m[0] == v {
			if p, ok := placeholders[m[1]]; ok {
				switch p.(type) {
				case int, int64, float64:
					return p
				}
			}
		}
		return fillPlaceholders(v, placeholders)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = fillBody(item, placeholders)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = fillBody(item, placeholders)
		}
		return out
	}
	return value
}

func resolveCustomProviderKey(ctx context.Context, name, section string, cfg *customProviderRequest) (string, bool, error) {
	if !cfg.HasAPIKey {
		return "", false, nil
	}
	key, err := ResolveCredential(ctx, CredentialOptions{Provider: name, ConfiguredValue: cfg.APIKey})
	if err != nil {
		return "", false, err
	}
	if key == "" {
		return "", false, fmt.Errorf("%s API key not found: set apiKey in %s.%s", name, section, name)
	}
	return key, true, nil
}

func customTimeoutError(name string, timeoutMs int64) error {
	return fmt.Errorf("%s request timed out after %ss", name, formatNumber(float64(timeoutMs)/1000))
}

// sendCustomProviderRequest sends the configured request and returns the parsed JSON reply,
// with the key redacted from any error.
func sendCustomProviderRequest(ctx context.Context, name string, cfg *customProviderRequest, placeholders map[string]any, apiKey string, hasKey bool, timeoutMs int64) (any, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for _, key := range sortedStringMapKeys(cfg.Query) {
		q.Set(key, fillPlaceholders(cfg.Query[key], placeholders))
	}
	if hasKey && cfg.APIKeyQuery != "" {
		q.Set(cfg.APIKeyQuery, apiKey)
	}
	u.RawQuery = q.Encode()
	redact := func(text string) string { return RedactCredential(text, apiKey) }
	headers := http.Header{}
	headers.Set("Accept", "application/json")
	// Replacing through Set keeps header names case-insensitive, so a configured
	// "content-type" is not sent twice.
	for _, key := range sortedStringMapKeys(cfg.Headers) {
		headers.Set(key, cfg.Headers[key])
	}
	var body []byte
	if cfg.HasBody {
		headers.Set("Content-Type", "application/json")
		payload, err := json.Marshal(fillBody(cfg.Body, placeholders))
		if err != nil {
			return nil, err
		}
		body = payload
	}
	var credHeaders []string
	if hasKey && cfg.APIKeyHeader != "" {
		headers.Set(cfg.APIKeyHeader, cfg.APIKeyPrefix+apiKey)
		credHeaders = append(credHeaders, cfg.APIKeyHeader)
	}
	var credQuery []string
	if hasKey && cfg.APIKeyQuery != "" {
		credQuery = append(credQuery, cfg.APIKeyQuery)
	}
	tctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	resp, err := FetchWithCredentialRedirects(tctx, u.String(), RequestInit{Method: cfg.Method, Header: headers, Body: body}, credHeaders, credQuery...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("Aborted")
		}
		if tctx.Err() == context.DeadlineExceeded {
			return nil, customTimeoutError(name, timeoutMs)
		}
		msg := redact(err.Error())
		if msg == err.Error() {
			return nil, err
		}
		return nil, &redactedError{msg, err}
	}
	text, readErr := readBody(resp)
	if readErr != nil {
		if ctx.Err() != nil {
			return nil, errors.New("Aborted")
		}
		if tctx.Err() == context.DeadlineExceeded {
			return nil, customTimeoutError(name, timeoutMs)
		}
		return nil, &redactedError{redact(readErr.Error()), readErr}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s API error %d: %s", name, resp.StatusCode, jsSlice(redact(text), 0, 300))
	}
	var data any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return nil, fmt.Errorf("%s API returned invalid JSON", name)
	}
	return data, nil
}

func sortedStringMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isCustomSearchProviderAvailable(name string, cfg *customSearchProvider) bool {
	if !cfg.HasAPIKey {
		return true
	}
	return HasCredentialSource(CredentialOptions{Provider: name, ConfiguredValue: cfg.APIKey})
}

// searchWithCustomProvider queries a customSearchProviders entry.
func searchWithCustomProvider(ctx context.Context, name string, cfg *customSearchProvider, query string, o SearchOptions) (*SearchResponse, error) {
	apiKey, hasKey, err := resolveCustomProviderKey(ctx, name, "customSearchProviders", &cfg.customProviderRequest)
	if err != nil {
		return nil, err
	}
	numResults := NormalizeSearchResultCount(o.NumResults)
	count := numResults
	if len(o.DomainFilter) > 0 {
		count = min(20, numResults+5)
	}
	data, err := sendCustomProviderRequest(ctx, name, &cfg.customProviderRequest, map[string]any{"query": query, "count": count}, apiKey, hasKey, 60_000)
	if err != nil {
		return nil, err
	}
	entriesAny := readPath(data, cfg.Results)
	var entries []any
	if entriesAny != nil {
		arr, ok := entriesAny.([]any)
		if !ok {
			at := "the top level"
			if cfg.Results != "" {
				at = `"` + cfg.Results + `"`
			}
			return nil, fmt.Errorf("%s API returned invalid response: expected an array at %s", name, at)
		}
		entries = arr
	}
	filters := normalizeDomainFilters(o.DomainFilter)
	var mapped []SearchResult
	for _, entry := range entries {
		titleAny := readPath(entry, cfg.Fields.Title)
		linkAny := readPath(entry, cfg.Fields.URL)
		title, titleOK := titleAny.(string)
		link, linkOK := linkAny.(string)
		if !titleOK || strings.TrimSpace(title) == "" || !linkOK {
			continue
		}
		parsed, err := url.Parse(strings.TrimSpace(link))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			continue
		}
		snippet := ""
		if cfg.Fields.HasSnippet {
			if s, ok := readPath(entry, cfg.Fields.Snippet).(string); ok {
				snippet = strings.TrimSpace(s)
			}
		}
		if !filters.matches(parsed.String()) {
			continue
		}
		mapped = append(mapped, SearchResult{Title: strings.TrimSpace(title), URL: parsed.String(), Snippet: snippet})
	}
	if len(mapped) > numResults {
		mapped = mapped[:numResults]
	}
	if mapped == nil {
		mapped = []SearchResult{}
	}
	return &SearchResponse{Answer: sourceLines(mapped), Results: mapped}, nil
}

// extractWithCustomProvider reads url through a customFetchProviders entry; an error value or
// missing content is an error, so routing moves on.
func extractWithCustomProvider(ctx context.Context, name string, cfg *customFetchProvider, rawURL string, timeoutMs int64) (title, content string, err error) {
	apiKey, hasKey, err := resolveCustomProviderKey(ctx, name, "customFetchProviders", &cfg.customProviderRequest)
	if err != nil {
		return "", "", err
	}
	data, err := sendCustomProviderRequest(ctx, name, &cfg.customProviderRequest, map[string]any{"url": rawURL}, apiKey, hasKey, timeoutMs)
	if err != nil {
		return "", "", err
	}
	if cfg.HasError {
		if e := readPath(data, cfg.Error); e != nil {
			if b, isBool := e.(bool); !isBool || b {
				if s, isString := e.(string); !isString || s != "" {
					text := fmt.Sprint(e)
					if !isString {
						if b, err := json.Marshal(e); err == nil {
							text = string(b)
						}
					}
					redacted := jsSlice(RedactCredential(text, apiKey), 0, 300)
					return "", "", fmt.Errorf("%s returned an error: %s", name, redacted)
				}
			}
		}
	}
	contentAny := readPath(data, cfg.Content)
	content, ok := contentAny.(string)
	if !ok || strings.TrimSpace(content) == "" {
		return "", "", fmt.Errorf("%s returned no content at %q", name, cfg.Content)
	}
	if cfg.HasTitle {
		if s, ok := readPath(data, cfg.Title).(string); ok {
			title = strings.TrimSpace(s)
		}
	}
	return title, strings.TrimSpace(content), nil
}
