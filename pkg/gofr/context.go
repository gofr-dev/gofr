package gofr

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/cmd/terminal"
	"gofr.dev/pkg/gofr/container"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/middleware"
	"gofr.dev/pkg/gofr/logging"
)

type Context struct {
	context.Context

	// Request needs to be public because handlers need to access request details. Else, we need to provide all
	// functionalities of the Request as a method on context. This is not needed because Request here is an interface
	// So, internals are not exposed anyway.
	Request

	// Same logic as above.
	*container.Container

	// responder is private as Handlers do not need to worry about how to respond. But it is still an abstraction over
	// normal response writer as we want to keep the context independent of http. Will help us in writing CMD application
	// or gRPC servers etc using the same handler signature.
	responder Responder

	// Terminal needs to be public as CMD applications need to access various terminal user interface(TUI) features.
	Out terminal.Output

	logging.ContextLogger
}

type AuthInfo interface {
	GetClaims() jwt.MapClaims
	GetUsername() string
	GetAPIKey() string
}

/*
Trace returns an open telemetry span. We have to always close the span after corresponding work is done. Usages:

	span := c.Trace("Some Work")
	// Do some work here.
	defer span.End()

If an entire function has to traced as span, we can use a simpler format:

	defer c.Trace("ExampleHandler").End()

We can write this at the start of function and because of how defer works, trace will start at that line
but End will be called after function ends.

Developer Note: If you chain methods in a defer statement, everything except the last function will be evaluated at call time.

Trace is safe to call from goroutines the handler starts while others use the Context. The new span becomes the
Context's current span, also for a context.Context taken from c.Context earlier.
*/
func (c *Context) Trace(name string) trace.Span {
	b := c.box()

	tr := otel.GetTracerProvider().Tracer("gofr-context")
	ctx, span := tr.Start(b.load(), name)
	// TODO: If we don't close the span using `defer` and run the http-server example by hitting `/trace` endpoint, we are
	// getting incomplete redis spans when viewing the trace using correlationID. If we remove assigning the ctx to GoFr
	// context then spans are coming correct but then parent-child span relationship is being hindered.

	b.store(ctx)

	return span
}

func (c *Context) Bind(i any) error {
	return c.Request.Bind(i)
}

// WriteMessageToSocket writes a message to the WebSocket connection associated with the context.
// The data parameter can be of type string, []byte, or any struct that can be marshaled to JSON.
// It retrieves the WebSocket connection from the context and sends the message as a TextMessage.
func (c *Context) WriteMessageToSocket(data any) error {
	// Retrieve connection from context based on connectionID
	conn := c.Container.GetConnectionFromContext(c.Context)
	if conn == nil {
		return ErrConnectionNotFound
	}

	message, err := serializeMessage(data)
	if err != nil {
		return err
	}

	return conn.WriteMessage(websocket.TextMessage, message)
}

// WriteMessageToService writes a message to the WebSocket connection associated with the given service name.
// The data parameter can be of type string, []byte, or any struct that can be marshaled to JSON.
func (c *Context) WriteMessageToService(serviceName string, data any) error {
	// Retrieve connection using serviceName
	conn := c.Container.GetWSConnectionByServiceName(serviceName)
	if conn == nil {
		return fmt.Errorf("%w: %s", ErrConnectionNotFound, serviceName)
	}

	message, err := serializeMessage(data)
	if err != nil {
		return err
	}

	return conn.WriteMessage(websocket.TextMessage, message)
}

type authInfo struct {
	claims   jwt.MapClaims
	username string
	apiKey   string
}

// headerReader and cookieReader are optional interfaces: gofr.Request itself is left unchanged, so existing
// Request implementations and user mocks keep compiling. The HTTP request implements both.
type headerReader interface {
	Header(key string) string
}

type cookieReader interface {
	Cookie(name string) (*http.Cookie, error)
}

// Header returns the first value of the request header with the given key (matched case-insensitively), or an
// empty string if it is absent. It returns an empty string when the request does not carry headers, such as CLI,
// cron, pub/sub, GraphQL and WebSocket handlers.
func (c *Context) Header(key string) string {
	if r, ok := c.Request.(headerReader); ok {
		return r.Header(key)
	}

	return ""
}

// Cookie returns the request cookie with the given name. It returns http.ErrNoCookie when the cookie was not sent
// or when the request does not carry cookies, such as CLI, cron, pub/sub, GraphQL and WebSocket handlers.
func (c *Context) Cookie(name string) (*http.Cookie, error) {
	if r, ok := c.Request.(cookieReader); ok {
		return r.Cookie(name)
	}

	return nil, http.ErrNoCookie
}

// GetAuthInfo is a method on context, to access different methods to retrieve authentication info.
//
// GetAuthInfo().GetClaims() : retrieves the jwt claims.
// GetAuthInfo().GetUsername() : retrieves the username while basic authentication.
// GetAuthInfo().GetAPIKey() : retrieves the APIKey being used for authentication.
func (c *Context) GetAuthInfo() AuthInfo {
	claims, _ := c.Request.Context().Value(middleware.JWTClaim).(jwt.MapClaims)

	APIKey, _ := c.Request.Context().Value(middleware.APIKey).(string)

	username, _ := c.Request.Context().Value(middleware.Username).(string)

	return &authInfo{
		claims:   claims,
		username: username,
		apiKey:   APIKey,
	}
}

