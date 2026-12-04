package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const openrouterOK = `{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":7},"completion_tokens_details":{"reasoning_tokens":5}}}`

// openrouterServer records each request body and answers with respond.
func openrouterServer(t *testing.T, respond func(body map[string]any) (int, string)) (*OpenRouterProvider, *[]map[string]any, *[]http.Header) {
	t.Helper()
	var bodies []map[string]any
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		headers = append(headers, r.Header.Clone())
		status, out := respond(b)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(out))
	}))
	t.Cleanup(srv.Close)
	return &OpenRouterProvider{apiKey: "or-key", apiURL: srv.URL, client: srv.Client()}, &bodies, &headers
}

func TestOpenRouterRequestShape(t *testing.T) {
	p, bodies, headers := openrouterServer(t, func(map[string]any) (int, string) { return 200, openrouterOK })
	segs := []Segment{{Text: "prefix", CacheMark: true}, {Text: "ctx", CacheMark: true}, {Text: "plan"}}

	// Anthropic model: content parts with cache breakpoints and 1h TTL.
	_, u, err := p.GenerateSegments(context.Background(), segs, Settings{
		Model: "anthropic/claude-opus-5.5", MaxTokens: 1000, Temperature: 0.2,
		OutputSchema: json.RawMessage(testSchema), Effort: "xhigh", CacheTTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	b := (*bodies)[0]
	if (*headers)[0].Get("Authorization") != "Bearer or-key" {
		t.Error("API key must be sent as a bearer token")
	}
	if b["model"] != "anthropic/claude-opus-5.5" || b["max_completion_tokens"] != float64(1000) || b["temperature"] != 0.2 {
		t.Errorf("basic fields wrong: %v", b)
	}
	rf := b["response_format"].(map[string]any)
	if rf["type"] != "json_schema" || rf["json_schema"].(map[string]any)["strict"] != true {
		t.Errorf("structured output should be strict json_schema: %v", rf)
	}
	if r := b["reasoning"].(map[string]any); r["effort"] != "xhigh" {
		t.Errorf("effort should pass through as reasoning.effort: %v", r)
	}
	if _, ok := b["provider"]; ok {
		t.Error("provider routing options must not be sent (require_parameters turns misses into retried 503s)")
	}
	parts := b["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(parts) != 3 {
		t.Fatalf("expected 3 content parts, got %v", parts)
	}
	for i, want := range []bool{true, true, false} {
		cc, has := parts[i].(map[string]any)["cache_control"].(map[string]any)
		if has != want || (has && cc["ttl"] != "1h") {
			t.Errorf("part %d cache_control = %v (want present=%v, ttl 1h)", i, cc, want)
		}
	}
	want := Usage{InputTokens: 100, OutputTokens: 20, CacheReadInputTokens: 60, CacheCreationInputTokens: 7, ReasoningTokens: 5}
	if u != want {
		t.Errorf("usage = %+v, want %+v", u, want)
	}

	// Non-Anthropic model: a plain string, no breakpoints, and high
	// reasoning effort when none is set.
	if _, _, err := p.GenerateSegments(context.Background(), segs, Settings{Model: "openai/gpt-5.2"}); err != nil {
		t.Fatal(err)
	}
	b = (*bodies)[1]
	if s, ok := b["messages"].([]any)[0].(map[string]any)["content"].(string); !ok || s != "prefixctxplan" {
		t.Errorf("non-Anthropic content should be one plain string: %v", b["messages"])
	}
	if r, _ := b["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Errorf("no effort on a non-Anthropic model: want high, got %v", b["reasoning"])
	}
	if b["model"] != "openai/gpt-5.2" {
		t.Errorf("model = %v", b["model"])
	}

	// Default model when none is given.
	if _, _, err := p.Generate(context.Background(), "hi", Settings{}); err != nil {
		t.Fatal(err)
	}
	if (*bodies)[2]["model"] != openrouterDefaultModel {
		t.Errorf("default model = %v", (*bodies)[2]["model"])
	}
}

func TestOpenRouterErrorsInside200(t *testing.T) {
	noSleep(t) // several fixtures carry retryable codes
	for name, body := range map[string]string{
		"top-level error": `{"error":{"code":502,"message":"upstream down","metadata":{"error_type":"provider_unavailable"}}}`,
		"choice error":    `{"choices":[{"message":{"content":"{\"part"},"finish_reason":"error","error":{"code":500,"message":"stream broke"}}]}`,
		"finish error":    `{"choices":[{"message":{"content":"{}"},"finish_reason":"error"}]}`,
		"no choices":      `{"choices":[]}`,
		"empty content":   `{"choices":[{"message":{"content":"  "},"finish_reason":"stop"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := openrouterServer(t, func(map[string]any) (int, string) { return 200, body })
			if _, _, err := p.Generate(context.Background(), "hi", Settings{}); err == nil {
				t.Error("an error reported inside a 200 must be returned as an error")
			}
		})
	}
	p, _, _ := openrouterServer(t, func(map[string]any) (int, string) {
		return 200, `{"error":{"code":502,"message":"upstream down","metadata":{"error_type":"provider_unavailable"}}}`
	})
	_, _, err := p.Generate(context.Background(), "hi", Settings{})
	if err == nil || !strings.Contains(err.Error(), "provider_unavailable") || !strings.Contains(err.Error(), "upstream down") {
		t.Errorf("error should carry the typed code and message: %v", err)
	}
}

func TestOpenRouterTruncation(t *testing.T) {
	p, _, _ := openrouterServer(t, func(map[string]any) (int, string) {
		return 200, `{"choices":[{"message":{"content":"{\"issues\":[{\"id\":"},"finish_reason":"length"}],"usage":{"prompt_tokens":1,"completion_tokens":9}}`
	})
	_, _, err := p.Generate(context.Background(), "hi", Settings{MaxTokens: 9})
	var te *TruncatedError
	if !errors.As(err, &te) || te.Provider != "openrouter" || te.MaxTokens != 9 || !strings.HasPrefix(te.Partial, `{"issues"`) {
		t.Errorf("finish_reason length should be a TruncatedError with the partial text: %#v", err)
	}
}

func TestOpenRouterFallbacks(t *testing.T) {
	noSleep(t)
	tests := []struct {
		name    string
		reject  func(b map[string]any) bool
		message string
		check   func(t *testing.T, retry map[string]any)
	}{
		{"json_schema", func(b map[string]any) bool { return b["response_format"].(map[string]any)["type"] == "json_schema" },
			"response_format json_schema is not supported", func(t *testing.T, r map[string]any) {
				if r["response_format"].(map[string]any)["type"] != "json_object" {
					t.Errorf("retry should use json_object: %v", r["response_format"])
				}
			}},
		{"reasoning", func(b map[string]any) bool { return b["reasoning"] != nil },
			"reasoning is not supported for this model", func(t *testing.T, r map[string]any) {
				if r["reasoning"] != nil {
					t.Error("retry should drop reasoning")
				}
			}},
		{"temperature", func(b map[string]any) bool { return b["temperature"] != nil },
			"Unsupported parameter: temperature", func(t *testing.T, r map[string]any) {
				if r["temperature"] != nil {
					t.Error("retry should drop temperature")
				}
			}},
		{"cache_control", func(b map[string]any) bool {
			_, parts := b["messages"].([]any)[0].(map[string]any)["content"].([]any)
			return parts
		}, "cache_control is not permitted", func(t *testing.T, r map[string]any) {
			if s, ok := r["messages"].([]any)[0].(map[string]any)["content"].(string); !ok || s != "prefixplan" {
				t.Errorf("retry should flatten parts to a plain string: %v", r["messages"])
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, bodies, _ := openrouterServer(t, func(b map[string]any) (int, string) {
				if tt.reject(b) {
					return 400, `{"error":{"code":400,"message":"` + tt.message + `"}}`
				}
				return 200, openrouterOK
			})
			segs := []Segment{{Text: "prefix", CacheMark: true}, {Text: "plan"}}
			_, _, err := p.GenerateSegments(context.Background(), segs, Settings{
				Model: "anthropic/claude-opus-5.5", Effort: "low", OutputSchema: json.RawMessage(testSchema),
			})
			if err != nil {
				t.Fatalf("fallback should succeed: %v", err)
			}
			if len(*bodies) != 2 {
				t.Fatalf("expected one retry, got %d requests", len(*bodies))
			}
			tt.check(t, (*bodies)[1])
		})
	}

	// An unrelated 400 is returned, with the message, and not retried.
	p, bodies, _ := openrouterServer(t, func(map[string]any) (int, string) {
		return 400, `{"error":{"code":400,"message":"context_length_exceeded"}}`
	})
	_, _, err := p.Generate(context.Background(), "hi", Settings{})
	if err == nil || !strings.Contains(err.Error(), "context_length_exceeded") || len(*bodies) != 1 {
		t.Errorf("unrelated 400 should fail once with its message: err=%v calls=%d", err, len(*bodies))
	}
}

// upstreamGrammarError is what OpenRouter returns when Anthropic rejects
// a strict schema as too large: a generic message, with the real reason
// only inside metadata.raw.
const upstreamGrammarError = `{"error":{"message":"Provider returned error","code":400,"metadata":{"raw":"{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"The compiled grammar is too large, which would cause performance issues.\"}}","provider_name":"Anthropic"}}}`

func TestOpenRouterGrammarTooLargeFallsBackToJSONObject(t *testing.T) {
	noSleep(t)
	p, bodies, _ := openrouterServer(t, func(b map[string]any) (int, string) {
		if rf, _ := b["response_format"].(map[string]any); rf["type"] == "json_schema" {
			return 400, upstreamGrammarError
		}
		return 200, openrouterOK
	})
	_, _, err := p.Generate(context.Background(), "hi", Settings{Model: "anthropic/claude-opus-5.5", OutputSchema: json.RawMessage(testSchema)})
	if err != nil {
		t.Fatalf("fallback should succeed: %v", err)
	}
	if len(*bodies) != 2 {
		t.Fatalf("expected one retry, got %d requests", len(*bodies))
	}
	if rf := (*bodies)[1]["response_format"].(map[string]any); rf["type"] != "json_object" {
		t.Errorf("retry should use json_object: %v", rf)
	}
}

func TestOpenRouterErrorTextIncludesUpstreamMessage(t *testing.T) {
	got := openrouterErrorText([]byte(upstreamGrammarError))
	want := "error 400 (Provider returned error: Anthropic: The compiled grammar is too large, which would cause performance issues.)"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	// A raw body that is not JSON is shown as is, capped.
	long := strings.Repeat("x", 400)
	got = openrouterErrorText([]byte(`{"error":{"message":"Provider returned error","code":502,"metadata":{"raw":"` + long + `"}}}`))
	if !strings.Contains(got, strings.Repeat("x", 300)+"...") || strings.Contains(got, strings.Repeat("x", 301)) {
		t.Errorf("non-JSON raw should be capped at 300 bytes: %q", got)
	}
}

func TestOpenRouterRetriesTransientStatus(t *testing.T) {
	noSleep(t)
	calls := 0
	p, _, _ := openrouterServer(t, func(map[string]any) (int, string) {
		calls++
		if calls == 1 {
			return 429, `{"error":{"code":429,"message":"rate limited"}}`
		}
		return 200, openrouterOK
	})
	if _, _, err := p.Generate(context.Background(), "hi", Settings{}); err != nil || calls != 2 {
		t.Errorf("429 should be retried: err=%v calls=%d", err, calls)
	}
}

func TestResolveProviderOpenRouter(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")

	check := func(provider, model, wantName, wantModel string) {
		t.Helper()
		p, err := ResolveProvider(provider, model)
		if err != nil {
			t.Fatalf("ResolveProvider(%q, %q): %v", provider, model, err)
		}
		if p.Name() != wantName || EffectiveModel(p, "") != wantModel {
			t.Errorf("ResolveProvider(%q, %q) = %s/%s, want %s/%s", provider, model, p.Name(), EffectiveModel(p, ""), wantName, wantModel)
		}
	}
	check("openrouter", "", "openrouter", openrouterDefaultModel)
	check("openrouter", "openai/gpt-5.2", "openrouter", "openai/gpt-5.2")
	check("openrouter", "openrouter:google/gemini-3.5-flash", "openrouter", "google/gemini-3.5-flash")
	check("", "openrouter:openai/gpt-5.2", "openrouter", "openai/gpt-5.2")
	check("", "anthropic/claude-sonnet-5.5", "openrouter", "anthropic/claude-sonnet-5.5")
	check("", "", "openrouter", openrouterDefaultModel) // auto-detected from the key

	// Gemini's "models/" resource prefix is not an OpenRouter ID.
	t.Setenv("GEMINI_API_KEY", "g-key")
	if p, _ := ResolveProvider("", "models/gemini-2.5-flash"); p == nil || p.Name() != "gemini" {
		t.Errorf("models/... must resolve to Gemini (via auto-detect), got %v", p)
	}
	// A direct key outranks OpenRouter in auto-detection.
	if p, _ := ResolveProvider("", ""); p.Name() != "gemini" {
		t.Errorf("a direct provider key should win over OpenRouter, got %s", p.Name())
	}

	t.Setenv("OPENROUTER_API_KEY", "")
	if _, err := ResolveProvider("openrouter", ""); err == nil || !strings.Contains(err.Error(), "OPENROUTER_API_KEY") {
		t.Errorf("missing key should be reported: %v", err)
	}
	if FastModel("openrouter") != openrouterFastModel || !IsSupportedProvider("OpenRouter") {
		t.Error("openrouter should have a fast tier and be a supported provider")
	}
}

func TestListOpenRouterModels(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"openai/gpt-5.2","name":"OpenAI: GPT-5.2","architecture":{"output_modalities":["text"]}},
			{"id":"anthropic/claude-opus-5.5:batch","name":"batch","architecture":{"output_modalities":["text"]}},
			{"id":"google/gemini-3-pro-image","name":"image","architecture":{"output_modalities":["image","text"]}},
			{"id":"vendor/voice","name":"voice","architecture":{"output_modalities":["audio","text"]}},
			{"id":"anthropic/claude-opus-5.5","name":"Anthropic: Claude Opus 5.5"}]}`))
	}))
	defer srv.Close()
	SetOpenRouterModelsAPIURL(srv.URL)
	t.Cleanup(func() { SetOpenRouterModelsAPIURL("https://openrouter.ai/api/v1/models") })

	models, err := ListModels(context.Background(), "openrouter")
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer or-key" {
		t.Errorf("auth header = %q", auth)
	}
	ids := map[string]string{}
	for _, m := range models {
		ids[m.ID] = m.DisplayName
	}
	if len(ids) != 2 || ids["anthropic/claude-opus-5.5"] != "Anthropic: Claude Opus 5.5" || ids["openai/gpt-5.2"] == "" {
		t.Errorf("batch variants and non-text-output models should be dropped, names kept: %v", ids)
	}
}

