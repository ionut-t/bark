package llm_factory

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProvidersForModel(t *testing.T) {
	tests := []struct {
		name  string
		model string
		want  []string
	}{
		// Bare vendor/model slugs infer OpenRouter first, Ollama second.
		{name: "qwen slug", model: "qwen/qwen3-coder", want: []string{"openrouter", "ollama"}},
		{name: "deepseek slug", model: "deepseek/deepseek-v4.1-flash", want: []string{"openrouter", "ollama"}},
		{name: "z-ai slug", model: "z-ai/glm-5.3-flash", want: []string{"openrouter", "ollama"}},
		{name: "numeric vendor slug", model: "01-ai/yi-large", want: []string{"openrouter", "ollama"}},
		{name: "meta-llama slug", model: "meta-llama/llama-3.3-70b-instruct", want: []string{"openrouter", "ollama"}},

		// Provider-prefixed bare slugs also allow Ollama when configured or OLLAMA_HOST is set alone.
		{name: "openai on openrouter", model: "openai/gpt-6.2-sol", want: []string{"openrouter", "ollama"}},
		{name: "anthropic on openrouter", model: "anthropic/claude-sonnet-4.5", want: []string{"openrouter", "ollama"}},
		{name: "google on openrouter", model: "google/gemini-2.5-pro", want: []string{"openrouter", "ollama"}},

		// openrouter/* stays OpenRouter-only; vendor/model with OpenRouter suffixes allows Ollama when configured.
		{name: "openrouter auto", model: "openrouter/auto", want: []string{"openrouter"}},
		{name: "openrouter free", model: "openrouter/free", want: []string{"openrouter"}},
		{name: "suffix free", model: "qwen/qwen3-coder:free", want: []string{"openrouter", "ollama"}},
		{name: "suffix floor", model: "openai/gpt-6.2-sol:floor", want: []string{"openrouter", "ollama"}},
		{name: "suffix nitro", model: "deepseek/deepseek-v4.1-flash:nitro", want: []string{"openrouter", "ollama"}},
		{name: "suffix thinking", model: "qwen/qwen3-235b-a22b:thinking", want: []string{"openrouter", "ollama"}},
		{name: "suffix online", model: "openai/gpt-5:online", want: []string{"openrouter", "ollama"}},
		{name: "suffix exacto", model: "qwen/qwen3-coder:exacto", want: []string{"openrouter", "ollama"}},
		{name: "suffix extended", model: "anthropic/claude-sonnet-4.5:extended", want: []string{"openrouter", "ollama"}},
		{name: "suffix beta", model: "openai/gpt-5:beta", want: []string{"openrouter", "ollama"}},
		{name: "suffix tee", model: "z-ai/glm-5.3:tee", want: []string{"openrouter", "ollama"}},
		{name: "chained suffixes", model: "qwen/qwen3-coder:free:nitro", want: []string{"openrouter"}},

		// OpenRouter's "~" aliases exist nowhere else.
		{name: "latest alias", model: "~anthropic/claude-opus-latest", want: []string{"openrouter"}},
		{name: "latest alias with suffix", model: "~z-ai/glm-latest:tee", want: []string{"openrouter"}},
		{name: "case-insensitive and trimmed", model: "  Qwen/Qwen3-Coder:FREE  ", want: []string{"openrouter", "ollama"}},

		// Existing providers preserved.
		{name: "models/gemini", model: "models/gemini-3-pro", want: []string{"gemini", "vertexai"}},
		{name: "fine-tune", model: "ft:gpt-4o-mini:org::abc", want: []string{"openai"}},
		{name: "claude", model: "claude-sonnet-5-5", want: []string{"anthropic"}},
		{name: "gemini", model: "gemini-3-pro", want: []string{"gemini", "vertexai"}},
		{name: "gpt", model: "gpt-5", want: []string{"openai"}},
		{name: "o-series", model: "o3-mini", want: []string{"openai"}},
		{name: "chatgpt", model: "chatgpt-4o-latest", want: []string{"openai"}},
		{name: "codex", model: "codex-mini-latest", want: []string{"openai"}},

		// Intentionally uninferred: Ollama / unknown tags.
		{name: "ollama user/model:8b", model: "user/llama3:8b", want: nil},
		{name: "ollama user/model:latest", model: "user/llama3:latest", want: nil},
		{name: "ollama user/model:q4_k_m", model: "user/llama3:q4_k_m", want: nil},
		{name: "gpt-oss:20b", model: "gpt-oss:20b", want: nil},
		{name: "qwen3:8b", model: "qwen3:8b", want: nil},

		// Intentionally uninferred: multi-slash registry paths (even with hosted prefixes).
		{name: "hf.co multi-slash", model: "hf.co/org/model", want: nil},
		{name: "hf.co multi-slash with tag", model: "hf.co/org/model:q4_k_m", want: nil},
		{name: "ollama registry path", model: "registry.ollama.ai/library/llama3:8b", want: nil},
		{name: "multi-slash gpt prefix", model: "gpt-registry/acme/code", want: nil},
		{name: "multi-slash claude prefix", model: "claude-org/repo/model", want: nil},
		{name: "multi-slash gemini prefix", model: "gemini-hub/team/model", want: nil},
		{name: "multi-slash o3 prefix", model: "o3-org/team/model", want: nil},
		{name: "multi-slash chatgpt prefix", model: "chatgpt-org/team/model", want: nil},
		{name: "multi-slash codex prefix", model: "codex-org/team/model", want: nil},

		// Intentionally uninferred: dots/hostnames/paths in vendor.
		{name: "dotted vendor", model: "hf.co/model", want: nil},
		{name: "relative dot slash", model: "./local-model", want: nil},
		{name: "relative dotdot slash", model: "../local-model", want: nil},
		{name: "host port vendor", model: "localhost:5000/model", want: nil},

		// Intentionally uninferred: models/ non-Gemini or extra segments.
		{name: "models/foo", model: "models/foo", want: nil},
		{name: "models/a/b", model: "models/a/b", want: nil},
		{name: "models/gemini with colon", model: "models/gemini-3-pro:foo", want: nil},
		{name: "models/gemini with slash", model: "models/gemini-3-pro/bar", want: nil},
		{name: "bare models/", model: "models/", want: nil},

		// Intentionally uninferred: malformed forms.
		{name: "tilde without vendor", model: "~/x", want: nil},
		{name: "double tilde", model: "~~a/b", want: nil},
		{name: "tilde without slash", model: "~a", want: nil},
		{name: "tilde inside vendor", model: "a~b/c", want: nil},
		{name: "tilde in model", model: "a/~b", want: nil},
		{name: "tilde alias with unknown tag", model: "~a/b:8b", want: nil},
		{name: "tilde multi-slash", model: "~a/b/c", want: nil},
		{name: "leading slash", model: "/foo", want: nil},
		{name: "trailing slash", model: "foo/", want: nil},
		{name: "trailing colon", model: "qwen/qwen3-coder:", want: nil},
		{name: "empty colon segment", model: "qwen/qwen3-coder::free", want: nil},
		{name: "empty base model before suffix", model: "qwen/:free", want: nil},
		{name: "dot base model", model: "qwen/.", want: nil},
		{name: "dotdot base model", model: "qwen/..", want: nil},
		{name: "punctuation-only question marks", model: "qwen/???", want: nil},
		{name: "punctuation-only dashes", model: "qwen/---", want: nil},
		{name: "punctuation-only dots", model: "qwen/...", want: nil},
		{name: "punctuation in base model", model: "qwen/foo?bar", want: nil},
		{name: "internal whitespace", model: "qwen/qwen3 coder", want: nil},
		{name: "internal unicode whitespace openrouter", model: "qwen/qwen\u00a0coder", want: nil},
		{name: "internal unicode whitespace claude", model: "claude-\u00a0sonnet", want: nil},
		{name: "internal unicode whitespace models gemini", model: "models/gemini-\u00a0pro", want: nil},
		{name: "unicode kelvin sign", model: "qwen/\u212aoder", want: nil},
		{name: "control character in claude", model: "claude-\x1bsonnet", want: nil},
		{name: "control character in openrouter", model: "qwen/qwen\x1bcoder", want: nil},

		// Plain unknown names.
		{name: "llama3", model: "llama3", want: nil},
		{name: "empty", model: "", want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, providersForModel(tt.model))
		})
	}
}
