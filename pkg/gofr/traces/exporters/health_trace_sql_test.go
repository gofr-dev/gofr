//go:build !gofr_nosqldrivers

package exporters

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"
)

func TestSQLHealthCheckStartsNoTrace(t *testing.T) {
	recorder := recordSpans(t)

	db := sql.NewSQL(config.NewMockConfig(map[string]string{
		"DB_DIALECT": "sqlite", "DB_NAME": filepath.Join(t.TempDir(), "health.db"),
	}), logging.NewMockLogger(logging.ERROR), noMetrics{})
	require.NotNil(t, db)
	t.Cleanup(func() { _ = db.Close() })

	recorder.Reset()

	// The second check takes the connection out of the pool again, which resets its session.
	for range 2 {
		require.Equal(t, datasource.StatusUp, db.HealthCheck().Status)
	}

	assert.Empty(t, spanNames(recorder))
}
