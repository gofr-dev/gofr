---
description: "Use SurrealDB with GoFr through the framework's datasource interface. Insert, query, and update records with traces and metrics emitted automatically."
nextjs:
  metadata:
    title: "SurrealDB in GoFr — Multi-Model Datasource Integration"
    description: "Use SurrealDB with GoFr through the framework's datasource interface. Insert, query, and update records with traces and metrics emitted automatically."
---

# SurrealDB

## Configuration
To connect to `SurrealDB`, you need to provide the following environment variables:
- `HOST`: The hostname or IP address of your SurrealDB server.
- `PORT`: The port number.
- `USERNAME`: The username for connecting to the database.
- `PASSWORD`: The password for the specified user.
- `NAMESPACE`: Top level container in SurrealDB that groups databases.
- `DATABASE`: The name of the database to connect to.
- `TLSENABLED`: TLS mode (e.g., disable, require)

`USERNAME` and `PASSWORD` must be set together; leave both empty to connect without signing in. Setting only one of
them, or a failure to select the namespace/database or to sign in, is treated as a failed connection. GoFr then logs
the error, closes the connection, and the SurrealDB health check (the `surrealdb` key of the health map) reports `DOWN`;
it is reported in the health body, and makes the app report `DEGRADED` only with `HEALTH_CHECK_STRICT=true`.
The check runs in the background: a health call waits at most 500 ms for it, then shows the last result, or `PENDING` if no check has finished yet (see [health checks](/docs/advanced-guide/monitoring-service-health)).

## Setup 
GoFr supports injecting SurrealDB database that supports the following interface. Any driver that implements the interface can be added
using `app.AddSurrealDB()` method, and users can use Surreal DB across application through the `gofr.Context`.

```go
// SurrealDB defines an interface representing a SurrealDB client with common database operations.
type SurrealDB interface {
    // Query executes a Surreal query with the provided variables and returns the query results as a slice of interfaces{}.
    // It returns an error if the query execution fails.
    Query(ctx context.Context, query string, vars map[string]any) ([]any, error)

    // Create inserts a new record into the specified table and returns the created record as a map.
    // It returns an error if the operation fails.
    Create(ctx context.Context, table string, data any) (map[string]any, error)

    // Update modifies an existing record in the specified table by its ID with the provided data.
    // It returns the updated record as an interface and an error if the operation fails.
    Update(ctx context.Context, table string, id string, data any) (any, error)

    // Delete removes a record from the specified table by its ID.
    // It returns the result of the delete operation as an interface and an error if the operation fails.
    Delete(ctx context.Context, table string, id string) (any, error)

    // Select retrieves all records from the specified table.
    // It returns a slice of maps representing the records and an error if the operation fails.
    Select(ctx context.Context, table string) ([]map[string]any, error)

    HealthChecker
}

// SurrealDBProvider is an interface that extends SurrealDB with additional methods for logging, metrics, or connection management.
// It is typically used for initializing and managing SurrealDB-based data sources.
type SurrealDBProvider interface {
    SurrealDB

    provider
}
```

### Values returned by Query

`Query` converts the top-level fields of each returned record as follows:

- SurrealDB integers come back as `int`. An integer too large for `int` comes back as `uint64`.
- SurrealDB floats always come back as `float64`, also when the value is a whole number: `42.0` is `float64(42)`, not `int`.
- NaN and Infinity come back as `float64` too. They cannot be encoded as JSON, so filter them out before returning such a record from a handler.
- Nested values (maps and arrays inside a field) keep the types returned by the driver, where a float can be a `float32` or a `float64`.

Import the gofr's external driver for SurrealDB:
```shell
  go get gofr.dev/pkg/gofr/datasource/surrealdb
```
The following example demonstrates injecting an SurrealDB instance into a GoFr application.

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/surrealdb"
)

type Person struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Age   int    `json:"age"`
	Email string `json:"email,omitempty"`
}

type ErrorResponse struct {
	Message string `json:"message"`
}

func main() {
	app := gofr.New()

	client := surrealdb.New(&surrealdb.Config{
		Host:       app.Config.Get("HOST"),
		Port:       app.Config.Get("PORT"),
		Username:   app.Config.Get("USERNAME"),
		Password:   app.Config.Get("PASSWORD"),
		Namespace:  app.Config.Get("NAMESPACE"),
		Database:   app.Config.Get("DATABASE"),
		TLSEnabled: app.Config.Get("TLSENABLED"),
	})

	app.AddSurrealDB(client)

	// GET request to fetch person by ID
	app.GET("/person/{id}", func(ctx *gofr.Context) (any, error) {
		id := ctx.PathParam("id")

		query := "SELECT * FROM type::thing('person', $id)"
		vars := map[string]any{
			"id": id,
		}

		result, err := ctx.SurrealDB.Query(ctx, query, vars)
		if err != nil {
			return nil, err
		}

		return result, nil
	})

	// POST request to create a new person
	app.POST("/person", func(ctx *gofr.Context) (any, error) {
		var person Person

		if err := ctx.Bind(&person); err != nil {
			return ErrorResponse{Message: "Invalid request body"}, nil
		}

		result, err := ctx.SurrealDB.Create(ctx, "person", map[string]any{
			"name":  person.Name,
			"age":   person.Age,
			"email": person.Email,
		})

		if err != nil {
			return nil, err
		}

		return result, nil
	})

	app.Run()
}

```

## Namespace and database names

`CreateNamespace`, `CreateDatabase`, `DropNamespace` and `DropDatabase` quote the name as a SurrealQL identifier, so
names such as `tenant-1`, or a name that is a reserved word, work as they are. A name is always one identifier: spaces
or a `;` inside it are part of the name and never start another statement.

These forms are read the way SurrealDB read them before quoting was added, so they keep pointing at the same namespace
or database:

- Spaces around the name are dropped: `" tenant "` is `tenant`.
- A name already quoted, in SurrealDB's angle brackets or in backticks, is unwrapped: `⟨tenant-1⟩` is `tenant-1`. Spaces
  inside the quotes are kept, as SurrealDB keeps them.
- Keywords in front of the name, in any case, stay part of the statement: `IF NOT EXISTS` and `OVERWRITE` when creating,
  `IF EXISTS` when dropping. `CreateNamespace(ctx, "IF NOT EXISTS tenant")` creates `tenant` and returns no error when
  it already exists. To use a name that starts with such a keyword, quote it: `⟨overwrite me⟩`.

An empty name, or a name containing a backtick (other than the pair around it), a backslash or a NUL byte, returns an
error and nothing is sent to SurrealDB.
