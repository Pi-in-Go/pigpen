package websearch

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests for the v0.33.0 -> v0.49.0 upstream sync: removed providers, custom providers, Exa
// options, routing weak results and timeouts, fetch settings, get_search_content handling and
// retrieval-only / tool activation.

func TestSyncRemovedProviders(t *testing.T) {
	t.Run("removed search provider in config names customSearchProviders", func(t *testing.T) {
		_, dir := isolate(t)
		writeConfig(t, dir, `{"provider":"serper"}`)
		fn := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		_, err := Search(bg(), "q", FullSearchOptions{Provider: Auto})
		wantErr(t, err, `provider in .*serper was removed as a built-in provider.*customSearchProviders`)
		wantCalls(t, fn)
	})
	t.Run("removed search provider in a tool call", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		fn := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		_, err := execTool(t, r, "web_search", map[string]any{"query": "x", "provider": "serpdive"})
		wantErr(t, err, `serpdive was removed as a built-in provider.*customSearchProviders`)
		wantCalls(t, fn)
	})
	t.Run("removed fetch provider names customFetchProviders", func(t *testing.T) {
		extractEnv(t, `{"fetchRouting":{"providers":["http","search1api"]}}`)
		r := ExtractContent(bg(), "https://93.184.216.34/page", ExtractOptions{})
		if r.Error == nil {
			t.Fatal("expected an error")
		}
		wantErr(t, errors.New(*r.Error), `lists search1api, which was removed as a fetch provider.*customFetchProviders`)
	})
	t.Run("a removed name works as a custom search provider", func(t *testing.T) {
		_, dir := isolate(t)
		t.Setenv("SYNC_SERPER_KEY", "secret")
		writeConfig(t, dir, `{"customSearchProviders":{"serper":{"url":"https://api.serper.test/search","method":"POST","apiKey":"$SYNC_SERPER_KEY","apiKeyHeader":"X-API-Key","body":{"q":"{query}","num":"{count}"},"results":"organic.results.0.items","fields":{"title":"t","url":"u","snippet":"s"}}}}`)
		fn := useNet(t, func(c netCall) netReply {
			return reply(200, `{"organic":{"results":[{"items":[{"t":"Custom result","u":"https://example.com/custom","s":"custom snippet"}]}]}}`)
		})
		res, err := Search(bg(), "custom query", FullSearchOptions{Provider: ProviderSelection{Name: "serper"}, SearchOptions: SearchOptions{NumResults: nf(4)}})
		noErr(t, err)
		if res.Provider != "serper" || len(res.Results) != 1 || res.Results[0].Title != "Custom result" || res.Results[0].Snippet != "custom snippet" {
			t.Fatalf("%+v", res)
		}
		if len(fn.calls) != 1 {
			t.Fatalf("%v", fn.urls())
		}
		c := fn.calls[0]
		if c.URL != "https://api.serper.test/search" || c.Method != "POST" || c.Header.Get("X-API-Key") != "secret" {
			t.Fatalf("%+v", c)
		}
		var body map[string]any
		noErr(t, json.Unmarshal([]byte(c.Body), &body))
		if body["q"] != "custom query" || body["num"] != float64(4) {
			t.Fatalf("%#v", body)
		}
	})
}

func TestSyncCustomProviderValidation(t *testing.T) {
	cases := []struct{ config, pattern string }{
		{`{"customSearchProviders":{"Bad":{}}}`, `customSearchProviders.Bad: a provider name may contain only lowercase letters, digits, and "-"`},
		{`{"customSearchProviders":{"brave":{"url":"https://x.test","results":"r","fields":{"title":"t","url":"u"}}}}`, `"brave" is already a built-in provider name`},
		{`{"customSearchProviders":{"x":{"url":"https://x.test"}}}`, `customSearchProviders.x.fields must be an object`},
		{`{"customSearchProviders":{"x":{"url":"https://x.test","apiKey":"k","results":"r","fields":{"title":"t","url":"u"}}}}`, `needs exactly one of apiKeyHeader or apiKeyQuery`},
		{`{"customSearchProviders":{"x":{"url":"https://x.test","body":{},"results":"r","fields":{"title":"t","url":"u"}}}}`, `body needs method "POST"`},
		{`{"customFetchProviders":{"reader":{"url":"https://x.test"}}}`, `customFetchProviders.reader.content is required`},
		{`{"customFetchProviders":{"search1api":{"url":"https://x.test","content":"c"}}}`, `"search1api" is already a built-in provider name`},
	}
	for _, c := range cases {
		extractEnv(t, c.config)
		_, err := loadSearchConfig()
		if err == nil {
			_, err = loadFetchRouting()
		}
		wantErr(t, err, c.pattern)
	}
}

