package http

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/internal/headercarrier"
)

const (
	// routerSpanName is the name of the span around the handler of every route added with Add.
	routerSpanName = "gofr-router"

	// routerSpanScope is the instrumentation scope that span has always carried. Tracing backends
	// group by it (some build the operation name from it), so it stays although GoFr now creates the
	// span itself: otelhttp records the same data with twice the allocations, and current versions also
	// record the query string, which can hold secrets.
	routerSpanScope = "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	// maxRouterSpanAttrs is the most attributes the span gets.
	maxRouterSpanAttrs = 13
)

//nolint:gochecknoglobals // immutable, shared by every request.
var routerSpanOpts = []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindServer)}

// attrPool holds the buffers the attributes are collected in. The span copies them.
//
//nolint:gochecknoglobals // shared by every route.
var attrPool = sync.Pool{
	New: func() any { return new([maxRouterSpanAttrs]attribute.KeyValue) },
}

// routerSpan runs a route's handler inside the "gofr-router" span: a SERVER span that describes the
// request and the response. The span of the Tracer middleware covers the middlewares too, this one
// only the handler.
type routerSpan struct {
	handler http.Handler
}

// Unwrap returns the handler the route was added with, for code that looks at what it is.
func (s routerSpan) Unwrap() http.Handler { return s.handler }

func (s routerSpan) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parent := trace.SpanFromContext(r.Context())
	if !isTraced(parent) {
		s.handler.ServeHTTP(w, r)

		return
	}

	// The incoming headers are read again, so for a request that carries a trace the parent of this
	// span is the caller's span, next to the Tracer middleware's span and not below it.
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), headercarrier.Carrier(r.Header))

	ctx, span := parent.TracerProvider().Tracer(routerSpanScope).Start(ctx, routerSpanName, routerSpanOpts...)
	defer span.End()

	// Collected before the handler runs, which may change the request, and set in one call after it:
	// the span copies its attributes each time the list grows.
	buf := attrPool.Get().(*[maxRouterSpanAttrs]attribute.KeyValue)
	attrs := appendRequestAttrs(buf[:0], r)

	r = r.WithContext(ctx)
	body := countBody(r)
	sw := &spanWriter{ResponseWriter: w}

	s.handler.ServeHTTP(sw, r)

	span.SetAttributes(appendResponseAttrs(attrs, sw, body)...)

	if sw.statusCode() >= http.StatusInternalServerError {
		span.SetStatus(codes.Error, "")
	}

	clear(buf[:])
	attrPool.Put(buf)
}

// isTraced reports whether the request around span is being recorded. A span that has ended records
// no more, but the request is still traced when a middleware ended its own span before calling the
// next handler; only a span the SDK records is a ReadOnlySpan.
func isTraced(span trace.Span) bool {
	if span.IsRecording() {
		return true
	}

	_, recorded := span.(sdktrace.ReadOnlySpan)

	return recorded
}

// appendRequestAttrs describes the request with the attributes of the OTel HTTP server convention.
// The query string is left out: it can hold secrets.
func appendRequestAttrs(attrs []attribute.KeyValue, r *http.Request) []attribute.KeyValue {
	scheme, defaultPort := "http", "80"
	if r.TLS != nil {
		scheme, defaultPort = "https", "443"
	}

	host, port := splitHostPort(r.Host)
	if port == defaultPort {
		port = ""
	}

	peer, peerPort := splitHostPort(r.RemoteAddr)

	client, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ",")
	if client == "" {
		client = peer
	}

	_, protocol, _ := strings.Cut(r.Proto, "/")

	attrs = append(attrs,
		attribute.String("server.address", host),
		attribute.String("http.request.method", r.Method),
		attribute.String("url.scheme", scheme))
	attrs = appendPort(attrs, "server.port", port)
	attrs = appendString(attrs, "network.peer.address", peer)
	attrs = appendPort(attrs, "network.peer.port", peerPort)
	attrs = appendString(attrs, "user_agent.original", r.UserAgent())
	attrs = appendString(attrs, "client.address", client)
	attrs = appendString(attrs, "url.path", r.URL.Path)

	return appendString(attrs, "network.protocol.version", protocol)
}

func appendResponseAttrs(attrs []attribute.KeyValue, w *spanWriter, body *countingBody) []attribute.KeyValue {
	if body != nil {
		if n := body.read.Load(); n > 0 {
			attrs = append(attrs, attribute.Int64("http.request.body.size", n))
		}
	}

	if w.written > 0 {
		attrs = append(attrs, attribute.Int64("http.response.body.size", w.written))
	}

	return append(attrs, attribute.Int("http.response.status_code", w.statusCode()))
}

func appendString(attrs []attribute.KeyValue, key, value string) []attribute.KeyValue {
	if value == "" {
		return attrs
	}

	return append(attrs, attribute.String(key, value))
}

func appendPort(attrs []attribute.KeyValue, key, port string) []attribute.KeyValue {
	if port == "" {
		return attrs
	}

	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return attrs
	}

	return append(attrs, attribute.Int64(key, int64(n)))
}

// splitHostPort is net.SplitHostPort for an address that may carry no port. That one returns an error
// then, which would cost an allocation on every request to a server on port 80 or 443.
func splitHostPort(hostport string) (host, port string) {
	host = hostport

	// A colon after the closing bracket, or the only colon, starts the port. An IPv6 address without
	// brackets has more than one and carries no port.
	if i := strings.LastIndexByte(hostport, ':'); i > strings.LastIndexByte(hostport, ']') &&
		(hostport[0] == '[' || strings.IndexByte(hostport, ':') == i) {
		host, port = hostport[:i], hostport[i+1:]
	}

	return strings.Trim(host, "[]"), port
}

// countingBody counts the bytes read from the request body. The count is atomic because a handler
// that outlives its request timeout keeps reading.
type countingBody struct {
	io.ReadCloser

	read atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))

	return n, err
}

// countBody wraps the body of r, or returns nil when there is none.
func countBody(r *http.Request) *countingBody {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}

	body := &countingBody{ReadCloser: r.Body}
	r.Body = body

	return body
}

// spanWriter records the status and the body size of a response. It offers what the middlewares'
// StatusResponseWriter offers, so a handler finds the same writer whether or not it is traced.
type spanWriter struct {
	http.ResponseWriter

	status  int
	written int64
}

func (w *spanWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}

	w.ResponseWriter.WriteHeader(status)
}

func (w *spanWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	n, err := w.ResponseWriter.Write(b)
	w.written += int64(n)

	return n, err
}

// statusCode is the status net/http sends: 200 when the handler set none.
func (w *spanWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}

	return w.status
}

// Unwrap lets http.NewResponseController reach the connection.
func (w *spanWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *spanWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
