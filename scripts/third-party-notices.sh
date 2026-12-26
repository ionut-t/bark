#!/usr/bin/env bash
# Print the licenses and notices of everything the release binaries contain:
# Go itself, every module linked in on any release target, and gotreesitter's
# grammars.
#
# Usage:
#   scripts/third-party-notices.sh > THIRD_PARTY_NOTICES.txt
#
# Fails when a module has no license file, so that a new dependency can't
# ship without its notice.
set -euo pipefail

cd "$(dirname "$0")/.."

# The targets release-please.yaml builds.
targets="darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"

tags=$(scripts/release-tags.sh)
main=$(go list -m)

# One line per package: module, version, module directory, package directory.
packages=$(
	for target in $targets; do
		CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" go list -deps -tags "$tags" \
			-f '{{if .Module}}{{.Module.Path}}{{"\t"}}{{.Module.Version}}{{"\t"}}{{.Module.Dir}}{{"\t"}}{{.Dir}}{{end}}' . || exit 1
	done | sort -u
)

# files DIR prints the license and notice files in DIR itself.
files() {
	find "$1" -maxdepth 1 -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' \
		-o -iname 'notice*' -o -iname 'patents*' -o -iname 'third_party_notices*' \) \
		! -name '*.go' | sort
}

# section TITLE [URL] prints a heading.
section() {
	printf '\n%s\n%s\n' "================================================================================" "$1"
	if [ -n "${2:-}" ]; then
		printf 'Source: %s\n' "$2"
	fi
}

cat <<'INTRO'
Bark's release binaries contain the third-party software below, each part
under its own license. Bark itself is under the MIT license.

The binaries leave out gotreesitter's copyleft grammars (caddy, disassembly,
jq and nim), though gotreesitter's own notices, included here in full, still
list them.
INTRO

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

	# A package can carry a license of its own, below the module's root.
	found=$(
		awk -F '\t' -v path="$path" '$1 == path { print $4 }' <<<"$packages" |
			while read -r package; do
				while [ "$package" != "$dir" ]; do
					echo "$package"
					package=$(dirname "$package")
				done
				echo "$dir"
			done | sort -u | while read -r package; do files "$package"; done
	)

	if [ -z "$found" ]; then
		# Bark's author wrote these, so Bark's own license covers them here.
		case "$path" in
		github.com/ionut-t/*) continue ;;
		esac
		echo "no license file in $path $version" >&2
		exit 1
	fi

	section "$path $version" "https://pkg.go.dev/$path@$version"
	while read -r file; do
		printf '\n--- %s ---\n\n' "${file#"$dir"/}"
		cat "$file"
	done <<<"$found"
done < <(cut -f 1-3 <<<"$packages" | sort -u)
