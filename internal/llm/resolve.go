package llm

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// ResolveProvider selects an LLM provider based on the provider flag, model flag,
// and available API keys (in that priority order).
func ResolveProvider(providerFlag, modelFlag string) (Provider, error) {
	// Explicit --provider flag takes highest priority
	if providerFlag != "" {
		model := stripProviderPrefix(modelFlag)
		switch strings.ToLower(providerFlag) {
		case "anthropic":
			p, err := NewAnthropic()
			if err != nil {
				return nil, err
			}
			if model != "" {
				return &modelOverride{Provider: p, model: model}, nil
			}
			return p, nil
		case "openai":
			p, err := NewOpenAI()
			if err != nil {
				return nil, err
			}
			if model != "" {
				return &modelOverride{Provider: p, model: model}, nil
			}
			return p, nil
		case "gemini", "google":
			p, err := NewGemini()
			if err != nil {
				return nil, err
			}
			if model != "" {
				return &modelOverride{Provider: p, model: model}, nil
			}
			return p, nil
		case "openrouter":
			p, err := NewOpenRouter()
			if err != nil {
				return nil, err
			}
			if model != "" {
				return &modelOverride{Provider: p, model: model}, nil
			}
			return p, nil
		default:
			return nil, fmt.Errorf("unknown provider: %q (valid: anthropic, openai, gemini, openrouter)", providerFlag)
		}
	}

	// Infer provider from model flag prefix
	if modelFlag != "" {
		lower := strings.ToLower(modelFlag)
		switch {
		case strings.HasPrefix(lower, "anthropic:"):
			p, err := NewAnthropic()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: strings.TrimPrefix(modelFlag, "anthropic:")}, nil

		case strings.HasPrefix(lower, "claude"):
			p, err := NewAnthropic()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: modelFlag}, nil

		case strings.HasPrefix(lower, "openai:"):
			p, err := NewOpenAI()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: strings.TrimPrefix(modelFlag, "openai:")}, nil

		case strings.HasPrefix(lower, "gpt"):
			p, err := NewOpenAI()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: modelFlag}, nil

		case strings.HasPrefix(lower, "gemini:"):
			p, err := NewGemini()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: strings.TrimPrefix(modelFlag, "gemini:")}, nil

		case strings.HasPrefix(lower, "gemini"):
			p, err := NewGemini()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: modelFlag}, nil

		case strings.HasPrefix(lower, "openrouter:"):
			p, err := NewOpenRouter()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: modelFlag[len("openrouter:"):]}, nil

		case isOpenRouterModelID(lower):
			p, err := NewOpenRouter()
			if err != nil {
				return nil, err
			}
			return &modelOverride{Provider: p, model: modelFlag}, nil
		}
	}

	// Auto-detect from environment
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		return NewAnthropic()
	}
	if os.Getenv("OPENAI_API_KEY") != "" {
		return NewOpenAI()
	}
	if os.Getenv("GEMINI_API_KEY") != "" {
		return NewGemini()
	}
	// OpenRouter is checked last so a user who also has a direct
	// provider key keeps talking to that provider directly.
	if os.Getenv("OPENROUTER_API_KEY") != "" {
		return NewOpenRouter()
	}

	return nil, fmt.Errorf("no LLM provider configured: set ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, or OPENROUTER_API_KEY, or use --provider")
}

// Unwrap returns the underlying provider if p is a wrapper (e.g. from
// a --provider/--model override), otherwise p itself. Callers use this
// when they need to type-assert for provider-specific capabilities such
// as CachingProvider.
func Unwrap(p Provider) Provider {
	if m, ok := p.(*modelOverride); ok {
		return m.Provider
	}
	return p
}

// OverrideModel returns the model set on p if p is a wrapper, or the
// empty string otherwise. Use after Unwrap when the caller needs to
// know the effective model for cache keying.
func OverrideModel(p Provider) string {
	if m, ok := p.(*modelOverride); ok {
		return m.model
	}
	return ""
}

// modelOverride wraps a provider to override the model in settings.
type modelOverride struct {
	Provider
	model string
}

func (m *modelOverride) Generate(ctx context.Context, prompt string, s Settings) (string, Usage, error) {
	s.Model = m.model
	return m.Provider.Generate(ctx, prompt, s)
}

// GenerateSegments forwards to the wrapped provider when it supports
// segmented prompts. Otherwise it concatenates segments into a single
// prompt string and calls Generate.
func (m *modelOverride) GenerateSegments(ctx context.Context, segments []Segment, s Settings) (string, Usage, error) {
	s.Model = m.model
	if sp, ok := m.Provider.(SegmentedProvider); ok {
		return sp.GenerateSegments(ctx, segments, s)
	}
	return m.Provider.Generate(ctx, ConcatSegments(segments), s)
}

// ImpliedProvider returns the provider a model ID selects on its own,
// as ResolveProvider infers it without --provider: an explicit
// "provider:" prefix, a claude/gpt/gemini name, or an OpenRouter
// vendor/model ID. It returns "" when the ID implies none.
func ImpliedProvider(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(lower, "anthropic:"), strings.HasPrefix(lower, "claude"):
		return "anthropic"
	case strings.HasPrefix(lower, "openai:"), strings.HasPrefix(lower, "gpt"):
		return "openai"
	case strings.HasPrefix(lower, "gemini"): // also "gemini:"
		return "gemini"
	case strings.HasPrefix(lower, "openrouter:"), isOpenRouterModelID(lower):
		return "openrouter"
	}
	return ""
}

// stripProviderPrefix removes a leading "provider:" prefix from a model name.
func stripProviderPrefix(model string) string {
	for _, prefix := range []string{"anthropic:", "openai:", "gemini:", "openrouter:"} {
		if strings.HasPrefix(strings.ToLower(model), prefix) {
			return model[len(prefix):]
		}
	}
	return model
}

// isOpenRouterModelID reports whether a model ID has OpenRouter's
// vendor/model form ("anthropic/claude-opus-5.5", "openai/gpt-4o").
// No direct provider uses a slash, except Gemini's "models/" resource
// prefix, which is excluded.
func isOpenRouterModelID(lower string) bool {
	vendor, rest, ok := strings.Cut(lower, "/")
	return ok && vendor != "" && rest != "" && vendor != "models"
}
