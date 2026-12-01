package pgx

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIntegration_RealPostgres runs only when PGX_TEST_DSN points at a reachable
// Postgres, as a URL: postgres://user:password@host:port/dbname. CI has no Postgres
// service, so it is skipped there. The URL is split into the DB_* keys, so the test
// goes through the same configuration path an application does.
func TestIntegration_RealPostgres(t *testing.T) {
	raw := os.Getenv("PGX_TEST_DSN")
	if raw == "" {
		t.Skip("PGX_TEST_DSN not set")
	}

	conf := configFromURL(t, raw)

	connector, cleanup, err := New(conf).Connect()
	require.NoError(t, err)
	require.Nil(t, cleanup)

	db := sql.OpenDB(connector)

	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()

	require.NoError(t, db.PingContext(ctx))

	_, err = db.ExecContext(ctx, "CREATE TEMP TABLE posts (id int PRIMARY KEY, tags text[] NOT NULL)")
	require.NoError(t, err)

	t.Run("transaction commits", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		_, err = tx.ExecContext(ctx, "INSERT INTO posts (id, tags) VALUES ($1, $2)", 1, []string{"go", "pgx"})
		require.NoError(t, err)

		require.NoError(t, tx.Commit())
	})

	t.Run("array column scans into a slice through pgtype.Map", func(t *testing.T) {
		var tags []string

		row := db.QueryRowContext(ctx, "SELECT tags FROM posts WHERE id = $1", 1)
		require.NoError(t, row.Scan(pgtype.NewMap().SQLScanner(&tags)))
		assert.Equal(t, []string{"go", "pgx"}, tags)
	})

	t.Run("array column scans directly on Go 1.27+", func(t *testing.T) {
		testDirectArrayScan(ctx, t, db)
	})

	t.Run("UnwrapConn reaches *pgx.Conn through Conn.Raw", func(t *testing.T) {
		conn, err := db.Conn(ctx)
		require.NoError(t, err)

		defer conn.Close()

		err = conn.Raw(func(driverConn any) error {
			pgxConn, ok := UnwrapConn(driverConn)
			require.True(t, ok, "driver connection is %T", driverConn)

			var one int

			return pgxConn.QueryRow(ctx, "SELECT 1").Scan(&one)
		})
		require.NoError(t, err)
	})

	// GoFr opens the connector through otelsql, whose connection exposes the wrapped
	// one through Raw. rawWrapper stands in for it around a real pgx connection.
	t.Run("UnwrapConn reaches *pgx.Conn through a Raw wrapper", func(t *testing.T) {
		conn, err := db.Conn(ctx)
		require.NoError(t, err)

		defer conn.Close()

		err = conn.Raw(func(driverConn any) error {
			inner, ok := driverConn.(driver.Conn)
			require.True(t, ok)

			pgxConn, ok := UnwrapConn(rawWrapper{inner: rawWrapper{inner: inner}})
			require.True(t, ok)

			var one int

			return pgxConn.QueryRow(ctx, "SELECT 1").Scan(&one)
		})
		require.NoError(t, err)
	})
}

// TestIntegration_QueryExecMode shows the cached-plan failure after ALTER TABLE ADD
// COLUMN with the default mode, and that DB_QUERY_EXEC_MODE=exec avoids it. It runs
// under the same PGX_TEST_DSN condition as the test above.
func TestIntegration_QueryExecMode(t *testing.T) {
	raw := os.Getenv("PGX_TEST_DSN")
	if raw == "" {
		t.Skip("PGX_TEST_DSN not set")
	}

	for mode, wantErr := range map[string]bool{"": true, queryExecModeExec: false} {
		t.Run("mode="+mode, func(t *testing.T) {
			conf := configFromURL(t, raw)
			conf["DB_QUERY_EXEC_MODE"] = mode

			connector, _, err := New(conf).Connect()
			require.NoError(t, err)

			db := sql.OpenDB(connector)

			t.Cleanup(func() { _ = db.Close() })

			// One connection, so the statement cache is shared by every call.
			db.SetMaxOpenConns(1)

			ctx := context.Background()

			_, err = db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS exec_mode_t (id int)")
			require.NoError(t, err)

			t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS exec_mode_t") })

			read := func() error {
				rows, qErr := db.QueryContext(ctx, "SELECT * FROM exec_mode_t")
				if qErr != nil {
					return qErr
				}

				defer rows.Close()

				for rows.Next() {
				}

				return rows.Err()
			}

			require.NoError(t, read(), "caches the statement for SELECT *")

			_, err = db.ExecContext(ctx, "ALTER TABLE exec_mode_t ADD COLUMN extra int")
			require.NoError(t, err)

			err = read()
			if wantErr {
				require.ErrorContains(t, err, "cached plan must not change result type")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func configFromURL(t *testing.T, raw string) fakeConfig {
	t.Helper()

	u, err := url.Parse(raw)
	require.NoError(t, err)

	password, _ := u.User.Password()

	return fakeConfig{
		"DB_DIALECT":  "postgres",
		"DB_HOST":     u.Hostname(),
		"DB_PORT":     u.Port(),
		"DB_USER":     u.User.Username(),
		"DB_PASSWORD": password,
		"DB_NAME":     u.Path[1:],
		"DB_SSL_MODE": u.Query().Get("sslmode"),
	}
}
