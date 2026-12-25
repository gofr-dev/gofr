package dbresolver

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

var errTestConnRefused = errors.New("connection refused")

// sqlmockRow returns the *sql.Row of a query on a go-sqlmock database, the only way to build a row that carries an error.
func sqlmockRow(ctx context.Context, t *testing.T, expect func(sqlmock.Sqlmock)) *sql.Row {
	t.Helper()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	expect(mock)

	return db.QueryRowContext(ctx, "SELECT name FROM users")
}

// failuresToBrink records one failure less than the default threshold of 5.
func failuresToBrink(cb *circuitBreaker) {
	for range 4 {
		cb.recordFailure()
	}
}

func TestResolver_QueryRowContext_ReplicaFailureCountsAndFallsBackToPrimary(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	failedRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(errTestConnRefused) })
	primaryRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("alice"))
	})

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(failedRow)
	mocks.Primary.EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(primaryRow)
	mocks.Logger.EXPECT().Warn("Falling back to primary for read operation")

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	var name string

	require.NoError(t, row.Scan(&name))
	assert.Equal(t, "alice", name)
	assert.Equal(t, int32(5), cb.failures.Load())
	assert.Equal(t, circuitStateOpen, cb.currentState())
}

func TestResolver_QueryRowContext_ReplicaFailureWithoutFallbackReturnsTheError(t *testing.T) {
	mocks := setupMocks(t)
	mocks.Resolver.readFallback = false

	ctx := WithHTTPMethod(t.Context(), "GET")
	failedRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) { m.ExpectQuery("SELECT").WillReturnError(errTestConnRefused) })

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(failedRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	require.ErrorIs(t, row.Err(), errTestConnRefused)
	assert.Equal(t, int32(5), cb.failures.Load())
	assert.Equal(t, circuitStateOpen, cb.currentState())
}

func TestResolver_QueryRowContext_EmptyResultIsNotAReplicaFailure(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	emptyRow := sqlmockRow(ctx, t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"name"}))
	})

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().QueryRowContext(gomock.Any(), gomock.Any()).Return(emptyRow)

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	row := mocks.Resolver.QueryRowContext(ctx, "SELECT name FROM users")

	var name string

	require.NoError(t, row.Err())
	require.ErrorIs(t, row.Scan(&name), sql.ErrNoRows)
	assert.Equal(t, int32(0), cb.failures.Load())
	assert.Equal(t, circuitStateClosed, cb.currentState())
}

func TestResolver_Select_DoesNotResetTheReplicaBreaker(t *testing.T) {
	mocks := setupMocks(t)
	ctx := WithHTTPMethod(t.Context(), "GET")

	mocks.Strategy.EXPECT().Next(2).Return(0)
	mocks.MockReplicas[0].EXPECT().Select(gomock.Any(), gomock.Any(), gomock.Any())

	cb := mocks.Resolver.replicas[0].breaker
	failuresToBrink(cb)

	var names []string

	mocks.Resolver.Select(ctx, &names, "SELECT name FROM users")

	assert.Equal(t, int32(4), cb.failures.Load())
}
