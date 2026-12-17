package openrouter

import (
	"github.com/ionut-t/bark/v2/internal/llm/openai"
	"github.com/openai/openai-go/v3/option"
)

// BaseURL is OpenRouter's OpenAI-compatible API base URL; the Responses
// endpoint is BaseURL + "responses".
const BaseURL = "https://openrouter.ai/api/v1/"

const (
	httpReferer = "https://github.com/ionut-t/bark"
	appTitle    = "Bark"
)

// New returns an OpenRouter client backed by the Responses API.
// NewWithOptions constructs the Responses service without reading OpenAI
// environment defaults, so OPENAI_* variables cannot affect OpenRouter calls.
func New(model, apiKey, effort string) *openai.OpenAI {
	return newClient(model, apiKey, effort)
}

func newClient(model, apiKey, effort string, opts ...option.RequestOption) *openai.OpenAI {
	baseOpts := []option.RequestOption{
		option.WithBaseURL(BaseURL),
		option.WithHeader("HTTP-Referer", httpReferer),
		option.WithHeader("X-Title", appTitle),
	}

	return openai.NewWithOptions("openrouter", model, apiKey, effort, append(baseOpts, opts...)...)
}
