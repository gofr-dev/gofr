# Cloud SQL datasource

`cloudsql` is a GoFr SQL datasource for **Google Cloud SQL** (Postgres and MySQL).
It is built on top of GoFr's standard SQL datasource — it does not reimplement any
SQL behavior — and adds **IAM database authentication** via the
[Cloud SQL Go Connector](https://github.com/GoogleCloudPlatform/cloud-sql-go-connector).

It supports, with a single `DB_AUTH` switch and no code change:

- **IAM database authentication** on the cloud (no static password, no Cloud SQL
  Auth Proxy sidecar) — credentials resolve via Application Default Credentials,
  which works with Workload Identity Federation.
- **Username/password** for local development — when IAM auth is off the datasource
  is GoFr's standard SQL connection.

It is published as a separate module so the GCP SDK dependencies are only pulled in
by applications that actually use Cloud SQL — the GoFr core stays lean.

## Install

```bash
go get gofr.dev/pkg/gofr/datasource/cloudsql
```

## Usage

The same one line works locally and on GCP — only configuration changes:

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/cloudsql"
)

func main() {
	app := gofr.New()

	app.AddSQLDB(cloudsql.New(app.Config))

	app.Run()
}
```

Once added, `app.SQL()` / `ctx.SQL` behave like any other GoFr SQL connection,
including query logging, metrics and health checks.

## Configuration

| Env var               | Description                                                          |
|-----------------------|----------------------------------------------------------------------|
| `DB_HOST`             | Instance connection name `project:region:instance` (IAM), or host (standard) |
| `DB_DIALECT`          | `postgres` or `mysql`                                                |
| `DB_NAME`             | Database name                                                        |
| `DB_USER`             | IAM principal (SA email without `.gserviceaccount.com`), or DB user  |
| `DB_AUTH`             | `iam` enables IAM auth; `password` or unset uses standard username/password. Case-insensitive; with any other value GoFr logs an error and SQL is not set up, unless `DB_IAM_AUTH=true` is also set |
| `DB_IAM_AUTH`         | Deprecated: the older switch. `true` still enables IAM auth and wins over `DB_AUTH=password` or an unsupported `DB_AUTH` value, with a warning to set `DB_AUTH=iam` |
| `DB_PASSWORD`         | Only used for username/password auth                                  |
| `DB_CLOUDSQL_IP_TYPE` | `PUBLIC` (default), `PRIVATE` or `PSC`                                |
| `DB_MAX_IDLE_CONNECTION` / `DB_MAX_OPEN_CONNECTION` | Pool sizing; zero uses GoFr defaults    |
| `DB_CONN_MAX_LIFETIME` / `DB_CONN_MAX_IDLE_TIME` | Pool time limits as Go durations such as `30m`; unset means no limit |

On Postgres, `DB_HOST`, `DB_USER` and `DB_NAME` follow libpq quoting in the connection string: a
value holding a space, a quote or a backslash is single quoted and escaped, while a value already
written the way libpq reads it is passed through and arrives decoded — `'x'` as `x`, `my\ db` as
`my db`, `a\\b` as `a\b`. Plain values are sent unchanged.

## How it works

`New` returns a `*Connector` that GoFr drives via `AddSQLDB`, which calls its
`Connect` method. When `DB_AUTH` is `password` or unset (and `DB_IAM_AUTH` is not
`true`), `Connect` returns a nil connector, so `AddSQLDB` keeps GoFr's standard env-configured SQL datasource
(username/password) untouched. When IAM auth is requested, `Connect` builds a
`database/sql` `driver.Connector` that dials through the Cloud SQL connector
(Postgres via pgx, MySQL via go-sql-driver) plus a cleanup that tears down the
dialer's background credential refresh.

`AddSQLDB` hands the `*Connector` the app's logger through `UseLogger`, and `Connect` then logs the warning for
`DB_IAM_AUTH=true` combined with `DB_AUTH=password` or an unsupported value. GoFr versions whose `AddSQLDB` does not
call `UseLogger` skip the warning, unless you call `UseLogger` yourself with a logger that has a `Warnf` method.

GoFr core does the wrapping: `AddSQLDB` opens the connector through GoFr's standard
SQL datasource (`sql.NewSQLFromConnector`), so logging, metrics, health checks and
transactions behave identically and no SQL behavior is duplicated. Crucially this
module imports only `database/sql/driver` and the GCP SDK — never `gofr.dev` — so
the cloud SDK stays out of apps that don't use it.

## Extending to other cloud providers

This module is the reference implementation of a GoFr "managed SQL" provider. AWS
RDS/Aurora and Azure Database can be added as their own leaf modules without any
change to GoFr core, following the same contract. See the developer guide in
[`doc.go`](./doc.go) for the AWS/Azure token-refresh pattern.

See the runnable [example](../../../../examples/using-cloudsql).
