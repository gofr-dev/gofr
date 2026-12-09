#!/usr/bin/env bash
# Release version gate. A release PR into main must set version.Framework to a
# release version (vX.Y.Z) that differs from main, because main always holds the
# last released version: if the release PR leaves it the same, the new release
# reports the previous version in the app_info metric, the gofrVersion log field
# and the tracer scope names. v1.65.0 shipped with "v1.64.0" this way (#4713).
# The vX.Y.Z rule stops a value such as "dev" from passing just by differing.
#
# Usage: bash .github/scripts/release-version.sh <main version.go> <release version.go>
set -euo pipefail

base_file="${1:?usage: release-version.sh <main version.go> <release version.go>}"
head_file="${2:?usage: release-version.sh <main version.go> <release version.go>}"

read_version() {
	local file="$1" version

	if [[ ! -f "$file" ]]; then
		echo "::error::$file not found." >&2
		return 1
	fi

	version="$(sed -n 's/^const Framework = "\(.*\)"$/\1/p' "$file")"

	if [[ -z "$version" ]]; then
		echo "::error::no 'const Framework = \"...\"' line found in $file." >&2
		return 1
	fi

	echo "$version"
}

base="$(read_version "$base_file")"
head="$(read_version "$head_file")"

if [[ ! "$head" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	echo "::error file=pkg/gofr/version/version.go::version.Framework is \"$head\", which is not a release version. Set const Framework in pkg/gofr/version/version.go to the new release version, such as v1.65.0."
	exit 1
fi

if [[ "$head" == "$base" ]]; then
	echo "::error file=pkg/gofr/version/version.go::version.Framework is \"$head\", the same as on main. Update const Framework in pkg/gofr/version/version.go to the new release version."
	exit 1
fi

echo "version.Framework changes from $base (main) to $head (release)."