func TestSyncCustomFetchProvider(t *testing.T) {
	reader := `"reader":{"url":"https://reader.test/v1/fetch","method":"POST","apiKey":"secret","apiKeyHeader":"X-API-Key","body":{"urls":["{url}"]},"content":"results.0.content","title":"results.0.title","error":"results.0.error.code"}`
	t.Run("remote pages need allowRemoteHostedProviders", func(t *testing.T) {
		extractEnv(t, `{"customFetchProviders":{`+reader+`},"fetchRouting":{"providers":["reader"]}}`)
		fn := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		res := ExtractContent(bg(), "https://93.184.216.34/app", ExtractOptions{})
		wantErr(t, errors.New(syncDeref(res.Error)), `Remote hosted fetch providers are disabled`)
		wantCalls(t, fn)
	})
	t.Run("an opted-in reader returns content and title", func(t *testing.T) {
		extractEnv(t, `{"customFetchProviders":{`+reader+`},"fetchRouting":{"providers":["http","reader"],"allowRemoteHostedProviders":true}}`)
		fn := useNet(t, func(c netCall) netReply {
			if c.URL == "https://93.184.216.34/app" {
				return netReply{Status: 200, Header: hdr("content-type", "text/html"), Body: "<html><body></body></html>"}
			}
			return reply(200, `{"results":[{"url":"https://93.184.216.34/app","title":" Reader title ","content":" # Reader content "}]}`)
		})
		res := ExtractContent(bg(), "https://93.184.216.34/app", ExtractOptions{Lookup: publicLookup})
		if res.Error != nil || res.Title != "Reader title" || res.Content != "# Reader content" {
			t.Fatalf("%+v", res)
		}
		readerCall := fn.calls[1]
		if readerCall.URL != "https://reader.test/v1/fetch" || readerCall.Method != "POST" || readerCall.Header.Get("X-API-Key") != "secret" {
			t.Fatalf("%+v", readerCall)
		}
		var body map[string]any
		noErr(t, json.Unmarshal([]byte(readerCall.Body), &body))
		if !reflect.DeepEqual(body["urls"], []any{"https://93.184.216.34/app"}) {
			t.Fatalf("%#v", body)
		}
	})
	t.Run("an error value moves on and the guidance names the failure", func(t *testing.T) {
		extractEnv(t, `{"customFetchProviders":{`+reader+`},"fetchRouting":{"providers":["http","reader"],"allowRemoteHostedProviders":true}}`)
		useNet(t, func(c netCall) netReply {
			if c.URL == "https://93.184.216.34/app" {
				return netReply{Status: 200, Header: hdr("content-type", "text/html"), Body: "<html><body></body></html>"}
			}
			return reply(200, `{"results":[{"error":{"code":"blocked"}}]}`)
		})
		res := ExtractContent(bg(), "https://93.184.216.34/app", ExtractOptions{Lookup: publicLookup})
		wantErr(t, errors.New(syncDeref(res.Error)), `reader fallback failed: reader returned an error: blocked`)
	})
	t.Run("a custom reader never reads a non-http target", func(t *testing.T) {
		extractEnv(t, `{"customFetchProviders":{`+reader+`},"fetchRouting":{"providers":["reader"],"allowRemoteHostedProviders":true}}`)
		fn := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		res := ExtractContent(bg(), "ftp://127.0.0.1/private", ExtractOptions{})
		wantErr(t, errors.New(syncDeref(res.Error)), `custom readers only read http and https URLs`)
		wantCalls(t, fn)
	})
}

