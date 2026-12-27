package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	gofrhttp "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/internal/headercarrier"
	"gofr.dev/pkg/gofr/internal/routemark"
	"gofr.dev/pkg/gofr/internal/untraced"
	"gofr.dev/pkg/gofr/version"
)

// methodKV constructs the http.request.method attribute (OTel HTTP
// semconv ≥ v1.21 stable). Previously this used the v1.4 "http.method"
// attribute key — that key is now deprecated in upstream semconv and
// downstream dashboards built against current semconv versions miss the
// attribute if we keep emitting the old key.
//
// Allocation note: the returned KeyValue + the underlying string are
// hoisted into the variadic ...attribute.KeyValue slice passed to
// trace.WithAttributes below, which the compiler escape-analyzes onto
// the heap (verified via go build -gcflags='-m=2'). Factoring the
// constructor into its own function does not avoid the alloc — it is
// still useful as a single source of truth for the attribute key.
func methodKV(method string) attribute.KeyValue {
	return attribute.String("http.request.method", method)
}

// buildSpanName renders the span name ("GET /users/42").
//
// Concatenation rather than fmt.Sprintf. Both cost the one unavoidable
// allocation for the result string, so this is a CPU saving only, not an
// allocation saving: Sprintf walks a format string and boxes two arguments that
// are already strings.
//
// No before/after figure is quoted here: the fmt.Sprintf baseline it would be
// measured against is gone, so nothing in the tree can reproduce one.
func buildSpanName(method, route string) string {
	return method + " " + route
}

// unmatchedRouteLabel is the route a span reports for a request GoFr's 404 catch-all served. It
// is the label the RBAC span gives the same request (rbac.unknownRouteLabel), so one search finds
// a 404 in both spans. A test in each package pins the literal, since the two cannot share an
// unexported constant.
const unmatchedRouteLabel = "<unmatched>"

// routeTemplate returns the matched route template (e.g. "/users/{id}") for the request, otherwise
// the raw URL path. Used for the http.route attribute, so that attribute stays bounded by route
// count, not request count, whatever paths are requested. The span name has the requested path.
//
// The bool reports whether a template was resolved, which is what makes the span-name cache safe:
// only a templated route may be cached, since a raw path is unbounded and would grow the cache once
// per distinct request. gofrhttp.RouteTemplate resolves the template under both the trie and the
// default mux router.
//
// A request GoFr's 404 catch-all served reports unmatchedRouteLabel ("<unmatched>"), not the
// catch-all's template "/", so it is not mistaken for an application route at "/" (gofr#4457). The
// catch-all is recognized by its registration mark, never by its template: a route at "/" and a
// static directory served from "/" share that template and keep reporting "/". The label is a
// fixed string, so it is as bounded as a template and may be cached.
func routeTemplate(r *http.Request) (route string, templated bool) {
	if routemark.CatchAllAnswered(r) {
		return unmatchedRouteLabel, true
	}

	if t := gofrhttp.RouteTemplate(r); t != "" {
		return t, true
	}

	return r.URL.Path, false
}

// spanMeta is the immutable per-route span data: the name the span starts with and
// the start options carrying its attributes. Both are pure functions of (method,
// route), so they are provider-independent and safe to share process wide even
// across TracerProvider replacement.
type spanMeta struct {
	name string
	// startOpts is the fully built []trace.SpanStartOption handed to Start.
	// trace.WithAttributes allocates an option wrapper AND the variadic option
	// slice on every call, so caching the attribute slice alone still left two
	// allocations per request. The option is immutable once constructed, so it
	// is safe to share.
	startOpts []trace.SpanStartOption
}

// tracerSpanCache maps routeKey -> *spanMeta.
//
// Keyed on the ROUTE TEMPLATE ("/users/{id}"), never a concrete path. That alone
// was once believed to bound it by routes x methods, but neither half of that
// product is bounded by itself in a real GoFr app -- see cacheableMethod, and
// routeCache for the cap that backs the argument up.
//
// It is package level because the middleware chain is rebuilt around the matched
// handler on every request, so a cache owned by the closure would be discarded
// each time and never serve a second request.
//
//nolint:gochecknoglobals // rationale above: a per-closure cache would never be reused.
var tracerSpanCache routeCache[*spanMeta]

// spanMetaFor returns the span name and attributes for a route, building them on
// first use.
//
// templated reports whether route came from a matched route template; when false
// the value is a raw request path and must not enter the cache. That guard is
// necessary but NOT sufficient -- GoFr's catch-all makes it true for every
// request, including ones no route matched -- so the method is filtered too, and
// the cache itself is capped. An entry that cannot be cached is simply rebuilt,
// which is what every request did before this cache existed.
func spanMetaFor(method, route string, templated bool) *spanMeta {
	if !templated || !cacheableMethod(method) {
		return newSpanMeta(method, route)
	}

	key := routeKey{method: method, route: route}

	if meta, ok := tracerSpanCache.load(key); ok {
		return meta
	}

	meta := newSpanMeta(method, route)
	tracerSpanCache.store(key, meta)

	return meta
}

func newSpanMeta(method, route string) *spanMeta {
	attrs := []attribute.KeyValue{
		methodKV(method),
		attribute.String("http.route", route),
	}

	return &spanMeta{
		name:      buildSpanName(method, route),
		startOpts: []trace.SpanStartOption{trace.WithAttributes(attrs...)},
	}
}

