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

write v1.64.0 v1640.go
write v1.64.0 v1640_copy.go
write v1.65.0 v1650.go
write dev dev.go
write v1.65 v165.go
write v1.65.0-rc1 v1650rc1.go
printf 'package version\n\nvar Framework = "v1.65.0"\n' > "$work/novalue.go"

fail=0

# check <name> <want-exit> <want-fragment> <main file> <release file>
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

check "changed version passes" 0 'changes from v1.64.0 (main) to v1.65.0 (release)' "$work/v1640.go" "$work/v1650.go"
check "same version fails" 1 'is "v1.64.0", the same as on main' "$work/v1640.go" "$work/v1640_copy.go"
check "same file fails" 1 'the same as on main' "$work/v1650.go" "$work/v1650.go"
check "dev fails" 1 'is "dev", which is not a release version' "$work/v1640.go" "$work/dev.go"
check "two-part version fails" 1 'is "v1.65", which is not a release version' "$work/v1640.go" "$work/v165.go"
check "pre-release suffix fails" 1 'is "v1.65.0-rc1", which is not a release version' "$work/v1640.go" "$work/v1650rc1.go"
check "missing main file fails" 1 'not found' "$work/absent.go" "$work/v1650.go"
check "missing release file fails" 1 'not found' "$work/v1640.go" "$work/absent.go"
check "release file without const line fails" 1 "no 'const Framework" "$work/v1640.go" "$work/novalue.go"

exit "$fail"
