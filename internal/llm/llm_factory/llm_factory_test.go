package llm_factory

import (
	"context"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The configured provider must win over auto-detection when the --provider
// flag is not passed, even if credentials for other providers are present.
func TestNewUsesConfiguredProviderWithoutFlag(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "fake")
	t.Setenv("ANTHROPIC_API_KEY", "fake")

	cfg := config.New("", config.Data{LLMProvider: "anthropic", LLMModel: "claude-sonnet-5-5"})
	require.NoError(t, cfg.OverrideProvider("")) // what the commands do when -P is not passed

	_, provider, err := New(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, "anthropic", provider)
}

// Every provider the config accepts must be handled by the factory.
func TestValidateProvider_HandlesEverySupportedProvider(t *testing.T) {
	creds := &providerCredentials{
		vertexAIProjectID: "project",
		vertexAILocation:  "location",
		hasGemini:         true,
		hasVertexAI:       true,
		hasOpenAI:         true,
		hasOllama:         true,
		hasAnthropic:      true,
		hasOpenRouter:     true,
	}

	for _, provider := range config.SupportedProviders() {
		t.Run(provider, func(t *testing.T) {
			assert.NoError(t, creds.validateProvider(provider))
		})
	}
}

func TestValidateProvider_InvalidErrorListsSupportedProviders(t *testing.T) {
	err := (&providerCredentials{}).validateProvider("not-a-provider")
	require.ErrorIs(t, err, ErrInvalidProvider)

	for _, provider := range config.SupportedProviders() {
		assert.Contains(t, err.Error(), provider)
	}
}

// --model naming another provider's model must switch to that provider
// instead of sending it to the configured one.
func TestNewInfersProviderFromOverriddenModel(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "fake")
	t.Setenv("ANTHROPIC_API_KEY", "fake")

	cfg := config.New("", config.Data{LLMProvider: "gemini", LLMModel: "gemini-2.5-pro"})
	require.NoError(t, cfg.OverrideProvider(""))
	cfg.OverrideModel("claude-sonnet-5-5")

	_, provider, err := New(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, "anthropic", provider)
}

