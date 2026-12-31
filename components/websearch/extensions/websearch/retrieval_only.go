package websearch

import (
	"fmt"
	"os"
	"strings"
)

// Port of retrieval-only.ts: PI_WEB_ACCESS_RETRIEVAL_ONLY=1 or "retrievalOnly": true stops
// every route that sends content to a model while search and page reading keep working.

const (
	retrievalOnlyEnv             = "PI_WEB_ACCESS_RETRIEVAL_ONLY"
	retrievalOnlyDescriptionTail = " Retrieval-only: no model calls."
)

// RetrievalOnlyPolicy says whether the policy is on and how it was turned on.
type RetrievalOnlyPolicy struct {
	Enabled bool
	Source  string
}

var modelSearchProviders = []string{"openai", "gemini", "xai", "mistral", "tabstack"}

func isModelSearchProvider(provider string) bool { return sliceHas(modelSearchProviders, provider) }
func isModelFetchProvider(provider string) bool  { return provider == "gemini" }
func isModelFetchMode(mode string) bool          { return mode == "answer" || mode == "extract" }

func retrievalOnlyEnvValue() (bool, error) {
	raw, ok := os.LookupEnv(retrievalOnlyEnv)
	if !ok {
		return false, nil
	}
	value := strings.ToLower(strings.TrimSpace(raw))
	switch value {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	}
	return false, fmt.Errorf("Invalid configuration: %s must be 1, true, 0, or false", retrievalOnlyEnv)
}

func resolveRetrievalOnlyPolicy(root map[string]any, path string) (RetrievalOnlyPolicy, error) {
	fromEnv, err := retrievalOnlyEnvValue()
	if err != nil {
		return RetrievalOnlyPolicy{}, err
	}
	configured := false
	if raw, present := root["retrievalOnly"]; present && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return RetrievalOnlyPolicy{}, fmt.Errorf("retrievalOnly in %s must be a boolean", path)
		}
		configured = b
	}
	var sources []string
	if fromEnv {
		sources = append(sources, retrievalOnlyEnv+"=1")
	}
	if configured {
		sources = append(sources, "retrievalOnly: true in "+path)
	}
	if len(sources) > 0 {
		return RetrievalOnlyPolicy{Enabled: true, Source: strings.Join(sources, " and ")}, nil
	}
	return RetrievalOnlyPolicy{}, nil
}

// LoadRetrievalOnlyPolicy reads the policy from the environment and web-search.json. Neither
// source can turn the other off.
func LoadRetrievalOnlyPolicy() (RetrievalOnlyPolicy, error) {
	root, err := readLenientConfig()
	if err != nil {
		return RetrievalOnlyPolicy{}, err
	}
	return resolveRetrievalOnlyPolicy(root, ConfigPath())
}

func retrievalOnlyError(route string, policy RetrievalOnlyPolicy) error {
	return fmt.Errorf("%s is blocked by the retrieval-only policy (%s): it sends content to a model.", route, policy.Source)
}

func retrievalOnlyExhaustedError(routeKind string, skipped []string, policy RetrievalOnlyPolicy) error {
	return fmt.Errorf("No retrieval route is available under the retrieval-only policy (%s); %s routes that use a model were skipped: %s.", policy.Source, routeKind, strings.Join(skipped, ", "))
}

func assertNoModelSearchProviders(sel ProviderSelection, origin string, policy RetrievalOnlyPolicy) error {
	if !policy.Enabled {
		return nil
	}
	var names []string
	if sel.IsList() {
		names = sel.List
	} else {
		names = []string{sel.Name}
	}
	for _, p := range names {
		if isModelSearchProvider(p) {
			route := fmt.Sprintf("Search provider %q", p)
			if origin != "" {
				route += " set by " + origin
			}
			return retrievalOnlyError(route, policy)
		}
	}
	return nil
}

func withoutModelSearchProviders(list []string) []string {
	var out []string
	for _, p := range list {
		if !isModelSearchProvider(p) {
			out = append(out, p)
		}
	}
	return out
}

func modelProvidersSkippedByPolicy(candidates []string, configured []string) []string {
	var out []string
	for _, p := range candidates {
		if isModelSearchProvider(p) && sliceHas(configured, p) {
			out = append(out, p)
		}
	}
	return out
}