func TestSyncExaOptions(t *testing.T) {
	t.Run("keyed Exa sends type, category and objective", func(t *testing.T) {
		extractEnv(t, `{"exaSearchType":"deep-lite"}`)
		t.Setenv("EXA_API_KEY", "exa-key")
		fn := useNet(t, func(c netCall) netReply { return reply(200, `{"results":[]}`) })
		objective := strings.Repeat("🐈", 4096)
		_, err := SearchWithExa(bg(), "papers only", SearchOptions{Category: "research paper", Objective: objective})
		noErr(t, err)
		if len(fn.calls) != 1 || fn.calls[0].URL != "https://api.exa.ai/search" {
			t.Fatalf("%v", fn.urls())
		}
		var body map[string]any
		noErr(t, json.Unmarshal([]byte(fn.calls[0].Body), &body))
		if body["type"] != "deep-lite" || body["category"] != "research paper" || body["objective"] != objective {
			t.Fatalf("%#v", body)
		}
	})
	t.Run("an objective over 4096 characters fails before sending", func(t *testing.T) {
		extractEnv(t, `{}`)
		t.Setenv("EXA_API_KEY", "exa-key")
		fn := useNet(t, func(c netCall) netReply { return reply(200, `{"results":[]}`) })
		_, err := SearchWithExa(bg(), "q", SearchOptions{Objective: strings.Repeat("x", 4097)})
		wantErr(t, err, `Exa objective must be 4096 characters or fewer`)
		wantCalls(t, fn)
	})
	t.Run("an invalid exaSearchType fails before any request", func(t *testing.T) {
		extractEnv(t, `{"exaSearchType":"fast"}`)
		fn := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		_, err := SearchWithExa(bg(), "q", SearchOptions{})
		wantErr(t, err, `exaSearchType in .* must be one of auto, lite, deep-lite, deep; got "fast"`)
		wantCalls(t, fn)
	})
	t.Run("keyless Exa sends category and configured type to the advanced MCP tool", func(t *testing.T) {
		extractEnv(t, `{"exaSearchType":"lite"}`)
		fn := useNet(t, func(c netCall) netReply {
			var body map[string]any
			noErr(t, json.Unmarshal([]byte(c.Body), &body))
			params := body["params"].(map[string]any)
			if params["name"] == "web_search_advanced_exa" {
				return reply(200, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"results\":[{\"title\":\"Paper\",\"url\":\"https://example.org/paper\",\"highlights\":[\"finding\"]}]}"}]}}`)
			}
			return reply(200, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"Title: Paper\nURL: https://example.org/paper\nText: finding\n---"}]}}`)
		})
		res, err := SearchWithExa(bg(), "transformer scaling", SearchOptions{Category: "research paper", Objective: "ignored keyless"})
		noErr(t, err)
		if res == nil || len(res.Results) != 1 {
			t.Fatalf("%+v", res)
		}
		if len(fn.calls) != 1 {
			t.Fatalf("%v", fn.urls())
		}
		var body map[string]any
		noErr(t, json.Unmarshal([]byte(fn.calls[0].Body), &body))
		args := body["params"].(map[string]any)["arguments"].(map[string]any)
		if args["type"] != "lite" || args["category"] != "research paper" || args["query"] != "transformer scaling" {
			t.Fatalf("%#v", args)
		}
		if _, has := args["objective"]; has {
			t.Fatal("keyless MCP must not send objective")
		}
	})
}

func TestSyncProviderArgumentAndModel(t *testing.T) {
	extractEnv(t, `{}`)
	cfg, err := loadSearchConfig()
	noErr(t, err)
	if sel, present, err := parseProviderArgument(" brave , EXA ", cfg.custom, cfg.allowed); err != nil || !present || !reflect.DeepEqual(sel.List, []string{"brave", "exa"}) {
		t.Fatalf("%+v %v %v", sel, present, err)
	}
	if sel, present, err := parseProviderArgument("brave", cfg.custom, cfg.allowed); err != nil || !present || sel.Name != "brave" {
		t.Fatalf("%+v %v %v", sel, present, err)
	}
	if _, _, err := parseProviderArgument("bogus", cfg.custom, cfg.allowed); err == nil || !strings.Contains(err.Error(), `Unknown search provider "bogus"`) || !strings.Contains(err.Error(), "openai, brave") || !strings.Contains(err.Error(), "tabstack") {
		t.Fatalf("%v", err)
	}
	if _, _, err := parseProviderArgument("brave,all", cfg.custom, cfg.allowed); err == nil || err.Error() != `"auto" and "all" cannot be combined with provider names` {
		t.Fatalf("%v", err)
	}
	if _, _, err := parseProviderArgument("brave,brave", cfg.custom, cfg.allowed); err == nil || !strings.Contains(err.Error(), "must not contain duplicates: brave") {
		t.Fatalf("%v", err)
	}
	if _, _, err := parseProviderArgument("[bad", cfg.custom, cfg.allowed); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("%v", err)
	}
	if m, err := validateSearchModelOverride("brave", "  ", cfg); err != nil || m != "" {
		t.Fatalf("%q %v", m, err)
	}
	if _, err := validateSearchModelOverride(nil, "gpt-x", cfg); err == nil || !strings.Contains(err.Error(), "requires one explicit provider") {
		t.Fatalf("%v", err)
	}
	if _, err := validateSearchModelOverride("brave", "gpt-x", cfg); err == nil || !strings.Contains(err.Error(), `not supported for provider "brave"`) {
		t.Fatalf("%v", err)
	}
	if m, err := validateSearchModelOverride("openai", " gpt-x ", cfg); err != nil || m != "gpt-x" {
		t.Fatalf("%q %v", m, err)
	}
}

