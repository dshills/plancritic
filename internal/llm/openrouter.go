package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	openrouterAPIURL = "https://openrouter.ai/api/v1/chat/completions"
	// OpenRouter model IDs are vendor/model and use dots in Anthropic
	// version numbers ("anthropic/claude-opus-5.5", not "-5-5").
	openrouterDefaultModel = "anthropic/claude-opus-5.5"
	openrouterFastModel    = "anthropic/claude-sonnet-5.5"

	// openrouterMaxFallbacks is the number of distinct features a 400
	// can make GenerateSegments drop and retry without.
	openrouterMaxFallbacks = 5
)

// OpenRouterProvider implements Provider using OpenRouter's
// OpenAI-compatible Chat Completions API, which routes one request
// format to many vendors' models. It is a separate implementation from
// OpenAIProvider because OpenRouter model IDs ("openai/gpt-4o") defeat
// the OpenAI provider's model-prefix capability checks, and because
// OpenRouter reports cache usage, reasoning, and some errors differently.
type OpenRouterProvider struct {
	apiKey string
	apiURL string
	client *http.Client
}

// NewOpenRouter creates an OpenRouter provider using the
// OPENROUTER_API_KEY env var.
func NewOpenRouter() (*OpenRouterProvider, error) {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("OPENROUTER_API_KEY environment variable not set")
	}
	return &OpenRouterProvider{apiKey: key, apiURL: openrouterAPIURL, client: &http.Client{}}, nil
}

func (o *OpenRouterProvider) Name() string { return "openrouter" }

// DefaultModel implements ModelDefaulter.
func (o *OpenRouterProvider) DefaultModel() string { return openrouterDefaultModel }

func (o *OpenRouterProvider) Generate(ctx context.Context, prompt string, s Settings) (string, Usage, error) {
	return o.GenerateSegments(ctx, []Segment{{Text: prompt}}, s)
}

