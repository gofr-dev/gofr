// Package pgx runs GoFr's SQL datasource over the jackc/pgx/v5 driver instead of
// lib/pq, for the postgres, supabase and cockroachdb dialects.
//
// It reads the same DB_* configuration as GoFr's built-in PostgreSQL support and
// builds only a database/sql driver.Connector. It does not import GoFr core: GoFr's
// App.AddSQLDB opens the connector through GoFr's standard SQL datasource, so
// logging, metrics, health checks, transactions and pool sizing behave exactly as
// for the built-in driver.
//
//	app := gofr.New()
//	app.AddSQLDB(pgx.New(app.Config))
//	app.Run()
//
// On top of the built-in configuration it applies DB_TLS_CA_CERT, DB_TLS_CLIENT_CERT
// and DB_TLS_CLIENT_KEY as the libpq sslrootcert, sslcert and sslkey settings, and
// DB_QUERY_EXEC_MODE as pgx's default_query_exec_mode. GoFr's built-in connection,
// which opens first, also picks the default port by dialect. Older GoFr releases
// use 3306 for postgres and cockroachdb, so set DB_PORT explicitly with those.
//
// See https://gofr.dev/docs/datasources/pgx for the full configuration reference.
package pgx
