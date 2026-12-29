// Package securitypin keeps security-sensitive transitive dependencies at a
// fixed minimum version.
//
// go-jose is pulled only transitively (through cloud.google.com/go and the auth
// chain), so an "// indirect" pin in go.mod is dropped by `go mod tidy` and by
// Dependabot's group updates, which silently regresses go-jose below its fixed
// version (CVE-2026-116587, HIGH). A blank import makes go-jose a tracked direct
// dependency, so the version in go.mod survives tidy and dependency updates.
//
// This package is never imported by application code; it exists only to hold the
// floor. Remove an entry here once no dependency pulls the affected module.
package securitypin

import (
	_ "github.com/go-jose/go-jose/v4" // CVE-2026-116587 (HIGH) fixed in v4.1.6
)
