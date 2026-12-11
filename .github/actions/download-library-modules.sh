#!/usr/bin/env bash
# Downloads, for the bark-review action's library-code input, the Go
# modules the review will read library code from: Bark lists them as
# module@version (checked as it checks the paths it reads; private modules
# never listed), and go mod download fetches them into the module cache,
# where the review reads them.
#
# Only downloads: go mod download runs no module code and checks what it
# fetches against the checksum database. It runs outside the checkout, so
# the repository's go.mod (its toolchain line) has no say, and without
# GH_TOKEN. A module reached through a type alias (klog.Logger =
# logr.Logger) is listed once the aliasing module is cached, so Bark is
# asked again, up to three times.
#
# Never fails the job: library code is optional context.
#
# Needs GH_TOKEN, PR_NUMBER and RUNNER_TEMP; BARK_WITH_CONTEXT optional.
set -uo pipefail

if ! command -v go >/dev/null 2>&1; then
  echo "bark: library code: no go command on the runner, so no modules are downloaded (add actions/setup-go before this action)" >&2
  exit 0
fi

workdir=$(mktemp -d "${RUNNER_TEMP:-/tmp}/bark-modules.XXXXXX")
seen=""
for _ in 1 2 3; do
  # Bark's notes go to stderr, the modules to stdout; anything else on
  # stdout, such as "nothing to review", isn't a module@version. Bark
  # checks the paths too; the filter is a second line.
  list=$(bark review --pr "$PR_NUMBER" --full --library-modules "--with-context=${BARK_WITH_CONTEXT:-true}" |
    grep -E '^[A-Za-z0-9][A-Za-z0-9._~/-]*@v[0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]*$' | grep -vF '..' | sort -u || true)

  mods=()
  while IFS= read -r m; do
    [ -n "$m" ] && ! grep -qxF -- "$m" <<<"$seen" && mods+=("$m")
  done <<<"$list"
  [ ${#mods[@]} -eq 0 ] && break

  echo "bark: library code: downloading ${#mods[@]} Go module(s): ${mods[*]}" >&2
  if ! (cd "$workdir" && env -u GH_TOKEN GOTOOLCHAIN=local go mod download "${mods[@]}"); then
    echo "bark: library code: some modules couldn't be downloaded; the review goes on without them" >&2
  fi
  seen=$(printf '%s\n' "$seen" "${mods[@]}")
done

exit 0
