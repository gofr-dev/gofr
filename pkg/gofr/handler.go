package gofr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel/trace"

	"gofr.dev/pkg/gofr/container"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/static"
)

const colorCodeError = 202 // 202 is red color code

// faviconContentType is the media type of the favicon served at /favicon.ico.
const faviconContentType = "image/x-icon"

type Handler func(c *Context) (any, error)

/*
Developer Note: There is an implementation where we do not need this internal handler struct
and directly use Handler. However, in that case the container dependency is not injected and
has to be created inside ServeHTTP method, which will result in multiple unnecessary calls.
This is what we implemented first.

There is another possibility where we write our own Router implementation and let httpServer
use that router which will return a Handler and httpServer will then create the context with
injecting container and call that Handler with the new context. A similar implementation is
done in CMD. Since this will require us to write our own router - we are not taking that path
for now. In the future, this can be considered as well if we are writing our own HTTP router.
*/

type handler struct {
	function       Handler
	container      *container.Container
	requestTimeout time.Duration

	// builtIn marks a route GoFr registered for itself; httpServerSetup reads it during its walk.
	builtIn bool

	// webSocket marks a route registered through App.WebSocket; httpServerSetup reads it
	// during its walk, the same way it reads builtIn.
	webSocket bool
}

// handlerOutcome carries the (result, error) pair from the per-request
// handler goroutine back to ServeHTTP. Sending it through a buffered
// channel keeps the goroutine's writes invisible to the main goroutine
// until the channel receive completes — no shared writable state across
// the two goroutines.
type handlerOutcome struct {
	result any
	err    error
}

