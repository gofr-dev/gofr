package pgx

import (
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
)

// rawWrapper stands in for GoFr's tracing wrapper (otelsql), which exposes the
// connection it wraps through Raw.
type rawWrapper struct{ inner driver.Conn }

func (w rawWrapper) Raw() driver.Conn                  { return w.inner }
func (rawWrapper) Prepare(string) (driver.Stmt, error) { return nil, errNotImplemented }
func (rawWrapper) Close() error                        { return nil }
func (rawWrapper) Begin() (driver.Tx, error)           { return nil, errNotImplemented }

// selfWrapper returns itself from Raw, so a naive unwrap loop would never end.
type selfWrapper struct{ rawWrapper }

func (s *selfWrapper) Raw() driver.Conn { return s }

var errNotImplemented = errors.New("not implemented")

func TestUnwrapConn_NotPgx(t *testing.T) {
	tests := []struct {
		name string
		conn any
	}{
		{name: "nil", conn: nil},
		{name: "not a driver connection", conn: "conn"},
		{name: "wrapper around nothing", conn: rawWrapper{}},
		{name: "nested wrappers around a non-pgx connection", conn: rawWrapper{inner: rawWrapper{}}},
		{name: "wrapper that returns itself", conn: &selfWrapper{}},
		{name: "stdlib.Conn with no pgx connection", conn: rawWrapper{inner: &stdlib.Conn{}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conn, ok := UnwrapConn(tc.conn)

			assert.False(t, ok)
			assert.Nil(t, conn)
		})
	}
}