func TestListOpenRouterModelsLargeCatalog(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	// A catalog bigger than the default 512 KiB model-list cap, as the
	// real one is.
	var b strings.Builder
	b.WriteString(`{"data":[`)
	for i := 0; i < 900; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"vendor/model-` + strings.Repeat("x", 4) + string(rune('a'+i%26)) + `-` + strconv.Itoa(i) + `","name":"n","description":"` + strings.Repeat("d", 700) + `"}`)
	}
	b.WriteString(`]}`)
	body := b.String()
	if len(body) <= defaultModelsMaxBytes {
		t.Fatalf("fixture must exceed the default cap, got %d bytes", len(body))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()
	SetOpenRouterModelsAPIURL(srv.URL)
	t.Cleanup(func() { SetOpenRouterModelsAPIURL("https://openrouter.ai/api/v1/models") })

	models, err := ListModels(context.Background(), "openrouter")
	if err != nil || len(models) != 900 {
		t.Errorf("a catalog over the default cap should still load: %d models, err=%v", len(models), err)
	}
}

func TestOpenRouterRetriesTransientErrorInside200(t *testing.T) {
	noSleep(t)
	for name, transient := range map[string]string{
		"top-level": `{"error":{"code":503,"message":"overloaded","metadata":{"error_type":"provider_overloaded"}}}`,
		"choice":    `{"choices":[{"message":{"content":""},"finish_reason":"error","error":{"code":429,"message":"rate limited"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			p, _, _ := openrouterServer(t, func(map[string]any) (int, string) {
				calls++
				if calls == 1 {
					return 200, transient
				}
				return 200, openrouterOK
			})
			if _, _, err := p.Generate(context.Background(), "hi", Settings{}); err != nil || calls != 2 {
				t.Errorf("a transient error inside a 200 should be retried: err=%v calls=%d", err, calls)
			}
		})
	}

	// A non-transient embedded error is not retried and is reported.
	calls := 0
	p, _, _ := openrouterServer(t, func(map[string]any) (int, string) {
		calls++
		return 200, `{"error":{"code":402,"message":"insufficient credits","metadata":{"error_type":"payment_required"}}}`
	})
	_, _, err := p.Generate(context.Background(), "hi", Settings{})
	if err == nil || calls != 1 || !strings.Contains(err.Error(), "payment_required") {
		t.Errorf("402 inside a 200 should fail once with its message: err=%v calls=%d", err, calls)
	}

	// An embedded 400 naming a feature reaches the fallback.
	p2, b2, _ := openrouterServer(t, func(b map[string]any) (int, string) {
		if b["reasoning"] != nil {
			return 200, `{"error":{"code":400,"message":"reasoning is not supported"}}`
		}
		return 200, openrouterOK
	})
	if _, _, err := p2.Generate(context.Background(), "hi", Settings{Effort: "low"}); err != nil || len(*b2) != 2 || (*b2)[1]["reasoning"] != nil {
		t.Errorf("an embedded 400 should trigger the reasoning fallback: err=%v requests=%d", err, len(*b2))
	}
}

