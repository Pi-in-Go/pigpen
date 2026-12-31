package websearch

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

type proxyKey struct{}

type proxyDecision struct {
	proxy string // "" means: forced direct access
}

// WithProxy scopes a proxy decision to ctx, like `runWithProxy(proxy, fn)` with a value:
// a non-empty proxy routes every request of the call through it, "" forces direct access.
func WithProxy(ctx context.Context, proxy string) context.Context {
	return context.WithValue(ctx, proxyKey{}, proxyDecision{proxy: proxy})
}

// ScopeProxy is `runWithProxy(proxy, fn)`: a call parameter (nil when omitted) wins; else
// `proxy` in web-search.json applies; else there is no scoped decision. lockProxy rejects a
// different per-call proxy. Invalid values fail closed with the original's messages.
func ScopeProxy(ctx context.Context, param *string) (context.Context, error) {
	configured, locked, err := loadProxyConfig()
	if err != nil {
		return ctx, err
	}
	if param == nil {
		if configured == "" {
			return ctx, nil
		}
		return WithProxy(ctx, configured), nil
	}
	normalized, _, err := NormalizeProxyURL(*param, "proxy")
	if err != nil {
		return ctx, err
	}
	if locked && normalized != configured {
		return ctx, fmt.Errorf("proxy argument rejected: lockProxy is set in %s; omit proxy to use the configured proxy", ConfigPath())
	}
	return WithProxy(ctx, normalized), nil
}

func activeProxy(ctx context.Context) string {
	if d, ok := ctx.Value(proxyKey{}).(proxyDecision); ok {
		return d.proxy
	}
	return ""
}

func hasScopedProxyDecision(ctx context.Context) bool {
	_, ok := ctx.Value(proxyKey{}).(proxyDecision)
	return ok
}

func loadConfiguredProxy() (string, error) {
	proxy, _, err := loadProxyConfig()
	return proxy, err
}

func loadProxyConfig() (string, bool, error) {
	path := ConfigPath()
	root, err := ReadConfigRoot()
	if err != nil {
		return "", false, fmt.Errorf("Failed to load proxy config from %s: %s", path, strings.TrimPrefix(err.Error(), "Failed to parse "+path+": "))
	}
	locked := false
	if root != nil {
		if raw, present := root["lockProxy"]; present && raw != nil {
			b, ok := raw.(bool)
			if !ok {
				return "", false, fmt.Errorf("lockProxy in %s must be true or false", path)
			}
			locked = b
		}
	}
	proxy := ""
	if root != nil {
		if value, present := root["proxy"]; present {
			normalized, _, err := NormalizeProxyURL(value, "proxy in "+path)
			if err != nil {
				return "", false, err
			}
			proxy = normalized
		}
	}
	if locked && proxy == "" {
		return "", false, fmt.Errorf("lockProxy is set in %s but no proxy is configured there; set proxy or remove lockProxy", path)
	}
	return proxy, locked, nil
}

// NormalizeProxyURL validates a proxy URL: http(s) or socks, with a host. It returns the
// normalized value without query and fragment; empty input means "no proxy".
func NormalizeProxyURL(value any, source string) (string, bool, error) {
	if value == nil {
		return "", false, nil
	}
	s, ok := value.(string)
	if !ok {
		return "", false, fmt.Errorf("%s must be an http(s) or socks proxy URL string", source)
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", false, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || (parsed.Host == "" && parsed.Opaque == "") {
		return "", false, fmt.Errorf("%s must be a valid proxy URL: %s", source, jsonString(trimmed))
	}
	switch parsed.Scheme {
	case "http", "https", "socks4", "socks4a", "socks5", "socks5h":
	default:
		return "", false, fmt.Errorf("%s must use the http://, https://, or socks scheme: %s", source, trimmed)
	}
	if parsed.Hostname() == "" {
		return "", false, fmt.Errorf("%s must include a proxy host: %s", source, trimmed)
	}
	parsed.Fragment, parsed.RawQuery, parsed.ForceQuery = "", "", false
	out := parsed.String()
	return out, true, nil
}

// RedactProxyURL hides proxy credentials in messages.
func RedactProxyURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User == nil {
		return value
	}
	name := parsed.User.Username()
	if name != "" {
		name = "redacted"
	}
	if _, hasPassword := parsed.User.Password(); hasPassword {
		parsed.User = url.UserPassword(name, "redacted")
	} else {
		parsed.User = url.User(name)
	}
	return parsed.String()
}
