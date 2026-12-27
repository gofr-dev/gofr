package exporters

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestBuildExportsOnlyFailedSQLResets(t *testing.T) {
	const reset = "sql.conn.reset_session"

	out := tracetest.NewInMemoryExporter()

	Register("test-resets", func(context.Context, *Config, Logger) (sdktrace.SpanExporter, error) {
		return out, nil
	})

	shutdown, tp := Build(t.Context(), &Config{Exporter: "test-resets", Ratio: 1}, nil)
	defer func() { _ = shutdown(context.Background()) }()

	sql := tp.Tracer("github.com/XSAM/otelsql")
	_, ok := sql.Start(t.Context(), reset)
	ok.End()

	_, failed := sql.Start(t.Context(), reset)
	failed.SetStatus(codes.Error, "reset failed")
	failed.End()

	_, query := sql.Start(t.Context(), "sql.conn.query")
	query.End()

	_, custom := tp.Tracer("application").Start(t.Context(), reset)
	custom.End()

	require.NoError(t, tp.(*sdktrace.TracerProvider).ForceFlush(t.Context()))

	got := out.GetSpans()
	require.Len(t, got, 3)
	assert.Equal(t, failed.SpanContext(), got[0].SpanContext)
	assert.Equal(t, query.SpanContext(), got[1].SpanContext)
	assert.Equal(t, custom.SpanContext(), got[2].SpanContext)
}