type ErrorLogEntry struct {
	TraceID string `json:"trace_id,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (el *ErrorLogEntry) PrettyPrint(writer io.Writer) {
	fmt.Fprintf(writer, "\u001B[38;5;8m%s \u001B[38;5;%dm%s \n", el.TraceID, colorCodeError, el.Error)
}

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Carry the SpanContext (a value type, no allocation) rather than eagerly
	// formatting the trace ID. TraceID().String() allocates a 32-character
	// string on every request, but the only consumer is logError, which runs
	// only when a handler returns an error.
	spanCtx := trace.SpanFromContext(r.Context()).SpanContext()

	isWebSocket := websocket.IsWebSocketUpgrade(r)

	// A WebSocket upgrade gets no timeout. The timeout context is built before the Context so
	// it is the Context's first context rather than a later replacement (see ctxBox).
	reqCtx := r.Context()

	if !isWebSocket && h.requestTimeout != 0 {
		var cancel context.CancelFunc

		reqCtx, cancel = context.WithTimeout(reqCtx, h.requestTimeout)
		defer cancel()
	}

	c := newHTTPContextWith(reqCtx, w, r, h.container)

	var (
		result any
		err    error
	)

	if !isWebSocket && h.requestTimeout == 0 {
		defer h.removeMultipartFiles(r)

		result, err = h.serveInline(c, spanCtx)
	} else {
		result, err = h.serveWithGoroutine(c, spanCtx, r)
	}

	// Handle custom headers if 'result' is a 'Response'. A pointer is handled
	// equivalently to the value form, otherwise its Headers are silently dropped.
	switch resp := result.(type) {
	case response.Response:
		resp.SetCustomHeaders(w)
	case *response.Response:
		if resp != nil {
			resp.SetCustomHeaders(w)
		}
	}

	c.responder.Respond(result, err)
}

// serveInline runs the user handler in the calling goroutine. Used when
// there is no server-side request timeout and the request is not a
// WebSocket upgrade — the dominant case in pprof. Avoids the per-request
// goroutine + 2 channels + select that serveWithGoroutine needs (~3-4 KB
// allocations and a goroutine context switch per request).
//
// Cancellation still works: c.Context.Err() is checked after the handler
// returns. The goroutine path's "abort on cancel" was always cosmetic —
// Go can't kill a goroutine, so the handler ran to completion in both
// designs. The client never sees the disconnect-detected response either
// way (TCP connection is gone). Response wire shape is byte-identical to
// serveWithGoroutine because the (result, err) pair feeds the same
// Respond call.
func (h handler) serveInline(c *Context, spanCtx trace.SpanContext) (result any, err error) {
	panicked := false

	func() {
		defer func() {
			if re := recover(); re != nil {
				if isAbortPanic(re) {
					// Not a failure: net/http's request to abort the response. This is the
					// ServeHTTP goroutine, so net/http recovers it and closes the connection.
					panic(http.ErrAbortHandler)
				}

				logPanic(h.container.Logger, re)

				err = gofrHTTP.ErrorPanicRecovery{}
				panicked = true
			}
		}()

		result, err = h.function(c)
	}()

	if !panicked {
		h.logError(spanCtx, err)
	}

	// Map a canceled / deadline-exceeded ctx to the right error so the
	// wire shape matches serveWithGoroutine:
	//   - context.Canceled         → ErrorClientClosedRequest (HTTP 499)
	//   - context.DeadlineExceeded → ErrorRequestTimeout      (HTTP 408)
	// In both cases we drop the handler's result (which may have been
	// computed despite the cancellation) so Respond emits the bare error
	// envelope instead of a 206 Partial Content.
	if ctxErr := c.Context.Err(); !panicked && ctxErr != nil {
		result = nil
		err = gofrHTTP.ErrorRequestTimeout{}

		if errors.Is(ctxErr, context.Canceled) {
			err = gofrHTTP.ErrorClientClosedRequest{}
		}
	}

	return result, err
}

// serveWithGoroutine runs the user handler in a fresh goroutine and waits
// on a select. Used when h.requestTimeout > 0 (the deadline branch must
// be able to fire while the handler is still running) or when the request
// is a WebSocket upgrade (handleWebSocketUpgrade has to see the request
// after the handler hijacks the connection).
//
// The handler outcome is sent through a buffered channel rather than to
// shared variables, so its (result, err) pair never becomes a location
// both goroutines touch. Buffer size 1 lets the handler goroutine finish
// writing and exit even after the main goroutine has already taken the
// ctx.Done or panicked branch.
//
// c.Context is a location both goroutines DO touch: h.function runs in the
// spawned goroutine and is free to reassign it (a user handler may assign
// the field directly), while this goroutine's select used to
// read c.Context.Done() directly — a data race, since nothing ordered the
// two accesses. See the watchCtx snapshot below, taken before the goroutine
// is spawned, for the fix.
func (h handler) serveWithGoroutine(c *Context, spanCtx trace.SpanContext, r *http.Request) (result any, err error) {
	done := make(chan handlerOutcome, 1)
	panicked := make(chan struct{})
	aborted := make(chan struct{})

	// Snapshot the context to watch for cancellation before spawning the
	// handler goroutine below. h.function may reassign c.Context while it
	// runs (a user handler may assign the field directly) —
	// reading c.Context in the select instead of here would race that
	// write. watchCtx is a local copy this goroutine alone reads, so the
	// write in the spawned goroutine and this read never overlap.
	watchCtx := c.Context

	go func() {
		// The handler may outlive the request timeout and still read its upload, so its temporary files are
		// removed here, once it returns or panics, rather than when ServeHTTP returns.
		defer h.removeMultipartFiles(r)

		defer func() {
			panicRecoveryHandler(recover(), h.container.Logger, panicked, aborted)
		}()

		res, e := h.function(c)
		h.logError(spanCtx, e)

		done <- handlerOutcome{res, e}
	}()

	select {
	case <-watchCtx.Done():
		// Server-side timeout or client cancellation. Map to the matching
		// gofrHTTP error so Respond emits 408 (timeout) or 499 (client
		// closed).
		err = gofrHTTP.ErrorRequestTimeout{}

		if errors.Is(watchCtx.Err(), context.Canceled) {
			err = gofrHTTP.ErrorClientClosedRequest{}
		}
	case out := <-done:
		result = out.result
		err = out.err

		handleWebSocketUpgrade(r)
	case <-panicked:
		err = gofrHTTP.ErrorPanicRecovery{}
	case <-aborted:
		// The handler goroutine cannot re-panic (nothing would recover it and the process would
		// crash), so the abort is handed back here, on the ServeHTTP goroutine net/http recovers.
		// When the timeout or a cancellation already won the select, the abort is dropped.
		panic(http.ErrAbortHandler)
	}

	return result, err
}

// removeMultipartFiles deletes the temporary files that binding a multipart form spooled to disk, the parts above
// its in-memory limit. net/http does this only for the request it passed to the server's handler, and the request
// GoFr's handler sees is a derived copy (the tracer's WithContext, the router's path variables), so without this
// every large upload would leave its file in the temp directory until the process exits.
func (h handler) removeMultipartFiles(r *http.Request) {
	if r.MultipartForm == nil {
		return
	}

	if err := r.MultipartForm.RemoveAll(); err != nil {
		h.container.Logger.Errorf("failed to remove the temporary files of a multipart upload: %v", err)
	}
}

func liveHandler(*Context) (any, error) {
	return struct {
		Status string `json:"status"`
	}{Status: "UP"}, nil
}

func faviconHandler(*Context) (any, error) {
	data, err := os.ReadFile("./static/favicon.ico")
	if err != nil {
		data, err = static.Files.ReadFile("favicon.ico")
	}

	return response.File{
		Content:     data,
		ContentType: faviconContentType,
	}, err
}

func catchAllHandler(*Context) (any, error) {
	return nil, gofrHTTP.ErrorInvalidRoute{}
}

func methodNotAllowedHandler(*Context) (any, error) {
	return nil, gofrHTTP.ErrorMethodNotAllowed{}
}

// catchAll answers every request no registered route matched: 405 when the path is registered for
// other methods, 404 when it is not registered at all.
//
// It is installed as a real PathPrefix("/") route rather than as mux's NotFoundHandler and
// MethodNotAllowedHandler because mux applies the middleware chain only to a matched route
// (gorilla/mux mux.go, guarded by MatchErr == nil). Served from those two fields, a 404 or 405
// skips Tracer, Logging, Metrics and CORS — the CORS preflight to a GET-only path is answered 405
// with no CORS headers, and every unknown path disappears from logs and metrics. As a route it
// always matches, mux clears the method mismatch left by the routes before it (route.go, the else
// arm of the matcher loop), and the whole chain runs.
func (a *App) catchAll() http.Handler {
	router := a.httpServer.router
	notFound := handler{function: catchAllHandler, container: a.container}
	methodNotAllowed := handler{function: methodNotAllowedHandler, container: a.container}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods := router.AllowedMethods(r)
		if len(methods) == 0 {
			notFound.ServeHTTP(w, r)

			return
		}

		// OPTIONS is listed because the CORS middleware answers it for every path before any route
		// handler runs, so the resource does support it; RFC 9110 §10.2.1 has Allow list exactly that.
		// A route registered for OPTIONS on the router itself has already put it in the list.
		if !slices.Contains(methods, http.MethodOptions) {
			methods = append(methods, http.MethodOptions)
		}

		// Sort after adding OPTIONS so the header is fully ordered, not "registered methods first,
		// OPTIONS last". RFC 9110 treats Allow as an unordered set, so order is for readability only.
		slices.Sort(methods)

		w.Header().Set("Allow", strings.Join(methods, ", "))
		methodNotAllowed.ServeHTTP(w, r)
	})
}

// isAbortPanic reports whether a recovered panic value is http.ErrAbortHandler, net/http's
// sentinel for aborting a response without a 500 or a panic log.
func isAbortPanic(re any) bool {
	err, ok := re.(error)

	return ok && errors.Is(err, http.ErrAbortHandler)
}

func panicRecoveryHandler(re any, log logging.Logger, panicked, aborted chan struct{}) {
	if re == nil {
		return
	}

	if isAbortPanic(re) {
		close(aborted)

		return
	}

	close(panicked)
	logPanic(log, re)
}

// logPanic emits the panicLog structure used by both serveInline and
// serveWithGoroutine. Single definition prevents the two paths drifting
// in what they record (error message, stack trace) for an otherwise
// identical recover.
func logPanic(log logging.Logger, re any) {
	log.Error(panicLog{
		Error:      fmt.Sprint(re),
		StackTrace: string(debug.Stack()),
	})
}

// logError logs the error (if any) with the trace ID and the error message.
// The trace ID is formatted here, on the error path only, rather than on every
// request.
func (h handler) logError(spanCtx trace.SpanContext, err error) {
	if err != nil {
		errorLog := &ErrorLogEntry{TraceID: spanCtx.TraceID().String(), Error: err.Error()}

		// define the default log level for error
		loggerHelper := h.container.Logger.Error

		switch logging.GetLogLevelForError(err) {
		case logging.ERROR:
			// we use the default log level for error
		case logging.INFO:
			loggerHelper = h.container.Logger.Info
		case logging.NOTICE:
			loggerHelper = h.container.Logger.Notice
		case logging.DEBUG:
			loggerHelper = h.container.Logger.Debug
		case logging.WARN:
			loggerHelper = h.container.Logger.Warn
		case logging.FATAL:
			loggerHelper = h.container.Logger.Fatal
		}

		loggerHelper(errorLog)
	}
}

func handleWebSocketUpgrade(r *http.Request) {
	if websocket.IsWebSocketUpgrade(r) {
		// Do not respond with HTTP headers since this is a WebSocket request
		return
	}
}
