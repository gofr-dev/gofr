//go:build go1.27

package pgx

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// From Go 1.27, database/sql lets the pgx driver scan a column straight into the
// destination, so a text[] scans into a []string with no pgtype.Map wrapper.
func testDirectArrayScan(ctx context.Context, t *testing.T, db *sql.DB) {
	t.Helper()

	var tags []string

	require.NoError(t, db.QueryRowContext(ctx, "SELECT tags FROM posts WHERE id = $1", 1).Scan(&tags))
	assert.Equal(t, []string{"go", "pgx"}, tags)
}
