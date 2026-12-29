#!/usr/bin/env bash
# Self-test for release-version.sh. CI runs it before the real gate, so a change
# that leaves the gate passing everything fails here instead of going quietly
# inert.
#
# Every case asserts the exit code AND a fragment of the message, so a script
# that fails for the wrong reason does not count as a pass.
#
# Usage: bash .github/scripts/release-version_test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/release-version.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

write() { printf 'package version\n\nconst Framework = "%s"\n' "$1" > "$work/$2"; }

write v1.63.0 v1630.go
write v1.64.0 v1640.go
write v1.64.0 v1640_copy.go
write v1.65.0 v1650.go
write v1.66.0 v1660.go
write dev dev.go
write v1.65 v165.go
write v1.65.0-rc1 v1650rc1.go
printf 'package version\n\nvar Framework = "v1.65.0"\n' > "$work/novalue.go"

# Tags as git ls-remote lists them, with tags the gate must ignore: submodule
# tags, a pre-release, and v1.9.0, which sorts above v1.64.0 as text.
printf 'v1.9.0\nv1.63.1\nv1.64.0\npkg/gofr/datasource/mongo/v0.9.0\nv1.65.0-rc1\n' > "$work/tags.txt"
printf 'v1.63.1\nv1.64.0\nv1.65.0' > "$work/tags_v1650.txt" # no trailing newline
printf 'v1.64.0\nv1.100.0\n' > "$work/tags_v11000.txt"
printf 'pkg/gofr/datasource/mongo/v0.9.0\n' > "$work/tags_none.txt"

fail=0

# check <name> <want-exit> <want-fragment> <main file> <release file> <branch> <tags file>
check() {
	local name="$1" want_code="$2" want_msg="$3"
	shift 3

	local out code=0
	out="$(bash "$script" "$@" 2>&1)" || code=$?

	if [[ "$code" -ne "$want_code" || "$out" != *"$want_msg"* ]]; then
		echo "FAIL $name: exit $code (want $want_code), output: $out"
		fail=1
	else
		echo "ok   $name"
	fi
}

w="$work"
b=release/v1.65.0
t="$w/tags.txt"

check "new release version passes" 0 'is v1.65.0: matches release/v1.65.0, changes from v1.64.0 (main) and is above the latest release tag v1.64.0' "$w/v1640.go" "$w/v1650.go" "$b" "$t"
check "same version as main fails" 1 'is "v1.64.0", but the release branch is release/v1.65.0' "$w/v1640.go" "$w/v1640_copy.go" "$b" "$t"
check "same version as main on its own branch fails" 1 'is "v1.64.0", the same as on main' "$w/v1640.go" "$w/v1640_copy.go" release/v1.64.0 "$t"
check "same file fails" 1 'the same as on main' "$w/v1650.go" "$w/v1650.go" "$b" "$t"
check "dev fails" 1 'is "dev", which is not a release version' "$w/v1640.go" "$w/dev.go" "$b" "$t"
check "two-part version fails" 1 'is "v1.65", which is not a release version' "$w/v1640.go" "$w/v165.go" "$b" "$t"
check "pre-release suffix fails" 1 'is "v1.65.0-rc1", which is not a release version' "$w/v1640.go" "$w/v1650rc1.go" "$b" "$t"
check "branch and constant mismatch fails" 1 'is "v1.66.0", but the release branch is release/v1.65.1. Set const Framework in pkg/gofr/version/version.go to v1.65.1' "$w/v1640.go" "$w/v1660.go" release/v1.65.1 "$t"
check "branch not release/vX.Y.Z fails" 1 'the release branch "release/v1.65" is not named release/vX.Y.Z' "$w/v1640.go" "$w/v1650.go" release/v1.65 "$t"
check "downgrade fails" 1 'is "v1.63.0", which is not higher than the latest release tag v1.65.0' "$w/v1650.go" "$w/v1630.go" release/v1.63.0 "$w/tags_v1650.txt"
check "same as the latest tag fails" 1 'is "v1.65.0", which is not higher than the latest release tag v1.65.0' "$w/v1640.go" "$w/v1650.go" "$b" "$w/tags_v1650.txt"
check "latest tag compared as numbers fails" 1 'not higher than the latest release tag v1.100.0' "$w/v1640.go" "$w/v1650.go" "$b" "$w/tags_v11000.txt"
check "no release tag fails" 1 'no vX.Y.Z release tag found' "$w/v1640.go" "$w/v1650.go" "$b" "$w/tags_none.txt"
check "missing tags file fails" 1 'not found' "$w/v1640.go" "$w/v1650.go" "$b" "$w/absent.txt"
check "missing main file fails" 1 'not found' "$w/absent.go" "$w/v1650.go" "$b" "$t"
check "missing release file fails" 1 'not found' "$w/v1640.go" "$w/absent.go" "$b" "$t"
check "release file without const line fails" 1 "no 'const Framework" "$w/v1640.go" "$w/novalue.go" "$b" "$t"

exit "$fail"
