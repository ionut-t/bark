#!/usr/bin/env bash
# Prints the provider whose API key variable the api-key goes into:
# BARK_PROVIDER, lowercased, when set; otherwise the provider BARK_MODEL's
# name says, or nothing when it doesn't say.
#
# The names follow Bark's own inference (providersForModel in
# internal/llm/llm_factory/infer.go), limited to the providers that take
# only an API key: claude-* is anthropic, gemini-* is gemini, and gpt-*,
# chatgpt-*, codex-*, o1, o3-mini... and ft: fine-tunes are openai. A name
# with an Ollama tag (gpt-oss:20b) or gpt-oss says nothing.
set -euo pipefail

# Lowercased, with surrounding whitespace (newlines included) trimmed.
# Whitespace inside is kept: "open ai" is an unknown provider, not openai,
# and a model name with whitespace inside says nothing.
normalize() {
  local value=$1
  value=${value#"${value%%[![:space:]]*}"}
  value=${value%"${value##*[![:space:]]}"}
  printf '%s' "$value" | tr '[:upper:]' '[:lower:]'
}

PROVIDER=$(normalize "${BARK_PROVIDER:-}")
if [ -n "$PROVIDER" ]; then
  # printf, not echo: echo reads a provider such as -n as an option.
  printf '%s\n' "$PROVIDER"
  exit 0
fi

MODEL=$(normalize "${BARK_MODEL:-}")
MODEL=${MODEL#models/}

case "$MODEL" in
  *[[:space:]]*) ;;
  ft:*) echo openai ;;
  *:*) ;;
  claude-*) echo anthropic ;;
  gemini-*) echo gemini ;;
  gpt-oss*) ;;
  gpt-* | chatgpt-* | codex-* | o[0-9]*) echo openai ;;
esac
