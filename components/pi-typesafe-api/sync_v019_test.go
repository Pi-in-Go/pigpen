package pitypesafe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MichaelKinsy/pigpen/components/typesafe/libraries/typesafe"
)

func TestNewBackendsV019(t *testing.T) {
	t.Run("registry entries name the new backends", func(t *testing.T) {
		liquid, err := ResolveBackend(BackendLiquid)
		if err != nil {
			t.Fatal(err)
		}
		if liquid.Label != "Liquid AI" || liquid.Host != "https://api.liquid.ai" || liquid.KeyEnv != "LIQUID_API_KEY" ||
			liquid.Path != "/decisions/v1/systemone" || liquid.ModelsPath != "/decisions/v1/models" || !liquid.ModelsVerifyKey ||
			liquid.DefaultModel != "d1:free" {
			t.Fatalf("liquid = %+v", liquid)
		}
		if price, ok := BackendPrice(liquid, "d1:free"); !ok || price != 0 {
			t.Errorf("d1:free price = %v, %v", price, ok)
		}
		if price, ok := BackendPrice(liquid, "d1"); !ok || price != 0.04 {
			t.Errorf("d1 price = %v, %v", price, ok)
		}
		if _, ok := BackendPrice(liquid, "other"); ok {
			t.Error("an unpriced model has no registry price")
		}
		subq, err := ResolveBackend(BackendSubQ)
		if err != nil {
			t.Fatal(err)
		}
		if subq.Label != "SubQ" || subq.Host != "https://api.subq.ai" || subq.KeyEnv != "SUBQ_API_KEY" ||
			subq.ModelsPath != "" || subq.ModelsField != "data" || subq.ModelsIDField != "id" || subq.ModelsVerifyKey ||
			subq.DefaultModel != "subq-snap-preview" || subq.Limits != (BackendLimits{16, 2, 64, 10}) {
			t.Fatalf("subq = %+v", subq)
		}
		if price, ok := BackendPrice(subq, "subq-snap-preview"); !ok || price != 0.05 {
			t.Errorf("subq price = %v, %v", price, ok)
		}
		nace, err := ResolveBackend(BackendNace)
		if err != nil {
			t.Fatal(err)
		}
		if nace.Label != "Nace.AI" || nace.Host != "https://console.nace.ai" || nace.KeyEnv != "NACE_API_KEY" ||
			nace.Path != "" || nace.ModelsPath != "" || !nace.ModelsVerifyKey || nace.DefaultModel != "drex-v2.0" || nace.Limits != DefaultBackendLimits {
			t.Fatalf("nace = %+v", nace)
		}
		if price, ok := BackendPrice(nace, "drex-max"); !ok || price != 0.03 {
			t.Errorf("nace price = %v, %v", price, ok)
		}
		if _, ok := BackendPrice(nace, "drex-max-finance"); ok {
			t.Error("an unpriced nace model falls back to the default")
		}
		warden, err := ResolveBackend(BackendWardenS1)
		if err != nil {
			t.Fatal(err)
		}
		if !warden.Local || warden.Host != "http://127.0.0.1" || warden.KeyEnv != "" || warden.ModelsVerifyKey ||
			warden.DefaultModel != "warden-s1-752m" {
			t.Fatalf("warden-s1 = %+v", warden)
		}
		if price, ok := BackendPrice(warden, "anything"); !ok || price != 0 {
			t.Errorf("local price = %v, %v", price, ok)
		}
		openrouter, err := ResolveBackend(BackendOpenRouter)
		if err != nil {
			t.Fatal(err)
		}
		if !openrouter.ReportsCost || openrouter.ModelsPath != "/api/v1/models?endpoints=%2Fapi%2Falpha%2Fdecisions&model_authors=typesafe" {
			t.Fatalf("openrouter = %+v", openrouter)
		}
	})
	t.Run("environment reads backend and model loudly", func(t *testing.T) {
		if got, err := BackendFromEnvironment(func(string) string { return "" }); err != nil || got != DefaultBackend {
			t.Fatalf("blank = %q, %v", got, err)
		}
		env := map[string]string{BackendEnv: " openrouter "}
		if got, err := BackendFromEnvironment(func(k string) string { return env[k] }); err != nil || got != "openrouter" {
			t.Fatalf("valid = %q, %v", got, err)
		}
		for _, name := range []string{"liquid", "subq", "nace", "warden-s1", "ownmodel"} {
			env[BackendEnv] = name
			if got, err := BackendFromEnvironment(func(k string) string { return env[k] }); err != nil || got != name {
				t.Errorf("%s = %q, %v", name, got, err)
			}
		}
		for _, name := range []string{"open-router", "toString", "constructor", "__proto__", "hasOwnProperty"} {
			env[BackendEnv] = name
			_, err := BackendFromEnvironment(func(k string) string { return env[k] })
			if !hasCode(err, CodeConfiguration) || !strings.Contains(err.Error(), `Unknown judgment backend "`+name+`"`) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if got := ModelFromEnvironment(func(string) string { return "" }); got != "" {
			t.Errorf("blank model = %q", got)
		}
		if got := ModelFromEnvironment(func(string) string { return " jev-1.14 " }); got != "jev-1.14" {
			t.Errorf("model = %q", got)
		}
	})
	t.Run("endpoint limits are validated and narrow a request", func(t *testing.T) {
		isolate(t)
		t.Setenv("GATEWAY_JEV_KEY", "gw_fake_key_0123456789abcdef")
		message := "Backend limits must be an object of whole numbers within the schema's bounds: maxQuestions 1–32, minChoiceOptions and maxChoiceOptions 1–64 with min at most max, maxScoreLevels 2–32."
		for _, limits := range []any{7, nil, []any{}, map[string]any{"maxQuestions": 0}, map[string]any{"maxQuestions": 33}, map[string]any{"maxQuestions": 1.5}, map[string]any{"maxQuestions": "16"}, map[string]any{"maxScoreLevels": 1}, map[string]any{"maxScoreLevels": 33}, map[string]any{"maxChoiceOptions": 65}, map[string]any{"minChoiceOptions": 0}, map[string]any{"minChoiceOptions": 5, "maxChoiceOptions": 4}, map[string]any{"maxTokens": 10}} {
			spec := endpointMap(map[string]any{"limits": limits})
			if limits == nil {
				spec["limits"] = nil
			}
			_, err := ResolveBackend(spec)
			if !hasCode(err, CodeConfiguration) || err.Error() != message {
				t.Errorf("limits %v: %v", limits, err)
			}
		}
		spec := endpointMap(map[string]any{"limits": map[string]any{"maxQuestions": 8, "minChoiceOptions": 2}})
		resolved, err := ResolveBackend(spec)
		if err != nil || resolved.Limits != (BackendLimits{8, 2, 64, 32}) {
			t.Fatalf("limits = %+v, %v", resolved.Limits, err)
		}
		var calls atomic.Int32
		client, err := New(Options{Backend: endpointMap(map[string]any{"limits": map[string]any{"maxQuestions": 2, "maxScoreLevels": 3}}), HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return responseFor(requestBody(t, r)), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if client.Limits().MaxQuestions != 2 {
			t.Fatalf("limits = %+v", client.Limits())
		}
		three := typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(3)}
		_, err = client.Evaluate(context.Background(), three)
		if !hasCode(err, CodeValidation) || err.Error() != "Evaluation exceeds the backend's limits: 3 questions, at most 2 per request. evaluateAll splits a request to this limit." {
			t.Fatalf("err = %v", err)
		}
		if calls.Load() != 0 || client.GetUsage().RequestsStarted != 0 {
			t.Fatal("an over-limit request must not be sent or counted")
		}
		batch := client.EvaluateAll(context.Background(), three, BatchOptions{})
		if !batch.OK || calls.Load() != 2 {
			t.Fatalf("batch = %+v calls=%d", batch, calls.Load())
		}
	})
}

func TestLiquidAndSubqAndNaceV019(t *testing.T) {
	t.Run("liquid request, pricing, model list, and zero usdPerMTok", func(t *testing.T) {
		isolate(t)
		const key = "lq_fake_key_0123456789abcdef"
		t.Setenv("LIQUID_API_KEY", key)
		var model string
		client, err := New(Options{Backend: BackendLiquid, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://api.liquid.ai/decisions/v1/systemone" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("url=%s auth=%s", r.URL, r.Header.Get("Authorization"))
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(requestBody(t, r), &body)
			model = body.Model
			return jsonResponse(200, map[string]any{"model": "d1", "answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}}, "usage": map[string]any{"input_tokens": 1_000_000, "output_tokens": 0}}, nil), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if client.GetSpend().UsdPerMTok != 0 {
			t.Errorf("d1:free rate = %v", client.GetSpend().UsdPerMTok)
		}
		if _, err := client.Evaluate(context.Background(), sampleRequest()); err != nil || model != "d1:free" {
			t.Fatalf("err=%v model=%s", err, model)
		}
		if client.GetUsage().EstimatedUSD != 0 || client.GetSpend().Today.EstimatedUSD != 0 {
			t.Fatalf("free model cost: usage=%+v today=%+v", client.GetUsage(), client.GetSpend().Today)
		}
		req := sampleRequest()
		req.Model = "d1"
		if _, err := client.Evaluate(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if client.GetUsage().EstimatedUSD != 0.04 || client.GetUsage().InputTokens != 2_000_000 {
			t.Fatalf("paid model cost: %+v", client.GetUsage())
		}
		// Model list checks the key.
		ClearAuthState(BackendLiquid)
		listClient, _ := New(Options{Backend: BackendLiquid, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://api.liquid.ai/decisions/v1/models" {
				t.Errorf("models url = %s", r.URL)
			}
			return jsonResponse(200, map[string]any{"models": []any{map[string]any{"name": "d1"}, map[string]any{"name": "d1:free"}}}, nil), nil
		})})
		names, err := listClient.ListModels(context.Background())
		if err != nil || len(names) != 2 || mustAuth(t, BackendLiquid).Status != AuthVerified {
			t.Fatalf("names=%v err=%v", names, err)
		}
		// A caller's usdPerMTok wins, and 0 is accepted.
		paid, err := New(Options{Backend: BackendLiquid, UsdPerMTok: new(2.0), Ledger: OpenUsageLedger(LedgerOptions{Path: filepath.Join(t.TempDir(), "l.json")}), HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			return jsonResponse(200, map[string]any{"model": "d1", "answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}}, "usage": map[string]any{"input_tokens": 1_000_000, "output_tokens": 0}}, nil), nil
		})})
		if err != nil || paid.GetSpend().UsdPerMTok != 2 {
			t.Fatalf("paid=%v err=%v", paid, err)
		}
		if _, err := paid.Evaluate(context.Background(), sampleRequest()); err != nil || paid.GetUsage().EstimatedUSD != 2 {
			t.Fatalf("paid usage=%+v err=%v", paid.GetUsage(), err)
		}
		free, err := New(Options{Backend: BackendLiquid, UsdPerMTok: new(0.0), HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			return jsonResponse(200, map[string]any{"model": "d1", "answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}}, "usage": map[string]any{"input_tokens": 1_000_000, "output_tokens": 0}}, nil), nil
		})})
		if err != nil || free.GetSpend().UsdPerMTok != 0 {
			t.Fatalf("free=%+v err=%v", free, err)
		}
		reqD1 := sampleRequest()
		reqD1.Model = "d1"
		if _, err := free.Evaluate(context.Background(), reqD1); err != nil || free.GetUsage().EstimatedUSD != 0 {
			t.Fatalf("free usage=%+v err=%v", free.GetUsage(), err)
		}
		if _, err := New(Options{Backend: BackendLiquid, UsdPerMTok: new(-1.0)}); !hasCode(err, CodeConfiguration) || err.Error() != "usdPerMTok must be a non-negative number." {
			t.Fatalf("negative rate: %v", err)
		}
	})
	t.Run("subq limits, chunking, and public model list", func(t *testing.T) {
		isolate(t)
		t.Setenv("SUBQ_API_KEY", "sq_fake_key_0123456789abcdef")
		calls := 0
		client, err := New(Options{Backend: BackendSubQ, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://api.subq.ai/v1/systemone" {
				t.Errorf("url = %s", r.URL)
			}
			body := requestBody(t, r)
			var req struct {
				Model     string                     `json:"model"`
				Questions map[string]json.RawMessage `json:"questions"`
			}
			_ = json.Unmarshal(body, &req)
			if req.Model != "subq-snap-preview" {
				t.Errorf("model = %s", req.Model)
			}
			answers := map[string]any{}
			for id := range req.Questions {
				answers[id] = map[string]any{"type": "noul", "noul": 0.5}
			}
			return jsonResponse(200, map[string]any{"model": "subq-snap-preview", "answers": answers, "usage": map[string]any{"input_tokens": 10, "output_tokens": 0}}, nil), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if client.Limits() != (BackendLimits{16, 2, 64, 10}) {
			t.Fatalf("limits = %+v", client.Limits())
		}
		_, err = client.Evaluate(context.Background(), typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(17)})
		if !hasCode(err, CodeValidation) || err.Error() != "Evaluation exceeds the backend's limits: 17 questions, at most 16 per request. evaluateAll splits a request to this limit." {
			t.Fatalf("17 questions: %v", err)
		}
		if calls != 0 || client.GetUsage().RequestsStarted != 0 {
			t.Fatal("over-limit request must not be sent")
		}
		batch := client.EvaluateAll(context.Background(), typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(17)}, BatchOptions{Concurrency: 1})
		if !batch.OK || len(batch.Answers) != 17 || calls != 2 || batch.Usage.InputTokens != 20 {
			t.Fatalf("batch=%+v calls=%d", batch, calls)
		}
		chunks := ChunkEvaluationRequest(typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(33)}, ChunkOptions{Backend: BackendSubQ})
		if len(chunks) != 3 || len(chunks[0].Questions) != 16 || len(chunks[1].Questions) != 16 || len(chunks[2].Questions) != 1 {
			t.Fatalf("subq chunks = %d", len(chunks))
		}
		defaultChunks := ChunkEvaluationRequest(typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(33)}, ChunkOptions{})
		if len(defaultChunks) != 2 || len(defaultChunks[0].Questions) != 32 {
			t.Fatalf("default chunks = %d", len(defaultChunks))
		}
		if len(ChunkEvaluationRequest(typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(33)}, ChunkOptions{MaxQuestions: 24, Backend: BackendSubQ})) != 3 {
			t.Error("maxQuestions is capped at the backend limit")
		}
		if len(ChunkEvaluationRequest(typesafe.SystemOneRequest{State: typesafe.Text("s"), Questions: manyQuestions(33)}, ChunkOptions{MaxQuestions: 10, Backend: BackendSubQ})) != 4 {
			t.Error("a smaller caller chunk size applies")
		}
		// 1-option choice and 11-level score refused before fetch.
		_, err = client.EvaluateRaw(context.Background(), map[string]any{"state": "s", "questions": map[string]any{"pick": map[string]any{"type": "choice", "criteria": map[string]any{"only": nil}}}})
		if !hasCode(err, CodeValidation) || !strings.Contains(err.Error(), "has 1 choice options; 2–64 allowed") {
			t.Fatalf("1-option choice: %v", err)
		}
		levels := make([]any, 11)
		for i := range levels {
			levels[i] = fmt.Sprintf("level %d", i)
		}
		_, err = client.EvaluateRaw(context.Background(), map[string]any{"state": "s", "questions": map[string]any{"rate": map[string]any{"type": "score", "criteria": levels}}})
		if !hasCode(err, CodeValidation) || !strings.Contains(err.Error(), "has 11 score levels; 2–10 allowed") {
			t.Fatalf("11 levels: %v", err)
		}
		ClearAuthState(BackendSubQ)
		list, _ := New(Options{Backend: BackendSubQ, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://api.subq.ai/v1/models" {
				t.Errorf("models url = %s", r.URL)
			}
			return jsonResponse(200, map[string]any{"object": "list", "data": []any{map[string]any{"id": "subq-snap-preview", "name": "SubQ Snap Preview"}}}, nil), nil
		})})
		names, err := list.ListModels(context.Background())
		if err != nil || len(names) != 1 || names[0] != "subq-snap-preview" || mustAuth(t, BackendSubQ).Verified {
			t.Fatalf("names=%v err=%v", names, err)
		}
	})
	t.Run("nace requests, pricing, and labelled errors", func(t *testing.T) {
		isolate(t)
		const key = "nace_fake_key_0123456789abcdef"
		t.Setenv("NACE_API_KEY", key)
		var model string
		client, err := New(Options{Backend: BackendNace, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://console.nace.ai/v1/systemone" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("url=%s auth=%s", r.URL, r.Header.Get("Authorization"))
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(requestBody(t, r), &body)
			model = body.Model
			return jsonResponse(200, map[string]any{"model": "drex-v2.0", "answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}}, "usage": map[string]any{"input_tokens": 2_000_000, "output_tokens": 0}}, nil), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if client.GetSpend().UsdPerMTok != 0.06 {
			t.Errorf("rate = %v", client.GetSpend().UsdPerMTok)
		}
		if _, err := client.Evaluate(context.Background(), sampleRequest()); err != nil || model != "drex-v2.0" || client.GetUsage().EstimatedUSD != 0.12 {
			t.Fatalf("err=%v model=%s usage=%+v", err, model, client.GetUsage())
		}
		req := sampleRequest()
		req.Model = "drex-max"
		if _, err := client.Evaluate(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		fail, _ := New(Options{Backend: BackendNace, HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			return jsonResponse(422, map[string]any{"detail": "secret detail"}, nil), nil
		})})
		_, err = fail.Evaluate(context.Background(), sampleRequest())
		ie, _ := err.(*IntegrationError)
		if ie == nil || ie.Status != 422 || ie.Message != "Nace.AI returned HTTP 422. Check the question format and model limits. No automatic retry was made." || strings.Contains(ie.Message, "secret detail") {
			t.Fatalf("422: %v", err)
		}
		t.Setenv("NACE_API_KEY", "")
		if _, err := New(Options{Backend: BackendNace}); !hasCode(err, CodeConfiguration) || err.Error() != "No API key. Run /typesafe login nace in PiG, or set NACE_API_KEY in the environment." {
			t.Fatalf("missing key: %v", err)
		}
	})
}

func TestOpenRouterV019(t *testing.T) {
	isolate(t)
	const key = "or_fake_key_0123456789abcdef"
	t.Setenv("OPENROUTER_API_KEY", key)
	orReply := func(extraUsage string, id, provider any) *http.Response {
		usage := fmt.Sprintf(`{"input_tokens":1000000,"output_tokens":20%s}`, extraUsage)
		idField, providerField := "", ""
		if id != nil {
			idField = fmt.Sprintf(`"id":%s,`, mustJSONString(id))
		}
		if provider != nil {
			providerField = fmt.Sprintf(`"provider":%s,`, mustJSONString(provider))
		}
		body := fmt.Sprintf(`{%s%s"model":"typesafe/jev-1.13-20260917","answers":{"yes":{"type":"noul","noul":0.98}},"usage":%s}`, idField, providerField, usage)
		return rawResponse(200, body)
	}
	t.Run("attribution headers, cost, id and provider", func(t *testing.T) {
		var headers http.Header
		client, err := New(Options{Backend: BackendOpenRouter, Ledger: OpenUsageLedger(LedgerOptions{Path: filepath.Join(t.TempDir(), "o.json")}), HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			headers = r.Header.Clone()
			if r.URL.String() != "https://openrouter.ai/api/alpha/decisions" {
				t.Errorf("url = %s", r.URL)
			}
			return orReply(`,"cost":0.00003`, "gen-dec-test", "TypeSafe"), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.Evaluate(context.Background(), sampleRequest())
		if err != nil {
			t.Fatal(err)
		}
		if headers.Get("HTTP-Referer") != "https://github.com/DevMortimer/pi-typesafe" || headers.Get("X-OpenRouter-Title") != "pi-typesafe" || headers.Get("X-OpenRouter-Categories") != "cli-agent" {
			t.Errorf("headers = %v", headers)
		}
		if result.ID != "gen-dec-test" || result.Provider != "TypeSafe" || result.Model != "typesafe/jev-1.13-20260917" {
			t.Errorf("result = %+v", result)
		}
		if client.GetUsage().EstimatedUSD != 0.00003 || client.GetSpend().Today.EstimatedUSD != 0.00003 {
			t.Fatalf("usage=%+v today=%+v", client.GetUsage(), client.GetSpend().Today)
		}
		raw, _ := result.MarshalJSON()
		if !strings.Contains(string(raw), `"cost":0.00003`) || !strings.Contains(string(raw), `"id":"gen-dec-test"`) || !strings.Contains(string(raw), `"provider":"TypeSafe"`) {
			t.Errorf("marshaled = %s", raw)
		}
	})
	t.Run("custom attribution replaces the default whole and other backends get none", func(t *testing.T) {
		var headers http.Header
		c2, err := New(Options{Backend: BackendOpenRouter, Attribution: &Attribution{URL: " https://example.com/my-extension ", Title: " My Extension ", Categories: []string{"ide-extension", "cli-agent"}, Hidden: true}, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			headers = r.Header.Clone()
			return orReply("", "gen-dec-test", "TypeSafe"), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c2.Evaluate(context.Background(), sampleRequest()); err != nil {
			t.Fatal(err)
		}
		if headers.Get("HTTP-Referer") != "https://example.com/my-extension" || headers.Get("X-OpenRouter-Title") != "My Extension" ||
			headers.Get("X-OpenRouter-Categories") != "ide-extension,cli-agent" || headers.Get("X-OpenRouter-App-Visibility") != "hidden" {
			t.Errorf("headers = %v", headers)
		}
		// Only the URL leaves the other fields out.
		c3, _ := New(Options{Backend: BackendOpenRouter, Attribution: &Attribution{URL: "https://example.com"}, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			headers = r.Header.Clone()
			return orReply("", "gen-dec-test", "TypeSafe"), nil
		})})
		_, _ = c3.Evaluate(context.Background(), sampleRequest())
		if headers.Get("HTTP-Referer") != "https://example.com" || headers.Get("X-OpenRouter-Title") != "" || headers.Get("X-OpenRouter-Categories") != "" || headers.Get("X-OpenRouter-App-Visibility") != "" {
			t.Errorf("url-only headers = %v", headers)
		}
		// TypeSafe gets no attribution header even when one is passed.
		ts, _ := New(Options{Backend: BackendTypeSafe, APIKey: "ts_fake_key_0123456789abcdef", Attribution: &Attribution{URL: "https://example.com", Title: "X"}, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			headers = r.Header.Clone()
			return responseFor(requestBody(t, r)), nil
		})})
		_, _ = ts.Evaluate(context.Background(), sampleRequest())
		if headers.Get("HTTP-Referer") != "" || headers.Get("X-OpenRouter-Title") != "" {
			t.Errorf("typesafe headers = %v", headers)
		}
	})
	t.Run("invalid attribution is a configuration error on every backend", func(t *testing.T) {
		const urlMsg = "Attribution url must be an absolute https: or http: URL of at most 200 printable ASCII characters, with no user info, query, or fragment."
		const titleMsg = "Attribution title must be a nonempty string of at most 60 printable ASCII characters."
		const catMsg = `Attribution categories must be an array of at most 2 lowercase, hyphen-separated slugs of at most 30 characters, such as "cli-agent".`
		cases := []struct {
			attr *Attribution
			want string
		}{
			{&Attribution{}, urlMsg},
			{&Attribution{URL: "example.com"}, urlMsg},
			{&Attribution{URL: "ftp://example.com"}, urlMsg},
			{&Attribution{URL: "https://user:pw-secret@example.com"}, urlMsg},
			{&Attribution{URL: "https://example.com/?token=pw-secret"}, urlMsg},
			{&Attribution{URL: "https://example.com/#pw-secret"}, urlMsg},
			{&Attribution{URL: "https://exämple.com"}, urlMsg},
			{&Attribution{URL: "https://example.com/" + strings.Repeat("a", 200)}, urlMsg},
			{&Attribution{URL: "https://example.com", Title: " "}, titleMsg},
			{&Attribution{URL: "https://example.com", Title: strings.Repeat("a", 61)}, titleMsg},
			{&Attribution{URL: "https://example.com", Title: "Line\r\nX-Injected: 1"}, titleMsg},
			{&Attribution{URL: "https://example.com", Title: "Café"}, titleMsg},
			{&Attribution{URL: "https://example.com", Categories: []string{"cli-agent", "cloud-agent", "ide-extension"}}, catMsg},
			{&Attribution{URL: "https://example.com", Categories: []string{"CLI Agent"}}, catMsg},
			{&Attribution{URL: "https://example.com", Categories: []string{"a" + strings.Repeat("-b", 15)}}, catMsg},
		}
		for _, backend := range []string{"openrouter", "typesafe"} {
			for _, c := range cases {
				calls := 0
				_, err := New(Options{Backend: backend, APIKey: key, Attribution: c.attr, HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
					calls++
					return orReply("", nil, nil), nil
				})})
				if !hasCode(err, CodeConfiguration) || err.Error() != c.want || strings.Contains(err.Error(), "pw-secret") || calls != 0 {
					t.Errorf("%s %+v: err=%v calls=%d", backend, c.attr, err, calls)
				}
			}
		}
	})
	t.Run("reported cost fallbacks, malformed identity, and non-openrouter isolation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			extra string
		}{
			{"missing", ""},
			{"null", `,"cost":null`},
			{"string", `,"cost":"0.00003"`},
			{"negative", `,"cost":-0.00003`},
			{"object", `,"cost":{"usd":0.00003}`},
			{"byok", `,"cost":0.00003,"is_byok":true`},
		} {
			client, _ := New(Options{Backend: BackendOpenRouter, Ledger: OpenUsageLedger(LedgerOptions{Path: filepath.Join(t.TempDir(), "r.json")}), HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
				return orReply(tc.extra, "", ""), nil
			})})
			if _, err := client.Evaluate(context.Background(), sampleRequest()); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if client.GetUsage().EstimatedUSD != DefaultUSDPerMTok {
				t.Errorf("%s: estimatedUsd = %v", tc.name, client.GetUsage().EstimatedUSD)
			}
		}
		free, _ := New(Options{Backend: BackendOpenRouter, Ledger: OpenUsageLedger(LedgerOptions{Path: filepath.Join(t.TempDir(), "f.json")}), HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			return orReply(`,"cost":0`, "", ""), nil
		})})
		if _, err := free.Evaluate(context.Background(), sampleRequest()); err != nil || free.GetUsage().EstimatedUSD != 0 {
			t.Errorf("reported zero cost: %v %+v", err, free.GetUsage())
		}
		// Malformed id/provider are left out.
		bad, _ := New(Options{Backend: BackendOpenRouter, HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			return orReply("", " gen-dec-test", map[string]any{"v": 1}), nil
		})})
		res, err := bad.Evaluate(context.Background(), sampleRequest())
		if err != nil || res.ID != "" || res.Provider != "" {
			t.Fatalf("malformed identity: %+v %v", res, err)
		}
		// A non-openrouter backend receives no attribution or trace fields.
		ts, _ := New(Options{Backend: BackendTypeSafe, APIKey: "ts_fake_key_0123456789abcdef", HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			body := requestBody(t, r)
			if strings.Contains(string(body), "session_id") || strings.Contains(string(body), "trace") {
				t.Errorf("typesafe body carries trace fields: %s", body)
			}
			if r.Header.Get("HTTP-Referer") != "" {
				t.Errorf("typesafe got attribution: %v", r.Header)
			}
			return responseFor(body), nil
		})})
		_, _ = ts.EvaluateOptions(context.Background(), sampleRequest(), EvaluationOptions{SessionID: "session-1234", Trace: &Trace{TraceID: "trace-abc123"}})
	})
	t.Run("trace and session fields on openrouter and their validation", func(t *testing.T) {
		var body map[string]any
		client, _ := New(Options{Backend: BackendOpenRouter, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			_ = json.Unmarshal(requestBody(t, r), &body)
			return orReply("", "gen-dec-test", "TypeSafe"), nil
		})})
		_, err := client.EvaluateOptions(context.Background(), sampleRequest(), EvaluationOptions{
			SessionID: "session-1234",
			Trace:     &Trace{TraceID: "trace-abc123", TraceName: "triage", SpanName: "classify", GenerationName: "urgency", ParentSpanID: "span-42"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if body["session_id"] != "session-1234" {
			t.Errorf("session_id = %v", body["session_id"])
		}
		trace, _ := body["trace"].(map[string]any)
		want := map[string]any{"trace_id": "trace-abc123", "trace_name": "triage", "span_name": "classify", "generation_name": "urgency", "parent_span_id": "span-42"}
		for k, v := range want {
			if trace[k] != v {
				t.Errorf("trace[%s] = %v, want %v", k, trace[k], v)
			}
		}
		// A field left out or an empty trace adds nothing.
		body = nil
		_, _ = client.EvaluateOptions(context.Background(), sampleRequest(), EvaluationOptions{})
		if _, ok := body["session_id"]; ok {
			t.Error("no options adds no session_id")
		}
		if _, ok := body["trace"]; ok {
			t.Error("no options adds no trace")
		}
		_, _ = client.EvaluateOptions(context.Background(), sampleRequest(), EvaluationOptions{Trace: &Trace{}})
		if _, ok := body["trace"]; ok {
			t.Error("an empty trace adds no trace")
		}
		for _, tc := range []struct {
			opts EvaluationOptions
			msg  string
		}{
			{EvaluationOptions{SessionID: "   "}, "sessionId must be a nonempty string of at most 256 characters."},
			{EvaluationOptions{SessionID: strings.Repeat("s", 257)}, "sessionId must be a nonempty string of at most 256 characters."},
			{EvaluationOptions{Trace: &Trace{TraceID: " "}}, "Trace traceId must be a nonempty string of at most 256 characters."},
			{EvaluationOptions{Trace: &Trace{SpanName: strings.Repeat("t", 257)}}, "Trace spanName must be a nonempty string of at most 256 characters."},
		} {
			calls := 0
			c, _ := New(Options{Backend: BackendOpenRouter, HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return orReply("", "", ""), nil
			})})
			_, err := c.EvaluateOptions(context.Background(), sampleRequest(), tc.opts)
			if !hasCode(err, CodeValidation) || err.Error() != tc.msg || calls != 0 || c.GetUsage().RequestsStarted != 0 {
				t.Errorf("%+v: %v calls=%d", tc.opts, err, calls)
			}
		}
	})
}