// GetClaims returns a response of jwt.MapClaims type when OAuth is enabled.
// It returns nil if called, when OAuth is not enabled.
func (a *authInfo) GetClaims() jwt.MapClaims {
	return a.claims
}

// GetUsername returns the username when basic auth is enabled.
// It returns an empty string if called, when basic auth is not enabled.
func (a *authInfo) GetUsername() string {
	return a.username
}

// GetAPIKey returns the APIKey when APIKey auth is enabled.
// It returns an empty string if called, when APIKey auth is not enabled.
func (a *authInfo) GetAPIKey() string {
	return a.apiKey
}

// func (c *Context) reset(w Responder, r Request) {
//	c.Request = r
//	c.responder = w
//	c.Context = nil
//	// c.Logger = nil // For now, all loggers are same. So, no need to set nil.
// }

// httpContext bundles a Context with the concrete HTTP Request and Responder it
// uses. All three are created together, live for exactly one request and die
// together, so giving them one allocation instead of three changes nothing
// observable -- Context still holds them through the same interfaces.
//
// One consequence is worth knowing: sharing an allocation means they are now
// reachable as a unit, so a handler that retains any one of them past the
// request keeps the other two -- including the ResponseWriter -- alive with it.
// Retaining any of them after the handler returns was already a bug, since
// net/http forbids using the ResponseWriter then, but the cost of doing it is
// larger now.
//
// The framework itself has one such path, and it is not a user bug: App.WebSocket
// assigns ctx.Request = conn and then loops in handleWebSocketConnection for as
// long as the socket lives. Reassigning that interface field used to make the
// *gofrHTTP.Request unreachable, so the underlying *http.Request -- headers, URL,
// the pathParams map -- could be collected while the connection stayed open. It
// now shares an allocation with the still-live Context, so it is retained for the
// connection's whole lifetime. Small per connection, but it scales with the number
// of concurrent long-lived sockets.
type httpContext struct {
	ctx  Context
	req  gofrHTTP.Request
	resp gofrHTTP.Responder
	box  boxedContext
}

// newHTTPContext builds the request Context for the HTTP server in a single
// allocation. The other transports (CMD, GraphQL, cron, subscribers) supply
// their own Request implementations and keep using newContext.
func newHTTPContext(w http.ResponseWriter, r *http.Request, c *container.Container) *Context {
	return newHTTPContextWith(r.Context(), w, r, c)
}

// newHTTPContextWith is newHTTPContext with the Context's initial context.Context given
// explicitly (ServeHTTP passes the request-timeout context), derived from r.Context().
func newHTTPContextWith(ctx context.Context, w http.ResponseWriter, r *http.Request, c *container.Container) *Context {
	a := &httpContext{
		req:  gofrHTTP.RequestFor(r),
		resp: gofrHTTP.ResponderFor(w, r.Method),
	}

	a.ctx = Context{
		Context:       a.box.init(ctx),
		Request:       &a.req,
		responder:     &a.resp,
		Container:     c,
		ContextLogger: logging.ContextLoggerFor(r.Context(), c.Logger),
	}

	return &a.ctx
}

func newContext(w Responder, r Request, c *container.Container) *Context {
	return &Context{
		Context:       newCtxBox(r.Context()),
		Request:       r,
		responder:     w,
		Container:     c,
		ContextLogger: *logging.NewContextLogger(r.Context(), c.Logger),
	}
}

func newCMDContext(w Responder, r Request, c *container.Container, out terminal.Output) *Context {
	return &Context{
		Context:       newCtxBox(r.Context()),
		responder:     w,
		Request:       r,
		Container:     c,
		Out:           out,
		ContextLogger: *logging.NewContextLogger(r.Context(), c.Logger),
	}
}

// ctxBox is the context.Context a GoFr-built Context embeds. It forwards to a current context
// held in an atomic pointer, so Trace can move the current span with an atomic store while
// other goroutines call Done, Err, Deadline or Value on the same Context (issue #3823).
//
// The box must never hold a context derived from the box itself: a Value lookup for a missing
// key would then walk box -> ctx -> box forever. Derive from load (or Context.currentContext),
// never from the box.
type ctxBox struct {
	cur atomic.Pointer[ctxRef]
}

// ctxRef holds one context.Context. atomic.Value cannot be used instead: it panics when the
// stored concrete type changes, and the stored contexts differ in type.
type ctxRef struct {
	ctx context.Context
}

// boxedContext is a box together with its first ref, so creating a box is one allocation,
// and none when it is embedded in a larger struct (httpContext).
type boxedContext struct {
	box   ctxBox
	first ctxRef
}

func newCtxBox(ctx context.Context) *ctxBox {
	return (&boxedContext{}).init(ctx)
}