func TestEmbeddedErrorCode(t *testing.T) {
	for body, want := range map[string]int{
		openrouterOK:                                         0,
		`{"error":{"code":503,"message":"x"}}`:               503,
		`{"error":{"code":"429","message":"x"}}`:             429,
		`{"choices":[{"error":{"code":502,"message":"x"}}]}`: 502,
		`{"error":{"code":200,"message":"odd"}}`:             0,
		`{"error":{"message":"no code"}}`:                    0,
		`not json`:                                           0,
	} {
		if got := embeddedErrorCode([]byte(body)); got != want {
			t.Errorf("embeddedErrorCode(%s) = %d, want %d", body, got, want)
		}
	}
}

func TestOpenRouterFallsBackFromJSONSchemaToNoFormat(t *testing.T) {
	noSleep(t)
	p, bodies, _ := openrouterServer(t, func(b map[string]any) (int, string) {
		if b["response_format"] != nil {
			return 400, `{"error":{"code":400,"message":"response_format is not supported by this model"}}`
		}
		return 200, openrouterOK
	})
	if _, _, err := p.Generate(context.Background(), "hi", Settings{OutputSchema: json.RawMessage(testSchema)}); err != nil {
		t.Fatalf("should fall back to no response_format: %v", err)
	}
	if len(*bodies) != 3 {
		t.Fatalf("expected json_schema, then json_object, then none: %d requests", len(*bodies))
	}
	if rf := (*bodies)[1]["response_format"].(map[string]any); rf["type"] != "json_object" {
		t.Errorf("second request should use json_object: %v", rf)
	}
	if (*bodies)[2]["response_format"] != nil {
		t.Errorf("third request should carry no response_format: %v", (*bodies)[2]["response_format"])
	}
}

