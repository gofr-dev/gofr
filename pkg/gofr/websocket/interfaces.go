package websocket

import (
	"net/http"

	"github.com/gorilla/websocket"
)

// Upgrader interface for upgrading HTTP connections to WebSocket connections.
//
// On failure Upgrade should write the error response itself (as gorilla does); if it writes
// nothing, GoFr answers 400 Bad Request. GoFr never writes after an Upgrade that already responded.
type Upgrader interface {
	Upgrade(w http.ResponseWriter, r *http.Request, responseHeader http.Header) (*websocket.Conn, error)
}
