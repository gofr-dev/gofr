---
description: "Run GoFr's ctx.SQL over the pgx driver (jackc/pgx/v5) for PostgreSQL, Supabase and CockroachDB, configured with the same DB_* variables as the built-in driver."
nextjs:
  metadata:
    title: "pgx in GoFr — PostgreSQL over jackc/pgx"
    description: "Run GoFr's ctx.SQL over the pgx driver (jackc/pgx/v5) for PostgreSQL, Supabase and CockroachDB, configured with the same DB_* variables as the built-in driver."
---

# pgx

By default GoFr connects to PostgreSQL, Supabase and CockroachDB through the
`lib/pq` driver. The `pgx` datasource switches that connection to
[`jackc/pgx/v5`](https://github.com/jackc/pgx), reading the same `DB_*`
configuration.

Use it when you want what pgx offers over `lib/pq`:

- pgx's error type, `*pgconn.PgError`, which carries the SQLSTATE code, constraint name and other fields;
- pgx's type system for PostgreSQL arrays, `uuid`, `jsonb`, `numeric` and range types (see [Scanning PostgreSQL types](#scanning-postgresql-types));
- the pgx-only API (`SendBatch`, `CopyFrom`) on the same connection pool (see [Using the pgx API directly](#using-the-pgx-api-directly));
- client-certificate TLS for PostgreSQL through `DB_TLS_*`, which the built-in driver does not apply.

It is a separate, opt-in module, so `pgx` is added to your build only when you use
it. Once added, it behaves like any other GoFr SQL connection: `ctx.SQL`, query
logging, metrics, health checks, transactions and the `DB_MAX_*_CONNECTION` pool
settings all work the same.

## Setup

```shell
go get gofr.dev/pkg/gofr/datasource/pgx@latest
```

### Example

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/pgx"
)

func main() {
	app := gofr.New()

	// From here on ctx.SQL runs over pgx instead of lib/pq.
	app.AddSQLDB(pgx.New(app.Config))

	app.GET("/customers", func(ctx *gofr.Context) (any, error) {
		var count int

		err := ctx.SQL.QueryRowContext(ctx, "SELECT count(*) FROM customers").Scan(&count)

		return count, err
	})

	app.Run()
}
```

Set `DB_PORT` explicitly (`5432` for PostgreSQL and Supabase, `26257` for
CockroachDB), for example in `configs/.env`:

```dotenv
DB_DIALECT=postgres
DB_HOST=localhost
DB_PORT=5432
DB_USER=postgres
DB_PASSWORD=password
DB_NAME=postgres
```

GoFr's configuration warnings, such as an invalid `DB_CONNECT_TIMEOUT`, are logged by
GoFr itself; the module has no logger of its own.

Call `app.AddSQLDB` before `app.Migrate`, so migrations run over the pgx connection.

## Configuration

The module reads the same variables as GoFr's built-in PostgreSQL support.

| Variable | Description | Default |
|----------|-------------|---------|
| `DB_DIALECT` | `postgres`, `supabase` or `cockroachdb`. Any other value, or no value, is an error. | — |
| `DB_HOST` | Database host. If it is empty, GoFr logs a warning and connects to the local machine. | `localhost`; Supabase: `db.<SUPABASE_PROJECT_REF>.supabase.co` |
| `DB_PORT` | Database port. Set it explicitly: `5432` for `postgres` and `supabase`, `26257` for `cockroachdb`. GoFr's built-in `lib/pq` connection, which opens first, dials port `3306` when it is unset (see [Startup behavior](#startup-behavior)). | The module falls back to `5432` (`26257` for `cockroachdb`), but do not rely on it |
| `DB_USER` | Username. | — |
| `DB_PASSWORD` | Password. | — |
| `DB_NAME` | Database name. | Supabase: `postgres` |
| `DB_SSL_MODE` | pgx/libpq SSL mode: `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`. For Supabase, see below. | `disable` |
| `DB_CONNECT_TIMEOUT` | Whole seconds allowed for establishing a connection. Unset or `0` means GoFr sets no timeout. A negative or non-numeric value logs a warning and is ignored. | `0` |
| `DB_QUERY_EXEC_MODE` | pgx's `default_query_exec_mode`: `cache_statement`, `cache_describe`, `describe_exec`, `exec` or `simple_protocol`. Any other value is an error. See [Prepared statements and schema changes](#prepared-statements-and-schema-changes). | Unset: pgx's default, `cache_statement` |
| `DB_TLS_CA_CERT` | Path to the CA certificate used to verify the server (`sslrootcert`). The built-in `lib/pq` connection uses it only with `verify-ca` and `verify-full`; for pgx, see [TLS](#tls). | — |
| `DB_TLS_CLIENT_CERT` | Path to the client certificate for mutual TLS (`sslcert`). Must be set together with `DB_TLS_CLIENT_KEY`. **pgx only.** | — |
| `DB_TLS_CLIENT_KEY` | Path to the client private key for mutual TLS (`sslkey`). Must be set together with `DB_TLS_CLIENT_CERT`. **pgx only.** | — |
| `DB_MAX_IDLE_CONNECTION` / `DB_MAX_OPEN_CONNECTION` | Pool sizing, applied by GoFr exactly as for the built-in driver. | `2` / `0` (unlimited) |

If `DB_PORT` is unset, the module's fallback port follows the dialect, but GoFr's
built-in driver defaults it to `3306` for every dialect, so always set it.

### TLS

The `DB_TLS_*` certificates are used only when TLS is on:

- With `DB_SSL_MODE=disable` (the default), setting any `DB_TLS_*` key is an error,
  so certificates are never silently ignored on a plaintext connection. This does
  not apply to Supabase, which never uses `disable` (see below).
- With `allow` or `prefer`, the connection may be encrypted, but the server
  certificate is not verified, even when `DB_TLS_CA_CERT` is set.
- With `require` and `DB_TLS_CA_CERT`, pgx verifies the server certificate against
  that CA, as `verify-ca` does. `verify-full` also checks the host name.
- With `verify-ca` or `verify-full` and no `DB_TLS_CA_CERT`, pgx verifies against
  the system's CA pool.
- `DB_TLS_CA_CERT=system` is pgx's special value: it verifies against the system's
  CA pool and turns on `verify-full`.

Setting only one of `DB_TLS_CLIENT_CERT` and `DB_TLS_CLIENT_KEY` is also an error.

### What happens on an error

A configuration error (an unsupported dialect, the TLS combinations above, or a value pgx cannot parse) stops the connection from opening. The error
is logged, and it never contains the password. `ctx.SQL` is left unset, which
means:

- the health check has no SQL entry at all (it does not report the database as down);
- a handler that calls `ctx.SQL` panics, and GoFr answers that request with a 500;
- `app.AddDBResolver` stops the app, because it needs a primary connection.

Check the startup logs for the `failed to initialize SQL connector` error.

### libpq environment variables and files

Like `lib/pq`, pgx fills in settings that GoFr leaves empty from the standard
libpq environment variables and files:

- Host, port, database and SSL mode always come from the `DB_*` variables. Set
  `DB_USER` too: an empty user is left to pgx's own default.
- With `DB_PASSWORD` empty, pgx reads the password from `PGPASSFILE` or `~/.pgpass`.
- With `DB_CONNECT_TIMEOUT` unset, `0` or invalid, `PGCONNECT_TIMEOUT` applies if it is set.
- With `DB_TLS_*` unset, `PGSSLROOTCERT`, `PGSSLCERT` and `PGSSLKEY`, or the files
  `~/.postgresql/root.crt`, `postgresql.crt` and `postgresql.key`, are used. A
  `root.crt` there makes `require` verify the server, as above.
- Settings GoFr does not set at all, such as `PGAPPNAME`, `PGOPTIONS` and `PGTZ`, are applied as they are.

### Supabase

With `DB_DIALECT=supabase` the module applies GoFr's built-in Supabase defaults:

- if `DB_HOST` is empty, the host is `db.<SUPABASE_PROJECT_REF>.supabase.co`;
- if `DB_NAME` is empty, the database is `postgres`;
- if `DB_PORT` is empty, the port is `5432`;
- the connection is always encrypted. `DB_SSL_MODE` values `disable`, `allow`,
  `prefer`, an unset value, or any other value are replaced by `require`, and a warning is logged. `verify-ca` and
  `verify-full` are kept, because they are stricter. The built-in driver keeps
  them only when `DB_TLS_CA_CERT` is set. Without it, GoFr logs that it uses `require`; that applies to the
  built-in connection, not to pgx.

An explicit `DB_HOST`, `DB_NAME` or `DB_PORT` always wins.
`SUPABASE_CONNECTION_TYPE` is not read.

Connect directly, or through Supabase's **session** pooler: set `DB_HOST` and
`DB_PORT` (`5432`) to the pooler's address and `DB_USER` to `postgres.<project-ref>`.
The **transaction** pooler (port `6543`) is not supported yet. pgx caches prepared
statements on each connection, which a transaction-mode pooler does not allow.

### Prepared statements and schema changes

By default pgx caches a prepared statement per connection. After a schema change
such as `ALTER TABLE ... ADD COLUMN`, a `SELECT *` on a connection that already
cached it fails with `cached plan must not change result type (SQLSTATE 0A000)`.
This can happen during a rolling deploy whose migration adds a column: pooled
connections opened before the migration keep the old plan until they are replaced.
A pooler in transaction mode, such as PgBouncer, can break the cache too: the next
transaction may run on a different server connection, where the statement pgx
cached does not exist.

Set `DB_QUERY_EXEC_MODE` to opt out of the statement cache:

- `exec` sends each query with its arguments in one round trip and does not cache
  a prepared statement;
- `simple_protocol` sends the query as text with the arguments interpolated by the
  client, which also works behind poolers that reject the extended protocol.

`cache_statement` (the default), `cache_describe` and `describe_exec` are also
accepted. Any other value makes `AddSQLDB` fail with `pgx: invalid DB_QUERY_EXEC_MODE`,
because GoFr core does not know this key and would not report it.

## Switching from lib/pq

- Database errors become `*pgconn.PgError` instead of `*pq.Error`, so code that
  checks for `*pq.Error` stops matching:

  ```go
  import "github.com/jackc/pgx/v5/pgconn"

  var pgErr *pgconn.PgError
  if errors.As(err, &pgErr) && pgErr.Code == "23505" {
  	// unique_violation
  }
  ```

- Columns of PostgreSQL types may need a wrapper to scan; see the next section.
- With a DBResolver (read/write splitting, see the end of
  [Connecting to MySQL](/docs/quick-start/connecting-mysql)), only the
  primary uses pgx. Replicas are still opened with the built-in `lib/pq`
  driver, so replica connections ignore `DB_TLS_CLIENT_*` and use `DB_TLS_CA_CERT` only with
  `verify-ca` and `verify-full`, and `UnwrapConn` (below) cannot reach
  a pgx connection on them. Call `app.AddSQLDB` **before** `app.AddDBResolver`:
  `AddSQLDB` replaces whatever `ctx.SQL` holds, so calling it afterwards closes the
  resolver and silently drops read/write splitting.

## Scanning PostgreSQL types

Before Go 1.27, `database/sql` converts each column to a basic value before your
`Scan` sees it. A PostgreSQL array, range, `uuid` or `numeric` column therefore
arrives as a string. Wrap the destination with pgx's type map to scan it into a Go
type:

```go
import "github.com/jackc/pgx/v5/pgtype"

var tags []string

err := ctx.SQL.QueryRowContext(ctx, "SELECT tags FROM posts WHERE id = $1", id).
	Scan(pgtype.NewMap().SQLScanner(&tags))
```

From Go 1.27, `database/sql` lets the driver scan directly, so `Scan(&tags)` works
without the wrapper. The wrapper keeps working on every version.

## Using the pgx API directly

`ctx.SQL` is a `database/sql` connection, so everything in the GoFr SQL docs works
unchanged. For pgx-only calls such as `SendBatch` or `CopyFrom`, take a connection
from the pool and reach the underlying `*pgx.Conn`:

```go
import (
	"errors"

	"github.com/jackc/pgx/v5"

	"gofr.dev/pkg/gofr"
	gofrpgx "gofr.dev/pkg/gofr/datasource/pgx"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
)

func copyUsers(ctx *gofr.Context, rows [][]any) error {
	db, ok := ctx.SQL.(*gofrSQL.DB)
	if !ok {
		return errors.New("ctx.SQL is not a single gofr SQL connection")
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	return conn.Raw(func(driverConn any) error {
		pgxConn, ok := gofrpgx.UnwrapConn(driverConn)
		if !ok {
			return errors.New("connection is not a pgx connection")
		}

		_, err := pgxConn.CopyFrom(ctx, pgx.Identifier{"users"}, []string{"id", "name"}, pgx.CopyFromRows(rows))

		return err
	})
}
```

GoFr wraps every SQL connection for tracing, so the `driverConn` passed to `Raw`
is GoFr's tracing wrapper, not pgx's connection. `UnwrapConn` removes that
wrapper (and any other wrapper with a `Raw() driver.Conn` method) and returns the
`*pgx.Conn`. A direct `driverConn.(*stdlib.Conn)` assertion panics; its comma-ok
form reports false.

Note the following:

- The `*gofrSQL.DB` assertion only works when `ctx.SQL` is GoFr's own SQL
  connection. It fails when `ctx.SQL` is a DBResolver or a mock in tests, so always
  check the `ok` value.
- Calls made on `*pgx.Conn` bypass GoFr: they do not appear in GoFr's query logs,
  query metrics or traces.

## Startup behavior

When `DB_DIALECT` is set, `gofr.New()` first opens its built-in `lib/pq` connection
from the `DB_*` variables, pings it, and starts its background retry, which pings
again. `app.AddSQLDB` then closes that connection and replaces it with the pgx one,
so nothing leaks. It does cost extra connection attempts at startup:

- the first ping can take as long as the operating system's connect timeout when
  the database is unreachable and `DB_CONNECT_TIMEOUT` is unset;
- closing waits up to 5 seconds for the retry to stop, and logs a warning if it
  has not.

**Connection errors that show a port after the host come from that discarded
`lib/pq` connection.** They can be ignored when pgx connects. Both connections log
a `connected` line; pgx's is the one with no port after the host, because the
connector, not GoFr, chooses the port. Typical causes are settings only pgx handles:

- `DB_PORT` unset: the built-in driver dials port `3306`;
- a password with a space, a leading quote or a backslash, which the built-in
  driver does not quote (for example `missing "=" after ... in connection info
  string`);
- a server that requires the client certificate from `DB_TLS_*`.

Other messages are not from the discarded connection and apply to the pgx
connection: an invalid `DB_CONNECT_TIMEOUT`, the Supabase SSL override (except for
`verify-ca` and `verify-full`, which pgx keeps) and
`failed to initialize SQL connector`. GoFr logs the first two once; the module does
not repeat them.
