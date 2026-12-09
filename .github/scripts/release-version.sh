#!/usr/bin/env bash
# Release version gate (#4713). A release PR (release/vX.Y.Z into main) must set
# version.Framework in pkg/gofr/version/version.go to exactly vX.Y.Z. GoFr reports
# this constant as its own version in the app_info metric, the gofrVersion log
# field and the tracer scope names, so a wrong value ships a release that reports
# the wrong version. v1.65.0 shipped with "v1.64.0" this way.
#
# The release version must:
#   1. look like vX.Y.Z, so a value such as "dev" cannot pass;
#   2. equal the vX.Y.Z in the release branch name;
#   3. differ from main, which holds the last released version;
#   4. be higher than the latest vX.Y.Z release tag, so a downgrade or a
#      re-used version cannot pass.
#
# Usage: bash .github/scripts/release-version.sh <main version.go> <release version.go> <release branch> <tags file>
# The tags file lists tag names, one per line; tags that are not vX.Y.Z are ignored.
set -euo pipefail

usage="usage: release-version.sh <main version.go> <release version.go> <release branch> <tags file>"
base_file="${1:?$usage}"
head_file="${2:?$usage}"
branch="${3:?$usage}"
tags_file="${4:?$usage}"

semver='^v([0-9]+)\.([0-9]+)\.([0-9]+)$'
version_file="pkg/gofr/version/version.go"

fail() {
	echo "::error file=$version_file::$1"
	exit 1
}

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

# newer <a> <b> succeeds when vX.Y.Z a is higher than vX.Y.Z b.
newer() {
	local a b i
	[[ "$1" =~ $semver ]] && a=("${BASH_REMATCH[@]:1}")
	[[ "$2" =~ $semver ]] && b=("${BASH_REMATCH[@]:1}")

	for i in 0 1 2; do
		((10#${a[i]} > 10#${b[i]})) && return 0
		((10#${a[i]} < 10#${b[i]})) && return 1
	done

	return 1
}

base="$(read_version "$base_file")"
head="$(read_version "$head_file")"

if [[ ! -f "$tags_file" ]]; then
	echo "::error::$tags_file not found." >&2
	exit 1
fi

[[ "$head" =~ $semver ]] ||
	fail "version.Framework is \"$head\", which is not a release version. Set const Framework in $version_file to the new release version, such as v1.65.0."

[[ "$branch" =~ ^release/(v[0-9]+\.[0-9]+\.[0-9]+)$ ]] ||
	fail "the release branch \"$branch\" is not named release/vX.Y.Z, so the release version cannot be checked against it."

[[ "$head" == "${BASH_REMATCH[1]}" ]] ||
	fail "version.Framework is \"$head\", but the release branch is $branch. Set const Framework in $version_file to ${BASH_REMATCH[1]}."

[[ "$head" != "$base" ]] ||
	fail "version.Framework is \"$head\", the same as on main. Update const Framework in $version_file to the new release version."

latest=""
while IFS= read -r tag || [[ -n "$tag" ]]; do
	[[ "$tag" =~ $semver ]] || continue
	if [[ -z "$latest" ]] || newer "$tag" "$latest"; then
		latest="$tag"
	fi
done <"$tags_file"

[[ -n "$latest" ]] || fail "no vX.Y.Z release tag found in $tags_file, so the release version cannot be checked against the latest release."

newer "$head" "$latest" ||
	fail "version.Framework is \"$head\", which is not higher than the latest release tag $latest. Set const Framework in $version_file to a version above $latest."

echo "version.Framework is $head: matches $branch, changes from $base (main) and is above the latest release tag $latest."
