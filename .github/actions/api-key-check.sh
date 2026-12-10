#!/usr/bin/env bash
# Checks the API key before an action does anything else. GitHub passes no
# secrets to pull requests from forks or Dependabot, so the key is empty
# there: the action is skipped (skip=true in GITHUB_OUTPUT) with a notice,
# not failed. An empty key anywhere else means the secret is missing.
#
# Reads BARK_API_KEY, REPO (the base repository), PR_HEAD_REPO (the pull
# request's head repository) and ACTOR (who triggered the run).
set -euo pipefail

if [ -n "${BARK_API_KEY//[[:space:]]/}" ]; then
  exit 0
fi

if [ "$ACTOR" = "dependabot[bot]" ]; then
  echo "::notice title=Bark skipped::GitHub passes no secrets to pull requests from Dependabot, so there is no API key for the review."
  echo "skip=true" >>"$GITHUB_OUTPUT"
  exit 0
fi
if [ -n "$PR_HEAD_REPO" ] && [ "$PR_HEAD_REPO" != "$REPO" ]; then
  echo "::notice title=Bark skipped::GitHub passes no secrets to pull requests from forks, so there is no API key for the review."
  echo "skip=true" >>"$GITHUB_OUTPUT"
  exit 0
fi

echo "Error: the api-key input is empty. Add your provider's API key as a repository secret (BARK_API_KEY in the workflow bark init writes) and pass it as api-key." >&2
exit 1