func TestSyncQueriesEmptyWithQuery(t *testing.T) {
	r, _ := newRuntime(t, `{"provider":"tavily"}`)
	t.Setenv("TAVILY_API_KEY", "tavily-test-key")
	fn := useNet(t, func(c netCall) netReply {
		return reply(200, tavilyBody("answer", map[string]string{"title": "T", "url": "https://example.com/t", "content": "c"}))
	})
	out, err := execTool(t, r, "web_search", map[string]any{"queries": []any{}, "query": "from query"})
	noErr(t, err)
	if out.IsError || len(fn.calls) != 1 {
		t.Fatalf("%+v %v", out, fn.urls())
	}
	var body map[string]any
	noErr(t, json.Unmarshal([]byte(fn.calls[0].Body), &body))
	if body["query"] != "from query" {
		t.Fatalf("%#v", body)
	}
}

func TestSyncRoutingWeakResultsAndTimeout(t *testing.T) {
	t.Run("empty moves on only when fallbackOn includes it", func(t *testing.T) {
		_, dir := isolate(t)
		t.Setenv("BRAVE_API_KEY", "b")
		t.Setenv("TAVILY_API_KEY", "t")
		writeConfig(t, dir, `{"searchRouting":{"providers":["brave","tavily"],"fallbackOn":["empty"]}}`)
		fn := useNet(t, func(c netCall) netReply {
			if strings.Contains(c.URL, "brave") {
				return reply(200, `{"web":{"results":[]}}`)
			}
			return reply(200, tavilyBody("", map[string]string{"title": "T", "url": "https://example.com/a", "content": "text"}))
		})
		res, err := Search(bg(), "q", FullSearchOptions{Provider: Auto})
		noErr(t, err)
		if res.Provider != "tavily" || len(fn.calls) != 2 {
			t.Fatalf("%s %v", res.Provider, fn.urls())
		}
		writeConfig(t, dir, `{"searchRouting":{"providers":["brave","tavily"],"fallbackOn":["network"]}}`)
		fn = useNet(t, func(c netCall) netReply {
			if strings.Contains(c.URL, "brave") {
				return reply(200, `{"web":{"results":[]}}`)
			}
			return reply(200, tavilyBody("", map[string]string{"title": "T", "url": "https://example.com/a", "content": "text"}))
		})
		res, err = Search(bg(), "q", FullSearchOptions{Provider: Auto})
		noErr(t, err)
		if res.Provider != "brave" || len(fn.calls) != 1 {
			t.Fatalf("%s %v", res.Provider, fn.urls())
		}
	})
	t.Run("domain-miss moves on when no result matches a requested domain", func(t *testing.T) {
		_, dir := isolate(t)
		t.Setenv("BRAVE_API_KEY", "b")
		t.Setenv("TAVILY_API_KEY", "t")
		writeConfig(t, dir, `{"searchRouting":{"providers":["brave","tavily"],"fallbackOn":["domain-miss"]}}`)
		fn := useNet(t, func(c netCall) netReply {
			if strings.Contains(c.URL, "brave") {
				return reply(200, `{"web":{"results":[{"title":"Other","url":"https://other.example.org/x","description":"d"}]}}`)
			}
			return reply(200, tavilyBody("", map[string]string{"title": "Docs", "url": "https://docs.example.com/y", "content": "text"}))
		})
		res, err := Search(bg(), "q", FullSearchOptions{Provider: Auto, SearchOptions: SearchOptions{DomainFilter: []string{"example.com"}}})
		noErr(t, err)
		if res.Provider != "tavily" || len(fn.calls) != 2 {
			t.Fatalf("%s %v", res.Provider, fn.urls())
		}
	})
	t.Run("the timeout budget stops a stalled candidate", func(t *testing.T) {
		_, dir := isolate(t)
		writeConfig(t, dir, `{"customSearchProviders":{"slow":{"url":"https://slow.test/search","results":"results","fields":{"title":"t","url":"u"}}},"searchRouting":{"providers":["slow","tavily"],"fallbackOn":["network"],"timeoutMs":80}}`)
		t.Setenv("TAVILY_API_KEY", "t")
		slow := func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		t.Cleanup(SetHTTP(httpDoerFunc(slow)))
		started := time.Now()
		_, err := Search(bg(), "q", FullSearchOptions{Provider: Auto})
		wantErr(t, err, `Configured search routing exhausted`)
		wantErr(t, err, `routing timeout after 80ms`)
		if time.Since(started) > 3*time.Second {
			t.Fatalf("timeout took %v", time.Since(started))
		}
	})
	t.Run("invalid timeoutMs and fallbackOn kinds are rejected", func(t *testing.T) {
		for _, c := range []struct{ config, pattern string }{
			{`{"searchRouting":{"providers":["brave"],"fallbackOn":["network"],"timeoutMs":0}}`, `searchRouting.timeoutMs`},
			{`{"searchRouting":{"providers":["brave"],"fallbackOn":["weak"]}}`, `searchRouting.fallbackOn`},
		} {
			extractEnv(t, c.config)
			_, err := Search(bg(), "q", FullSearchOptions{Provider: Auto})
			wantErr(t, err, c.pattern)
		}
	})
}

