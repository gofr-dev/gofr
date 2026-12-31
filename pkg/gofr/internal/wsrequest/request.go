// Package wsrequest links GoFr's upgrade route to the private request field in websocket.Connection.
package wsrequest

import "context"

// Request is the request metadata a WebSocket connection delegates to after an
// upgrade. Keeping this small interface avoids coupling the websocket package
// to a particular HTTP transport implementation.
type Request interface {
	Context() context.Context
	Param(string) string
	PathParam(string) string
	HostName() string
	Params(string) []string
}

// Set attaches the upgrade request before the handler runs. The connection is
// a *websocket.Connection, passed as any to avoid an import cycle.
//
//nolint:gochecknoglobals // Registered once by websocket during package initialization.
var Set func(conn any, req Request)
