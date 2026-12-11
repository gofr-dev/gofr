---
description: "Connect a GoFr service to MySQL, PostgreSQL, or SQLite via env-var configs. The framework manages the connection and exposes ctx.SQL with traces and metrics."
nextjs:
  metadata:
    title: "Dealing with SQL in GoFr — MySQL, Postgres, SQLite"
    description: "Connect a GoFr service to MySQL, PostgreSQL, or SQLite via env-var configs. The framework manages the connection and exposes ctx.SQL with traces and metrics."
---

# Dealing with SQL

GoFr simplifies the process of connecting to SQL databases where one needs to add respective configs in .env,
which allows connecting to different SQL dialects(MySQL, PostgreSQL, SQLite) without going into complexity of configuring connections.

With GoFr, connecting to different SQL databases is as straightforward as setting the DB_DIALECT environment variable to the respective dialect.

If `DB_DIALECT` is not set, GoFr does not initialize SQL and `ctx.SQL` is nil, so an app can guard on `ctx.SQL == nil`.
GoFr logs an error at startup when `DB_DIALECT` is missing but `DB_HOST` or `DB_NAME` is set, since that usually means the dialect was forgotten.
Likewise, when `DB_DIALECT` is a networked dialect (`mysql`, `postgres`, `cockroachdb`, or `supabase` without `SUPABASE_PROJECT_REF`)
and `DB_HOST` is empty, GoFr logs an error and does not initialize SQL, rather than connecting to a default or local host.

## Usage for PostgreSQL and MySQL
To connect with PostgreSQL, set `DB_DIALECT` to `postgres`. Similarly, To connect with MySQL, simply set `DB_DIALECT` to `mysql`.

```dotenv
DB_HOST=localhost
DB_USER=root
DB_PASSWORD=root123
DB_NAME=test_db
DB_PORT=3306

DB_DIALECT=postgres
```

On PostgreSQL, Supabase and CockroachDB, every value that goes into the libpq connection string is
quoted when it is empty or holds a space, a single quote or a backslash, and passed through
unchanged when it is already quoted or escaped: that covers `DB_HOST`, `DB_PORT`, `DB_USER`,
`DB_PASSWORD`, `DB_NAME` and `DB_SSL_MODE`. Keep the raw value in `.env` — a password such as
`p@ss w0rd` or `ab\cd` works as it is.

`DB_TLS_CA_CERT`, when set, is added to that connection string as `sslrootcert`, so with
`DB_SSL_MODE=verify-ca` or `verify-full` the server certificate is checked against the CA file you
name. With `DB_SSL_MODE=require` the certificate is also checked against it, but only if the file
exists: a missing file is ignored in that mode, so check the path.

For Supabase, GoFr used to lower `DB_SSL_MODE=verify-ca` and `verify-full` to `require`. It now
keeps them. Supabase serves a certificate signed by its own CA, so with either mode set
`DB_TLS_CA_CERT` to Supabase's root certificate (download it from the database settings in the
Supabase dashboard). Without it the connection fails with an `x509: certificate signed by unknown
authority` error.

## Usage for SQLite
To connect with SQLite, set `DB_DIALECT` to `sqlite` and `DB_NAME` to the name of your DB File. If the DB file already exists then it will be used otherwise a new one will be created.

```dotenv
DB_NAME=test.db

DB_DIALECT=sqlite
```

## Setting Max open and Idle Connections

To set max open and idle connection for any MySQL, PostgreSQL, SQLite.
Add the following configs in `.env` file.

```dotenv
DB_MAX_IDLE_CONNECTION=5 // Default 2
DB_MAX_OPEN_CONNECTION=5 // Default unlimited
DB_CONN_MAX_LIFETIME=30m // Default no limit
DB_CONN_MAX_IDLE_TIME=5m // Default no limit
```

`DB_CONN_MAX_LIFETIME` and `DB_CONN_MAX_IDLE_TIME` take a Go duration (`30s`, `5m`, `1h`). Use them when a proxy, load balancer or
managed database closes old or idle connections on its side, so GoFr recycles them first. A value under `1s` logs a warning, because
every query may then open a new connection. Read replicas added through `dbresolver` use the same two values as the primary.

> ##### Check out the example on how to add configuration for SQL in GoFr: [Visit GitHub](https://github.com/gofr-dev/gofr/blob/main/examples/http-server/configs/.env)

## Keeping query arguments out of logs and traces

At `LOG_LEVEL=DEBUG`, GoFr logs every query together with its arguments, which can include personal data or
secrets. Set `DB_REDACT_ARGS=true` to replace each argument with `*****`, so the log still shows how many
arguments a query had but not their values:

```dotenv
DB_REDACT_ARGS=true // Default false
```

`DB_REDACT_ARGS` applies to the SQL datasource GoFr creates from config. A connection passed to `NewSQLFromDB` is not redacted.

The query text itself is still logged and traced, so pass sensitive values as arguments (`?` / `$1`) rather than
building them into the query string. Trace spans carry only the query text, never its arguments.

## Transactions

`ctx.SQL.Begin()` starts a transaction. Every statement run on the returned transaction is logged and
recorded in the `app_sql_stats` metric, the same as a statement run on `ctx.SQL` directly. Besides
`Exec`, `Query`, `QueryRow` and `Prepare`, the transaction has context-aware variants
(`ExecContext`, `QueryContext`, `QueryRowContext`, `PrepareContext`) and a `Select` that binds rows
into a slice or struct exactly like `ctx.SQL.Select`.

```go
func Transfer(ctx *gofr.Context) (any, error) {
	tx, err := ctx.SQL.Begin()
	if err != nil {
		return nil, err
	}

	defer tx.Rollback() // returns sql.ErrTxDone, and is not recorded, once Commit has succeeded

	if _, err = tx.ExecContext(ctx, "UPDATE accounts SET balance = balance - ? WHERE id = ?", 100, 1); err != nil {
		return nil, err
	}

	if _, err = tx.ExecContext(ctx, "UPDATE accounts SET balance = balance + ? WHERE id = ?", 100, 2); err != nil {
		return nil, err
	}

	var balances []int

	tx.Select(ctx, &balances, "SELECT balance FROM accounts WHERE id IN (?, ?)", 1, 2)

	return balances, tx.Commit()
}
```

`Begin` starts the transaction with `context.Background()`, so the request's deadline does not end
the transaction itself; only the statements given `ctx` are bound to it. To tie the whole
transaction to the request, or to set the isolation level or a read-only transaction, use
`BeginTxContext` on the SQL datasource. If the request context is canceled before `Commit`,
`database/sql` rolls the transaction back and `Commit` then returns `sql.ErrTxDone`. `BeginTxContext` returns the same logging transaction as `Begin`;
the `BeginTx` that `*gofrSQL.DB` inherits from `*sql.DB` still returns a plain `*sql.Tx`, whose
statements are not logged or recorded in `app_sql_stats`.

```go
import (
	"database/sql"

	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
)

db, ok := ctx.SQL.(*gofrSQL.DB)
if !ok {
	return nil, errors.New("BeginTxContext needs the built-in SQL datasource")
}

tx, err := db.BeginTxContext(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
```

The type assertion works when `ctx.SQL` is the built-in SQL datasource. It fails when the
datasource is wrapped, for example by the [DBResolver](/docs/quick-start/connecting-mysql), and with
`container.NewMockContainer` in tests.

## Related production guides

- **Connection Pooling**: [Tune `DB_MAX_OPEN_CONNECTION` and friends for production load](/docs/guides/connection-pooling) — sizing pools to match traffic and DB capacity.
