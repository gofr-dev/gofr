---
description: "Build gRPC servers and clients in GoFr for high-performance RPC. Generate handlers from .proto files with built-in tracing, metrics, and structured logging."
nextjs:
  metadata:
    title: "gRPC in GoFr — High-Performance RPC for Go Services"
    description: "Build gRPC servers and clients in GoFr for high-performance RPC. Generate handlers from .proto files with built-in tracing, metrics, and structured logging."
---

# gRPC with Gofr

We have already seen how GoFr can help ease the development of HTTP servers, but there are cases where performance is primarily required sacrificing flexibility. In these types of scenarios gRPC protocol comes into picture. {% new-tab-link title="gRPC" href="https://grpc.io/docs/what-is-grpc/introduction/" /%} is an open-source RPC(Remote Procedure Call) framework initially developed by Google.

GoFr streamlines the creation of gRPC servers and clients with unified GoFr's context support. 
It provides built-in tracing, metrics, and logging to ensure seamless performance monitoring for both gRPC servers and inter-service gRPC communication. 
With GoFr's context, you can seamlessly define custom metrics and traces across gRPC handlers, ensuring consistent observability and streamlined debugging throughout 
your system. Additionally, GoFr provides a built-in health check for all your services and supports inter-service 
health checks, allowing gRPC services to monitor each other effortlessly.

## Prerequisites

**1. Protocol Buffer Compiler (`protoc`) Installation:**

- **Linux (using `apt` or `apt-get`):**

```bash
sudo apt install -y protobuf-compiler
protoc --version # Ensure compiler version is 3+
```

- **macOS (using Homebrew):**

```bash
brew install protobuf
protoc --version # Ensure compiler version is 3+
```

**2. Go Plugins for Protocol Compiler:**

a. Install protocol compiler plugins for Go:

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.28
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.2
```

b. Update `PATH` for `protoc` to locate the plugins:

```bash
export PATH="$PATH:$(go env GOPATH)/bin"
```

## Creating Protocol Buffers

For a detailed guide, refer to the official gRPC documentation's tutorial: {% new-tab-link title="Tutorial" href="https://grpc.io/docs/languages/go/basics/" /%} at official gRPC docs.

**1. Define Your Service and RPC Methods:**

Create a `.proto` file (e.g., `customer.proto`) to define your service and the RPC methods it provides:

```protobuf
// Indicates the protocol buffer version that is being used
syntax = "proto3";
// Indicates the go package where the generated file will be produced
option go_package = "path/to/your/proto/file";

service <SERVICE_NAME>Service {
  rpc <SERVICE_METHOD> (<SERVICE_REQUEST>) returns (<SERVICE_RESPONSE>) {}
        }
```

**2. Specify Request and Response Types:**

Users must define the type of message being exchanged between server and client, for protocol buffer to serialize them when making a remote
procedure call. Below is a generic representation for services' gRPC messages type.

```protobuf
message <SERVICE_REQUEST> {
    int64 id = 1;
    string name = 2;
    // other fields that can be passed
        }

message <SERVICE_RESPONSE> {
    int64 id = 1;
    string name = 2;
    string address = 3;
    // other customer related fields
        }
```

**3. Generate Go Code:**

Run the following command to generate Go code using the Go gRPC plugins:

```bash
protoc \
	--go_out=. \
	--go_opt=paths=source_relative \
	--go-grpc_out=. \
	--go-grpc_opt=paths=source_relative \
	<SERVICE_NAME>.proto
```

This command generates two files, `<SERVICE_NAME>.pb.go` and `<SERVICE_NAME>_grpc.pb.go`, containing the necessary code for performing RPC calls.

## Prerequisite: gofr-cli must be installed
To install the CLI -

```bash
go install gofr.dev/cli/gofr@latest
```

## Generating gRPC Server Handler Template using `gofr wrap grpc server`

**1. Use the `gofr wrap grpc server` Command:**
   ```bash
