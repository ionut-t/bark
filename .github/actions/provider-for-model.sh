#!/usr/bin/env bash
# Prints the provider whose API key variable the api-key goes into:
# BARK_PROVIDER, lowercased, when set; otherwise the provider BARK_MODEL's
# name says, or nothing when it doesn't say.
#
# The names follow Bark's own inference (providersForModel in
# internal/llm/llm_factory/infer.go), limited to the providers that take
# only an API key: claude-* is anthropic, gemini-* (and models/gemini-*)
# is gemini, gpt-*, chatgpt-*, codex-*, o1, o3-mini... and ft: fine-tunes
# are openai, and vendor/model slugs (with optional OpenRouter suffixes like
# :free or :floor, and one optional '~' before the vendor, as in
# ~anthropic/claude-opus-latest) are openrouter. Names with gpt-oss,
# multi-slash paths, dotted vendors, or unknown ':' tags (gpt-oss:20b,
# user/llama3:8b) say nothing.
set -euo pipefail
export LC_ALL=C

# Lowercased, with surrounding whitespace (newlines included) trimmed.
# Whitespace inside is kept: "open ai" is an unknown provider, not openai,
# and a model name with whitespace inside says nothing.
normalize() {
  local value=$1
  value=${value#"${value%%[![:space:]]*}"}
  value=${value%"${value##*[![:space:]]}"}
  printf '%s' "$value" | tr '[:upper:]' '[:lower:]'
}

is_openrouter_model() {
  local model=$1
  local vendor rest base suffixes suffix

  case "$model" in
    */*) ;;
    *) return 1 ;;
  esac

  vendor=${model%%/*}
  vendor=${vendor#'~'}
  rest=${model#*/}

  case "$vendor" in
    "" | *[!a-z0-9_-]*) return 1 ;;
  esac

  case "$rest" in
    "" | */* | *: | *::*) return 1 ;;
  esac

  case "$rest" in
    *:*)
      base=${rest%%:*}
      suffixes=${rest#*:}
      ;;
    *)
      base=$rest
      suffixes=""
      ;;
  esac

  case "$base" in
    "" | *[!a-z0-9._-]*) return 1 ;;
    *[a-z0-9]*) ;;
    *) return 1 ;;
  esac

  while [ -n "$suffixes" ]; do
    suffix=${suffixes%%:*}
    case "$suffix" in
      free | nitro | floor | online | exacto | thinking | extended | beta | tee) ;;
      *) return 1 ;;
    esac
    if [ "$suffix" = "$suffixes" ]; then
      break
    fi
    suffixes=${suffixes#*:}
  done

  return 0
}

PROVIDER=$(normalize "${BARK_PROVIDER:-}")
if [ -n "$PROVIDER" ]; then
  # printf, not echo: echo reads a provider such as -n as an option.
  printf '%s\n' "$PROVIDER"
  exit 0
fi

MODEL=$(normalize "${BARK_MODEL:-}")

case "$MODEL" in
  *[[:space:]]* | *[![:print:]]*) exit 0 ;;
  models/*)
    REST=${MODEL#models/}
    case "$REST" in
      *:* | */*) ;;
      gemini-*) echo gemini ;;
    esac
    exit 0
    ;;
  ft:*)
    echo openai
    exit 0
    ;;
esac

if is_openrouter_model "$MODEL"; then
  echo openrouter
  exit 0
fi

case "$MODEL" in
  *:* | */*) ;;
  claude-*) echo anthropic ;;
  gemini-*) echo gemini ;;
  gpt-oss*) ;;
  gpt-* | chatgpt-* | codex-* | o[0-9]*) echo openai ;;
esac
