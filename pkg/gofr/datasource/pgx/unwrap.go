package pgx

import (
	"database/sql/driver"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// maxUnwrapDepth bounds UnwrapConn, so a wrapper whose Raw returns itself (or a
// cycle of wrappers) cannot loop forever. Real chains are one or two layers deep.
const maxUnwrapDepth = 8

// rawConn is a connection wrapper that exposes the connection it wraps, as GoFr's
// tracing wrapper (github.com/XSAM/otelsql) does.
type rawConn interface {
	Raw() driver.Conn
}

// UnwrapConn returns the *pgx.Conn behind driverConn, the value database/sql passes
// to the function given to (*sql.Conn).Raw. GoFr wraps every SQL connection for
// tracing, so driverConn is that wrapper rather than pgx's own connection;
// UnwrapConn removes every layer that has a Raw() driver.Conn method. It reports
// false when no pgx connection is found.
//
//	err := conn.Raw(func(driverConn any) error {
//		pgxConn, ok := pgx.UnwrapConn(driverConn)
//		...
//	})
//
// Calls made on the returned *pgx.Conn bypass GoFr's query logs, metrics and traces.
func UnwrapConn(driverConn any) (*pgx.Conn, bool) {
	for range maxUnwrapDepth {
		switch c := driverConn.(type) {
		case *stdlib.Conn:
			pgxConn := c.Conn()

			return pgxConn, pgxConn != nil
		case rawConn:
			driverConn = c.Raw()
		default:
			return nil, false
		}
	}

	return nil, false
}
