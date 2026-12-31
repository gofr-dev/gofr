---
description: "Build real-time WebSocket endpoints in GoFr. Full-duplex channels for chat, notifications, and live updates with customizable upgrader options included."
nextjs:
  metadata:
    title: "WebSockets in GoFr — Real-Time Bidirectional Channels"
    description: "Build real-time WebSocket endpoints in GoFr. Full-duplex channels for chat, notifications, and live updates with customizable upgrader options included."
---

# Websockets

WebSockets provide a full-duplex communication channel over a single, long-lived connection, making them ideal for 
real-time applications like chat, notifications, and live updates. GoFr provides a convenient way to integrate websockets
into your application. By leveraging GoFr's WebSocket support and customizable upgrader options,
users can efficiently manage real-time communication in your applications.

Only routes registered with `app.WebSocket` are upgraded to WebSocket connections. An upgrade request sent to any
other route is served as that route's normal HTTP response.

## Usage in GoFr

Here is a simple example to set up a WebSocket server in GoFr:

```go
package main

import (
	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.New()

	app.WebSocket("/ws", WSHandler)

	app.Run()
}

func WSHandler(ctx *gofr.Context) (any, error) {
	var message string

	err := ctx.Bind(&message)
	if err != nil {
		ctx.Logger.Errorf("Error binding message: %v", err)
		return nil, err
	}

	ctx.Logger.Infof("Received message: %s", message)

	return message, nil
}
```

### Request metadata

The WebSocket handler keeps the metadata from the HTTP upgrade request. Path parameters, query
parameters, the host name, and authentication information can be read from the same context as an
HTTP handler. `ctx.Request.Context()` is canceled when the connection closes.

```go
app.WebSocket("/rooms/{room}", func(ctx *gofr.Context) (any, error) {
	var msg string
	if err := ctx.Bind(&msg); err != nil {
		return nil, err
	}

	return map[string]any{
		"room": ctx.PathParam("room"),
		"filter": ctx.Param("filter"),
		"user": ctx.GetAuthInfo().GetUsername(),
	}, nil
})
```

## Configuration Options
GoFr allows us to customize the WebSocket upgrader with several options. We can set these options using the 
`websocket.NewWSUpgrader` function. Here is the list of options we can apply to your websocket upgrader using GoFr.

- `HandshakeTimeout (WithHandshakeTimeout)`: Sets the handshake timeout.
- `ReadBufferSize (WithReadBufferSize)`: Sets the size of the read buffer.
- `WriteBufferSize (WithWriteBufferSize)`: Sets the size of the write buffer.
- `Subprotocols (WithSubprotocols)`: Sets the supported sub-protocols.
- `Error (WithError)`:  Sets the function that writes the error response for a failed upgrade. GoFr adds nothing to that response. If the upgrader (or this function) writes nothing, GoFr answers `400 Bad Request`.
- `CheckOrigin (WithCheckOrigin)`: Sets a custom origin check function.
- `Compression (WithCompression)`:  Enables compression.

## Message Size Limit

By default, GoFr does not limit the size of a message a client sends over a WebSocket, so one client can make the server buffer a very large message in memory. Set `WS_MAX_MESSAGE_BYTES` to the largest message your app expects, for example `1048576` for 1 MiB.

- A message over the limit closes the connection with close code `1009` (message too big), and `ctx.Bind` returns `websocket: read limit exceeded`.
- If `WS_MAX_MESSAGE_BYTES` is unset or `0`, messages are not limited.
- A negative or non-numeric value logs a warning at startup, and no limit is applied.

The limit counts frame payload bytes on the wire, summed across fragments; frame headers are not counted. With `WithCompression` enabled it therefore bounds the compressed size of a message, not its size after decompression.

## Writing Messages

GoFr provides the `WriteMessageToSocket` method to send messages to the underlying websocket connection in a thread-safe way. The data parameter can be a string, []byte, or any struct that can be marshaled to JSON.

## Example:
We can configure the Upgrader by creating a chain of option functions provided by GoFr.

```go
package main

import (
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/websocket"
)

func main() {
	app := gofr.New()

	wsUpgrader := websocket.NewWSUpgrader(
		websocket.WithHandshakeTimeout(5*time.Second), // Set handshake timeout
		websocket.WithReadBufferSize(2048),            // Set read buffer size
		websocket.WithWriteBufferSize(2048),           // Set write buffer size
		websocket.WithSubprotocols("chat", "binary"),  // Specify subprotocols
		websocket.WithCompression(),                   // Enable compression
	)

	app.OverrideWebsocketUpgrader(wsUpgrader)

	app.WebSocket("/ws", WSHandler)

	app.Run()
}

func WSHandler(ctx *gofr.Context) (any, error) {
	var message string

	err := ctx.Bind(&message)
	if err != nil {
		ctx.Logger.Errorf("Error binding message: %v", err)
		return nil, err
	}

	ctx.Logger.Infof("Received message: %s", message)

	err = ctx.WriteMessageToSocket("Hello! GoFr")
	if err != nil {
		return nil, err
	}

	return message, nil
}
```
> #### Check out the example on how to read/write through a WebSocket in GoFr: [Visit GitHub](https://github.com/gofr-dev/gofr/blob/main/examples/using-web-socket/main.go)

## Inter-Service WebSocket Communication

GoFr also supports Inter-Service WebSocket Communication, enabling seamless communication between services using WebSocket connections. 
This feature is particularly useful for microservices architectures where services need to exchange real-time data.

## Key Methods: 

1. **AddWSService**
This method registers a WebSocket service and establishes a persistent connection to the specified service. It also supports automatic reconnection in case of connection failures.

**Parameters:**


- `serviceName (string)`: A unique name for the WebSocket service.
- `url (string)`: The WebSocket URL of the target service.
- `headers ( map[string][]string)`: HTTP headers to include in the WebSocket handshake.
-  `enableReconnection (bool)`: A boolean to enable automatic reconnection.
- `retryInterval (time.Duration)`: The interval between reconnection attempts.

2. **WriteMessageToService**
This method sends a message to a WebSocket connection associated with a specific service.

**Parameters:**

- `serviceName (string)`: The name of the WebSocket service.
- `data (any)`: The message to send. It can be a string, []byte, or any struct that can be marshaled to JSON.

## Usage in GoFr

```go
package main

import (
	"time"
	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.New()

	// Add a WebSocket service
	err := app.AddWSService("notification-service", "ws://notifications.example.com/ws", nil, true, 5*time.Second)
	if err != nil {
		app.Logger().Errorf("Failed to add WebSocket service: %v", err)
		return
	}

	// Example route to send a message to the notification service
	app.POST("/send-notification", func(ctx *gofr.Context) (any, error) {
		message := map[string]string{
			"title":   "New Message",
			"content": "You have a new notification!",
		}

		err := ctx.WriteMessageToService("notification-service", message)
		if err != nil {
			ctx.Logger.Errorf("Failed to send message: %v", err)
			return nil, err
		}

		return "Notification sent successfully!", nil
	})

	app.Run()
}
```