func TestSyncFetchSettings(t *testing.T) {
	t.Run("fetchContent.userAgent is sent and validated", func(t *testing.T) {
		_, dir := isolate(t)
		writeConfig(t, dir, `{"fetchContent":{"userAgent":" Custom Agent/1.0 "}}`)
		fn := useNet(t, func(c netCall) netReply {
			return netReply{Status: 200, Header: hdr("content-type", "text/plain"), Body: strings.Repeat("A", 600)}
		})
		res := ExtractContent(bg(), "https://93.184.216.34/page", ExtractOptions{Mode: "raw", Lookup: publicLookup})
		if res.Error != nil || len(fn.calls) != 1 || fn.calls[0].Header.Get("User-Agent") != "Custom Agent/1.0" {
			t.Fatalf("%+v %v", res, fn.calls)
		}
		writeConfig(t, dir, `{"fetchContent":{"userAgent":"bad\nInjected"}}`)
		fn2 := useNet(t, func(c netCall) netReply { return netReply{Err: errors.New("must not fetch " + c.URL)} })
		res = ExtractContent(bg(), "https://93.184.216.34/page", ExtractOptions{Lookup: publicLookup})
		wantErr(t, errors.New(syncDeref(res.Error)), `fetchContent.userAgent in .* must be a non-empty string of printable ASCII characters`)
		wantCalls(t, fn2)
	})
	t.Run("same-origin redirect policy and per-call redirects", func(t *testing.T) {
		_, dir := isolate(t)
		writeConfig(t, dir, `{"fetchContent":{"redirects":"same-origin"},"fetchRouting":{"providers":["http"]}}`)
		fn := useNet(t, func(c netCall) netReply {
			if c.URL == "https://93.184.216.34/start" {
				return redirectTo(302, "https://93.184.216.34/next")
			}
			return reply(200, strings.Repeat("hello ", 100))
		})
		res := ExtractContent(bg(), "https://93.184.216.34/start", ExtractOptions{Lookup: publicLookup})
		if res.Error != nil || len(fn.calls) != 2 {
			t.Fatalf("%+v %v", res, fn.urls())
		}
		fn = useNet(t, func(c netCall) netReply { return redirectTo(302, "https://other.example/next") })
		res = ExtractContent(bg(), "https://93.184.216.34/start", ExtractOptions{Lookup: publicLookup})
		wantErr(t, errors.New(syncDeref(res.Error)), `Refused cross-origin redirect by fetch_content redirect policy: https://93.184.216.34 -> https://other.example`)
		writeConfig(t, dir, `{}`)
		r, _ := newRuntime(t, `{}`)
		res = ExtractContent(bg(), "https://93.184.216.34/start", ExtractOptions{Lookup: publicLookup, Redirects: "same-origin"})
		wantErr(t, errors.New(syncDeref(res.Error)), `Refused cross-origin redirect`)
		if _, err := NormalizeFetchContentParams(map[string]any{"url": "https://x.test", "redirects": "follow"}); err == nil || err.Error() != `redirects must be "same-origin"` {
			t.Fatalf("%v", err)
		}
		_ = r
	})
	t.Run("raw mode accepts UTF-8 downloads and refuses binary", func(t *testing.T) {
		extractEnv(t, `{}`)
		useNet(t, func(c netCall) netReply {
			return netReply{Status: 200, Header: http.Header{"Content-Type": {"application/x-download"}}, Body: "id,name\n1,cat\n"}
		})
		res := ExtractContent(bg(), "https://93.184.216.34/data.csv", ExtractOptions{Mode: "raw", Lookup: publicLookup})
		if res.Error != nil || res.Content != "id,name\n1,cat\n" {
			t.Fatalf("%+v", res)
		}
		useNet(t, func(c netCall) netReply {
			return netReply{Status: 200, Header: http.Header{"Content-Type": {"application/x-download"}}, Body: "a\x00b"}
		})
		res = ExtractContent(bg(), "https://93.184.216.34/data.bin", ExtractOptions{Mode: "raw", Lookup: publicLookup})
		wantErr(t, errors.New(syncDeref(res.Error)), `Unsupported content type in raw mode: application/x-download`)
	})
	t.Run("allowHttpBaseUrls and lockProxy", func(t *testing.T) {
		_, dir := isolate(t)
		writeConfig(t, dir, `{"customSearchProviders":{"http":{"url":"http://api.example.test/search","results":"results","fields":{"title":"t","url":"u"}}}}`)
		_, err := loadSearchConfig()
		wantErr(t, err, `must be an absolute HTTPS URL`)
		writeConfig(t, dir, `{"allowHttpBaseUrls":true,"customSearchProviders":{"http":{"url":"http://api.example.test/search","results":"results","fields":{"title":"t","url":"u"}}}}`)
		cfg, err := loadSearchConfig()
		noErr(t, err)
		if _, ok := cfg.custom["http"]; !ok {
			t.Fatal("http custom provider not parsed")
		}
		t.Setenv("PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS", "2")
		writeConfig(t, dir, `{}`)
		_, err = ResolveAPIBaseURL(APIBaseURLOptions{ConfigKey: "braveBaseUrl", ConfiguredValue: "http://api.example.test", DefaultValue: "https://api.test"})
		wantErr(t, err, `PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS must be true, false, 1, or 0`)
		untestenv(t, "PI_WEB_ACCESS_ALLOW_HTTP_BASE_URLS")
		writeConfig(t, dir, `{"proxy":"http://proxy.example:8080","lockProxy":true}`)
		if _, err := ScopeProxy(bg(), nil); err != nil {
			t.Fatal(err)
		}
		other := "http://other.example:8080"
		_, err = ScopeProxy(bg(), &other)
		wantErr(t, err, `proxy argument rejected: lockProxy is set`)
		writeConfig(t, dir, `{"lockProxy":true}`)
		_, err = ScopeProxy(bg(), nil)
		wantErr(t, err, `lockProxy is set .* but no proxy is configured`)
		writeConfig(t, dir, `{"lockProxy":"yes"}`)
		_, err = ScopeProxy(bg(), nil)
		wantErr(t, err, `lockProxy in .* must be true or false`)
	})
	t.Run("cross-origin redirects drop a custom provider API key query and redirects stop at five", func(t *testing.T) {
		extractEnv(t, `{"customSearchProviders":{"q":{"url":"https://a.test/search","apiKey":"secret","apiKeyQuery":"api_key","query":{"q":"{query}"},"results":"results","fields":{"title":"t","url":"u"}}}}`)
		fn := useNet(t, func(c netCall) netReply {
			if strings.HasPrefix(c.URL, "https://a.test/") {
				return redirectTo(302, "https://b.test/search?api_key=secret&q=legacy")
			}
			return reply(200, `{"results":[]}`)
		})
		_, err := Search(bg(), "query", FullSearchOptions{Provider: ProviderSelection{Name: "q"}})
		noErr(t, err)
		if len(fn.calls) != 2 {
			t.Fatalf("%v", fn.urls())
		}
		if strings.Contains(fn.calls[1].URL, "secret") || query(fn.calls[1].URL, "api_key") != "" || query(fn.calls[1].URL, "q") != "legacy" {
			t.Fatalf("%s", fn.calls[1].URL)
		}
		extractEnv(t, `{"customSearchProviders":{"q":{"url":"https://a.test/search","results":"results","fields":{"title":"t","url":"u"}}}}`)
		target := 0
		useNet(t, func(c netCall) netReply {
			target++
			return redirectTo(302, "https://a.test/next"+strings.Repeat("x", target))
		})
		_, err = Search(bg(), "query", FullSearchOptions{Provider: ProviderSelection{Name: "q"}})
		wantErr(t, err, `Too many API redirects from https://a.test/search`)
	})
}

