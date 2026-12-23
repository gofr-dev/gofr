# pgx datasource

`pgx` runs GoFr's SQL datasource (`ctx.SQL`) over
[`jackc/pgx/v5`](https://github.com/jackc/pgx) instead of `lib/pq`, for
PostgreSQL, Supabase and CockroachDB. It reads the same `DB_*` configuration as
GoFr's built-in PostgreSQL support, and adds the `DB_TLS_CLIENT_*` certificate settings.

It is published as a separate module, so pgx is only added to applications that
use it. The module does not import GoFr core.

## Install

```bash
go get gofr.dev/pkg/gofr/datasource/pgx@latest
```

## Usage

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/pgx"
)

func main() {
	app := gofr.New()

	app.AddSQLDB(pgx.New(app.Config))

	app.Run()
}
```

Set `DB_PORT` explicitly (`5432`, or `26257` for CockroachDB):

```dotenv
DB_DIALECT=postgres
DB_HOST=localhost
DB_PORT=5432
DB_USER=postgres
DB_PASSWORD=password
DB_NAME=postgres
```

GoFr logs configuration warnings itself; the module has no logger of its own.

## Configuration

| Env var | Description | Default |
|---------|-------------|---------|
| `DB_DIALECT` | `postgres`, `supabase` or `cockroachdb`; anything else is an error | — |
| `DB_HOST` | Database host; empty means the local machine | `localhost`; Supabase: `db.<SUPABASE_PROJECT_REF>.supabase.co` |
| `DB_PORT` | Database port; older GoFr releases dial `3306` for `postgres` and `cockroachdb` on their built-in `lib/pq` connection when it is unset, so set it explicitly with those | `5432`; `26257` for `cockroachdb` |
| `DB_USER` / `DB_PASSWORD` | Credentials | — |
| `DB_NAME` | Database name | Supabase: `postgres` |
| `DB_SSL_MODE` | `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full`; Supabase keeps `verify-ca`/`verify-full` and turns any other value into `require` | `disable` |
| `DB_CONNECT_TIMEOUT` | Whole seconds; unset or `0` means none; negative or invalid is ignored (GoFr logs a warning) | `0` |
| `DB_QUERY_EXEC_MODE` | `cache_statement`, `cache_describe`, `describe_exec`, `exec` or `simple_protocol` (pgx `default_query_exec_mode`); any other value is an error | unset: `cache_statement` |
| `DB_TLS_CA_CERT` | CA certificate path (`sslrootcert`); an error with `DB_SSL_MODE=disable` | — |
| `DB_TLS_CLIENT_CERT` / `DB_TLS_CLIENT_KEY` | Client certificate and key paths (`sslcert`, `sslkey`); set both or neither; an error with `DB_SSL_MODE=disable` | — |
| `DB_MAX_IDLE_CONNECTION` / `DB_MAX_OPEN_CONNECTION` | Pool sizing, applied by GoFr | `2` / `0` |

For pgx-only calls (`SendBatch`, `CopyFrom`), take a `*sql.Conn` from the pool and
call `pgx.UnwrapConn` inside `Raw`. GoFr's tracing wraps the driver connection, so a
direct `driverConn.(*stdlib.Conn)` assertion panics; its comma-ok form reports false.

The Supabase transaction pooler (port 6543) is not supported yet; use the direct
connection or the session pooler.

pgx caches prepared statements per connection. After `ALTER TABLE ... ADD COLUMN`, a
`SELECT *` on a pooled connection that cached it fails with `cached plan must not
change result type (SQLSTATE 0A000)`, for example during a rolling deploy whose
migration adds a column. PgBouncer in transaction mode has the same problem. Set
`DB_QUERY_EXEC_MODE=exec` or `simple_protocol` to opt out.

Full documentation: https://gofr.dev/docs/datasources/pgx

## How it works

`New` returns a `Connector`. `App.AddSQLDB` calls its `Connect` method, which turns
the configuration into a pgx connection string, parses it with `pgx.ParseConfig`
and returns `stdlib.GetConnector(config)`, a plain `database/sql/driver.Connector`.
GoFr opens that connector through its standard SQL datasource, so query logging,
metrics, tracing, health checks, transactions and pool sizing are GoFr's own.
Nothing is dialed until GoFr pings the new pool.