// init stores ctx as the first context of bc's box and returns the box.
func (bc *boxedContext) init(ctx context.Context) *ctxBox {
	bc.first.ctx = ctx
	bc.box.cur.Store(&bc.first)

	return &bc.box
}

func (b *ctxBox) load() context.Context { return b.cur.Load().ctx }

func (b *ctxBox) store(ctx context.Context) { b.cur.Store(&ctxRef{ctx: ctx}) }

func (b *ctxBox) Deadline() (deadline time.Time, ok bool) { return b.load().Deadline() }

func (b *ctxBox) Done() <-chan struct{} { return b.load().Done() }

func (b *ctxBox) Err() error { return b.load().Err() }

func (b *ctxBox) Value(key any) any { return b.load().Value(key) }

// box returns the box c embeds. A Context built as a struct literal holds a plain
// context.Context; box wraps it on first use. That one write is not atomic, so on such a Context
// the first Trace must not race other goroutines using it.
func (c *Context) box() *ctxBox {
	if b, ok := c.Context.(*ctxBox); ok {
		return b
	}

	b := newCtxBox(c.Context)
	c.Context = b

	return b
}

// currentContext returns the context c forwards to. Derive new contexts from it, not from
// c.Context, before passing them to setContext.
func (c *Context) currentContext() context.Context {
	if b, ok := c.Context.(*ctxBox); ok {
		return b.load()
	}

	return c.Context
}

// setContext makes ctx the context c forwards to, keeping c's box so Trace stays race-free.
// ctx must be derived from currentContext, never from c.Context (see ctxBox).
func (c *Context) setContext(ctx context.Context) {
	if b, ok := c.Context.(*ctxBox); ok {
		b.store(ctx)
		return
	}

	c.Context = ctx
}

func (c *Context) GetCorrelationID() string {
	return trace.SpanFromContext(c).SpanContext().TraceID().String()
}

// logger returns the embedded ContextLogger when GoFr initialized it. A Context built as a struct
// literal (in tests, or by gofr-cli generated gRPC wrappers) leaves it zero-valued, so one is built
// from the Context's own context and Container.Logger, keeping the trace ID instead of panicking.
// A Context without a Container or Container.Logger has nothing to log to and panics, as ctx.Logger does.
func (c *Context) logger() *logging.ContextLogger {
	if c.ContextLogger != (logging.ContextLogger{}) {
		return &c.ContextLogger
	}

	cl := logging.ContextLoggerFor(c.Context, c.Container.Logger)

	return &cl
}

// Debug logs at DEBUG level, attaching the request's trace ID when one is present.
func (c *Context) Debug(args ...any) { c.logger().Debug(args...) }

// Debugf logs a formatted message at DEBUG level, attaching the request's trace ID when one is present.
func (c *Context) Debugf(format string, args ...any) { c.logger().Debugf(format, args...) }

// Log logs at INFO level, attaching the request's trace ID when one is present.
func (c *Context) Log(args ...any) { c.logger().Log(args...) }

// Logf logs a formatted message at INFO level, attaching the request's trace ID when one is present.
func (c *Context) Logf(format string, args ...any) { c.logger().Logf(format, args...) }

// Info logs at INFO level, attaching the request's trace ID when one is present.
func (c *Context) Info(args ...any) { c.logger().Info(args...) }

// Infof logs a formatted message at INFO level, attaching the request's trace ID when one is present.
func (c *Context) Infof(format string, args ...any) { c.logger().Infof(format, args...) }

// Notice logs at NOTICE level, attaching the request's trace ID when one is present.
func (c *Context) Notice(args ...any) { c.logger().Notice(args...) }

// Noticef logs a formatted message at NOTICE level, attaching the request's trace ID when one is present.
func (c *Context) Noticef(format string, args ...any) { c.logger().Noticef(format, args...) }

// Warn logs at WARN level, attaching the request's trace ID when one is present.
func (c *Context) Warn(args ...any) { c.logger().Warn(args...) }

// Warnf logs a formatted message at WARN level, attaching the request's trace ID when one is present.
func (c *Context) Warnf(format string, args ...any) { c.logger().Warnf(format, args...) }

// Error logs at ERROR level, attaching the request's trace ID when one is present.
func (c *Context) Error(args ...any) { c.logger().Error(args...) }

// Errorf logs a formatted message at ERROR level, attaching the request's trace ID when one is present.
func (c *Context) Errorf(format string, args ...any) { c.logger().Errorf(format, args...) }

// Fatal logs at FATAL level, attaching the request's trace ID when one is present, and exits the application.
func (c *Context) Fatal(args ...any) { c.logger().Fatal(args...) }

// Fatalf logs a formatted message at FATAL level, attaching the request's trace ID when one is present,
// and exits the application.
func (c *Context) Fatalf(format string, args ...any) { c.logger().Fatalf(format, args...) }

// ChangeLevel changes the level of the underlying logger.
func (c *Context) ChangeLevel(level logging.Level) { c.logger().ChangeLevel(level) }
