// Package requestlog is how the logging package writes the HTTP request log without reflection. The
// entry type is middleware.RequestLog, which logging cannot import (middleware depends on logging), and
// exporting an encoding method on it would add public API. This package is internal and imports nothing
// from either side, so a variable both can reach carries the call.
package requestlog

// Encoder appends one request log entry to b as encoding/json encodes it. It reports false, with b
// unchanged, when it cannot; the caller then uses encoding/json.
type Encoder interface {
	AppendJSON(b []byte) ([]byte, bool)
}

// EncoderFor is set by package middleware when it initializes. It returns the Encoder for msg, and
// false when msg is not a request log.
//
//nolint:gochecknoglobals // a hook variable is the only way to reach an unexported type from logging.
var EncoderFor func(msg any) (Encoder, bool)