func TestSyncGetSearchContentMultiAndFindTextEmpty(t *testing.T) {
	t.Run("findText [] is treated as omitted", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		storeFetched("single", "hello world")
		out := run(t, mustTool(t, r, "get_search_content"), map[string]any{"responseId": "single", "urlIndex": 0.0, "findText": []any{}, "findMode": "fuzzy"})
		if out.IsError || !strings.Contains(out.Text(), "hello world") || out.Details["findMode"] != nil {
			t.Fatalf("%+v %q", out.Details, out.Text())
		}
	})
	t.Run("multiple queries without an index list or search all with labels", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		StoreResult("multi", &StoredSearchData{ID: "multi", Type: "search", Timestamp: nowMs(), Queries: []QueryResultData{
			{Query: "first", Results: []SearchResult{{Title: "A", URL: "https://example.com/a", Snippet: "alpha marker"}}},
			{Query: "second", Results: []SearchResult{{Title: "B", URL: "https://example.com/b", Snippet: "beta marker"}}},
		}})
		s := mustTool(t, r, "get_search_content")
		out := run(t, s, map[string]any{"responseId": "multi"})
		if out.IsError || !strings.Contains(out.Text(), "holds 2 stored queries") || !strings.Contains(out.Text(), `0: "first"`) || !strings.Contains(out.Text(), `1: "second"`) {
			t.Fatalf("%+v %q", out.Details, out.Text())
		}
		if detailInt(out, "contentLength") == 0 {
			t.Fatalf("%+v", out.Details)
		}
		found := run(t, s, map[string]any{"responseId": "multi", "findText": "beta marker"})
		if found.IsError || !strings.Contains(found.Text(), "## queryIndex 1:") || !strings.Contains(found.Text(), "beta marker") || strings.Contains(found.Text(), "alpha marker") {
			t.Fatalf("%+v %q", found.Details, found.Text())
		}
		if detailInt(found, "matchCount") != 1 || detailInt(found, "returnedMatches") != 1 {
			t.Fatalf("%+v", found.Details)
		}
	})
	t.Run("single query without an index reads it", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		StoreResult("one", &StoredSearchData{ID: "one", Type: "search", Timestamp: nowMs(), Queries: []QueryResultData{{Query: "only", Results: []SearchResult{{Title: "Only", URL: "https://example.com/only"}}}}})
		out := run(t, mustTool(t, r, "get_search_content"), map[string]any{"responseId": "one"})
		if out.IsError || !strings.Contains(out.Text(), "Only") {
			t.Fatalf("%+v %q", out.Details, out.Text())
		}
	})
	t.Run("multiple URLs without an index list or find across all", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		StoreResult("urls", &StoredSearchData{ID: "urls", Type: "fetch", Timestamp: nowMs(), URLs: []ExtractedContent{
			{URL: "https://example.com/a", Title: "A", Content: "first alpha"},
			{URL: "https://example.com/b", Title: "B", Content: "second beta"},
		}})
		s := mustTool(t, r, "get_search_content")
		out := run(t, s, map[string]any{"responseId": "urls"})
		if out.IsError || !strings.Contains(out.Text(), "holds 2 stored URLs") || !strings.Contains(out.Text(), "0: A — https://example.com/a") || !strings.Contains(out.Text(), "1: B — https://example.com/b") {
			t.Fatalf("%+v %q", out.Details, out.Text())
		}
		found := run(t, s, map[string]any{"responseId": "urls", "findText": "beta"})
		if found.IsError || !strings.Contains(found.Text(), "## urlIndex 1: B — https://example.com/b") {
			t.Fatalf("%+v %q", found.Details, found.Text())
		}
	})
	t.Run("failed calls are marked isError true", func(t *testing.T) {
		r, _ := newRuntime(t, `{"provider":"tavily"}`)
		useNet(t, func(c netCall) netReply { return reply(503, "down") })
		out, err := execTool(t, r, "web_search", map[string]any{"query": "q", "provider": "tavily"})
		if err != nil || !out.IsError {
			t.Fatalf("%+v %v", out, err)
		}
		out, err = execTool(t, r, "get_search_content", map[string]any{"responseId": "missing"})
		if err != nil || !out.IsError {
			t.Fatalf("%+v %v", out, err)
		}
	})
}

