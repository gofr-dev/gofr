package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// WSKey defines the key type for WSConnectionKey.
type WSKey string

// WSConnectionKey is a key constant that stores the connection id in the request context.
const WSConnectionKey WSKey = "ws-connection-key"

// Connection is a wrapper for gorilla websocket connection.
type Connection struct {
	*websocket.Conn

	// Mutex to prevent race conditions on write operations
	writeMutex sync.Mutex
}

// ErrorConnection is the connection error that occurs when websocket connection cannot be established.
var ErrorConnection = errors.New("couldn't establish connection to web socket")

// ErrorNotWebSocketUpgrade is returned by a WebSocket route handler when the request never went
// through the WebSocket upgrade handshake (no WSConnectionKey on its context), as opposed to
// ErrorConnection, which means the upgrade happened but the resulting connection is missing or
// already closed. The former is a client error - the client simply never attempted an upgrade -
// while the latter is a server-side fault, so the two carry different HTTP status codes: this type
// implements StatusCode() to map to 400 (RFC 6455 4.2.1 calls for "an appropriate error code (such
// as 400 Bad Request)" on a failed handshake attempt), while ErrorConnection has no StatusCode()
// method and falls back to gofr's default 500.
type ErrorNotWebSocketUpgrade struct{}

func (ErrorNotWebSocketUpgrade) Error() string {
	return "request did not include a WebSocket upgrade"
}

func (ErrorNotWebSocketUpgrade) StatusCode() int {
	return http.StatusBadRequest
}

// The message types are defined in RFC 6455, section 11.8.
const (
	// TextMessage denotes a text data message. The text message payload is
	// interpreted as UTF-8 encoded text data.
	TextMessage = 1
)

type WSUpgrader struct {
	Upgrader Upgrader
}

// NewWSUpgrader initialize a new websocket upgrader that upgrades an incoming http request
// to a websocket connection. It takes in Options that can be used to customize the upgraded connections.
func NewWSUpgrader(opts ...Options) *WSUpgrader {
	defaultUpgrader := &websocket.Upgrader{}
	for _, opt := range opts {
		opt(defaultUpgrader)
	}

	return &WSUpgrader{
		Upgrader: defaultUpgrader,
	}
}

func (*Connection) Context() context.Context {
	return context.TODO() // Implement proper context handling if needed
}

func (*Connection) Param(_ string) string {
	return "" // Not applicable for WebSocket, can be implemented if needed
}

func (*Connection) PathParam(_ string) string {
	return "" // Not applicable for WebSocket, can be implemented if needed
}

func (w *Connection) Bind(v any) error {
	_, message, err := w.Conn.ReadMessage()
	if err != nil {
		return err
	}

	switch v := v.(type) {
	case *string:
		*v = string(message)
	default:
		return json.Unmarshal(message, v)
	}

	return nil
}

// WriteMessage writes the data on the underlying ws connection.
//
// gorilla/websocket allows one concurrent writer: NextWriter, WriteMessage, WriteJSON,
// WritePreparedMessage, SetWriteDeadline, EnableWriteCompression and SetCompressionLevel are
// all serialized by this wrapper through the same mutex, so they may be called concurrently.
func (w *Connection) WriteMessage(messageType int, data []byte) error {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	return w.Conn.WriteMessage(messageType, data)
}

// WriteJSON writes the JSON encoding of v as a message, serialized with the other write methods.
func (w *Connection) WriteJSON(v any) error {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	return w.Conn.WriteJSON(v)
}

// WritePreparedMessage writes a prepared message, serialized with the other write methods.
func (w *Connection) WritePreparedMessage(pm *websocket.PreparedMessage) error {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	return w.Conn.WritePreparedMessage(pm)
}

// EnableWriteCompression enables or disables write compression, serialized with the other write methods.
func (w *Connection) EnableWriteCompression(enable bool) {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	w.Conn.EnableWriteCompression(enable)
}

// SetCompressionLevel sets the flate compression level, serialized with the other write methods.
func (w *Connection) SetCompressionLevel(level int) error {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	return w.Conn.SetCompressionLevel(level)
}

