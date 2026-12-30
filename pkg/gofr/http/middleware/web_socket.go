package middleware

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/google/uuid"
	gorillaWebsocket "github.com/gorilla/websocket"

	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/internal/ownmw"
	"gofr.dev/pkg/gofr/internal/routemark"
	"gofr.dev/pkg/gofr/websocket"
)

var errHijackUnsupported = errors.New("response writer does not support hijacking")

// upgradeTracker records whether an Upgrader wrote a response or hijacked the connection, so a
// failed upgrade that answered nothing can still get a fallback status.
type upgradeTracker struct {
	http.ResponseWriter
	responded bool
}

func (t *upgradeTracker) WriteHeader(code int) {
	t.responded = true
	t.ResponseWriter.WriteHeader(code)
}

func (t *upgradeTracker) Write(b []byte) (int, error) {
	t.responded = true

	return t.ResponseWriter.Write(b)
}

func (t *upgradeTracker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := t.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errHijackUnsupported
	}

	t.responded = true

	return h.Hijack()
}

func (t *upgradeTracker) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// WSHandlerUpgrade middleware upgrades the incoming http request to a websocket connection using websocket upgrader.
//
// Only a request that matched a route registered through App.WebSocket is upgraded. An Upgrade
// header on any other route is ignored and the request is served as plain HTTP: upgrading every
// route hijacked connections no handler ever closed, so repeated upgrade requests to an ordinary
// route exhausted file descriptors (gofr#4635).
//
// The hub key is a server-generated ID, never the client-supplied Sec-WebSocket-Key: a repeated
// or missing key used to overwrite another client's connection (or the same empty key for all of
// them) — also gofr#4635.
func WSHandlerUpgrade(c *container.Container, wsManager *websocket.Manager) func(inner http.Handler) http.Handler {
	return ownmw.Mark(func(inner http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gorillaWebsocket.IsWebSocketUpgrade(r) && routemark.IsWebSocket(routemark.Matched(r)) {
				tw := &upgradeTracker{ResponseWriter: w}

				conn, err := wsManager.WebSocketUpgrader.Upgrade(tw, r, nil)
				if err != nil {
					c.Errorf("Failed to upgrade to WebSocket: %v", err)

					// gorilla's upgrader writes its own error response, so GoFr adds none. A custom
					// upgrader that wrote nothing would otherwise leave the client an empty 200.
					if tw.responded {
						return
					}

					http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)

					return
				}

				connID := uuid.New().String()

				// Add the connection to the hub
				wsManager.AddWebsocketConnection(connID, &websocket.Connection{Conn: conn})

				// Store the websocket connection ID in the context
				ctx := context.WithValue(r.Context(), websocket.WSConnectionKey, connID)
				r = r.WithContext(ctx)
			}

			inner.ServeHTTP(w, r)
		})
	})
}
