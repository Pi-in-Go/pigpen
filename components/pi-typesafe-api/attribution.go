package pitypesafe

import (
	"net/url"
	"regexp"
	"strings"
)

// Attribution says how an app names itself in OpenRouter's app attribution. It is sent only to the openrouter
// backend, as request headers that carry no key and no submitted content.
type Attribution struct {
	// URL is the app's URL, sent as HTTP-Referer; OpenRouter identifies the app by it.
	URL string
	// Title is the app's display name in OpenRouter's rankings, sent as X-OpenRouter-Title. Empty omits it.
	Title string
	// Categories is at most two category slugs, such as "cli-agent", sent as X-OpenRouter-Categories.
	Categories []string
	// Hidden asks OpenRouter to create the app hidden, sent as X-OpenRouter-App-Visibility: hidden.
	Hidden bool
}

// DefaultAttribution is what a client sends when the caller names no app: pi-typesafe itself, which runs
// inside Pi, a coding agent in the terminal.
var DefaultAttribution = Attribution{URL: "https://github.com/DevMortimer/pi-typesafe", Title: "pi-typesafe", Categories: []string{"cli-agent"}}

const (
	attributionShapeMessage      = "attribution must be an object with only url, title, categories, and hidden."
	attributionURLMessage        = "Attribution url must be an absolute https: or http: URL of at most 200 printable ASCII characters, with no user info, query, or fragment."
	attributionTitleMessage      = "Attribution title must be a nonempty string of at most 60 printable ASCII characters."
	attributionCategoriesMessage = `Attribution categories must be an array of at most 2 lowercase, hyphen-separated slugs of at most 30 characters, such as "cli-agent".`
	maxAttributionCategories     = 2
)

var attributionSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// printableASCII is true when every byte is printable ASCII, so every transport sends it alike.
func printableASCII(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

func validAttributionURL(value string) bool {
	if len(value) > 200 || !printableASCII(value) || strings.ContainsAny(value, "?#") {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return true
}

// AttributionHeaders returns the OpenRouter app-attribution headers for attribution, or for pi-typesafe when
// it is nil. A caller's value replaces the default whole: a field it leaves out is not sent. Messages never
// quote a caller value, because a URL can carry credentials in its user info.
func AttributionHeaders(attribution *Attribution) (map[string]string, error) {
	if attribution == nil {
		attribution = &DefaultAttribution
	}
	referer := strings.TrimSpace(attribution.URL)
	if !validAttributionURL(referer) {
		return nil, refuse(attributionURLMessage)
	}
	headers := map[string]string{"HTTP-Referer": referer}
	if attribution.Title != "" {
		name := strings.TrimSpace(attribution.Title)
		if name == "" || utf16Len(name) > 60 || !printableASCII(name) {
			return nil, refuse(attributionTitleMessage)
		}
		headers["X-OpenRouter-Title"] = name
	}
	if len(attribution.Categories) > maxAttributionCategories {
		return nil, refuse(attributionCategoriesMessage)
	}
	for _, slug := range attribution.Categories {
		if utf16Len(slug) > 30 || !attributionSlug.MatchString(slug) {
			return nil, refuse(attributionCategoriesMessage)
		}
	}
	if len(attribution.Categories) > 0 {
		headers["X-OpenRouter-Categories"] = strings.Join(attribution.Categories, ",")
	}
	if attribution.Hidden {
		headers["X-OpenRouter-App-Visibility"] = "hidden"
	}
	return headers, nil
}

// checkAttribution validates the attribution option for every backend, so a bad value fails where it is
// written rather than only once a user picks OpenRouter.
func checkAttribution(attribution *Attribution) (map[string]string, error) {
	headers, err := AttributionHeaders(attribution)
	if err != nil {
		return nil, err
	}
	return headers, nil
}
