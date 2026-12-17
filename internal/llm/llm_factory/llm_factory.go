package llm_factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/llm/anthropic"
	"github.com/ionut-t/bark/v2/internal/llm/gemini"
	"github.com/ionut-t/bark/v2/internal/llm/ollama"
	"github.com/ionut-t/bark/v2/internal/llm/openai"
	"github.com/ionut-t/bark/v2/internal/llm/openrouter"
	"github.com/ionut-t/bark/v2/internal/llm/vertexai"
)

var (
	ErrNoProviderConfigured = errors.New("no LLM provider configured")
	ErrInvalidProvider      = errors.New("unsupported LLM provider")
	ErrMissingCredentials   = errors.New("missing provider credentials")
)

// providerCredentials holds the environment variable values for different providers
type providerCredentials struct {
	geminiAPIKey      string
	vertexAIProjectID string
	vertexAILocation  string
	openAIAPIKey      string
	ollamaHost        string
	anthropicAPIKey   string
	openRouterAPIKey  string
	hasGemini         bool
	hasVertexAI       bool
	hasOpenAI         bool
	hasOllama         bool
	hasAnthropic      bool
	hasOpenRouter     bool
}

// loadCredentials reads and validates environment variables
func loadCredentials() *providerCredentials {
	creds := &providerCredentials{
		geminiAPIKey:      os.Getenv("GEMINI_API_KEY"),
		vertexAIProjectID: os.Getenv("VERTEXAI_PROJECT_ID"),
		vertexAILocation:  os.Getenv("VERTEXAI_LOCATION"),
		openAIAPIKey:      os.Getenv("OPENAI_API_KEY"),
		ollamaHost:        os.Getenv("OLLAMA_HOST"),
		anthropicAPIKey:   os.Getenv("ANTHROPIC_API_KEY"),
		openRouterAPIKey:  os.Getenv("OPENROUTER_API_KEY"),
	}

	creds.hasGemini = creds.geminiAPIKey != ""
	creds.hasVertexAI = creds.vertexAIProjectID != "" && creds.vertexAILocation != ""
	creds.hasOpenAI = creds.openAIAPIKey != ""
	creds.hasOllama = creds.ollamaHost != ""
	creds.hasAnthropic = creds.anthropicAPIKey != ""
	creds.hasOpenRouter = creds.openRouterAPIKey != ""

	return creds
}

// detectProvider automatically detects which provider to use based on available credentials
func (c *providerCredentials) detectProvider() (string, error) {
	if c.hasGemini {
		return "gemini", nil
	}
	if c.hasVertexAI {
		return "vertexai", nil
	}
	if c.hasOpenAI {
		return "openai", nil
	}
	if c.hasAnthropic {
		return "anthropic", nil
	}
	if c.hasOllama {
		return "ollama", nil
	}
	if c.hasOpenRouter {
		return "openrouter", nil
	}
	return "", fmt.Errorf("%w: set GEMINI_API_KEY, OPENAI_API_KEY, ANTHROPIC_API_KEY, OLLAMA_HOST, OPENROUTER_API_KEY, or both VERTEXAI_PROJECT_ID and VERTEXAI_LOCATION", ErrNoProviderConfigured)
}

// validateProvider checks if credentials exist for the specified provider
func (c *providerCredentials) validateProvider(provider string) error {
	switch provider {
	case "gemini":
		if !c.hasGemini {
			return fmt.Errorf("%w for Gemini: GEMINI_API_KEY not set", ErrMissingCredentials)
		}
	case "vertexai":
		if !c.hasVertexAI {
			missing := []string{}
			if c.vertexAIProjectID == "" {
				missing = append(missing, "VERTEXAI_PROJECT_ID")
			}
			if c.vertexAILocation == "" {
				missing = append(missing, "VERTEXAI_LOCATION")
			}
			return fmt.Errorf("%w for Vertex AI: %s not set", ErrMissingCredentials, strings.Join(missing, " and "))
		}
	case "openai":
		if !c.hasOpenAI {
			return fmt.Errorf("%w for OpenAI: OPENAI_API_KEY not set", ErrMissingCredentials)
		}
	case "anthropic":
		if !c.hasAnthropic {
			return fmt.Errorf("%w for Anthropic: ANTHROPIC_API_KEY not set", ErrMissingCredentials)
		}
	case "openrouter":
		if !c.hasOpenRouter {
			return fmt.Errorf("%w for OpenRouter: OPENROUTER_API_KEY not set", ErrMissingCredentials)
		}
	case "ollama":
		// Ollama runs locally; no credentials required
	default:
		return fmt.Errorf("%w: %s (supported: %s)", ErrInvalidProvider, provider, strings.Join(config.SupportedProviders(), ", "))
	}

	return nil
}

func New(ctx context.Context, cfg config.Config) (llm.LLM, string, error) {
	if l, provider, ok := demoOverride(); ok {
		return l, provider, nil
	}

	creds := loadCredentials()

	model, provider, err := modelAndProvider(cfg, creds)
	if err != nil {
		return nil, "", err
	}

	if err := creds.validateProvider(provider); err != nil {
		return nil, "", err
	}

	// Ollama has no effort setting that every model accepts, so it
	// ignores effort.
	effort := cfg.GetEffort()

	var l llm.LLM
	switch provider {
	case "gemini":
		l, err = gemini.New(ctx, model, creds.geminiAPIKey, effort)
	case "vertexai":
		l, err = vertexai.New(ctx, model, creds.vertexAIProjectID, creds.vertexAILocation, effort)
	case "openai":
		l = openai.New(model, creds.openAIAPIKey, effort)
	case "anthropic":
		l = anthropic.New(model, creds.anthropicAPIKey, effort)
	case "openrouter":
		l = openrouter.New(model, creds.openRouterAPIKey, effort)
	case "ollama":
		l = ollama.New(model)
	default:
		return nil, "", fmt.Errorf("%w: %s", ErrInvalidProvider, provider)
	}

	if err != nil {
		return nil, "", err
	}
	return l, provider, nil
}

// Provider returns the provider New would call cfg's model through, without
// creating a client or checking that its credentials are set, so a dry run
// can price a call it doesn't make.
func Provider(cfg config.Config) (string, error) {
	_, provider, err := modelAndProvider(cfg, loadCredentials())
	return provider, err
}

// noModelError is config.ErrLLMModelNotSet naming the configured provider,
// so the user knows which provider's model to pick.
func noModelError(provider string) error {
	return fmt.Errorf("%w for %s: %s", config.ErrLLMModelNotSet, provider, config.LLMModelHint)
}

// modelAndProvider returns cfg's model and the provider that serves it (see
// resolveProvider).
func modelAndProvider(cfg config.Config, creds *providerCredentials) (model, provider string, err error) {
	configured, pinned := cfg.LLMProviderChoice()
	model, err = cfg.GetLLMModel()

	// With no provider configured, the error names none: the model picks
	// the provider, and credentials for several may be set.
	if p := strings.ToLower(strings.TrimSpace(configured)); p != "" && errors.Is(err, config.ErrLLMModelNotSet) {
		return "", "", noModelError(p)
	}

	if err != nil {
		return "", "", err
	}

	provider, err = resolveProvider(configured, pinned, model, creds)
	if err != nil {
		return "", "", err
	}

	return model, provider, nil
}