// GenerateSegments sends the prompt as one user message. For Anthropic
// models the message is split into content parts with a cache_control
// breakpoint after each cache-marked segment (OpenRouter passes these
// through to Anthropic); other vendors cache automatically, so their
// prompt is sent as a plain string.
func (o *OpenRouterProvider) GenerateSegments(ctx context.Context, segments []Segment, s Settings) (string, Usage, error) {
	model := s.Model
	if model == "" {
		model = openrouterDefaultModel
	}
	maxTokens := s.MaxTokens
	if maxTokens <= 0 {
		maxTokens = openrouterFallbackMaxTokens
		if openrouterEffort(model, s.Effort) != "" {
			maxTokens = openrouterReasoningMaxTokens
		}
	}

	content, err := openrouterContent(model, segments, s.CacheTTL)
	if err != nil {
		return "", Usage{}, err
	}

	temperature := s.Temperature
	reqBody := openrouterRequest{
		Model:               model,
		MaxCompletionTokens: maxTokens,
		Temperature:         &temperature,
		Seed:                s.Seed,
		Messages:            []openrouterMessage{{Role: "user", Content: content}},
		ResponseFormat:      &openaiResponseFormat{Type: "json_object"},
	}
	if len(s.OutputSchema) > 0 {
		// Without provider.require_parameters, a provider that lacks
		// structured output simply ignores this; the prompt still
		// carries the schema and the response is validated locally.
		// require_parameters is not used because "no provider meets the
		// requirements" is a 503, which would be retried as transient.
		reqBody.ResponseFormat = &openaiResponseFormat{
			Type:       "json_schema",
			JSONSchema: &openaiJSONSchema{Name: "plancritic_review", Strict: true, Schema: s.OutputSchema},
		}
	}
	if effort := openrouterEffort(model, s.Effort); effort != "" {
		// OpenRouter's effort enum covers the whole shared vocabulary
		// (low, medium, high, xhigh, max) and sizes reasoning as a share
		// of max_completion_tokens, so it is always bounded by the cap.
		reqBody.Reasoning = &openrouterReasoning{Effort: effort}
	}

	var respBody []byte
	for attempt := 0; ; attempt++ {
		res, err := sendWithRetry(ctx, "openrouter", s.OnRetry, func(ctx context.Context) (httpResult, error) {
			return o.post(ctx, reqBody)
		})
		if err != nil {
			return "", Usage{}, err
		}
		status, data := res.Status, res.Body
		if status == http.StatusOK {
			respBody = data
			break
		}
		// OpenRouter holds credit for the whole output cap up front, so a
		// small balance can refuse the larger default cap for reasoning
		// models (402). Fall back to the usual default rather than fail a
		// request the balance could pay for; a cap the caller set is kept.
		if status == http.StatusPaymentRequired && s.MaxTokens <= 0 && reqBody.MaxCompletionTokens > openrouterFallbackMaxTokens {
			reqBody.MaxCompletionTokens = openrouterFallbackMaxTokens
			maxTokens = openrouterFallbackMaxTokens
			continue
		}
		// A 400 that names a feature the routed model does not accept is
		// retried without it, the same safety net the other providers
		// have.
		// One retry per feature that can be dropped (json_schema to
		// json_object, json_object to none, reasoning, temperature,
		// cache_control). Each case removes something, so it cannot loop.
		if status == http.StatusBadRequest && attempt < openrouterMaxFallbacks {
			msg := strings.ToLower(string(data))
			switch {
			case reqBody.ResponseFormat != nil && reqBody.ResponseFormat.Type == "json_schema" &&
				(strings.Contains(msg, "response_format") || strings.Contains(msg, "json_schema") || strings.Contains(msg, "structured") ||
					// Anthropic rejects a schema too large to compile as "The
					// compiled grammar is too large"; OpenRouter passes that
					// through only in metadata.raw.
					strings.Contains(msg, "grammar")):
				reqBody.ResponseFormat = &openaiResponseFormat{Type: "json_object"}
				continue
			case reqBody.ResponseFormat != nil && reqBody.ResponseFormat.Type == "json_object" &&
				(strings.Contains(msg, "response_format") || strings.Contains(msg, "json_object") || strings.Contains(msg, "json mode")):
				// Not even JSON mode: send no response_format at all. The
				// prompt still carries the schema and the response is
				// extracted and validated locally.
				reqBody.ResponseFormat = nil
				continue
			case reqBody.Reasoning != nil && (strings.Contains(msg, "reasoning") || strings.Contains(msg, "effort")):
				reqBody.Reasoning = nil
				continue
			case reqBody.Temperature != nil && strings.Contains(msg, "temperature"):
				reqBody.Temperature = nil
				continue
			case strings.Contains(msg, "cache_control") && clearOpenRouterCache(&reqBody):
				continue
			}
		}
		return "", Usage{}, fmt.Errorf("openrouter: API returned %d: %s", status, openrouterErrorText(data))
	}

	var result openrouterResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return "", Usage{}, fmt.Errorf("openrouter: parse response: %w", err)
	}
	usage := Usage{
		InputTokens:              result.Usage.PromptTokens,
		OutputTokens:             result.Usage.CompletionTokens,
		CacheReadInputTokens:     result.Usage.PromptTokensDetails.CachedTokens,
		CacheCreationInputTokens: result.Usage.PromptTokensDetails.CacheWriteTokens,
		ReasoningTokens:          result.Usage.CompletionTokensDetails.ReasoningTokens,
	}

	// Errors inside a 200 that carry a usable code were already turned
	// into statuses by post; these checks catch any that did not.
	if result.Error != nil {
		return "", usage, fmt.Errorf("openrouter: %s", result.Error.describe())
	}
	if len(result.Choices) == 0 {
		return "", usage, fmt.Errorf("openrouter: no choices in response")
	}
	choice := result.Choices[0]
	if choice.Error != nil {
		return "", usage, fmt.Errorf("openrouter: %s", choice.Error.describe())
	}
	text := choice.Message.Content
	switch choice.FinishReason {
	case "length":
		return text, usage, &TruncatedError{Provider: "openrouter", MaxTokens: maxTokens, Partial: text}
	case "error":
		return "", usage, fmt.Errorf("openrouter: the routed provider ended the response with an error")
	}
	if strings.TrimSpace(text) == "" {
		return "", usage, fmt.Errorf("openrouter: no text content in response")
	}
	return text, usage, nil
}

