#!/usr/bin/env bash
# Print the licenses and notices of everything the release binaries contain:
# Bark, Go itself, every module linked in on any release target, and gotreesitter's
# grammars.
#
# Usage:
#   scripts/third-party-notices.sh > THIRD_PARTY_NOTICES.txt
#
# Fails when a module has no license file, so that a new dependency can't
# ship without its notice.
set -euo pipefail

cd "$(dirname "$0")/.."

# A go.work would swap in local modules, not the versions in go.mod.
export GOWORK=off

# The targets release-please.yaml builds.
targets="darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"

tags=$(scripts/release-tags.sh)
main=$(go list -m)

# One line per package: module, version, module directory, package directory.
# A module replaced in go.mod is listed as its replacement.
packages=$(
	for target in $targets; do
		CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" go list -deps -tags "$tags" \
			-f '{{with $m := .Module}}{{with .Replace}}{{$m = .}}{{end}}{{$m.Path}}{{"\t"}}{{$m.Version}}{{"\t"}}{{$m.Dir}}{{"\t"}}{{$.Dir}}{{end}}' . || exit 1
	done | sort -u
)
modules=$(cut -f 1-3 <<<"$packages" | sort -u)

# files DIR prints the license and notice files in DIR itself.
files() {
	find "$1" -maxdepth 1 -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' \
		-o -iname 'notice*' -o -iname 'patents*' -o -iname 'third_party_notices*' \) \
		! -name '*.go' | sort
}

# section TITLE URL prints a heading.
section() {
	printf '\n%s\n%s\nSource: %s\n' "================================================================================" "$1" "$2"
}

cat <<'INTRO'
Bark's release binaries contain the third-party software below, each part
under its own license. Bark's own license comes first.

The binaries leave out gotreesitter's copyleft grammars (caddy, disassembly,
jq and nim), though gotreesitter's own notices, included here in full, still
list them.
INTRO

section "Bark" "https://github.com/ionut-t/bark"
echo
cat LICENSE

section "The Go standard library and runtime" "https://go.dev"
echo
# Homebrew keeps Go's license one directory above GOROOT.
goroot=$(go env GOROOT)
if [ -f "$goroot/LICENSE" ]; then
	cat "$goroot/LICENSE"
else
	cat "$goroot/../LICENSE"
fi

while IFS=$'\t' read -r path version dir; do
	if [ "$path" = "$main" ]; then
		continue
	fi

	# read skips the empty version, leaving no directory.
	if [ -z "$dir" ]; then
		echo "$path has no version: is it replaced with a local directory?" >&2
		exit 1
	fi

	# A package can carry a license of its own, below the module's root.
	found=$(
		awk -F '\t' -v path="$path" '$1 == path { print $4 }' <<<"$packages" |
			while read -r package; do
				while [ "$package" != "$dir" ]; do
					echo "$package"
					package=$(dirname "$package")
				done
				echo "$dir"
			done | sort -u | while read -r package; do files "$package" || exit 1; done
	)

	# A notice or patent grant alone isn't a license.
	if ! grep -qiE '/(licen[sc]e|copying)[^/]*$' <<<"$found"; then
		echo "no license file in $path $version" >&2
		exit 1
	fi

	section "$path $version" "https://pkg.go.dev/$path@$version"
	while read -r file; do
		printf '\n--- %s ---\n\n' "${file#"$dir"/}"
		cat "$file"
	done <<<"$found"
done <<<"$modules"
