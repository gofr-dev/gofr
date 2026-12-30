---
description: "Connect GoFr to MySQL, MariaDB, PostgreSQL, or Supabase via env vars. GoFr auto-initializes the SQL client and exposes it on ctx.SQL with traces and metrics."
nextjs:
  metadata:
    title: "Connecting MySQL in GoFr — Quick-Start SQL Setup"
    description: "Connect GoFr to MySQL, MariaDB, PostgreSQL, or Supabase via env vars. GoFr auto-initializes the SQL client and exposes it on ctx.SQL with traces and metrics."
---

# Connecting to MySQL

Just like Redis, GoFr supports connection to various SQL-compatible databases (MySQL, MariaDB, PostgreSQL, and Supabase) based on configuration variables.

## MySQL/MariaDB

### Setup

Users can run MySQL/MariaDB and create a database locally using the following Docker command:

```bash
docker run --name gofr-mysql -e MYSQL_ROOT_PASSWORD=root123 -e MYSQL_DATABASE=test_db -p 3306:3306 -d mysql:8.0.30
```

MySQL takes ~10–15 seconds to bootstrap. Wait for it to be ready before running the next command:

```bash
until docker exec gofr-mysql mysqladmin ping -uroot -proot123 --silent; do sleep 2; done
```

Access the `test_db` database and create a table customer with columns `id` and `name`. Change MySQL to MariaDB as needed:

```bash
docker exec gofr-mysql mysql -uroot -proot123 test_db -e "CREATE TABLE customers (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(255) NOT NULL);"
```

Now that the database with the table is ready, we can connect our GoFr server to MySQL/MariaDB. 

### Configuration & Usage

After adding MySQL/MariaDB configs `.env` will be updated to the following. Use ```DB_DIALECT=mysql``` for both MySQL and MariaDB.

```dotenv
# configs/.env
APP_NAME=test-service
HTTP_PORT=8000

REDIS_HOST=localhost
REDIS_PORT=2002
REDIS_PASSWORD=password

DB_HOST=localhost
DB_USER=root
DB_PASSWORD=root123
DB_NAME=test_db
DB_PORT=3306
DB_DIALECT=mysql
DB_CHARSET=utf8 #(optional)
```

### TLS/SSL Configuration

GoFr supports secure TLS connections to MySQL/MariaDB databases. Configure TLS by setting the `DB_SSL_MODE` environment variable and optionally providing certificate paths for enhanced security.

#### Available SSL Modes

| SSL Mode | Description |
|----------|-------------|
| `disable` | No TLS encryption (default) |
| `preferred` | Attempts TLS, falls back to plain connection if unavailable |
| `require` | Enforces TLS but skips certificate validation |
| `skip-verify` | Enforces TLS without validating server certificate |
| `verify-ca` | Enforces TLS and validates server certificate against CA |
| `verify-full` | Enforces TLS with full certificate validation (including hostname) |

#### TLS Environment Variables

| Variable | Required | Description |
|----------|----------|-------------|
| `DB_SSL_MODE` | No | TLS mode (defaults to `disable`) |
| `DB_TLS_CA_CERT` | Conditional | Path to CA certificate (required for `verify-ca`/`verify-full`) |
| `DB_TLS_CLIENT_CERT` | No | Path to client certificate (for mutual TLS) |
| `DB_TLS_CLIENT_KEY` | No | Path to client private key (for mutual TLS) |

#### Example Configuration

```dotenv
# configs/.env
DB_HOST=localhost
DB_USER=root
DB_PASSWORD=root123
DB_NAME=test_db
DB_PORT=3306
DB_DIALECT=mysql

# Basic TLS (no certificate validation)
DB_SSL_MODE=require

# OR with CA certificate validation (production)
DB_SSL_MODE=verify-ca
DB_TLS_CA_CERT=/path/to/ca-cert.pem

# OR with mutual TLS (enhanced security)
DB_SSL_MODE=verify-full
DB_TLS_CA_CERT=/path/to/ca-cert.pem
DB_TLS_CLIENT_CERT=/path/to/client-cert.pem
DB_TLS_CLIENT_KEY=/path/to/client-key.pem
```

## PostgreSQL

