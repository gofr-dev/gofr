---
description: "Use InfluxDB v2 from GoFr by injecting a driver that implements the framework's interface. Write and query time-series data with full observability."
nextjs:
  metadata:
    title: "InfluxDB in GoFr — Time-Series Datasource Integration"
    description: "Use InfluxDB v2 from GoFr by injecting a driver that implements the framework's interface. Write and query time-series data with full observability."
---

# InfluxDB
GoFr supports injecting InfluxDB using an interface that defines the necessary methods to interact with InfluxDB v2+.  
Any driver that implements this interface can be injected via the `app.AddInfluxDB()` method.

---

## Interface

```go
// InfluxDB defines the methods for interacting with an InfluxDB database.
type InfluxDB interface {
    CreateOrganization(ctx context.Context, orgName string) (string, error)
    DeleteOrganization(ctx context.Context, orgID string) error
    ListOrganization(ctx context.Context) (map[string]string, error)

    CreateBucket(ctx context.Context, orgID, bucket string) (string, error)
    DeleteBucket(ctx context.Context, bucketID string) error
    ListBuckets(ctx context.Context, org string) (map[string]string, error)

    Ping(ctx context.Context) (bool, error)
    HealthCheck(ctx context.Context) (any, error)

    Query(ctx context.Context, org, fluxQuery string) ([]map[string]any, error)
    WritePoint(ctx context.Context, org, bucket string, measurement string, tags map[string]string, fields map[string]any, timestamp time.Time) error
}
```

This structure supports all essential InfluxDB operations including organization/bucket management, health checks, and metrics ingestion.

Import the gofr's external driver for influxdb: 

```bash
go get gofr.dev/pkg/gofr/datasource/influxdb@latest
```

## Observability

When you register the client with `app.AddInfluxDB`, GoFr wires logs, the `app_influxdb_stats` histogram and OpenTelemetry tracing. Each call creates a span named `influxdb-<operation>` (for example `influxdb-write-point` or `influxdb-query`), and a failed call is marked as an error span with the error recorded on it.

`Query` spans carry the full Flux text in the `influxdb.query` attribute, including any literal values written in the query. Anyone who can read your tracing backend can read them, so keep secrets and personal data out of Flux queries.

OpenCensus tracers passed to `client.UseTracer` still work and still receive the spans, but they are deprecated: GoFr logs a `WARN`, and support will be removed in a future release. Remove the `UseTracer` call to use GoFr's OpenTelemetry tracer.

## Example
The client authenticates with `Token` only; the `Username` and `Password` fields of `influxdb.Config` are not used to connect.

```go
package main

import (
	"context"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/influxdb"
)

func main() {
	// Create a new GoFr application
	app := gofr.New()

	// Initialize InfluxDB client
	client := influxdb.New(influxdb.Config{
		URL:   "http://localhost:8086",
		Token: "<your-token>",
	})

	// Add InfluxDB to application context
	app.AddInfluxDB(client)

	// Sample route
	app.GET("/greet", func(ctx *gofr.Context) (any, error) {
		return "Hello World!", nil
	})

	// Ping InfluxDB
	ok, err := client.Ping(context.Background())
	if err != nil {
		app.Logger().Fatal(err)
	}
	app.Logger().Debug("InfluxDB connected: ", ok)

	// Create organization
	orgID, err := client.CreateOrganization(context.Background(), "demo-org")
	if err != nil {
		app.Logger().Fatal(err)
	}

	// List organizations
	orgs, _ := client.ListOrganization(context.Background())
	app.Logger().Debug("Organizations: ")
	for id, name := range orgs {
		app.Logger().Debug(id, name)
	}

	// Create bucket
	bucketID, err := client.CreateBucket(context.Background(), orgID, "demo-bucket")
	if err != nil {
		app.Logger().Fatal(err)
	}

	// List buckets for organization
	buckets, err := client.ListBuckets(context.Background(), "demo-org")
	if err != nil {
		app.Logger().Fatal(err)
	}
	app.Logger().Debug("Buckets:", buckets)

	// Delete bucket
	if err := client.DeleteBucket(context.Background(), bucketID); err != nil {
		app.Logger().Fatal(err)
	}
	app.Logger().Debug("Bucket deleted successfully")

	// Delete organization
	if err := client.DeleteOrganization(context.Background(), orgID); err != nil {
		app.Logger().Fatal(err)
	}
	app.Logger().Debug("Organization deleted successfully")
	// Start the server
	app.Run()
}
```
