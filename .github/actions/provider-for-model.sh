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

# Lowercased, with surrounding whitespace trimmed. Whitespace inside is
# kept: "open ai" is an unknown provider, not openai.
normalize() {
  local value
  read -r value <<<"$1"
  printf '%s' "$value" | tr '[:upper:]' '[:lower:]'
}

PROVIDER=$(normalize "${BARK_PROVIDER:-}")
if [ -n "$PROVIDER" ]; then
  echo "$PROVIDER"
  exit 0
fi

MODEL=$(normalize "${BARK_MODEL:-}")
MODEL=${MODEL#models/}

case "$MODEL" in
  ft:*) echo openai ;;
  *:*) ;;
  claude-*) echo anthropic ;;
  gemini-*) echo gemini ;;
  gpt-oss*) ;;
  gpt-* | chatgpt-* | codex-* | o[0-9]*) echo openai ;;
esac