// NextWriter returns a writer for the next message. The write lock is held until the returned
// writer is closed (or a Write on it fails), so the caller must Close it; other writes on this
// connection block meanwhile, so the goroutine holding the writer must not call them (including
// SetWriteDeadline) before Close. Unlike gorilla, an open writer is not auto-closed by the next write.
func (w *Connection) NextWriter(messageType int) (io.WriteCloser, error) {
	w.writeMutex.Lock()

	wc, err := w.Conn.NextWriter(messageType)
	if err != nil {
		w.writeMutex.Unlock()

		return nil, err
	}

	return &lockedWriter{WriteCloser: wc, unlock: w.writeMutex.Unlock}, nil
}

// lockedWriter releases the connection write lock exactly once when closed.
type lockedWriter struct {
	io.WriteCloser

	once   sync.Once
	unlock func()
}

// Write releases the lock when it fails: gorilla has already ended the message by then, so a
// caller that returns on the error without calling Close must not wedge every later write.
func (l *lockedWriter) Write(p []byte) (int, error) {
	n, err := l.WriteCloser.Write(p)
	if err != nil {
		l.once.Do(l.unlock)
	}

	return n, err
}

func (l *lockedWriter) Close() error {
	defer l.once.Do(l.unlock)

	return l.WriteCloser.Close()
}

// ReadMessage reads the next message from the websocket connection.
//
// This method is thread-safe and can be called concurrently with WriteMessage.
func (w *Connection) ReadMessage() (messageType int, p []byte, err error) {
	return w.Conn.ReadMessage()
}

// SetReadDeadline sets the read deadline for the websocket connection.
func (w *Connection) SetReadDeadline(t time.Time) error {
	return w.Conn.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline for the websocket connection.
func (w *Connection) SetWriteDeadline(t time.Time) error {
	w.writeMutex.Lock()
	defer w.writeMutex.Unlock()

	return w.Conn.SetWriteDeadline(t)
}

func (*Connection) HostName() string {
	return "" // Not applicable for WebSocket, can be implemented if needed
}

// Manager is a websocket manager that handles the upgrader and manages all
// active connections through ConnectionHub.
type Manager struct {
	ConnectionHub
	WebSocketUpgrader *WSUpgrader
}

// ConnectionHub stores and provide functionality to work with
// all active connections with websocket clients.
type ConnectionHub struct {
	mu                   sync.RWMutex
	WebSocketConnections map[string]*Connection
}

// New initializes a new websocket manager with default websocket upgrader.
func New() *Manager {
	return &Manager{
		WebSocketUpgrader: NewWSUpgrader(),
		ConnectionHub: ConnectionHub{
			mu:                   sync.RWMutex{},
			WebSocketConnections: make(map[string]*Connection),
		},
	}
}

// Upgrade calls the upgrader to upgrade an http connection to a websocket connection.
func (u *WSUpgrader) Upgrade(w http.ResponseWriter, r *http.Request,
	responseHeader http.Header) (*websocket.Conn, error) {
	return u.Upgrader.Upgrade(w, r, responseHeader)
}

// GetWebsocketConnection returns a websocket connection which has been initialized in the middleware.
func (ws *Manager) GetWebsocketConnection(connID string) *Connection {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	return ws.WebSocketConnections[connID]
}

// ListConnections returns a list of all active WebSocket connection IDs.
func (ws *Manager) ListConnections() []string {
	ws.mu.RLock()
	defer ws.mu.RUnlock()

	connections := make([]string, 0, len(ws.WebSocketConnections))
	for connID := range ws.WebSocketConnections {
		connections = append(connections, connID)
	}

	return connections
}

// GetConnectionByServiceName retrieves a WebSocket connection by its service name.
func (ws *Manager) GetConnectionByServiceName(serviceName string) *Connection {
	ws.mu.RLock()
	defer ws.mu.RUnlock()

	return ws.WebSocketConnections[serviceName]
}

// AddWebsocketConnection add a new connection with the connection id key.
func (ws *Manager) AddWebsocketConnection(connID string, conn *Connection) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	ws.WebSocketConnections[connID] = conn
}

// CloseConnection closes a websocket connection and then removes it from the connection hub.
func (ws *Manager) CloseConnection(connID string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()

	if conn, ok := ws.WebSocketConnections[connID]; ok {
		if conn.Conn != nil {
			conn.Close()
		}

		delete(ws.WebSocketConnections, connID)
	}
}

func (*Connection) Params(string) []string {
	return nil
}
