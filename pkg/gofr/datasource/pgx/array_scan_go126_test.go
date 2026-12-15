//go:build !go1.27

package pgx

import (
	"context"
	"database/sql"
	"testing"
)

// Before Go 1.27, database/sql converts the column to a driver.Value first, so a
// text[] arrives as a string and must be scanned through pgtype.Map.SQLScanner.
func testDirectArrayScan(_ context.Context, t *testing.T, _ *sql.DB) {
	t.Helper()

	t.Skip("direct array scanning through database/sql needs Go 1.27")
}