GoFr connects to PostgreSQL through the `lib/pq` driver. To use the `jackc/pgx` driver instead, with the same configuration, see [pgx](/docs/datasources/pgx).

### Setup

Users can run PostgreSQL and create a database locally using the following Docker command:

```bash
docker run --name gofr-postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=test_db -p 5432:5432 -d postgres:14
```

Access `test_db` database and create a table customer with columns `id` and `name`:

```bash
docker exec gofr-postgres psql -U postgres test_db -c "CREATE TABLE customers (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);"
```

### Configuration & Usage

After adding PostgreSQL configs, `.env` will be updated to the following:

```dotenv
# configs/.env
APP_NAME=test-service
HTTP_PORT=8000

REDIS_HOST=localhost
REDIS_PORT=2002
REDIS_PASSWORD=password

DB_HOST=localhost
DB_USER=postgres
DB_PASSWORD=postgres
DB_NAME=test_db
DB_PORT=5432
DB_DIALECT=postgres
DB_SSL_MODE=disable #(optional, defaults to disable)
```

### Hosted PostgreSQL

A hosted PostgreSQL database uses the same `postgres` dialect, so no local container is needed. When the provider accepts only TLS connections, set `DB_SSL_MODE` to `require`, because it defaults to `disable`. Use `verify-full` to also check the server certificate.