// openrouterDefaultEffort is sent when no --effort is given. Left to
// their own default, some reasoning models think until the output cap:
// z-ai/glm-5.3-flash spent 57,343 of 65,536 tokens reasoning over a
// 367-line plan and a 466-line spec, truncating the review. On the eval
// corpus (eval/README.md) it found 98% of seeded defects at high, against
// 90% at medium, which missed defects that span plan phases.
const openrouterDefaultEffort = "high"

// openrouterReasoningMaxTokens is the output cap used when the caller
// sets none and the request asks for reasoning. Reasoning counts against
// the cap, and OpenRouter sizes a model's reasoning budget from it, so at
// 16,384 a model at "high" left too little for the answer:
// z-ai/glm-5.3-flash failed two of two reviews of a 367-line plan there.
// The eval corpus ran eleven OpenRouter models at this cap.
const openrouterReasoningMaxTokens = 65536

// openrouterFallbackMaxTokens is the output cap when the caller sets none
// and no reasoning is requested, and the cap a reasoning request falls
// back to when the balance cannot cover openrouterReasoningMaxTokens.
const openrouterFallbackMaxTokens = 16384

// openrouterEffort returns the reasoning effort to request: the caller's,
// or the default for any model except Anthropic's. Those do not reason
// through OpenRouter unless asked, so a default would switch extended
// thinking on and add cost rather than bound it.
func openrouterEffort(model, effort string) string {
	if effort != "" {
		return effort
	}
	if strings.HasPrefix(strings.ToLower(model), "anthropic/") {
		return ""
	}
	return openrouterDefaultEffort
}

