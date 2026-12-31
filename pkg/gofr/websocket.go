package gofr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	gWebsocket "github.com/gorilla/websocket"

	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/internal/wsrequest"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/websocket"
)

const wsMaxMessageBytesKey = "WS_MAX_MESSAGE_BYTES"

var (
	ErrMarshalingResponse = errors.New("error marshaling response")
	ErrConnectionNotFound = errors.New("connection not found for service")
)

// OverrideWebsocketUpgrader replaces the WebSocket upgrader. A failing Upgrade should write its own
// error response; if it writes nothing, GoFr answers 400 Bad Request.
func (a *App) OverrideWebsocketUpgrader(wsUpgrader websocket.Upgrader) {
	a.httpServer.ws.WebSocketUpgrader.Upgrader = wsUpgrader
}

// applyWebSocketReadLimit sets WS_MAX_MESSAGE_BYTES on an upgraded connection, before the first read.
// Without a limit gorilla buffers a message of any size, so one client can exhaust the server's memory
// (gofr#4767). A larger message closes the connection with close code 1009.
func (a *App) applyWebSocketReadLimit(conn *gWebsocket.Conn) {
	if a.httpServer == nil || a.httpServer.wsMaxMessageBytes <= 0 {
		return
	}

	conn.SetReadLimit(a.httpServer.wsMaxMessageBytes)
}

// readWSMaxMessageBytes reads WS_MAX_MESSAGE_BYTES. Unset or 0 returns 0, which means no limit. A value that is
// negative or not an integer also returns 0, after a warning that names the key but not the value.
func readWSMaxMessageBytes(cfg config.Config, logger logging.Logger) int64 {
	value := strings.TrimSpace(cfg.Get(wsMaxMessageBytesKey))
	if value == "" {
		return 0
	}

	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		logger.Warnf("invalid value for config %s, expected a non-negative integer: no limit is applied",
			wsMaxMessageBytesKey)

		return 0
	}

	return n
}

// WebSocket registers a handler function for a WebSocket route. This method allows you to define a route handler for
// WebSocket connections. It internally handles the WebSocket handshake and provides a `websocket.Connection` object
// within the handler context. User can access the underlying WebSocket connection using `ctx.GetWebsocketConnection()`.
//
// The route is marked as a WebSocket route during server setup, and only such a route is ever
// upgraded to a WebSocket connection: an Upgrade header sent to any other route is ignored and
// the request is served as plain HTTP. Upgrading every route leaked the hijacked connection —
// no handler ever closed it — so repeated upgrade requests to an ordinary route exhausted file
// descriptors (gofr#4635).
func (a *App) WebSocket(route string, handler Handler) {
	a.registeringWebSocket = true
	defer func() { a.registeringWebSocket = false }()

	a.add("GET", route, func(ctx *Context) (any, error) {
		connID, ok := ctx.Request.Context().Value(websocket.WSConnectionKey).(string)
		if !ok {
			// The request never went through the WebSocket upgrade middleware
			// (e.g. a plain HTTP GET with no Upgrade headers), so no
			// WSConnectionKey was ever set on the context.
			return nil, websocket.ErrorNotWebSocketUpgrade{}
		}

		conn := a.httpServer.ws.GetWebsocketConnection(connID)
		if conn == nil || conn.Conn == nil {
			return nil, websocket.ErrorConnection
		}

		wsrequest.Set(conn, ctx.Request)
		ctx.Request = conn

		a.applyWebSocketReadLimit(conn.Conn)

		// The parent must be ctx.currentContext(), not ctx nor ctx.Context: both
		// forward to the context being set here, so the value context's parent
		// would be itself. Any walk of the parent chain other than the lucky
		// first lookup (e.g. .Done(), or a .Value() for any other key) would then
		// recurse into itself forever -- an unrecoverable stack overflow, since
		// recover() cannot catch a fatal error.
		ctx.setContext(context.WithValue(ctx.currentContext(), websocket.WSConnectionKey, conn))

		defer a.httpServer.ws.CloseConnection(connID)

		handleWebSocketConnection(ctx, conn, handler)

		return nil, nil
	})
}

// AddWSService registers a WebSocket service, establishes a persistent connection, and optionally handles reconnection.
func (a *App) AddWSService(serviceName, url string, headers http.Header, enableReconnection bool, retryInterval time.Duration) error {
	conn, resp, err := gWebsocket.DefaultDialer.Dial(url, headers)
	if resp != nil {
		resp.Body.Close()
	}

	if err != nil {
		a.Logger().Errorf("Failed to establish WebSocket connection to %s: %v", url, err)

		if enableReconnection {
			a.handleReconnection(serviceName, url, headers, retryInterval)

			return nil
		}

		return err
	}

	a.container.AddConnection(serviceName, &websocket.Connection{Conn: conn})

	a.Logger().Infof("Successfully connected to WebSocket service: %s", serviceName)

	return nil
}

func (a *App) handleReconnection(serviceName, url string, headers http.Header, retryInterval time.Duration) {
	go func() {
		for {
			conn, resp, err := gWebsocket.DefaultDialer.Dial(url, headers)
			if resp != nil {
				resp.Body.Close()
			}

			if err == nil {
				a.Logger().Infof("Successfully connected to WebSocket service: %s", serviceName)

				a.container.AddConnection(serviceName, &websocket.Connection{Conn: conn})

				return
			}

			time.Sleep(retryInterval)

			a.Logger().Debugf("Reconnecting to WebSocket service: %s. Retry interval: %v", url, retryInterval)
		}
	}()
}

func handleWebSocketConnection(ctx *Context, conn *websocket.Connection, handler Handler) {
	for {
		response, err := handler(ctx)
		if handleWebSocketError(ctx, "error handling message", err) {
			break
		}

		message, err := serializeMessage(response)
		if handleWebSocketError(ctx, "failed to serialize message", err) {
			continue
		}

		err = conn.WriteMessage(websocket.TextMessage, message)
		if handleWebSocketError(ctx, "failed to write response to websocket", err) {
			break
		}
	}
}

func handleWebSocketError(ctx *Context, msg string, err error) bool {
	if err == nil {
		return false
	}

	ctx.Errorf("%s: %v", msg, err)

	// Check if the error is a WebSocket close error or if the underlying TCP connection is closed.
	// This prevents unnecessary retries and avoids an infinite loop of read/write operations on the WebSocket.
	// ErrReadLimit is terminal too: gorilla has already closed the connection with code 1009, and reading a
	// failed connection again only repeats the error until gorilla panics (gofr#4767).
	// ErrCloseSent covers a handler that swallows that error: the close frame is already sent, so the next write fails with it.
	return gWebsocket.IsCloseError(err, gWebsocket.CloseNormalClosure, gWebsocket.CloseGoingAway,
		gWebsocket.CloseAbnormalClosure) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, gWebsocket.ErrReadLimit) || errors.Is(err, gWebsocket.ErrCloseSent) ||
		strings.Contains(err.Error(), "broken pipe") ||
		strings.Contains(err.Error(), "connection reset by peer")
}

func serializeMessage(response any) ([]byte, error) {
	var (
		message []byte
		err     error
	)

	switch v := response.(type) {
	case string:
		message = []byte(v)
	case []byte:
		message = v
	default:
		message, err = json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrMarshalingResponse, err)
		}
	}

	return message, nil
}