The following example connects to a [Prisma Postgres](https://www.prisma.io/postgres) database. Running `npx create-db@latest` creates a temporary one and prints its connection string. For another provider, take the host, user, password and database name from its connection string.

```dotenv
# configs/.env
APP_NAME=test-service
HTTP_PORT=8000

DB_HOST=db.prisma.io
DB_USER=your_database_user
DB_PASSWORD=your_database_password
DB_NAME=postgres
DB_PORT=5432
DB_DIALECT=postgres
DB_SSL_MODE=require
```

Create the `customers` table with `psql` and the same connection string:

```bash
psql "postgres://your_database_user:your_database_password@db.prisma.io:5432/postgres?sslmode=require" -c "CREATE TABLE customers (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);"
```

Use the provider's direct connection host, as in this example. GoFr's PostgreSQL driver (`lib/pq`) prepares a query that has arguments and runs it in two separate round trips. Through a connection pooler in transaction mode, such a query can fail intermittently with `pq: unnamed prepared statement does not exist`.

## Supabase

[Supabase](https://supabase.com) is an open-source Firebase alternative that provides a PostgreSQL database with additional features. GoFr supports connecting to Supabase databases with specialized configuration.

### Setup

To use Supabase with GoFr:

1. Sign up for a [Supabase account](https://supabase.com)
2. Create a new project
3. Get your connection information from the Supabase dashboard:
   - Project Reference ID
   - Database Password
   - Region (for pooled connections)

### Configuration & Usage

GoFr provides three connection types for Supabase:

1. **Direct Connection**: Standard connection to the database
2. **Session Pooler**: Connection via Supabase's connection pooler (maintains session variables)
3. **Transaction Pooler**: Connection via Supabase's transaction pooler (resets session variables)

Add Supabase configuration to your `.env` file:

```dotenv
# configs/.env
APP_NAME=test-service
HTTP_PORT=8000

# Supabase configuration
DB_DIALECT=supabase
DB_USER=postgres
DB_PASSWORD=your_database_password
DB_NAME=postgres
DB_PORT=5432      # Optional, defaults based on connection type
DB_SSL_MODE=require  # Optional; raised to at least "require" for Supabase (verify-ca and verify-full need DB_TLS_CA_CERT)

# Supabase-specific configs
SUPABASE_PROJECT_REF=your_project_ref_id
SUPABASE_CONNECTION_TYPE=direct  # Options: direct, session, transaction
SUPABASE_REGION=us-east-1  # Required for pooled connections
```

To have the server certificate verified, set `DB_SSL_MODE` to `verify-ca` or `verify-full` and `DB_TLS_CA_CERT` to the path of Supabase's root certificate, which you can download from the database settings in the Supabase dashboard. Without `DB_TLS_CA_CERT`, GoFr logs a warning and uses `require`, which encrypts the connection but does not verify the certificate.

Alternatively, you can provide a full connection string:

```dotenv
DB_DIALECT=supabase
DB_URL=postgresql://postgres:your_password@db.your_project_ref.supabase.co:5432/postgres
```

#### Connection Types

- **Direct** (`SUPABASE_CONNECTION_TYPE=direct`): Connects directly to your database at `db.[PROJECT_REF].supabase.co:5432`
- **Session Pooler** (`SUPABASE_CONNECTION_TYPE=session`): Uses Supabase's connection pooler at `aws-0-[REGION].pooler.supabase.co:5432`
- **Transaction Pooler** (`SUPABASE_CONNECTION_TYPE=transaction`): Uses Supabase's transaction pooler at `aws-0-[REGION].pooler.supabase.co:6543`

**Note:** For pooled connections, the `SUPABASE_REGION` parameter is required.

## Database Usage Example

For all supported SQL databases, GoFr provides a consistent API to interact with your data.

Now, in the following example, we'll store customer data using **POST** `/customer` and then use **GET** `/customer` to retrieve the same.
We will be storing the customer data with `id` and `name`.

After adding code to add and retrieve data from the SQL datastore, `main.go` will be updated to the following.
```go
package main

import (
	"errors"

	"github.com/redis/go-redis/v9"

	"gofr.dev/pkg/gofr"
)

type Customer struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func main() {
	// initialize gofr object
	app := gofr.New()

	app.GET("/redis", func(ctx *gofr.Context) (any, error) {
		// Get the value using the Redis instance

		val, err := ctx.Redis.Get(ctx.Context, "test").Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			// If the key is not found, we are not considering this an error and returning ""
			return nil, err
		}

		return val, nil
	})

	app.POST("/customer/{name}", func(ctx *gofr.Context) (any, error) {
		name := ctx.PathParam("name")

		// Inserting a customer row in database using SQL
		_, err := ctx.SQL.ExecContext(ctx, "INSERT INTO customers (name) VALUES (?)", name)

		return nil, err
	})

	app.GET("/customer", func(ctx *gofr.Context) (any, error) {
		var customers []Customer

		// Getting the customer from the database using SQL
		rows, err := ctx.SQL.QueryContext(ctx, "SELECT * FROM customers")
		if err != nil {
			return nil, err
		}

		for rows.Next() {
			var customer Customer
			if err := rows.Scan(&customer.ID, &customer.Name); err != nil {
				return nil, err
			}

			customers = append(customers, customer)
		}

		// return the customer
		return customers, nil
	})

	app.Run()
}
```

To update the database with the customer data access, use this curl command through the terminal

```bash
# here abc and xyz after /customer are the path parameters
curl --location --request POST 'http://localhost:9000/customer/abc'

curl --location --request POST 'http://localhost:9000/customer/xyz'
```

Now when we access {% new-tab-link title="http://localhost:9000/customer" href="http://localhost:9000/customer" /%} we should see the following output:

```json
{
  "data": [
    {
      "id": 1,
      "name": "abc"
    },
    {
      "id": 2,
      "name": "xyz"
    }
  ]
}
```

**Note:** PostgreSQL does not accept `?` as a placeholder. With `DB_DIALECT=postgres`, write the insert as `INSERT INTO customers (name) VALUES ($1)`. With `?`, the request fails with `pq: syntax error at or near ")"`. The `supabase` and `cockroachdb` dialects connect through the same driver.

## Enabling Read/Write Splitting in MySQL (DBResolver)
GoFr provides built-in support for read/write splitting using its `DBRESOLVER` module for **MySQL**.
This feature automatically routes requests to the **primary database** or **read replicas** based on:

- **HTTP Method**:
    -   Write operations (`POST`, `PUT`, `PATCH`, `DELETE`) → Primary
    -   Read operations (`GET`, `HEAD`, `OPTIONS`) → Replicas
- **Route Configuration**: Force specific routes to always use the primary database for strong consistency
- **Transactions**: `Begin` and `BeginTxContext` always run on the primary, including read-only transactions
  (`&sql.TxOptions{ReadOnly: true}`), so a transaction always sees the latest writes

### Installation

Import the GoFr's dbresolver for MySQL:

```shell
go get gofr.dev/pkg/gofr/datasource/dbresolver@latest
```

### Configuration

**1. Environment Variables**

Configure the primary database in your .env file:

```editorconfig
# Primary database
DB_HOST=localhost
DB_PORT=3306
DB_USER=root
DB_PASSWORD=root123
DB_NAME=test_db
DB_DIALECT=mysql
```

**2. Initialize DBResolver**

After importing the package, you can configure the DBResolver in your GoFr application using the `AddDBResolver` method.
You can choose the load balancing strategy and enable fallback to primary:

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/dbresolver"
)

type Customer struct {
	ID   int    `db:"id"`
	Name string `db:"name"`
}

func main() {
	a := gofr.New()

	// Initialize DB resolver with default settings
	err := dbresolver.InitDBResolver(a, &dbresolver.Config{
		Strategy:      dbresolver.StrategyRoundRobin, // use round-robin strategy or random strategy
		ReadFallback:  true, // allow reads on primary if all replicas are down
		MaxFailures:   3,  // consecutive failed replica queries that open the replica's circuit breaker (0 means 5)
		TimeoutSec:    30, // seconds a replica with an open circuit breaker is skipped (0 means 30)
		PrimaryRoutes: []string{"/admin", "/api/payments/*"},

		Replicas: []dbresolver.ReplicaCredential{
			{
				Host:     "localhost:3307",
				User:     "replica_user1",
				Password: "pass1",
			},
			{
				Host:     "replica2.example.com:3308",
				User:     "replica_user2",
				Password: "pass2",
			},
			{
				Host:     "replica3.example.com:3309",
				User:     "replica_user3",
				Password: "pass3",
			},
		},// routes that should go to primary
	})
	if err != nil {
		a.Logger().Errorf("failed to initialize db resolver: %v", err)
	}

	// Read endpoint - goes to replica
	a.GET("/customers", func(c *gofr.Context) (interface{}, error) {
		var customers []Customer

		c.SQL.Select(c, &customers, "SELECT id, name FROM customers")

		return customers, err
	})

	// Write endpoint - goes to primary
	a.POST("/customers", func(c *gofr.Context) (interface{}, error) {
		var customer Customer

		c.Bind(&customer)

		_, err := c.SQL.Exec("INSERT INTO customers (name) VALUES (?)", customer.Name)

		return customer, err
	})

	// Admin endpoint - forced to primary
	a.GET("/admin/customers", func(c *gofr.Context) (interface{}, error) {
		var customers []Customer

		c.SQL.Select(c, &customers, "SELECT id, name FROM customers")

		return customers, err
	})

	a.Run()
}
```

**Replica circuit breaker**

Each replica has its own circuit breaker. After `MaxFailures` consecutive failed queries on a replica, its breaker opens
and reads skip that replica: they go to the other replicas, or to the primary when `ReadFallback` is true.
After `TimeoutSec` seconds the replica is tried again: a successful query closes the breaker, a failed one opens it again
for another `TimeoutSec`. When either field is 0, the default applies: 5 failures and 30 seconds.

Only failures of `Query` and `QueryContext` on a replica are counted.

If you create the resolver with `dbresolver.NewResolver` instead of `InitDBResolver`, set the same values with the
`dbresolver.WithCircuitBreaker(maxFailures, timeoutSec)` option.

**3. Connection Pool Tuning (Optional)**

By default, replica pools are auto-scaled based on primary settings:

```editorconfig
# Defaults (automatically calculated)
DB_MAX_IDLE_CONNECTION=2    → Replicas: 8 (2 × 4)
DB_MAX_OPEN_CONNECTION=20   → Replicas: 40 (20 × 2)
```

Override with:

```editorconfig
DB_REPLICA_MAX_IDLE_CAP=100
DB_REPLICA_MIN_IDLE=5
DB_REPLICA_DEFAULT_IDLE=15

DB_REPLICA_MAX_OPEN_CAP=500
DB_REPLICA_MIN_OPEN=20
DB_REPLICA_DEFAULT_OPEN=150
```

Replicas use the primary's `DB_CONN_MAX_LIFETIME` and `DB_CONN_MAX_IDLE_TIME` values; there is no replica-specific override.

**Benefits**
- Performance: Offloads read traffic from the primary, reducing latency.
- Scalability: Easily scale reads by adding more replicas.
- Resilience: Ensures high availability through automatic fallback.