// Tracer is a middleware that starts a new OpenTelemetry trace span for each
// request and records http.request.method, http.route, and
// http.response.status_code attributes on it, following the current OTel
// HTTP semantic conventions (≥ v1.21).
//
// The span is named after the method and the requested path ("GET /users/42").
// http.route has the route template ("/users/{id}"), to group requests by. The
// "gofr-router" span the router adds around the handler describes the request
// and the response in full.
//
// The tracer is resolved once at chain-build time (after App.New has installed
// the real provider via initTracer; see factory.go) and captured in the
// per-request closure — otel.GetTracerProvider().Tracer(name) is a mutex-
// guarded map lookup under the SDK provider, so resolving once saves that
// lookup on every request.
func Tracer(inner http.Handler) http.Handler {
	tr := otel.Tracer("gofr-" + version.Framework)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		// extract the traceID and spanID from the headers and create a new context for the same
		// this context will make a new span using the traceID and link the incoming SpanID as
		// its parentID, thus connecting two spans
		ctx = otel.GetTextMapPropagator().Extract(ctx, headercarrier.Carrier(r.Header))

		method := strings.ToUpper(r.Method)
		// Prefer the gorilla/mux route template (e.g. "/users/{id}") so the
		// http.route attribute does not explode to one unique value per
		// concrete path (e.g. "/users/42"). A request GoFr's 404 catch-all
		// served reports "<unmatched>"; with no matched route at all (no GoFr
		// router), fall back to URL.Path.
		route, templated := routeTemplate(r)
		meta := spanMetaFor(method, route, templated)

		if untraced.HealthRoute(route) || (route == "/health" && untraced.Skipped(ctx)) {
			traceProbe(w, r.WithContext(ctx), inner, tr, meta, route)

			return
		}

		// The attribute slice is passed to Start, not applied afterwards: a
		// sampler can read attributes when deciding, so moving them after the
		// span exists would change sampling for anyone sampling on http.route.
		ctxOut, span := tr.Start(ctx, meta.name, meta.startOpts...)
		defer span.End()

		// The response status is only ever read to put it on the span, so the
		// writer is only wrapped when the span will keep it.
		//
		// Tracer is the outermost middleware, so the wrapper Logging installs
		// does not exist yet and this type assertion always failed -- meaning a
		// StatusResponseWriter was allocated on every request and, on the
		// default deployment, never read. GoFr installs a provider that never
		// records when no TRACE_EXPORTER is configured, so no span records.
		//
		// Recording spans are unaffected: they still get the wrapper and the
		// attribute, pinned by TestTracerStatusAttributeStillRecorded.
		//
		// The cost of this is that the ResponseWriter reaching the next middleware
		// now depends on whether the span records. GoFr's own chain is unaffected --
		// Logging wraps immediately after and Metrics reuses that wrapper -- but a
		// user middleware inserted between Tracer and Logging that type-asserts
		// *StatusResponseWriter will see it on a sampled request and not on an
		// unsampled one. That is a hard bug to find from the symptom, so it is worth
		// knowing before inserting anything at that position.
		if span.IsRecording() {
			// The span is named after the path as it was requested. Set here and not at the start,
			// because the name is a new string per path, which a span nobody records does not need.
			if r.URL.Path != route {
				span.SetName(buildSpanName(method, r.URL.Path))
			}

			srw, ok := w.(*StatusResponseWriter)
			if !ok {
				srw = &StatusResponseWriter{ResponseWriter: w}
				w = srw
			}

			// Status() normalizes the zero-default to http.StatusOK when the
			// handler called neither WriteHeader nor Write -- net/http emits an
			// implicit 200 in that case, so the span attribute must report 200
			// rather than be omitted, or worse recorded as 0.
			defer func(s trace.Span, rw *StatusResponseWriter) {
				s.SetAttributes(attribute.Int("http.response.status_code", rw.Status()))
			}(span, srw)
		}

		inner.ServeHTTP(w, r.WithContext(ctxOut))
	})
}

// traceProbe runs plain probes under a non-recording span so successful
// probes create no local or downstream traces. Only a failure needs a span
// covering the original request interval. An incoming parent always wins.
func traceProbe(w http.ResponseWriter, r *http.Request, inner http.Handler, tr trace.Tracer, meta *spanMeta, route string) {
	start := time.Now()
	parent := trace.SpanContextFromContext(r.Context())

	ctx, span := tr.Start(r.Context(), meta.name, meta.startOpts...)
	defer span.End()

	ctx, flag := untraced.TrackProbe(ctx, route)
	rw := &StatusResponseWriter{ResponseWriter: w}
	inner.ServeHTTP(rw, r.WithContext(ctx))

	status := rw.Status()
	if span.IsRecording() {
		span.SetAttributes(attribute.Int("http.response.status_code", status))
	}

	degraded := flag != nil && flag.Load()
	if status < http.StatusBadRequest && !degraded {
		return
	}

	if !parent.IsValid() && !span.IsRecording() {
		// Keep the correlation ID but no parent span ID: the initial span was
		// never exported. Apply the configured root ratio to the failure, then
		// add the route so the ordinary probe exclusion doesn't drop it again.
		root := trace.NewSpanContext(trace.SpanContextConfig{TraceID: span.SpanContext().TraceID()})
		ctx = trace.ContextWithSpanContext(context.Background(), root)

		_, span = tr.Start(ctx, meta.name, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()

		span.SetAttributes(methodKV(r.Method), attribute.String("http.route", route),
			attribute.Int("http.response.status_code", status))
	}

	verdict := "DOWN"
	if degraded {
		verdict = "DEGRADED"
	}

	span.SetAttributes(attribute.String("gofr.health.status", verdict))
	span.SetStatus(codes.Error, verdict)
}