gofr wrap grpc server -proto=./path/your/proto/file
   ```

This command leverages the `gofr-cli` to generate a `<SERVICE_NAME>_server.go` file (e.g., `customer_server.go`)
containing a template for your gRPC server implementation, including context support, in the same directory as
that of the specified proto file.

**2. Modify the Generated Code:**

- Customize the `<SERVICE_NAME>GoFrServer` struct with required dependencies and fields.
- Implement the `<SERVICE_METHOD>` method to handle incoming requests, as required in this usecase:
  - Bind the request payload using `ctx.Bind(&<SERVICE_REQUEST>)`.
  - Process the request and generate a response.

## Registering the gRPC Service with Gofr

**1. Import Necessary Packages:**

```go
import (
	"path/to/your/generated-grpc-server/packageName"

	"gofr.dev/pkg/gofr"
)
```

**2. Register the Service in your `main.go`:**

```go
func main() {
    app := gofr.New()

    packageName.Register<SERVICE_NAME>ServerWithGofr(app, &<PACKAGE_NAME>.New<SERVICE_NAME>GoFrServer())

    app.Run()
}
```

>Note: By default, gRPC server will run on port 9000, to customize the port users can set `GRPC_PORT` config in the .env

## Adding gRPC Server Options

To customize your gRPC server, use `AddGRPCServerOptions()`.

> Note: The gRPC server is built when the first service is registered, so call `AddGRPCServerOptions()` before
> registering services. Options added later, such as TLS credentials, are not applied, and GoFr logs an error.
> Interceptors and the `Enable*Auth` methods work before or after registering services. Interceptors added after
> registering run after those added before, in the order added.

### Example: Enabling TLS & other ServerOptions
```go
func main() {
    app := gofr.New()

    // Add TLS credentials and connection timeout in one call
    creds, _ := credentials.NewServerTLSFromFile("server-cert.pem", "server-key.pem")
	
    app.AddGRPCServerOptions(
		grpc.Creds(creds),
    	grpc.ConnectionTimeout(10 * time.Second),
    )

    packageName.Register<SERVICE_NAME>ServerWithGofr(app, &<PACKAGE_NAME>.New<SERVICE_NAME>GoFrServer())

    app.Run()
}
```

## Adding Custom Unary Interceptors

Interceptors help in implementing authentication, validation, request transformation, and error handling.

### Example: Authentication Interceptor
```go
func main() {
    app := gofr.New()

    app.AddGRPCUnaryInterceptors(authInterceptor)

    packageName.Register<SERVICE_NAME>ServerWithGofr(app, &<PACKAGE_NAME>.New<SERVICE_NAME>GoFrServer())

    app.Run()
}

func authInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
    if !isAuthenticated(ctx) {
        return nil, status.Errorf(codes.Unauthenticated, "authentication failed")
    }

    return handler(ctx, req)
}
```

## Adding Custom Stream interceptors

For streaming RPCs (client-stream, server-stream, or bidirectional), GoFr allows you to add stream interceptors using `AddGRPCServerStreamInterceptors`. These are useful for handling logic that needs to span the entire lifetime of a stream.

```go
func main() {
    app := gofr.New()

    app.AddGRPCServerStreamInterceptors(streamAuthInterceptor)

    // ... register your service
    app.Run()
}

func streamAuthInterceptor(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	// Example: Validate metadata for the entire stream
	md, ok := metadata.FromIncomingContext(ss.Context())
	if !ok || !isValidToken(md["auth-token"]) {
		return status.Errorf(codes.Unauthenticated, "invalid stream token")
	}

	// If valid, continue processing the stream
	return handler(srv, ss)
}
```

For more details on adding additional interceptors and server options, refer to the [official gRPC Go package](https://pkg.go.dev/google.golang.org/grpc#ServerOption).

## Rate Limiter Interceptor for gRPC

GoFr provides built-in rate limiter interceptors for gRPC to protect your services from abuse and ensure fair resource distribution.
It uses the same token bucket algorithm and configuration as the HTTP rate limiter, applied to both unary and streaming RPCs.

### Features

- **Token Bucket Algorithm**: Allows smooth rate limiting with configurable burst capacity
- **Per-IP Rate Limiting**: Each client IP gets its own rate limit bucket (configurable)
- **Unary and Stream Support**: Separate interceptors for unary RPCs and streaming RPCs
- **Prometheus Metrics**: Track rate limit violations via `app_grpc_rate_limit_exceeded_total` counter
- **gRPC Status Code**: Returns `RESOURCE_EXHAUSTED` (gRPC code 8) with a `retry-after` metadata header when the limit is exceeded

### Configuration

```go
import (
	"context"

	"gofr.dev/pkg/gofr"
	gofrGrpc "gofr.dev/pkg/gofr/grpc"
	"gofr.dev/pkg/gofr/http/middleware"
)

