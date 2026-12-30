---
description: "Run versioned data migrations in GoFr for MySQL, Postgres, Redis, ClickHouse, and Cassandra. Track applied changes and reproduce schema state across envs."
nextjs:
  metadata:
    title: "Data Migrations in GoFr — Versioned DB Schema Changes"
    description: "Run versioned data migrations in GoFr for MySQL, Postgres, Redis, ClickHouse, and Cassandra. Track applied changes and reproduce schema state across envs."
---

# Handling Data Migrations

If you make manual changes to your database, you must inform other developers so they can apply the same changes. Additionally, you need to keep track of which changes should be applied to production machines in the next deployment.
GoFr supports data migrations for MySQL, Postgres, Redis, ClickHouse & Cassandra which allows you to modify database state — such as adding columns, changing data types, adding constraints, or managing keys.

## Usage

### Creating Migration Files

It is recommended to maintain a `migrations` directory in your project root to enhance readability and maintainability.

**Migration file names**

It is recommended that each migration file should be numbered in the format of _YYYYMMDDHHMMSS_ when the migration was created.
This prevents numbering conflicts and ensures migrations sort correctly across different filesystems.

Run the following commands to create a migration file

```shell
  # Install GoFr CLI
  go install gofr.dev/cli/gofr@latest

  # Create migration
  gofr migrate create -name=create_employee_table
```

Add the `createEmployeeTable` function given below in the created file in `migrations` directory.

**Filename : 20240226153000_create_employee_table.go**

```go
package migrations

import "gofr.dev/pkg/gofr/migration"

const createTable = `CREATE TABLE IF NOT EXISTS employee
(
    id             int         not null
        primary key,
    name           varchar(50) not null,
    gender         varchar(6)  not null,
    contact_number varchar(10) not null
);`

func createEmployeeTable() migration.Migrate {
	return migration.Migrate{
		UP: func(d migration.Datasource) error {
			_, err := d.SQL.Exec(createTable)
			if err != nil {
				return err
			}
			return nil
		},
	}
}
```

`migration.Datasource` contains the supported datasources, i.e., Redis and SQL (MySQL and PostgreSQL).
All migrations run within a transaction.
If that transaction cannot be opened, for example because the database connection was reset, the migration is not run, any transaction already opened for another datasource is rolled back, and the application exits with a fatal error, the same as when a migration returns an error.

For MySQL, use `IF EXISTS` and `IF NOT EXISTS` in DDL commands because MySQL implicitly commits these statements.

**Create a function which returns all the migrations in a map**

**Filename : all.go**

```go
package migrations

import "gofr.dev/pkg/gofr/migration"

func All() map[int64]migration.Migrate {
	return map[int64]migration.Migrate{
		20240226153000: createEmployeeTable(),
	}
}
```

Migrations run in ascending order of keys in this map.

