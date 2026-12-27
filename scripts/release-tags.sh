#!/usr/bin/env bash
# Print the build tags for a release binary, comma-separated.
#
# Usage:
#   tags=$(scripts/release-tags.sh) && GOWORK=off go build -tags "$tags"
#
# By default gotreesitter embeds every grammar it has, some of them under
# the GPL or MPL. Its gotreesitter_no_copyleft tag leaves their parse tables
# in the binary, so this picks the grammars to embed one by one instead:
# those whose license, in gotreesitter's own audit, is on the list below. A
# grammar under any other license is left out.
set -euo pipefail

cd "$(dirname "$0")/.."

# A go.work would swap in local modules, not the versions in go.mod.
export GOWORK=off

module=github.com/odvcencio/gotreesitter
go mod download "$module"
dir=$(go list -m -f '{{.Dir}}' "$module")

jq -er '
	["Apache-2.0", "Apache-2.0 OR MIT", "Apache-2.0 WITH LLVM-exception",
	 "CC0-1.0", "ISC", "MIT", "Unlicense", "WTFPL"] as $allowed
	| [.entries[] | select(.spdx | IN($allowed[])) | "grammar_subset_" + .name]
	| if length == 0 then error("no grammars in the audit") else . end
	| ["grammar_subset"] + .
	| join(",")
' "$dir/licenses/grammars.json"