func main() {
	app := gofr.New()

	// ctx controls the lifetime of the rate limiter's background cleanup goroutine.
	// Canceling this context stops cleanup gracefully, preventing goroutine leaks
	// during rolling restarts. In production, tie this to your server's shutdown signal.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Configure rate limiter (shared config for both unary and stream)
	cfg := middleware.RateLimiterConfig{
		RequestsPerSecond: 5,    // Average requests per second
		Burst:             10,   // Maximum burst size
		PerIP:             true, // Enable per-IP limiting
	}

	// IMPORTANT: create ONE shared store if you want a single budget
	// for both unary and stream RPCs. If Store is left nil, each
	// interceptor will create its own in-memory store and limits
	// will be enforced independently.
	store := middleware.NewMemoryRateLimiterStore(cfg)
	cfg.Store = store

	// Add rate limiter interceptors for gRPC
	app.AddGRPCUnaryInterceptors(gofrGrpc.UnaryRateLimitInterceptor(ctx, cfg, app.Logger(), app.Metrics()))
	app.AddGRPCServerStreamInterceptors(gofrGrpc.StreamRateLimitInterceptor(ctx, cfg, app.Logger(), app.Metrics()))

	// Register your gRPC service
	packageName.Register<SERVICE_NAME>ServerWithGofr(app, &packageName.New<SERVICE_NAME>GoFrServer())

	app.Run()
}
```

> **Note**: The example above creates a single shared store so unary and stream RPCs draw from the **same** token bucket.
> If you want **independent limits** for each call type (e.g., high throughput for unary, tight limits for streams),
> omit the shared store and pass separate configs — see [Separate Limits for Unary and Stream RPCs](#separate-limits-for-unary-and-stream-rpcs) below.

> **Graceful Shutdown**: The `ctx` parameter controls the lifetime of the background cleanup goroutine that evicts expired token buckets.
> Cancel this context when the server shuts down to prevent goroutine leaks during rolling restarts.

### Parameters

The gRPC rate limiter uses the same `middleware.RateLimiterConfig` as the HTTP rate limiter:

- `RequestsPerSecond`: Average number of requests allowed per second
- `Burst`: Maximum number of requests that can be made in a burst (allows temporary spikes)
- `PerIP`: Set to `true` for per-IP limiting (recommended) or `false` for a global rate limit across all clients
- `TrustedProxies`: *(Optional)* Set to `true` to trust `X-Forwarded-For` and `X-Real-IP` gRPC metadata headers for IP extraction. Only enable when behind a trusted reverse proxy.

> **Invalid configuration**: `RequestsPerSecond` and `Burst` must both be greater than zero (a `NaN` rate is also
> rejected). If the config is invalid, the interceptor logs the error at `ERROR` level (via the logger you pass, or
> stderr if it is `nil`) and passes every RPC through **without rate limiting** (the app does not crash). To fail fast
> at startup instead, call `cfg.Validate()` and handle the returned error yourself. Because this is reported only once
> at startup, a zero `app_grpc_rate_limit_exceeded_total` does not prove the limiter is active.
>
> `MaxKeys` of `0` selects the default of 100000 keys. A negative `MaxKeys` does not disable the limiter: when GoFr
> builds the default in-memory store it falls back to the same default of 100000 and logs the correction at `ERROR`
> level. A custom `Store` is responsible for its own bound.

> **Security Warning**: Only set `TrustedProxies: true` if your application is behind a trusted reverse proxy (nginx, ALB, etc.).
> Without a trusted proxy, clients can spoof metadata headers to bypass rate limits.

### Behavior on Rate Limit Exceeded

When a client exceeds the rate limit:

1. The interceptor returns a gRPC error with status code `RESOURCE_EXHAUSTED`
2. A `retry-after` response metadata header is set, indicating how many seconds the client should wait before retrying
3. The `app_grpc_rate_limit_exceeded_total` Prometheus counter is incremented with `method` and `type` (`unary` or `stream`) labels

### Separate Limits for Unary and Stream RPCs

Unary calls and stream connections often have very different resource costs. You can pass independent configurations to each interceptor to enforce separate budgets — for example, allowing a high rate for lightweight unary calls while tightly limiting new stream connections:

```go
unaryCfg := middleware.RateLimiterConfig{
	RequestsPerSecond: 100, // High throughput for lightweight unary calls
	Burst:             50,
	PerIP:             true,
}

streamCfg := middleware.RateLimiterConfig{
	RequestsPerSecond: 5, // Streams are long-lived and expensive
	Burst:             3,
	PerIP:             true,
}

