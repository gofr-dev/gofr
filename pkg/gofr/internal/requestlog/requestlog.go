// Package requestlog holds the HTTP request log entry. It lives apart from the middleware package so the
// logging package can write the entry without reflection while neither package imports the other;
// middleware re-exports the type as RequestLog.
package requestlog

import (
	"fmt"
	"io"
	"unicode/utf8"

	"gofr.dev/pkg/gofr/internal/jsonenc"
)

// RequestLog represents a log entry for HTTP requests.
type RequestLog struct {
	TraceID      string `json:"trace_id,omitempty"`
	SpanID       string `json:"span_id,omitempty"`
	StartTime    string `json:"start_time,omitempty"`
	ResponseTime int64  `json:"response_time,omitempty"`
	Method       string `json:"method,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	IP           string `json:"ip,omitempty"`
	URI          string `json:"uri,omitempty"`
	Response     int    `json:"response,omitempty"`
}

// AppendJSON appends rl as encoding/json encodes it: declared field order, every field omitted when
// zero. It reports false, with b unchanged, when a string field is not valid UTF-8; the caller then
// encodes rl with encoding/json. A reflective test fails if a field is added to RequestLog without
// being handled here.
func AppendJSON(b []byte, rl *RequestLog) ([]byte, bool) {
	if rl == nil {
		return append(b, "null"...), true
	}

	if !rl.valid() {
		return b, false
	}

	b = append(b, '{')
	n := len(b)

	b = appendStringField(b, n, "trace_id", rl.TraceID)
	b = appendStringField(b, n, "span_id", rl.SpanID)
	b = appendStringField(b, n, "start_time", rl.StartTime)

	if rl.ResponseTime != 0 {
		b = jsonenc.AppendInt(appendKey(b, n, "response_time"), rl.ResponseTime)
	}

	b = appendStringField(b, n, "method", rl.Method)
	b = appendStringField(b, n, "user_agent", rl.UserAgent)
	b = appendStringField(b, n, "ip", rl.IP)
	b = appendStringField(b, n, "uri", rl.URI)

	if rl.Response != 0 {
		b = jsonenc.AppendInt(appendKey(b, n, "response"), int64(rl.Response))
	}

	return append(b, '}'), true
}

func (rl *RequestLog) valid() bool {
	return utf8.ValidString(rl.TraceID) && utf8.ValidString(rl.SpanID) && utf8.ValidString(rl.StartTime) &&
		utf8.ValidString(rl.Method) && utf8.ValidString(rl.UserAgent) && utf8.ValidString(rl.IP) &&
		utf8.ValidString(rl.URI)
}

// appendKey writes `"key":`, preceded by a comma unless b is still just past the opening brace at n.
func appendKey(b []byte, n int, key string) []byte {
	if len(b) > n {
		b = append(b, ',')
	}

	b = append(b, '"')
	b = append(b, key...)

	return append(b, '"', ':')
}

func appendStringField(b []byte, n int, key, v string) []byte {
	if v == "" {
		return b
	}

	return jsonenc.AppendString(appendKey(b, n, key), v)
}

func (rl *RequestLog) PrettyPrint(writer io.Writer) {
	fmt.Fprintf(writer, "\u001B[38;5;8m%s \u001B[38;5;%dm%-6d\u001B[0m "+
		"%8d\u001B[38;5;8mµs\u001B[0m %s %s \n", rl.TraceID, colorForStatusCode(rl.Response), rl.Response, rl.ResponseTime, rl.Method, rl.URI)
}

func colorForStatusCode(status int) int {
	const (
		blue   = 34
		red    = 202
		yellow = 220
	)

	switch {
	case status >= 200 && status < 300:
		return blue
	case status >= 400 && status < 500:
		return yellow
	case status >= 500 && status < 600:
		return red
	}

	return 0
}
