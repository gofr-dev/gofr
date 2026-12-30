---
description: "Connect GoFr to ScyllaDB via the external driver. Run CQL queries against the high-throughput Cassandra-compatible store with traces and metrics."
nextjs:
  metadata:
    title: "ScyllaDB in GoFr — Cassandra-Compatible Datasource"
    description: "Connect GoFr to ScyllaDB via the external driver. Run CQL queries against the high-throughput Cassandra-compatible store with traces and metrics."
---

# ScyllaDB

## Configuration
To connect to `ScyllaDB`, you need to provide the following environment variables:
- `HOST`: The hostname or IP address of your ScyllaDB server.
- `KEYSPACE`: The top level namespace.
- `PORT`: The port number.
- `USERNAME`: The username for connecting to the database.
- `PASSWORD`: The password for the specified user.

## Setup
GoFr supports pluggable ScyllaDB drivers. It defines an interface that specifies the required methods for interacting
with ScyllaDB. Any driver implementation that adheres to this interface can be integrated into GoFr using the
`app.AddScyllaDB()` method.

```go
type ScyllaDB interface {
	// Query executes a CQL (Cassandra Query Language) query on the ScyllaDB cluster
	// and stores the result in the provided destination variable `dest`.
	// Accepts pointer to struct or slice as dest parameter for single and multiple
	Query(dest any, stmt string, values ...any) error
	// QueryWithCtx executes the query with a context and binds the result into dest parameter.
	// Accepts pointer to struct or slice as dest parameter for single and multiple rows retrieval respectively.
	QueryWithCtx(ctx context.Context, dest any, stmt string, values ...any) error
	// Exec executes a CQL statement (e.g., INSERT, UPDATE, DELETE) on the ScyllaDB cluster without returning any result.
	Exec(stmt string, values ...any) error
	// ExecWithCtx executes a CQL statement with the provided context and without returning any result.
	ExecWithCtx(ctx context.Context, stmt string, values ...any) error
	// ExecCAS executes a lightweight transaction (i.e. an UPDATE or INSERT statement containing an IF clause).
	// If the transaction fails because the existing values did not match, the previous values will be stored in dest.
	// Returns true if the query is applied otherwise false.
	// Returns false and error if any error occur while executing the query.
	// Accepts only pointer to struct and built-in types as the dest parameter.
	// A scalar dest only works for a single-column condition; when the LWT is not applied (e.g.
	// INSERT ... IF NOT EXISTS returns the whole row), a scalar dest fails with
	// "not enough columns to scan into" - use a struct or one pointer per column instead.
	ExecCAS(dest any, stmt string, values ...any) (bool, error)
	// NewBatch initializes a new batch operation with the specified name and batch type.
	NewBatch(name string, batchType int) error
	// NewBatchWithCtx takes context,name and batchtype and return error.
	NewBatchWithCtx(_ context.Context, name string, batchType int) error
	// BatchQuery executes a batch query in the ScyllaDB cluster with the specified name, statement, and values.
	BatchQuery(name, stmt string, values ...any) error
	// BatchQueryWithCtx executes a batch query with the provided context.
	BatchQueryWithCtx(ctx context.Context, name, stmt string, values ...any) error
	// ExecuteBatchWithCtx executes a batch with context and name returns error.
	ExecuteBatchWithCtx(ctx context.Context, name string) error
	// HealthChecker defines the HealthChecker interface.
	HealthChecker
}
```


Import the gofr's external driver for ScyllaDB:

```shell
go get gofr.dev/pkg/gofr/datasource/scylladb
```

```go
package main

import (
	"github.com/gocql/gocql"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/scylladb"
	"gofr.dev/pkg/gofr/http"
)

type User struct {
	ID    gocql.UUID `json:"id"`
	Name  string     `json:"name"`
	Email string     `json:"email"`
}

func main() {
	app := gofr.New()

	client := scylladb.New(scylladb.Config{
		Host:     app.Config.Get("HOST"),
		Keyspace: app.Config.Get("KEYSPACE"),
		Port:     app.Config.Get("PORT"),
		Username: app.Config.Get("USERNAME"),
		Password: app.Config.Get("PASSWORD"),
	})

	app.AddScyllaDB(client)

	app.GET("/users/{id}", getUser)
	app.POST("/users", addUser)

	app.Run()
}

func addUser(c *gofr.Context) (any, error) {
	var newUser User
	err := c.Bind(&newUser)
	if err != nil {
		return nil, err
	}
	_ = c.ScyllaDB.ExecWithCtx(c, `INSERT INTO users (user_id, username, email) VALUES (?, ?, ?)`, newUser.ID, newUser.Name, newUser.Email)

	return newUser, nil
}

func getUser(c *gofr.Context) (any, error) {
	var user User
	id := c.PathParam("id")

	userID, err := gocql.ParseUUID(id)
	if err != nil {
		c.Logger.Error("Invalid UUID format:", err)
		return nil, err
	}

	err = c.ScyllaDB.QueryWithCtx(c, &user, "SELECT id, name, email FROM users WHERE id = ?", userID)
	if err != nil {
		c.Logger.Error("Error querying user:", err)
		return nil, err
	}

	return user, nil
}
```

## Batches

Batches are created by name with `NewBatchWithCtx`, filled with `BatchQueryWithCtx` and run with `ExecuteBatchWithCtx` (or `ExecuteBatchCASWithCtx`).
The calls are safe to use from concurrent handlers.

- A batch lives on the shared client and is looked up by its name, so every in-flight batch needs a unique name. Include the request or order ID, for example.
- Calling `NewBatchWithCtx` with a name that is already in use replaces that batch. Two requests that use the same name share one batch.
- A batch stays on the client after `ExecuteBatchWithCtx` or `ExecuteBatchCASWithCtx`, whether they succeed or fail. A failed batch can be retried by calling execute again, and running it again re-runs every statement in it.
- Nothing removes a batch: it stays on the client until `NewBatchWithCtx` replaces its name. With a name unique to each request, the stored batches grow with the number of requests.

```go
func addOrder(c *gofr.Context) (any, error) {
	var order Order
	if err := c.Bind(&order); err != nil {
		return nil, err
	}

	// the name is unique to this request, so concurrent requests never share a batch
	name := "order-" + order.ID

	if err := c.ScyllaDB.NewBatchWithCtx(c, name, scylladb.LoggedBatch); err != nil {
		return nil, err
	}

	for _, item := range order.Items {
		err := c.ScyllaDB.BatchQueryWithCtx(c, name,
			`INSERT INTO order_items (order_id, item_id, qty) VALUES (?, ?, ?)`, order.ID, item.ID, item.Qty)
		if err != nil {
			return nil, err
		}
	}

	if err := c.ScyllaDB.ExecuteBatchWithCtx(c, name); err != nil {
		return nil, err
	}

	return "created", nil
}
```