app.AddGRPCUnaryInterceptors(gofrGrpc.UnaryRateLimitInterceptor(ctx, unaryCfg, app.Logger(), app.Metrics()))
app.AddGRPCServerStreamInterceptors(gofrGrpc.StreamRateLimitInterceptor(ctx, streamCfg, app.Logger(), app.Metrics()))
```

Each config creates its own store (when `Store` is nil), so the limits are completely independent. If you instead want a **single shared budget** across both call types, create one store and assign it to both configs as shown in the [Configuration](#configuration) example above.

## Generating gRPC Client using `gofr wrap grpc client`

**1. Use the `gofr wrap grpc client` Command:**
   ```bash
gofr wrap grpc client -proto=./path/your/proto/file
   ```
This command leverages the `gofr-cli` to generate a `<SERVICE_NAME>_client.go` file (e.g., `customer_client.go`). This file must not be modified.

**2. Register the connection to your gRPC service inside your <SERVICE_METHOD> and make inter-service calls as follows :**

   ```go
// gRPC Handler with context support
func <SERVICE_METHOD>(ctx *gofr.Context) (*<SERVICE_RESPONSE>, error) {
	// Create the gRPC client
    srv, err := New<SERVICE_NAME>GoFrClient("your-grpc-server-host", ctx.Metrics())
    if err != nil {
        return nil, err
    }

    // Prepare the request
    req := &<SERVICE_REQUEST>{
    // populate fields as necessary
    }

	// Call the gRPC method with tracing/metrics enabled
    res, err := srv.<SERVICE_METHOD>(ctx, req)
    if err != nil {
        return nil, err
    }

    return res, nil
}
```
## Error Handling and Validation
GoFr's gRPC implementation includes built-in error handling and validation:

**Port Validation**: Automatically validates that gRPC ports are within valid range (1-65535)
**Port Availability**: Checks if the specified port is available before starting the server
**Server Creation**: Validates server creation and provides detailed error messages
**Container Injection**: Validates container injection into gRPC services with detailed logging
**Panic Recovery**: A panic in a unary or streaming handler is logged on the server at `ERROR` with its stack trace, and the client receives only `codes.Internal` with the message `Internal Server Error`. The call still appears in the gRPC access log and metrics.

Port Configuration
```bash
// Set custom gRPC port in .env file
GRPC_PORT=9001

// Or use default port 9000 if not specified
```
## gRPC Reflection
GoFr supports gRPC reflection for easier debugging and testing. Enable it using the configuration:
```bash
# In your .env file
GRPC_ENABLE_REFLECTION=true
```
When enabled, you can use tools like grpcurl to inspect and test your gRPC services:

```bash
# List available services
grpcurl -plaintext localhost:9000 list

# Describe a service
grpcurl -plaintext localhost:9000 describe YourService

# Make a test call
grpcurl -plaintext -d '{"name": "test"}' localhost:9000 YourService/YourMethod
```

## Built-in Metrics
GoFr automatically registers the following gRPC metrics:

+ **grpc_server_status**: Gauge indicating server status (1=running, 0=stopped)
+ **grpc_server_errors_total**: Counter for total gRPC server errors
+ **grpc_services_registered_total**: Counter for total registered gRPC services

These metrics are automatically available in your metrics endpoint and can be used for monitoring and alerting.

Request duration histograms `app_gRPC-Server_stats` and `app_gRPC-Client_stats` include `method` and `status` labels.
The `status` value is the numeric gRPC status code as a string (`"0"` for OK, `"13"` for Internal), matching the logged `statusCode`.
For example, calculate the server RPC error ratio over five minutes using the Prometheus-exported metric name:

```promql
sum(rate(app_gRPC_Server_stats_count{status!="0"}[5m]))
/
sum(rate(app_gRPC_Server_stats_count[5m]))
```

Compatibility note: the new `status` label splits existing histogram series by outcome. Update dashboards and alerts that assume one series per method to aggregate across `status`.

## Customizing gRPC Client with DialOptions

GoFr provides flexibility to customize your gRPC client connections using gRPC `DialOptions`. This allows users to configure aspects such as transport security, interceptors, and load balancing policies.
You can pass optional parameters while creating your gRPC client to tailor the connection to your needs. Here’s an example of a Unary Interceptor that sets metadata on outgoing requests:

```go
func main() {
    app := gofr.New()

    // Create a gRPC client for the service
    gRPCClient, err := client.New<SERVICE_NAME>GoFrClient(
        app.Config.Get("GRPC_SERVER_HOST"),
        app.Metrics(),
        grpc.WithChainUnaryInterceptor(MetadataUnaryInterceptor),
    )
	
    if err != nil {
        app.Logger().Errorf("Failed to create gRPC client: %v", err)
        return
    }

    greet := NewGreetHandler(gRPCClient)

    app.GET("/hello", greet.Hello)

    app.Run()
}