// openrouterContent builds the user message content: a plain string,
// or for Anthropic models an array of text parts with cache_control
// breakpoints on cache-marked segments. A TTL of an hour or more uses
// Anthropic's 1-hour cache, as the direct Anthropic provider does.
func openrouterContent(model string, segments []Segment, ttl time.Duration) (json.RawMessage, error) {
	if !strings.HasPrefix(strings.ToLower(model), "anthropic/") {
		return json.Marshal(ConcatSegments(segments))
	}
	parts := make([]openrouterPart, 0, len(segments))
	for _, seg := range segments {
		if seg.Text == "" {
			continue
		}
		part := openrouterPart{Type: "text", Text: seg.Text}
		if seg.CacheMark {
			part.CacheControl = &anthropicCacheControl{Type: "ephemeral"}
			if ttl >= time.Hour {
				part.CacheControl.TTL = "1h"
			}
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("openrouter: empty prompt")
	}
	return json.Marshal(parts)
}

// clearOpenRouterCache drops cache_control from a parts-array message
// by flattening it to a plain string, and reports whether it changed
// anything.
func clearOpenRouterCache(r *openrouterRequest) bool {
	changed := false
	for i, m := range r.Messages {
		var parts []openrouterPart
		if err := json.Unmarshal(m.Content, &parts); err != nil {
			continue // already a plain string
		}
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		if flat, err := json.Marshal(b.String()); err == nil {
			r.Messages[i].Content = flat
			changed = true
		}
	}
	return changed
}

// post sends one request and returns the HTTP status and raw body; a
// non-200 status is not an error so callers can inspect it.
func (o *OpenRouterProvider) post(ctx context.Context, reqBody openrouterRequest) (httpResult, error) {
	body, err := json.Marshal(reqBody)
	if err != nil {
		return httpResult{}, fmt.Errorf("openrouter: marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.apiURL, bytes.NewReader(body))
	if err != nil {
		return httpResult{}, fmt.Errorf("openrouter: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+o.apiKey)

	resp, err := o.client.Do(req)
	if err != nil {
		return httpResult{}, fmt.Errorf("openrouter: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return httpResult{}, fmt.Errorf("openrouter: read response: %w", err)
	}
	status := resp.StatusCode
	if status == http.StatusOK {
		// OpenRouter can report a provider failure inside an HTTP 200.
		// Surfacing its code as the status lets sendWithRetry retry a
		// transient one (429, 5xx) exactly like a real HTTP error, and
		// lets the caller's feature fallbacks see a 400.
		if code := embeddedErrorCode(data); code != 0 {
			status = code
		}
	}
	return httpResult{Status: status, Body: data, RetryAfter: resp.Header.Get("Retry-After")}, nil
}

// embeddedErrorCode returns the HTTP-style code of an error reported in
// a 200 body, either top level (with no usable choices) or on the first
// choice, or 0 when there is none. Codes outside 400-599 are ignored.
func embeddedErrorCode(data []byte) int {
	var body struct {
		Error   *openrouterError `json:"error"`
		Choices []struct {
			Error *openrouterError `json:"error"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return 0
	}
	e := body.Error
	if e == nil && len(body.Choices) > 0 {
		e = body.Choices[0].Error
	}
	if e == nil {
		return 0
	}
	code, err := e.Code.Int64()
	if err != nil || code < 400 || code > 599 {
		return 0
	}
	return int(code)
}

// openrouterErrorText extracts a readable message from an error body,
// falling back to the raw body.
func openrouterErrorText(data []byte) string {
	var body struct {
		Error *openrouterError `json:"error"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Error != nil {
		return body.Error.describe()
	}
	return strings.TrimSpace(string(data))
}

type openrouterRequest struct {
	Model               string                `json:"model"`
	MaxCompletionTokens int                   `json:"max_completion_tokens"`
	Temperature         *float64              `json:"temperature,omitempty"`
	Seed                *int                  `json:"seed,omitempty"`
	Messages            []openrouterMessage   `json:"messages"`
	ResponseFormat      *openaiResponseFormat `json:"response_format,omitempty"`
	Reasoning           *openrouterReasoning  `json:"reasoning,omitempty"`
}

type openrouterMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // a string or an array of parts
}

type openrouterPart struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type openrouterReasoning struct {
	Effort string `json:"effort"`
}

type openrouterError struct {
	Code     json.Number `json:"code"`
	Message  string      `json:"message"`
	Metadata struct {
		ErrorType    string `json:"error_type"`
		ProviderName string `json:"provider_name"`
		// Raw is the upstream provider's error body, as a string. For a
		// generic "Provider returned error" it is the only useful detail.
		Raw string `json:"raw"`
	} `json:"metadata"`
}

func (e *openrouterError) describe() string {
	msg := e.Message
	if e.Metadata.ErrorType != "" {
		msg = e.Metadata.ErrorType + ": " + msg
	}
	if detail := upstreamErrorMessage(e.Metadata.Raw); detail != "" && detail != e.Message {
		if e.Metadata.ProviderName != "" {
			detail = e.Metadata.ProviderName + ": " + detail
		}
		msg += ": " + detail
	}
	if e.Code != "" {
		msg = "error " + e.Code.String() + " (" + msg + ")"
	}
	return msg
}

type openrouterResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string           `json:"finish_reason"`
		Error        *openrouterError `json:"error"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens     int `json:"cached_tokens"`
			CacheWriteTokens int `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
	Error *openrouterError `json:"error"`
}

// upstreamErrorMessage pulls the message out of an upstream provider's
// raw error body (OpenAI and Anthropic both use {"error":{"message"}}),
// falling back to the trimmed raw text, capped so a large body cannot
// flood the error line.
func upstreamErrorMessage(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err == nil && body.Error.Message != "" {
		return body.Error.Message
	}
	const maxRaw = 300
	if len(raw) > maxRaw {
		raw = raw[:maxRaw] + "..."
	}
	return raw
}