func TestOpenRouterAllFallbacksInSequence(t *testing.T) {
	noSleep(t)
	// Reject every optional feature, one per response, until none is left.
	p, bodies, _ := openrouterServer(t, func(b map[string]any) (int, string) {
		msg := ""
		switch {
		case b["response_format"] != nil:
			msg = "response_format not supported"
		case b["reasoning"] != nil:
			msg = "reasoning not supported"
		case b["temperature"] != nil:
			msg = "temperature not supported"
		default:
			if _, parts := b["messages"].([]any)[0].(map[string]any)["content"].([]any); parts {
				msg = "cache_control not permitted"
			}
		}
		if msg != "" {
			return 400, `{"error":{"code":400,"message":"` + msg + `"}}`
		}
		return 200, openrouterOK
	})
	segs := []Segment{{Text: "prefix", CacheMark: true}, {Text: "plan"}}
	_, _, err := p.GenerateSegments(context.Background(), segs, Settings{
		Model: "anthropic/claude-opus-5.5", Effort: "low", OutputSchema: json.RawMessage(testSchema),
	})
	if err != nil {
		t.Fatalf("all five fallbacks in a row should still succeed: %v", err)
	}
	if len(*bodies) != openrouterMaxFallbacks+1 {
		t.Errorf("expected %d requests, got %d", openrouterMaxFallbacks+1, len(*bodies))
	}
}

