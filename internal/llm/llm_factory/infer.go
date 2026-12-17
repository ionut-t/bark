package llm_factory

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// oSeries matches OpenAI's reasoning models: o1, o3-mini, o4-mini, ...
var oSeries = regexp.MustCompile(`^o\d`)

// openRouterSuffixes are the routing and modifier tags OpenRouter accepts
// after ':'. Other ':' tags (such as Ollama's :8b or :latest) are left
// uninferred so local models are not routed to OpenRouter.
var openRouterSuffixes = map[string]bool{
	"free":     true,
	"nitro":    true,
	"floor":    true,
	"online":   true,
	"exacto":   true,
	"thinking": true,
	"extended": true,
	"beta":     true,
}

// providersForModel returns the providers that serve model, in the order
// Bark prefers them, or nil when the name doesn't say. It only claims
// names whose shape is unambiguous:
//   - Anthropic (claude-*), Gemini / Vertex AI (gemini-*, models/gemini-*),
//     and OpenAI (gpt-*, chatgpt-*, codex-*, o1/o3-*, ft:*), excluding gpt-oss
//   - OpenRouter / Ollama: bare single-slash vendor/model slugs (with
//     lowercase ASCII alphanumeric/hyphen/underscore vendor) return
//     ["openrouter", "ollama"] so configured Ollama or OLLAMA_HOST without
//     OPENROUTER_API_KEY stays on Ollama, while OpenRouter is preferred
//     otherwise. openrouter/* and slugs with known OpenRouter suffixes
//     (:free, :nitro, :floor, :online, :exacto, :thinking, :extended, :beta)
//     return ["openrouter"] only. Multi-slash registry paths (hf.co/org/model),
//     dotted hostnames, models/* names other than Gemini, and unknown ':' tags
//     (qwen3:8b, user/llama3:8b) are left uninferred.
func providersForModel(model string) []string {
	m := strings.ToLower(strings.TrimSpace(model))

	if rest, ok := strings.CutPrefix(m, "models/"); ok {
		if strings.HasPrefix(rest, "gemini-") && !strings.ContainsAny(rest, ":/") && strings.IndexFunc(rest, unicode.IsSpace) < 0 {
			return []string{"gemini", "vertexai"}
		}
		return nil
	}

	if strings.HasPrefix(m, "ft:") {
		// OpenAI fine-tunes: ft:gpt-4o-mini:org::id
		return []string{"openai"}
	}

	if providers := openRouterProviders(m); providers != nil {
		return providers
	}

	switch {
	case strings.Contains(m, ":"):
		return nil
	case strings.HasPrefix(m, "claude-"):
		return []string{"anthropic"}
	case strings.HasPrefix(m, "gemini-"):
		return []string{"gemini", "vertexai"}
	case strings.HasPrefix(m, "gpt-oss"):
		// Open weights; usually run locally.
		return nil
	case strings.HasPrefix(m, "gpt-"),
		strings.HasPrefix(m, "chatgpt-"),
		strings.HasPrefix(m, "codex-"),
		oSeries.MatchString(m):
		return []string{"openai"}
	}

	return nil
}

func openRouterProviders(m string) []string {
	if strings.IndexFunc(m, unicode.IsSpace) >= 0 {
		return nil
	}

	vendor, rest, ok := strings.Cut(m, "/")
	if !ok || !isOpenRouterVendor(vendor) || rest == "" || strings.Contains(rest, "/") {
		return nil
	}

	parts := strings.Split(rest, ":")
	base := parts[0]
	if base == "" || base == "." || base == ".." {
		return nil
	}

	for _, suffix := range parts[1:] {
		if !openRouterSuffixes[suffix] {
			return nil
		}
	}

	if vendor == "openrouter" || len(parts) > 1 {
		return []string{"openrouter"}
	}

	return []string{"openrouter", "ollama"}
}

func isOpenRouterVendor(s string) bool {
	if s == "" {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}

	return true
}

// resolveProvider picks the provider for model. A pinned provider (see
// config.Config.LLMProviderChoice) always wins. Otherwise a model whose name
// says which providers serve it decides: the configured provider if it is
// one of them, else the first with credentials, else the first (so the
// credentials error names the key to set). A name that says nothing falls
// back to the configured provider, then to detection by credentials.
func resolveProvider(provider string, pinned bool, model string, creds *providerCredentials) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if pinned && provider != "" {
		return provider, nil
	}

	candidates := providersForModel(model)
	if len(candidates) == 0 {
		if provider != "" {
			return provider, nil
		}
		return creds.detectProvider()
	}

	if slices.Contains(candidates, provider) {
		return provider, nil
	}
	for _, c := range candidates {
		if creds.has(c) {
			return c, nil
		}
	}
	return candidates[0], nil
}

// has reports whether the credentials for provider are set.
func (c *providerCredentials) has(provider string) bool {
	switch provider {
	case "gemini":
		return c.hasGemini
	case "vertexai":
		return c.hasVertexAI
	case "openai":
		return c.hasOpenAI
	case "anthropic":
		return c.hasAnthropic
	case "openrouter":
		return c.hasOpenRouter
	case "ollama":
		return c.hasOllama
	}
	return false
}