func TestSyncRetrievalOnlyAndActivation(t *testing.T) {
	t.Run("retrievalOnly suffixes descriptions and blocks answer mode", func(t *testing.T) {
		extractEnv(t, `{}`)
		t.Setenv("PI_WEB_ACCESS_RETRIEVAL_ONLY", "1")
		r, err := NewRuntime(&fakeHost{})
		noErr(t, err)
		search := mustTool(t, r, "web_search")
		fetch := mustTool(t, r, "fetch_content")
		if !strings.HasSuffix(search.Description, retrievalOnlyDescriptionTail) || !strings.HasSuffix(fetch.Description, retrievalOnlyDescriptionTail) {
			t.Fatalf("%q / %q", search.Description, fetch.Description)
		}
		if _, has := search.ParametersMap()["properties"].(map[string]any)["model"]; has {
			t.Fatal("model parameter must not be advertised under retrieval-only")
		}
		out, err := execTool(t, r, "fetch_content", map[string]any{"url": "https://93.184.216.34/page", "mode": "answer", "prompt": "q"})
		if err != nil || !out.IsError || !strings.Contains(out.Text(), "retrieval-only policy (PI_WEB_ACCESS_RETRIEVAL_ONLY=1)") {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("retrievalOnly config validation and env errors", func(t *testing.T) {
		extractEnv(t, `{"retrievalOnly":"yes"}`)
		_, err := NewRuntime(&fakeHost{})
		wantErr(t, err, `retrievalOnly in .* must be a boolean`)
		extractEnv(t, `{}`)
		t.Setenv("PI_WEB_ACCESS_RETRIEVAL_ONLY", "2")
		_, err = NewRuntime(&fakeHost{})
		wantErr(t, err, `PI_WEB_ACCESS_RETRIEVAL_ONLY must be 1, true, 0, or false`)
	})
	t.Run("toolActivation defaults to auto and none registers no loader", func(t *testing.T) {
		r, _ := newRuntime(t, `{}`)
		if r.Config().ToolActivation != "auto" || mustTool(t, r, "web_enable") == nil {
			t.Fatal(r.Config().ToolActivation)
		}
		r, _ = newRuntime(t, `{"toolActivation":"none"}`)
		if r.Tool("web_enable") != nil || len(r.Tools()) != 4 {
			t.Fatalf("%v", toolNames(r))
		}
	})
	t.Run("brave strips html and retries once after a rate limit", func(t *testing.T) {
		extractEnv(t, `{}`)
		t.Setenv("BRAVE_API_KEY", "brave-key")
		resetBraveRateLimit(nil)
		attempts := 0
		fn := useNet(t, func(c netCall) netReply {
			attempts++
			if attempts == 1 {
				return netReply{Status: 429, Header: http.Header{"Retry-After": {"0"}}, Body: "slow down"}
			}
			return reply(200, `{"web":{"results":[{"title":"<strong>Hello</strong> &mdash; world","url":"https://example.com/a","description":"A &amp; B <em>tag</em>"}]}}`)
		})
		res, err := SearchWithBrave(bg(), "q", SearchOptions{})
		noErr(t, err)
		if len(fn.calls) != 2 || len(res.Results) != 1 || res.Results[0].Title != "Hello — world" || res.Results[0].Snippet != "A & B tag" {
			t.Fatalf("%d %+v", len(fn.calls), res.Results)
		}
	})
	t.Run("duckduckgo uses a browser user agent and reports bot checks", func(t *testing.T) {
		extractEnv(t, `{}`)
		resetDuckDuckGoRateLimit(&duckDuckGoRateLimitOptions{minIntervalMs: 0, windowMs: 60_000, maxStarts: 100, cooldownMs: 10, maxCooldownMs: 10, timeoutMs: 10_000, statePath: ""})
		fn := useNet(t, func(c netCall) netReply { return reply(200, ddgResultHTML) })
		_, err := SearchWithDuckDuckGo(bg(), "q", SearchOptions{})
		noErr(t, err)
		if !strings.HasPrefix(fn.calls[0].Header.Get("User-Agent"), "Mozilla/5.0") || strings.Contains(fn.calls[0].Header.Get("User-Agent"), "pi-web-access") {
			t.Fatalf("%q", fn.calls[0].Header.Get("User-Agent"))
		}
		useNet(t, func(c netCall) netReply { return reply(202, "challenge") })
		_, err = SearchWithDuckDuckGo(bg(), "q", SearchOptions{})
		wantErr(t, err, `DuckDuckGo blocked the request with a bot check \(HTTP 202`)
	})
}

type httpDoerFunc func(*http.Request) (*http.Response, error)

func (f httpDoerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func syncDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func untestenv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	_ = os.Unsetenv(key)
}

func detailInt(o ToolOutput, key string) int {
	if v, ok := o.Details[key].(int); ok {
		return v
	}
	if v, ok := o.Details[key].(float64); ok {
		return int(v)
	}
	return 0
}