func TestOpenRouterEffort(t *testing.T) {
	tests := []struct{ model, effort, want string }{
		{"z-ai/glm-5.3-flash", "", "high"},
		{"z-ai/glm-5.3-flash", "medium", "medium"},
		{"anthropic/claude-sonnet-5.5", "", ""},
		{"Anthropic/claude-sonnet-5.5", "", ""},
		{"anthropic/claude-sonnet-5.5", "low", "low"},
	}
	for _, tt := range tests {
		if got := openrouterEffort(tt.model, tt.effort); got != tt.want {
			t.Errorf("openrouterEffort(%q, %q) = %q, want %q", tt.model, tt.effort, got, tt.want)
		}
	}
}

func TestImpliedProvider(t *testing.T) {
	tests := map[string]string{
		"claude-opus-5-5":       "anthropic",
		"anthropic:my-alias":    "anthropic",
		"gpt-6.1-sol":           "openai",
		"openai:o9":             "openai",
		"gemini-3-pro":          "gemini",
		"gemini:x":              "gemini",
		"z-ai/glm-5.3-flash":    "openrouter",
		"openrouter:x":          "openrouter",
		"  Z-AI/GLM-5.3-Flash ": "openrouter",
		"models/gemini-3-pro":   "",
		"my-alias":              "",
		"":                      "",
	}
	for in, want := range tests {
		if got := ImpliedProvider(in); got != want {
			t.Errorf("ImpliedProvider(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenRouterDefaultMaxTokens(t *testing.T) {
	p, bodies, _ := openrouterServer(t, func(map[string]any) (int, string) { return 200, openrouterOK })
	tests := []struct {
		s    Settings
		want float64
	}{
		// A reasoning request gets room to reason and still answer.
		{Settings{Model: "z-ai/glm-5.3-flash"}, 65536},
		{Settings{Model: "anthropic/claude-sonnet-5.5", Effort: "low"}, 65536},
		// No reasoning requested: the usual default.
		{Settings{Model: "anthropic/claude-sonnet-5.5"}, 16384},
		// An explicit cap always wins.
		{Settings{Model: "z-ai/glm-5.3-flash", MaxTokens: 4000}, 4000},
	}
	for i, tt := range tests {
		if _, _, err := p.Generate(context.Background(), "hi", tt.s); err != nil {
			t.Fatal(err)
		}
		if got := (*bodies)[i]["max_completion_tokens"]; got != tt.want {
			t.Errorf("%+v: max_completion_tokens = %v, want %v", tt.s, got, tt.want)
		}
	}
}

func TestLowerEffort(t *testing.T) {
	for in, want := range map[string]string{"max": "xhigh", "xhigh": "high", "high": "medium", "medium": "low", "low": "", "": "", "ultra": ""} {
		if got := LowerEffort(in); got != want {
			t.Errorf("LowerEffort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEffectiveEffort(t *testing.T) {
	or := &OpenRouterProvider{}
	gem := &GeminiProvider{}
	tests := []struct {
		p             Provider
		model, effort string
		want          string
	}{
		{or, "z-ai/glm-5.3-flash", "", "high"},
		{or, "anthropic/claude-sonnet-5.5", "", ""},
		{or, "z-ai/glm-5.3-flash", "low", "low"},
		{gem, "gemini-3-flash-preview", "", "medium"},
		{gem, "gemini-2.5-flash", "", ""},
		{gem, "gemini-3-flash-preview", "max", "high"},
		{gem, "gemini-2.5-flash", "max", "xhigh"},
		{&OpenAIProvider{}, "gpt-6.1-sol", "max", "xhigh"},
		{&OpenAIProvider{}, "gpt-6.1-sol", "high", "high"},
		{&AnthropicProvider{}, "claude-opus-5-5", "", ""},
		{&AnthropicProvider{}, "claude-opus-5-5", "max", "max"},
	}
	for _, tt := range tests {
		if got := EffectiveEffort(tt.p, tt.model, tt.effort); got != tt.want {
			t.Errorf("EffectiveEffort(%s, %q, %q) = %q, want %q", tt.p.Name(), tt.model, tt.effort, got, tt.want)
		}
	}
}

func TestOpenRouterFallsBackFromDefaultCapOn402(t *testing.T) {
	p, bodies, _ := openrouterServer(t, func(b map[string]any) (int, string) {
		if b["max_completion_tokens"] == float64(65536) {
			return 402, `{"error":{"code":402,"message":"This request requires more credits"}}`
		}
		return 200, openrouterOK
	})
	if _, _, err := p.Generate(context.Background(), "hi", Settings{Model: "z-ai/glm-5.3-flash"}); err != nil {
		t.Fatalf("a 402 at the default cap should fall back to 16384, got %v", err)
	}
	if len(*bodies) != 2 || (*bodies)[1]["max_completion_tokens"] != float64(16384) {
		t.Errorf("expected a retry at 16384, got %v", *bodies)
	}

	// A cap the caller chose is not second-guessed.
	*bodies = nil
	if _, _, err := p.Generate(context.Background(), "hi", Settings{Model: "z-ai/glm-5.3-flash", MaxTokens: 65536}); err == nil || len(*bodies) != 1 {
		t.Errorf("an explicit cap should fail on 402 without a retry: err=%v calls=%d", err, len(*bodies))
	}
}