func TestResolveProvider(t *testing.T) {
	all := &providerCredentials{hasGemini: true, hasVertexAI: true, hasOpenAI: true, hasAnthropic: true, hasOpenRouter: true, hasOllama: true}
	vertexOnly := &providerCredentials{hasVertexAI: true}
	geminiOnly := &providerCredentials{hasGemini: true}
	ollamaOnly := &providerCredentials{hasOllama: true}
	openRouterOnly := &providerCredentials{hasOpenRouter: true}
	ollamaAndOpenRouter := &providerCredentials{hasOllama: true, hasOpenRouter: true}

	tests := []struct {
		name     string
		provider string
		pinned   bool
		model    string
		creds    *providerCredentials
		want     string
		wantErr  error
	}{
		// Pinned provider always wins, even over an obvious model name.
		{name: "pinned wins", provider: "openai", pinned: true, model: "claude-sonnet-5-5", creds: all, want: "openai"},
		{name: "pinned openrouter wins over gpt model", provider: "openrouter", pinned: true, model: "gpt-5", creds: all, want: "openrouter"},
		{name: "pinned openrouter wins over claude model", provider: "openrouter", pinned: true, model: "claude-sonnet-5-5", creds: all, want: "openrouter"},
		{name: "pinned is normalised", provider: " Anthropic ", pinned: true, model: "x", creds: all, want: "anthropic"},
		{name: "pinned ollama with a gpt- name", provider: "ollama", pinned: true, model: "gpt-oss:20b", creds: all, want: "ollama"},
		{name: "pinned ollama wins over vendor/model", provider: "ollama", pinned: true, model: "user/local-model", creds: all, want: "ollama"},

		// An unpinned provider gives way to a model that names another.
		{name: "claude", provider: "gemini", model: "claude-sonnet-5-5", creds: all, want: "anthropic"},
		{name: "gpt", provider: "gemini", model: "gpt-5", creds: all, want: "openai"},
		{name: "o-series", provider: "gemini", model: "o3-mini", creds: all, want: "openai"},
		{name: "fine-tune", provider: "gemini", model: "ft:gpt-4o-mini:org::abc", creds: all, want: "openai"},
		{name: "case-insensitive", provider: "gemini", model: "Claude-Opus-5-5", creds: all, want: "anthropic"},
		{name: "no provider at all", model: "claude-sonnet-5-5", creds: all, want: "anthropic"},
		{name: "openrouter vendor/model over gemini", provider: "gemini", model: "qwen/qwen3-coder", creds: all, want: "openrouter"},
		{name: "openrouter suffix over gemini", provider: "gemini", model: "qwen/qwen3-coder:free", creds: all, want: "openrouter"},
		{name: "openrouter vendor/model without provider keeps openrouter over ollama", model: "qwen/qwen3-coder", creds: ollamaAndOpenRouter, want: "openrouter"},
		{name: "openrouter vendor/model without provider beats other keys", model: "qwen/qwen3-coder", creds: all, want: "openrouter"},
		{name: "openrouter/auto over openai", provider: "openai", model: "openrouter/auto", creds: all, want: "openrouter"},

		// Bare and suffixed vendor/model slugs run on both OpenRouter and Ollama.
		{name: "bare vendor/model keeps configured ollama", provider: "ollama", model: "user/local-model", creds: all, want: "ollama"},
		{name: "bare vendor/model with ollama creds only", model: "user/local-model", creds: ollamaOnly, want: "ollama"},
		{name: "bare vendor/model over unpinned gemini with ollama creds only", provider: "gemini", model: "user/local-model", creds: ollamaOnly, want: "ollama"},
		{name: "suffixed vendor/model keeps configured ollama", provider: "ollama", model: "acme/code:beta", creds: all, want: "ollama"},
		{name: "openrouter floor suffix keeps configured ollama", provider: "ollama", model: "qwen/qwen3-coder:floor", creds: all, want: "ollama"},
		{name: "chained openrouter suffixes switch from ollama to openrouter", provider: "ollama", model: "qwen/qwen3-coder:free:nitro", creds: all, want: "openrouter"},
		{name: "tee suffix keeps configured ollama", provider: "ollama", model: "z-ai/glm-5.3:tee", creds: all, want: "ollama"},
		{name: "latest alias switches from ollama to openrouter", provider: "ollama", model: "~anthropic/claude-opus-latest", creds: all, want: "openrouter"},
		{name: "latest alias with ollama creds only", model: "~anthropic/claude-opus-latest", creds: ollamaOnly, want: "openrouter"},
		{name: "multi-slash gpt- prefix keeps configured ollama", provider: "ollama", model: "gpt-registry/acme/code", creds: all, want: "ollama"},
		{name: "openrouter/auto switches from ollama to openrouter", provider: "ollama", model: "openrouter/auto", creds: all, want: "openrouter"},

		// Gemini models run on both Gemini and Vertex AI.
		{name: "gemini keeps configured vertexai", provider: "vertexai", model: "gemini-3-pro", creds: all, want: "vertexai"},
		{name: "gemini keeps configured gemini", provider: "gemini", model: "gemini-3-pro", creds: all, want: "gemini"},
		{name: "gemini with vertex creds only", model: "gemini-3-pro", creds: vertexOnly, want: "vertexai"},
		{name: "gemini with both creds prefers gemini", provider: "openai", model: "gemini-3-pro", creds: all, want: "gemini"},
		{name: "models/ prefix", provider: "openai", model: "models/gemini-3-pro", creds: all, want: "gemini"},

		// Names Bark can't place fall back to today's behaviour; Ollama is never inferred.
		{name: "unknown keeps configured", provider: "ollama", model: "llama3", creds: all, want: "ollama"},
		{name: "unknown without provider detects openrouter when only its key is set", model: "llama3", creds: openRouterOnly, want: "openrouter"},
		{name: "unknown without provider keeps local ollama over openrouter", model: "llama3", creds: ollamaAndOpenRouter, want: "ollama"},
		{name: "unknown without provider prefers direct provider keys", model: "llama3", creds: all, want: "gemini"},
		{name: "ollama user/model:8b keeps configured", provider: "ollama", model: "user/llama3:8b", creds: all, want: "ollama"},
		{name: "ollama user/model:8b keeps local ollama over openrouter", model: "user/llama3:8b", creds: ollamaAndOpenRouter, want: "ollama"},
		{name: "multi-slash registry path keeps configured", provider: "ollama", model: "hf.co/org/model", creds: all, want: "ollama"},
		{name: "ollama tag isn't openai", provider: "ollama", model: "gpt-oss:20b", creds: all, want: "ollama"},
		{name: "unknown without provider detects", model: "llama3", creds: geminiOnly, want: "gemini"},
		{name: "unknown with nothing configured", model: "llama3", creds: &providerCredentials{}, wantErr: ErrNoProviderConfigured},

		// An inferred provider without credentials is still the answer, so
		// the error names the key the user needs.
		{name: "inferred without creds", provider: "gemini", model: "claude-sonnet-5-5", creds: geminiOnly, want: "anthropic"},
		{name: "inferred openrouter without creds", provider: "gemini", model: "qwen/qwen3-coder", creds: geminiOnly, want: "openrouter"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveProvider(tt.provider, tt.pinned, tt.model, tt.creds)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A dry run prices the call New would make, so Provider must name the same
// provider without needing its credentials.
func TestProviderNeedsNoCredentials(t *testing.T) {
	for _, key := range []string{"GEMINI_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "OPENROUTER_API_KEY", "OLLAMA_HOST", "VERTEXAI_PROJECT_ID", "VERTEXAI_LOCATION", "BARK_DEMO_MOCK"} {
		t.Setenv(key, "")
	}

	tests := []struct {
		name    string
		data    config.Data
		model   string // --model
		want    string
		wantErr error
	}{
		{name: "configured", data: config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"}, want: "gemini"},
		{name: "configured openrouter", data: config.Data{LLMProvider: "openrouter", LLMModel: "qwen/qwen3-coder"}, want: "openrouter"},
		{name: "inferred from --model", data: config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"}, model: "claude-sonnet-5-5", want: "anthropic"},
		{name: "inferred openrouter from --model", data: config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"}, model: "qwen/qwen3-coder", want: "openrouter"},
		{name: "nothing says", data: config.Data{LLMModel: "llama3"}, wantErr: ErrNoProviderConfigured},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New("", tt.data)
			require.NoError(t, cfg.OverrideProvider(""))
			cfg.OverrideModel(tt.model)

			got, err := Provider(cfg)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)

			_, _, err = New(context.Background(), cfg)
			assert.ErrorIs(t, err, ErrMissingCredentials, "New still needs the credentials")
		})
	}
}

// With no model set, the error says how to set one and names the
// configured provider, but never a detected one: the model picks the
// provider, and credentials for several may be set.
func TestNoModelNamesTheProvider(t *testing.T) {
	tests := []struct {
		name     string
		data     config.Data
		creds    *providerCredentials
		want     string
		dontWant string
	}{
		{name: "not configured", creds: &providerCredentials{hasGemini: true, hasOpenAI: true}, dontWant: " for "},
		{name: "configured", data: config.Data{LLMProvider: "anthropic"}, creds: &providerCredentials{hasOpenAI: true}, want: "anthropic", dontWant: "openai"},
		{name: "nothing to detect", creds: &providerCredentials{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.New("", tt.data)

			_, _, err := modelAndProvider(cfg, tt.creds)

			require.ErrorIs(t, err, config.ErrLLMModelNotSet)
			assert.Contains(t, err.Error(), "bark config --model")
			assert.Contains(t, err.Error(), tt.want)
			if tt.dontWant != "" {
				assert.NotContains(t, err.Error(), tt.dontWant)
			}
		})
	}
}

func TestNewOpenRouter(t *testing.T) {
	for _, key := range []string{"GEMINI_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "OPENROUTER_API_KEY", "OLLAMA_HOST", "VERTEXAI_PROJECT_ID", "VERTEXAI_LOCATION", "BARK_DEMO_MOCK"} {
		t.Setenv(key, "")
	}

	t.Run("missing OPENROUTER_API_KEY", func(t *testing.T) {
		cfg := config.New("", config.Data{LLMProvider: "openrouter", LLMModel: "qwen/qwen3-coder"})
		_, _, err := New(context.Background(), cfg)
		require.ErrorIs(t, err, ErrMissingCredentials)
		assert.Contains(t, err.Error(), "OPENROUTER_API_KEY")
	})

	t.Run("configured openrouter succeeds", func(t *testing.T) {
		t.Setenv("OPENROUTER_API_KEY", "sk-or-v1-fake")
		cfg := config.New("", config.Data{LLMProvider: "openrouter", LLMModel: "qwen/qwen3-coder"})
		client, provider, err := New(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "openrouter", provider)
		assert.NotNil(t, client)
	})

	t.Run("inferred from vendor/model without provider", func(t *testing.T) {
		t.Setenv("GEMINI_API_KEY", "fake")
		t.Setenv("OPENROUTER_API_KEY", "sk-or-v1-fake")
		cfg := config.New("", config.Data{LLMModel: "qwen/qwen3-coder"})
		client, provider, err := New(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "openrouter", provider)
		assert.NotNil(t, client)
	})

	t.Run("inferred from vendor/model missing OPENROUTER_API_KEY", func(t *testing.T) {
		t.Setenv("GEMINI_API_KEY", "fake")
		cfg := config.New("", config.Data{LLMProvider: "gemini", LLMModel: "gemini-3-pro"})
		require.NoError(t, cfg.OverrideProvider(""))
		cfg.OverrideModel("qwen/qwen3-coder")
		_, _, err := New(context.Background(), cfg)
		require.ErrorIs(t, err, ErrMissingCredentials)
		assert.Contains(t, err.Error(), "OPENROUTER_API_KEY")
	})
}