// MetadataUnaryInterceptor sets a custom metadata value on outgoing requests
func MetadataUnaryInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
    md := metadata.Pairs("client-id", "GoFr-Client-123")
    ctx = metadata.NewOutgoingContext(ctx, md)

    err := invoker(ctx, method, req, reply, cc, opts...)
    if err != nil {
        return fmt.Errorf("Error in %s: %v", method, err)
	}
	
	return err
}
```

This interceptor sets a metadata key `client-id` with a value of `GoFr-Client-123` for each request. Metadata can be used for authentication, tracing, or custom behaviors.

### Using TLS Credentials and Advanced Service Config
By default, gRPC connections in GoFr are made over insecure connections, which is not recommended for production. You can override this behavior using TLS credentials. Additionally, a more comprehensive service configuration can define retry policies and other settings:

```go
import (
    "google.golang.org/grpc"
    "google.golang.org/grpc/credentials"
)

// The default serviceConfig in GoFr only sets the loadBalancingPolicy to "round_robin".
const serviceConfig = `{
    "loadBalancingPolicy": "round_robin", 
    "methodConfig": [{
        "name": [{"service": "HelloService"}],
        "retryPolicy": {
            "maxAttempts": 4,
            "initialBackoff": "0.1s",
            "maxBackoff": "1s",
            "backoffMultiplier": 2.0,
            "retryableStatusCodes": ["UNAVAILABLE", "RESOURCE_EXHAUSTED"]
        }
    }]
}`

func main() {
    app := gofr.New()

    creds, err := credentials.NewClientTLSFromFile("path/to/cert.pem", "")
    if err != nil {
        app.Logger().Errorf("Failed to load TLS certificate: %v", err)
        return
    }

    gRPCClient, err := client.New<SERVICE_NAME>GoFrClient(
        app.Config.Get("GRPC_SERVER_HOST"),
        app.Metrics(),
        grpc.WithTransportCredentials(creds),
        grpc.WithDefaultServiceConfig(serviceConfig),
    )
	
    if err != nil {
        app.Logger().Errorf("Failed to create gRPC client: %v", err)
        return
    }

    greet := NewGreetHandler(gRPCClient)

    app.GET("/hello", greet.Hello)

    app.Run()
}
```

In this example:
- `WithTransportCredentials` sets up TLS security.
- `WithDefaultServiceConfig` defines retry policies with exponential backoff and specific retryable status codes.

### Further Reading
For more details on configurable DialOptions, refer to the [official gRPC package for Go](https://pkg.go.dev/google.golang.org/grpc#DialOption).

## HealthChecks in GoFr's gRPC Service/Clients
Health Checks in GoFr's gRPC Services

GoFr provides built-in health checks for gRPC services, enabling observability, monitoring, and inter-service health verification.

### Client Interface

```go
type <SERVICE_NAME>GoFrClient interface {
    SayHello(*gofr.Context, *HelloRequest, ...grpc.CallOption) (*HelloResponse, error)
    health
}

type health interface {
    Check(ctx *gofr.Context, in *grpc_health_v1.HealthCheckRequest, opts ...grpc.CallOption) (*grpc_health_v1.HealthCheckResponse, error)
    Watch(ctx *gofr.Context, in *grpc_health_v1.HealthCheckRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[grpc_health_v1.HealthCheckResponse], error)
}
```

### Server Integration
```go
type <SERVICE_NAME>GoFrServer struct {
    health *healthServer
}
```
Supported Methods for HealthCheck :
```go
func (h *healthServer) Check(ctx *gofr.Context, req *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error)
func (h *healthServer) Watch(ctx *gofr.Context, in *grpc_health_v1.HealthCheckRequest, stream grpc_health_v1.Health_WatchServer) error
func (h *healthServer) SetServingStatus(ctx *gofr.Context, service string, status grpc_health_v1.HealthCheckResponse_ServingStatus)
func (h *healthServer) Shutdown(ctx *gofr.Context)
func (h *healthServer) Resume(ctx *gofr.Context)
```
> ##### Check out the example of setting up a gRPC server/client in GoFr: [Visit GitHub](https://github.com/gofr-dev/gofr/tree/main/examples/grpc)