func mustJSONString(v any) string {
	if s, ok := v.(string); ok {
		b, _ := json.Marshal(s)
		return string(b)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestBudgetAndAuthV019(t *testing.T) {
	t.Run("daily cap is never masked by the session cap", func(t *testing.T) {
		isolate(t)
		t.Setenv("TYPESAFE_API_KEY", "env-key-0123456789abcdef")
		client, err := New(Options{MaxRequests: 1, MaxRequestsPerDay: 1, Ledger: OpenUsageLedger(LedgerOptions{Path: filepath.Join(t.TempDir(), "u.json")}), HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			return responseFor(requestBody(t, r)), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Evaluate(context.Background(), sampleRequest()); err != nil {
			t.Fatal(err)
		}
		spend := client.GetSpend()
		if spend.Blocked == nil || spend.Blocked.Cap != CapRequestsPerDay || spend.Budget.Status != BudgetDailyCap {
			t.Fatalf("spend = %+v", spend)
		}
		_, err = client.Evaluate(context.Background(), sampleRequest())
		if !hasCode(err, CodeBudget) || !strings.Contains(err.Error(), "daily request cap reached") {
			t.Fatalf("err = %v", err)
		}
		if client.GetSpend().Budget.RemainingRequests != 0 && client.GetSpend().Budget.Status == BudgetWithin {
			t.Error("a reached cap cannot report within_budget")
		}
	})
	t.Run("per-backend auth records isolate rejections and selective clearing", func(t *testing.T) {
		isolate(t)
		t.Setenv("TYPESAFE_API_KEY", "env-ts-key-0123456789abcdef")
		t.Setenv("OPENROUTER_API_KEY", "env-or-key-0123456789abcdef")
		t.Setenv("CUSTOM_GATEWAY_KEY", "env-gw-key-0123456789abcdef")
		endpoint := BackendEndpoint{BackendConfig: BackendConfig{Label: "Gateway", Host: "https://gw.example.com", Path: "/v1/decisions", KeyEnv: "CUSTOM_GATEWAY_KEY"}, DefaultModel: "jev-latest"}
		ClearAuthState()
		RecordAuthVerified(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), AuthWriteOptions{Backend: "typesafe"})
		RecordAuthVerified(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), AuthWriteOptions{Backend: endpoint})
		RecordAuthFailure(&IntegrationError{Code: CodeHTTP, Message: "OpenRouter returned HTTP 401. Check OPENROUTER_API_KEY. No automatic retry was made.", Status: 401}, time.Now().Add(-time.Minute), AuthWriteOptions{Backend: "openrouter"})
		ts := mustAuth(t, "typesafe")
		if ts.Status != AuthVerified || !ts.Usable || !ts.Verified || ts.LastFailure != nil {
			t.Errorf("typesafe = %+v", ts)
		}
		or := mustAuth(t, "openrouter")
		if or.Status != AuthRejected || or.Usable || or.Verified || mustDescribe(t, or).Level != LevelError {
			t.Errorf("openrouter = %+v", or)
		}
		ClearAuthState("openrouter")
		if s := mustAuth(t, "openrouter"); s.Status != AuthUnverified || s.LastFailure != nil {
			t.Errorf("cleared openrouter = %+v", s)
		}
		if s := mustAuth(t, "typesafe"); s.Status != AuthVerified {
			t.Errorf("typesafe after clearing openrouter = %+v", s)
		}
		if s := mustAuth(t, endpoint); s.Status != AuthVerified {
			t.Errorf("endpoint after clearing openrouter = %+v", s)
		}
		ClearAuthState(endpoint)
		if s := mustAuth(t, endpoint); s.Status != AuthUnverified {
			t.Errorf("cleared endpoint = %+v", s)
		}
		if s := mustAuth(t, "typesafe"); s.Status != AuthVerified {
			t.Errorf("typesafe after clearing endpoint = %+v", s)
		}
		ClearAuthState()
		if s := mustAuth(t, "typesafe"); s.Status != AuthUnverified {
			t.Errorf("cleared all = %+v", s)
		}
	})
	t.Run("legacy top-level auth-state heals into typesafe only", func(t *testing.T) {
		isolate(t)
		t.Setenv("TYPESAFE_API_KEY", "env-ts-key-0123456789abcdef")
		t.Setenv("OPENROUTER_API_KEY", "env-or-key-0123456789abcdef")
		fresh := time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
		writeFile(t, AuthStatePath(), `{"version":1,"verifiedAt":"2026-01-01T00:00:00.000Z","lastFailure":{"code":"http","status":401,"message":"TypeSafe returned HTTP 401. Check TYPESAFE_API_KEY. No automatic retry was made.","at":"`+fresh+`"}}`, 0o600)
		if s := mustAuth(t, "typesafe"); s.Status != AuthRejected || s.Usable {
			t.Errorf("typesafe = %+v", s)
		}
		if s := mustAuth(t, "openrouter"); s.Status != AuthUnverified || !s.Usable || s.LastFailure != nil {
			t.Errorf("openrouter = %+v", s)
		}
		RecordAuthVerified(time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC), AuthWriteOptions{Backend: "openrouter"})
		if s := mustAuth(t, "openrouter"); s.Status != AuthVerified {
			t.Errorf("openrouter after write = %+v", s)
		}
		if s := mustAuth(t, "typesafe"); s.Status != AuthRejected {
			t.Errorf("typesafe after writing another backend = %+v", s)
		}
	})
	t.Run("401 rejection expires after the window and describe names the way back", func(t *testing.T) {
		isolate(t)
		t.Setenv("TYPESAFE_API_KEY", "env-key-0123456789abcdef")
		RecordAuthVerified(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		freshAt := time.Now().Add(-time.Minute)
		RecordAuthFailure(&IntegrationError{Code: CodeHTTP, Message: "unauthorized", Status: 401}, freshAt)
		s := mustAuth(t, nil)
		if s.Status != AuthRejected || s.Usable || s.Verified || mustDescribe(t, s).Level != LevelError {
			t.Fatalf("fresh = %+v", s)
		}
		staleAt := time.Now().Add(-AuthRejectionTTL - time.Minute)
		RecordAuthFailure(&IntegrationError{Code: CodeHTTP, Message: "unauthorized", Status: 401}, staleAt)
		s = mustAuth(t, nil)
		r := mustDescribe(t, s)
		if s.Status != AuthRejectionExpired || !s.Usable || !s.Verified || r.Level != LevelWarning {
			t.Fatalf("expired = %+v report = %+v", s, r)
		}
		if !strings.Contains(r.Text, "was rejected at "+isoTime(staleAt)) || !strings.Contains(r.Text, "the next request proves the key") {
			t.Errorf("report text = %q", r.Text)
		}
		if IsKeyRejection(403) || !IsKeyRejection(401) || IsKeyRejection(402) {
			t.Error("only 401 is a key rejection")
		}
	})
}

func TestUsageV019(t *testing.T) {
	t.Run("concurrent ledger instances lose no count", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "shared.json")
		now := func() time.Time { return at(11, 12) }
		var wg sync.WaitGroup
		ledgers := make([]UsageLedger, 4)
		for i := range 4 {
			ledgers[i] = OpenUsageLedger(LedgerOptions{Path: path, Now: now})
			wg.Add(1)
			go func(l UsageLedger) {
				defer wg.Done()
				for range 25 {
					l.RecordStart()
					l.RecordSuccess(10, 3, 0.000125)
				}
			}(ledgers[i])
		}
		wg.Wait()
		for _, l := range ledgers {
			l.Flush()
		}
		today := OpenUsageLedger(LedgerOptions{Path: path, Now: now}).Today()
		if today.RequestsStarted != 100 || today.RequestsSucceeded != 100 || today.InputTokens != 1000 || today.OutputTokens != 300 {
			t.Fatalf("today = %+v", today)
		}
		if diff := today.EstimatedUSD - 0.0125; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("usd = %v", today.EstimatedUSD)
		}
		if _, err := os.Stat(path + ".lock"); err == nil {
			t.Error("the lock file must be released")
		}
	})
	t.Run("a held lock bounds the wait and the delta lands later", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "held.json")
		if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		l := OpenUsageLedger(LedgerOptions{Path: path, Now: func() time.Time { return at(12, 12) }})
		started := time.Now()
		l.RecordStart()
		waited := time.Since(started)
		if waited < LockWait-20*time.Millisecond || waited > LockWait+400*time.Millisecond {
			t.Errorf("waited %v", waited)
		}
		if _, err := os.Stat(path); err == nil {
			t.Error("the file must not be written while the lock is held")
		}
		if l.Today().RequestsStarted != 1 || l.Blocked(SpendCaps{MaxRequestsPerDay: 1}) == nil {
			t.Fatalf("held delta must be visible in this process: %+v", l.Today())
		}
		_ = os.Remove(path + ".lock")
		l.RecordSuccess(40, 5, 0.001)
		data, _ := os.ReadFile(path)
		var file struct {
			Days map[string]DayRecord `json:"days"`
		}
		_ = json.Unmarshal(data, &file)
		day := file.Days["2026-01-12"]
		if day.RequestsStarted != 1 || day.RequestsSucceeded != 1 || day.InputTokens != 40 || day.CostUSD == nil || *day.CostUSD != 0.001 || day.CostedInputTokens == nil || *day.CostedInputTokens != 40 {
			t.Fatalf("day = %+v (%s)", day, data)
		}
	})
	t.Run("a stale lock is taken over", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "stale.json")
		if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-LockStale - 5*time.Second)
		if err := os.Chtimes(path+".lock", old, old); err != nil {
			t.Fatal(err)
		}
		l := OpenUsageLedger(LedgerOptions{Path: path, Now: func() time.Time { return at(13, 12) }})
		started := time.Now()
		l.RecordStart()
		if time.Since(started) >= LockWait {
			t.Error("a stale lock must not delay the update")
		}
		if _, err := os.Stat(path + ".lock"); err == nil {
			t.Error("the stale lock must be released")
		}
		if l.Today().RequestsStarted != 1 {
			t.Fatalf("today = %+v", l.Today())
		}
	})
	t.Run("held-back deltas land on the day they were recorded", func(t *testing.T) {
		day := 8
		path := filepath.Join(t.TempDir(), "rollheld.json")
		if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		l := OpenUsageLedger(LedgerOptions{Path: path, Now: func() time.Time { return at(day, 12) }})
		l.RecordStart()
		_ = os.Remove(path + ".lock")
		day = 9
		l.RecordFailure()
		data, _ := os.ReadFile(path)
		var file struct {
			Days map[string]DayRecord `json:"days"`
		}
		_ = json.Unmarshal(data, &file)
		if file.Days["2026-01-08"].RequestsStarted != 1 || file.Days["2026-01-09"].RequestsFailed != 1 || file.Days["2026-01-09"].RequestsStarted != 0 {
			t.Fatalf("file = %s", data)
		}
	})
	t.Run("an old ledger file is estimated, then extended with recorded costs", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "old.json")
		writeFile(t, path, `{"version":1,"days":{"2026-01-10":{"requestsStarted":2,"requestsSucceeded":2,"requestsFailed":0,"inputTokens":1000000,"outputTokens":5}}}`, 0o600)
		l := OpenUsageLedger(LedgerOptions{Path: path, Now: func() time.Time { return at(10, 12) }, UsdPerMTok: new(1.0)})
		if l.Today().EstimatedUSD != 1 {
			t.Fatalf("old = %+v", l.Today())
		}
		l.RecordStart()
		data, _ := os.ReadFile(path)
		var file struct {
			Days map[string]DayRecord `json:"days"`
		}
		_ = json.Unmarshal(data, &file)
		if file.Days["2026-01-10"].CostUSD != nil {
			t.Error("a start alone must not add cost fields")
		}
		l.RecordSuccess(500_000, 0, 0.25)
		if l.Today().EstimatedUSD != 1.25 {
			t.Fatalf("today = %+v", l.Today())
		}
	})
	t.Run("per-request cost stays right across models and free requests", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "mixed.json")
		l := OpenUsageLedger(LedgerOptions{Path: path})
		l.RecordSuccess(1_000_000, 0, 0)
		l.RecordSuccess(1_000_000, 0, 0.04)
		other := OpenUsageLedger(LedgerOptions{Path: path})
		other.RecordSuccess(1_000_000, 0, 0.042)
		if got := OpenUsageLedger(LedgerOptions{Path: path}).Today(); got.EstimatedUSD != 0.082 || got.InputTokens != 3_000_000 {
			t.Fatalf("today = %+v", got)
		}
		if OpenUsageLedger(LedgerOptions{Path: path}).Blocked(SpendCaps{MaxUSDPerDay: 0.05}) == nil {
			t.Error("the daily USD cap follows recorded costs")
		}
	})
}