> **Best Practice:** Before creating multiple migrations, learn about [organizing migrations by feature](#organizing-migrations-by-feature) to avoid creating one migration per table or operation.

### Initialization from main.go

```go
package main

import (
	"gofr.dev/examples/using-migrations/migrations"
	"gofr.dev/pkg/gofr"
)

func main() {
	// Create a new application
	a := gofr.New()

	// Add migrations to run
	a.Migrate(migrations.All())

	// Run the application
	a.Run()
}
```

When we run the app we will see the following log line for migrations which ran successfully. GoFr emits structured JSON to stdout by default:

```json
{"level":"INFO","time":"2024-02-26T16:55:46.123456789+05:30","message":"Migration 20240226153000 ran successfully","gofrVersion":"v1.56.4"}
```

GoFr maintains the records in the database itself which helps in tracking which migrations have already been executed and ensures that only migrations that have never been run are executed.

## Organizing Migrations by Feature

**Important:** Migrations should be organized by **feature**, not by individual database operations. The migration history should tell the story of feature evolution, not database operation granularity.

### Bad Practice: One Migration Per Operation

A common mistake is to create one migration for each table or operation, even when they're part of the same feature:

```go
func All() map[int64]migration.Migrate {
    return map[int64]migration.Migrate{
        20251114000001: createTableUsers(),
        20251114000002: createTableMonitors(),
        20251114000003: createTableCheckResults(),
        20251114000004: createTableIncidents(),
    }
}
```

**Why this is problematic:**

- When reverting a feature, you want to revert all related changes together
- When deploying, you want to deploy the entire feature atomically
- Having multiple migrations for a single feature creates unnecessary complexity and potential inconsistencies

### Good Practice: One Migration Per Feature

Instead, group all database operations related to a single feature into one migration:

```go
func All() map[int64]migration.Migrate {
    return map[int64]migration.Migrate{
        20251114000001: addMonitoringFeature(), // Creates all 4 tables together
    }
}

func addMonitoringFeature() migration.Migrate {
    return migration.Migrate{
        UP: func(d migration.Datasource) error {
            // Create all tables for the monitoring feature
            if _, err := d.SQL.Exec(createTableUsers); err != nil {
                return err
            }
            if _, err := d.SQL.Exec(createTableMonitors); err != nil {
                return err
            }
            if _, err := d.SQL.Exec(createTableCheckResults); err != nil {
                return err
            }
            if _, err := d.SQL.Exec(createTableIncidents); err != nil {
                return err
            }
            return nil
        },
    }
}
```

**Benefits of this approach:**

- **Atomic deployment:** The entire feature is deployed or reverted together
- **Clear history:** Migration history reflects feature evolution, not granular operations
- **Easier rollback:** Reverting a feature means reverting one migration, not tracking multiple related migrations
- **Better organization:** Related changes stay together, making the codebase easier to understand

## Migration Keys Must Increase

On startup, GoFr runs only the migrations whose key is greater than the highest key already applied. A migration
added with a key **lower** than that is never run.

This usually happens when two branches add migrations at the same time. Suppose branch A adds `20260101` and branch
B adds `20260102`, and B is merged and deployed first. GoFr applies `20260102`. When A is merged later, `20260101`
is below the last applied key, so GoFr skips it on every start.

GoFr does not run such a migration out of order, because it may depend on a state that later migrations already
changed. Instead it logs one error on startup that names every skipped key, and the application keeps starting:

```text
migrations [20260101] are below the last applied version 20260102 and have never run; they will not run. Give them a key above 20260102.
```

To fix it, give the skipped migration a new key above the last applied one (for example, `20260103`) and deploy again.

> **Note:** Migrations that only use PubSub are not recorded, so one with a key below the last applied key is
> reported on every start.

## Multi-Instance Deployments

When running multiple instances of your application (e.g., in Kubernetes or Docker Swarm), only one instance should run the migrations. Migrations take a lock only when SQL, Redis, MongoDB or Oracle is configured. With any other datasource, migrations run without a lock, so run a single instance in that case.

### How It Works

1. **Automatic Coordination:** When multiple instances start simultaneously, they coordinate using distributed locks
2. **One Runs, Others Wait:** The first instance to acquire the lock runs migrations, while others wait
3. **Fast Path:** If migrations are already complete, instances return immediately without acquiring locks

### Lock Mechanism

**SQL (MySQL/PostgreSQL/SQLite):**
- Uses a dedicated `gofr_migration_locks` table
- Lock TTL: 15 seconds
- Heartbeat: Refreshes every 5 seconds for long migrations

**Redis:**
- Uses `SETNX` with TTL
- Lock TTL: 15 seconds  
- Heartbeat: Refreshes every 5 seconds for long migrations
- When a migration fails, the lock is released before the application exits, so the next start does not wait for it to expire. Only a lock this instance owns is released.

**MongoDB:**
- Uses a lock document in the `gofr_migration_locks` collection
- Lock TTL: 15 seconds
- Heartbeat: Refreshes every 5 seconds for long migrations

**Oracle:**
- Uses a dedicated `gofr_migration_locks` table
- Lock TTL: 15 seconds
- Heartbeat: Refreshes every 5 seconds for long migrations

**Everything else (Cassandra, ScyllaDB, ClickHouse, ArangoDB, Dgraph, Elasticsearch, SurrealDB, Pub/Sub, OpenTSDB):**
- No distributed lock. OpenTSDB keeps its migration records in a local JSON file.
- Only safe when a single instance runs at a time. With several instances on a shared working directory, each one may run the same `UP` migration.

**Retry Behavior:**
- Max retries: Indefinite (pods wait until migration is complete)
- Retry interval: 500ms

### What This Means for You

**✅ No code changes needed** - Locking happens automatically

**✅ Safe deployments** - Multiple instances won't corrupt data

**✅ Long migrations supported** - Locks are automatically extended via heartbeat

**✅ Crash recovery** - Locks auto-expire after 15 seconds if a pod crashes

### Example Deployment

\`\`\`yaml
# docker-compose.yaml or Kubernetes deployment
services:
  app:
    image: myapp:latest
    replicas: 3  # All 3 instances coordinate automatically
\`\`\`

When you deploy:
- Instance 1: Acquires lock → Runs migrations → Releases lock
- Instance 2: Waits for lock → Sees migrations complete → Continues startup
- Instance 3: Waits for lock → Sees migrations complete → Continues startup

> **Note:** Single-instance deployments work exactly as before with no performance impact.

## Migration Records

**SQL**

Migration records are stored in **gofr_migrations** table which has the following schema:

{% table %}

- Field
- Type

---

- version
- bigint

---

- method
- varchar(4)

---

- start_time
- timestamp

---

- duration
- bigint

---

{% /table %}

**REDIS**

Migration records are stored and maintained in a Redis Hash named **gofr_migrations** where key is the version and value contains other details in JSON format.

The Redis commands in a migration are queued and sent together in one MULTI/EXEC when the migration's UP returns without an error (if UP returns an error, the queued commands are discarded). Redis does not roll back a transaction: if one command fails when it runs (for example WRONGTYPE), the other commands are still applied. For a migration that uses only Redis, GoFr records it in **gofr_migrations** only when every command succeeded, so a failed migration runs again on the next start. Write Redis migrations so that running them twice is safe.

Example :

Key: 20240226153000

Value: {"method":"UP","startTime":"2024-02-26T15:03:46.844558+05:30","duration":0}

Explanation:

**Version** : The migration version is the numeric key defined in the map.

**Start Time** : Time when the migration started in UTC.

**Duration** : Time taken by Migration since it started in milliseconds.

**Method** : It indicates whether the migration ran in UP or DOWN mode.
(For now only method UP is supported)

> **Note**: For Redis migration using **Streams mode**, a consumer group ID is mandatory. An empty group ID will result in an error during subscription, however, publishing will still succeed.

### Migrations in Cassandra

`GoFr` provides support for migrations in Cassandra but does not guarantee atomicity for individual DML commands. To achieve atomicity during migrations, users can leverage batch operations using the `NewBatch`, `BatchQuery`, and `ExecuteBatch` methods. These methods allow multiple queries to be executed as a single atomic operation.

Alternatively, users can construct their batch queries using the `BEGIN BATCH` and `APPLY BATCH` statements to ensure that all the commands within the batch are executed successfully or not at all. This is particularly useful for complex migrations involving multiple inserts, updates, or schema changes in a single transaction-like operation.

When using batch operations, consider using a `LoggedBatch` for atomicity or an `UnloggedBatch` for improved performance where atomicity isn't required. This approach helps maintain data consistency in complex migrations.

> Note: The following example assumes that users have already created the `KEYSPACE` in Cassandra. A `KEYSPACE` in Cassandra is a container for tables that defines data replication settings across the cluster.

```go
package migrations

import (
	"gofr.dev/pkg/gofr/migration"
)

const (
	createTableCassandra = `CREATE TABLE IF NOT EXISTS employee (
                            id int PRIMARY KEY,
                            name text,
                            gender text,
                            number text
                            );`

	addCassandraRecords = `BEGIN BATCH
                           INSERT INTO employee (id, name, gender, number) VALUES (1, 'Alison', 'F', '1234567980');
                           INSERT INTO employee (id, name, gender, number) VALUES (2, 'Alice', 'F', '9876543210');
                           APPLY BATCH;
                           `

	employeeDataCassandra = `INSERT INTO employee (id, name, gender, number) VALUES (?, ?, ?, ?);`
)

func createEmployeeTableCassandra() migration.Migrate {
	return migration.Migrate{
		UP: func(d migration.Datasource) error {
			// Execute the create table statement
			if err := d.Cassandra.Exec(createTableCassandra); err != nil {
				return err
			}

			// Batch processes can also be executed in Exec as follows:
			if err := d.Cassandra.Exec(addCassandraRecords); err != nil {
				return err
			}

			// Create a new batch operation
			batchName := "employeeBatch"
			if err := d.Cassandra.NewBatch(batchName, 0); err != nil { // 0 for LoggedBatch
				return err
			}

			// Add multiple queries to the batch
			if err := d.Cassandra.BatchQuery(batchName, employeeDataCassandra, 1, "Harry", "M", "1234567980"); err != nil {
				return err
			}

			if err := d.Cassandra.BatchQuery(batchName, employeeDataCassandra, 2, "John", "M", "9876543210"); err != nil {
				return err
			}

			// Execute the batch operation
			if err := d.Cassandra.ExecuteBatch(batchName); err != nil {
				return err
			}

			return nil
		},
	}
}
```

## Migrations in Elasticsearch

GoFr supports Elasticsearch document migrations, including **single-document** and **bulk operations**.

### Single Document Migration

```go
func addSingleProduct() migration.Migrate {
 return migration.Migrate{
	 UP: func(d migration.Datasource) error {
			 product := map[string]any{
			 "title": "Laptop",
			 "price": 999.99,
			 "category": "electronics",
			 }

		return d.Elasticsearch.IndexDocument( context.Background(), "products", "1", product, ) }, }
		}
```

### Bulk Operation Migration

```go
func bulkProducts() migration.Migrate {
 return migration.Migrate{
 UP: func(d migration.Datasource) error {
		operations := []map[string]any{
			{"index": map[string]any{"_index": "products", "_id": "1"}},
			{"title": "Phone", "price": 699.99, "category": "electronics"},
			{"index": map[string]any{"_index": "products", "_id": "2"}},
			{"title": "Mug", "price": 12.99, "category": "kitchen"},
			}

		_, err := d.Elasticsearch.Bulk(context.Background(), operations) return err },}
	}
```

## PubSub in Migrations

GoFr provides support for interacting with PubSub systems during migrations. This is particularly useful for setting up your infrastructure (e.g., creating or deleting topics) before your application logic starts using them.

GoFr does not store migration records in PubSub. Migration version tracking is handled exclusively by primary data stores (SQL or Redis) that support atomicity and locking. This is because many PubSub backends (like Redis Streams or Kafka) persist messages even after they are consumed. If the PubSub bus were used as a source of truth for migration versions, stale data from previous runs or other environments could interfere with the migration process, causing legitimate migrations to be skipped.

### Configuration Requirements

When using PubSub in migrations, keep in mind the configuration requirements of your backend:

- **Publishing**: Generally only requires connection details (brokers, host, etc.).
- **Subscribing**: Requires a **Consumer Group ID** (e.g., `CONSUMER_ID` for Kafka or `REDIS_STREAMS_CONSUMER_GROUP` for Redis Streams). An empty or missing value will cause an error when attempting to subscribe, whereas publishing will still function correctly.

### Usage Examples

You can use the `PubSub` data source inside your `UP` migrations just like any other driver.

**Creating a topic during migration:**

```go
func setupMessagingFeature() migration.Migrate {
    return migration.Migrate{
        UP: func(d migration.Datasource) error {
            // Create a topic required for the new feature
            if err := d.PubSub.CreateTopic(context.Background(), "user-registrations"); err != nil {
                return err
            }

            return nil
        },
    }
}
```

**Publishing a message to an existing topic (topic not created by migration):**

```go
func seedInitialEvents() migration.Migrate {
    return migration.Migrate{
        UP: func(d migration.Datasource) error {
            // Publish a seed message to a pre-existing topic
            return d.PubSub.Publish(context.Background(), "order-events", []byte(`{"event":"system-initialized"}`))
        },
    }
}
```

> ##### Check out the example to add and run migrations in GoFr: [Visit GitHub](https://github.com/gofr-dev/gofr/blob/main/examples/using-migrations/main.go)

## Related production guides

- **DB Migrations in CI/CD**: [Run migrations safely from a pipeline](/docs/guides/db-migrations-in-cicd) — ordering, gating, and rollback strategies for managed deploys.
