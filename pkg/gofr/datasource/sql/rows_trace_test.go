package sql

import (
	"context"
	"database/sql/driver"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	sqliteDriver "modernc.org/sqlite"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/logging"
)

type sqliteConnector struct{ drv driver.Driver }

func (c sqliteConnector) Driver() driver.Driver { return c.drv }

func (c sqliteConnector) Connect(context.Context) (driver.Conn, error) {
	return c.drv.Open(":memory:")
}

func TestRowsTraceParent(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, tp.Shutdown(t.Context())) }()
	defer otel.SetTracerProvider(otel.GetTracerProvider())

	otel.SetTracerProvider(tp)

	for _, constructor := range []string{"NewSQL", "NewSQLFromConnector"} {
		t.Run(constructor, func(t *testing.T) {
			conf := config.NewMockConfig(map[string]string{
				"DB_DIALECT": "sqlite", "DB_NAME": filepath.Join(t.TempDir(), "rows.db"),
			})
			logger := logging.NewMockLogger(logging.ERROR)

			var db *DB
			if constructor == "NewSQL" {
				db = NewSQL(conf, logger, newConnectorMetrics(t))
			} else {
				db = NewSQLFromConnector(sqliteConnector{&sqliteDriver.Driver{}}, conf, logger, newConnectorMetrics(t), nil)
			}

			require.NotNil(t, db)
			defer db.Close()

			stmt, err := db.PrepareContext(t.Context(), "SELECT 1")
			require.NoError(t, err)

			defer stmt.Close()

			for _, tc := range []struct {
				name             string
				prepared, caller bool
			}{
				{"direct", false, false}, {"prepared", true, false},
				{"direct with caller", false, true}, {"prepared with caller", true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx := t.Context()

					if tc.caller {
						var span trace.Span

						ctx, span = tp.Tracer("test").Start(ctx, "caller")
						defer span.End()
					}

					recorder.Reset()

					var (
						n       int
						scanErr error
					)
					if tc.prepared {
						scanErr = stmt.QueryRowContext(ctx).Scan(&n)
					} else {
						scanErr = db.QueryRowContext(ctx, "SELECT 1").Scan(&n)
					}

					require.NoError(t, scanErr)
					require.Equal(t, 1, n)

					spans := make(map[string]sdktrace.ReadOnlySpan)
					for _, s := range recorder.Ended() {
						spans[s.Name()] = s
					}

					query := spans["sql.conn.query"]
					if tc.prepared {
						query = spans["sql.stmt.query"]
					}

					rows := spans["sql.rows"]

					require.NotNil(t, query)
					require.NotNil(t, rows)
					require.Equal(t, trace.SpanContextFromContext(ctx).SpanID(), query.Parent().SpanID())
					require.Equal(t, query.SpanContext().TraceID(), rows.SpanContext().TraceID())
					require.Equal(t, query.SpanContext().SpanID(), rows.Parent().SpanID())
				})
			}
		})
	}
}