func TestWardenS1V019(t *testing.T) {
	t.Run("auth state reports local readiness", func(t *testing.T) {
		isolate(t)
		t.Setenv("PI_WARDEN_CACHE_DIR", t.TempDir())
		s := mustAuth(t, BackendWardenS1)
		if s.Usable || s.Kind != KeyMissing || s.Status != AuthMissing || mustDescribe(t, s).Level != LevelError {
			t.Fatalf("not ready = %+v", s)
		}
		if !strings.Contains(mustDescribe(t, s).Text, "not ready") {
			t.Errorf("report = %+v", mustDescribe(t, s))
		}
		t.Setenv(MockWeightsEnv, "1")
		ready := mustAuth(t, BackendWardenS1)
		if !ready.Usable || ready.Kind != KeyLocal || ready.Status != AuthVerified || ready.KeyName != "local daemon (mock weights)" {
			t.Fatalf("mock ready = %+v", ready)
		}
		if r := mustDescribe(t, ready); r.Level != LevelOK || !strings.Contains(r.Text, "ready") {
			t.Errorf("ready report = %+v", r)
		}
	})
	t.Run("installed manifest makes the local backend ready", func(t *testing.T) {
		isolate(t)
		cache := t.TempDir()
		t.Setenv("PI_WARDEN_CACHE_DIR", cache)
		runtimeName, repoID, modelID, _, _ := SelectWardenS1Runtime()
		dir := ResolveModelDir(runtimeName)
		writeFile(t, filepath.Join(dir, "model.safetensors"), "abc", 0o600)
		manifest := map[string]any{
			"version": 1, "runtime": runtimeName, "repoId": repoID, "modelId": modelID,
			"downloadedAt": "2026-01-01T00:00:00Z", "totalBytes": 3,
			"files": []any{map[string]any{"path": "model.safetensors", "bytes": 3, "sha256": strings.Repeat("a", 64)}},
		}
		body, _ := json.Marshal(manifest)
		writeFile(t, filepath.Join(dir, ReadyManifestFile), string(body), 0o600)
		status := GetWardenS1Status()
		if !status.Ready || status.State != "ready" || status.ModelDir != dir || status.ManifestFiles != 1 {
			t.Fatalf("status = %+v", status)
		}
		s := mustAuth(t, BackendWardenS1)
		if !s.Usable || s.Kind != KeyLocal || s.KeyName != "local daemon (no key)" {
			t.Fatalf("state = %+v", s)
		}
	})
	t.Run("a local request carries the local key and free pricing", func(t *testing.T) {
		isolate(t)
		var url, auth, model string
		mock, err := New(Options{Backend: BackendWardenS1, HTTPClient: doerFunc(func(r *http.Request) (*http.Response, error) {
			url = r.URL.String()
			auth = r.Header.Get("Authorization")
			var body struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(requestBody(t, r), &body)
			model = body.Model
			return jsonResponse(200, map[string]any{"model": "warden-s1-752m", "answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}}, "usage": map[string]any{"input_tokens": 100, "output_tokens": 0}}, nil), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		if mock.GetSpend().UsdPerMTok != 0 {
			t.Errorf("rate = %v", mock.GetSpend().UsdPerMTok)
		}
		if _, err := mock.Evaluate(context.Background(), sampleRequest()); err != nil {
			t.Fatal(err)
		}
		if url != "http://127.0.0.1/v1/systemone" || auth != "Bearer warden-s1-local" || model != "warden-s1-752m" {
			t.Errorf("url=%s auth=%s model=%s", url, auth, model)
		}
		if mock.GetUsage().EstimatedUSD != 0 {
			t.Errorf("usage = %+v", mock.GetUsage())
		}
	})
}
