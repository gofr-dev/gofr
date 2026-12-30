package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/httptrace/otelhttptrace"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Metric label names used for the app_http_service_response histogram.
// Defined as constants so each emit-site uses the same spelling.
const (
	metricLabelPath    = "path"
	metricLabelMethod  = "method"
	metricLabelStatus  = "status"
	metricLabelService = "service"
)

// methodQuery is the HTTP QUERY method (RFC 10008). It mirrors the exported
// gofrHTTP.MethodQuery / gofr.MethodQuery constant and is deliberately a second
// copy: importing gofr/http here for one string would pull gorilla/mux,
// html/template and archive/zip into the outbound HTTP client's dependency
// graph, which is nine packages the client has no other use for. (The import
// itself compiles -- there is no cycle -- so the reason is the dependency
// weight, not a build constraint.) Go's net/http has no http.MethodQuery yet.
// TestMethodQueryMatchesInboundConstant pins this string to the inbound one.
const methodQuery = "QUERY"

// maxRedirects mirrors the limit Go applies when following redirects.
const maxRedirects = 10

// errTooManyRedirects is the static sentinel returned when a redirect chain
// exceeds maxRedirects. The count is attached with %w so callers can still use
// errors.Is against it.
var errTooManyRedirects = errors.New("stopped after too many redirects")

// redactedUserInfo replaces the credentials of a service address wherever the address is logged,
// used as a metric label or used as a span name.
const redactedUserInfo = "REDACTED"

type httpService struct {
	*http.Client
	trace.Tracer
	url string
	// redactedURL is url with its credentials replaced, set only when url carries any. It is
	// what logs, the metric label and span names show.
	redactedURL string
	name        string
	Logger
	Metrics

	// healthEndpoint is the custom endpoint for health checks (shared across options)
	healthEndpoint string
	// healthTimeout is the timeout in seconds for health check requests
	healthTimeout int
}

type HTTP interface {
	// HTTP is embedded as HTTP would be able to access it's clients method
	httpClient

	// HealthCheck to get the service health and report it to the current application
	HealthCheck(ctx context.Context) *Health
	getHealthResponseForEndpoint(ctx context.Context, endpoint string, timeout int) *Health
}

type httpClient interface {
	// Get performs an HTTP GET request.
	Get(ctx context.Context, api string, queryParams map[string]any) (*http.Response, error)
	// GetWithHeaders performs an HTTP GET request with custom headers.
	GetWithHeaders(ctx context.Context, path string, queryParams map[string]any,
		headers map[string]string) (*http.Response, error)

	// Post performs an HTTP POST request.
	Post(ctx context.Context, path string, queryParams map[string]any, body []byte) (*http.Response, error)
	// PostWithHeaders performs an HTTP POST request with custom headers.
	PostWithHeaders(ctx context.Context, path string, queryParams map[string]any, body []byte,
		headers map[string]string) (*http.Response, error)

	// Put performs an HTTP PUT request.
	Put(ctx context.Context, api string, queryParams map[string]any, body []byte) (*http.Response, error)
	// PutWithHeaders performs an HTTP PUT request with custom headers.
	PutWithHeaders(ctx context.Context, api string, queryParams map[string]any, body []byte,
		headers map[string]string) (*http.Response, error)

	// Patch performs an HTTP PATCH request.
	Patch(ctx context.Context, api string, queryParams map[string]any, body []byte) (*http.Response, error)
	// PatchWithHeaders performs an HTTP PATCH request with custom headers.
	PatchWithHeaders(ctx context.Context, api string, queryParams map[string]any, body []byte,
		headers map[string]string) (*http.Response, error)

	// Delete performs an HTTP DELETE request.
	Delete(ctx context.Context, api string, body []byte) (*http.Response, error)
	// DeleteWithHeaders performs an HTTP DELETE request with custom headers.
	DeleteWithHeaders(ctx context.Context, api string, body []byte, headers map[string]string) (*http.Response, error)

	// Query performs an HTTP QUERY request (RFC 10008). QUERY is a safe, idempotent
	// method that carries the query in the request body.
	Query(ctx context.Context, path string, queryParams map[string]any, body []byte) (*http.Response, error)
	// QueryWithHeaders performs an HTTP QUERY request with custom headers.
	QueryWithHeaders(ctx context.Context, path string, queryParams map[string]any, body []byte,
		headers map[string]string) (*http.Response, error)
}

// NewHTTPService function creates a new instance of the httpService struct, which implements the HTTP interface.
// It initializes the http.Client, url, Tracer, and Logger fields of the httpService struct with the provided values.
func NewHTTPService(serviceAddress string, logger Logger, metrics Metrics, options ...Options) HTTP {
	h := &httpService{
		// using default HTTP client to do HTTP communication
		Client:  &http.Client{CheckRedirect: redirectPolicy},
		url:     serviceAddress,
		Tracer:  otel.Tracer("gofr-http-client"),
		Logger:  logger,
		Metrics: metrics,
	}

	if redacted := redactAddress(serviceAddress); redacted != serviceAddress {
		h.redactedURL = redacted
	}

	var svc HTTP

	svc = h

	// if options are given, then add them to the httpService struct.
	// Options that implement Observable receive the logger and metrics
	// before AddOption so they can wire up out-of-band observability
	// (e.g. background goroutines) without taking these from the caller.
	for _, o := range options {
		if obs, ok := o.(Observable); ok {
			obs.SetLogger(logger)
			obs.SetMetrics(metrics)
		}

		svc = o.AddOption(svc)
	}

	return svc
}

// redirectPolicy keeps the api key while the chain stays on the origin host. It
// follows the rule net/http applies to the Authorization header, with one
// difference: a downgrade from https to http drops the key even on the same host.
// The drop is sticky, as it is for Authorization: once a hop has left the origin
// the key is not sent again, even if a later redirect points back at the origin.
func redirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("%w (%d)", errTooManyRedirects, maxRedirects)
	}

	if len(via) > 0 && leftOrigin(req, via) {
		req.Header.Del(xAPIKeyHeader)
	}

	return nil
}

// leftOrigin reports whether the key must be withheld from req. net/http copies
// the original headers onto every hop, so comparing only the current hop would
// let the key reappear when a later redirect points back at the origin; any hop
// that left the origin makes the drop sticky.
func leftOrigin(req *http.Request, via []*http.Request) bool {
	for _, hop := range via {
		if !keepAPIKey(hop.URL, via[0].URL) {
			return true
		}
	}

	return !keepAPIKey(req.URL, via[0].URL)
}

// keepAPIKey reports whether the api key may be sent on a redirect from initial
// to dest. net/http still sends Authorization on an https to http hop to the same
// host; the key is deliberately stricter and is dropped there.
func keepAPIKey(dest, initial *url.URL) bool {
	if initial.Scheme == "https" && dest.Scheme != "https" {
		return false
	}

	return isDomainOrSubdomain(strings.ToLower(dest.Hostname()), strings.ToLower(initial.Hostname()))
}

// isDomainOrSubdomain reports whether sub is parent or a subdomain of it.
// It mirrors the helper net/http uses for credentials on redirects.
func isDomainOrSubdomain(sub, parent string) bool {
	if sub == parent {
		return true
	}

	// An IPv6 literal is never a subdomain. Checking for ":" and "%" also keeps a
	// zone identifier such as "::1%.example.com" from matching "example.com".
	if strings.ContainsAny(sub, ":%") {
		return false
	}

	if !strings.HasSuffix(sub, parent) {
		return false
	}

	return len(sub) > len(parent) && sub[len(sub)-len(parent)-1] == '.'
}

func (h *httpService) Get(ctx context.Context, path string, queryParams map[string]any) (*http.Response, error) {
	return h.GetWithHeaders(ctx, path, queryParams, nil)
}

func (h *httpService) GetWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, http.MethodGet, path, queryParams, nil, headers)
}

func (h *httpService) Post(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return h.PostWithHeaders(ctx, path, queryParams, body, nil)
}

func (h *httpService) PostWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, http.MethodPost, path, queryParams, body, headers)
}

func (h *httpService) Patch(ctx context.Context, path string, queryParams map[string]any, body []byte) (*http.Response, error) {
	return h.PatchWithHeaders(ctx, path, queryParams, body, nil)
}

func (h *httpService) PatchWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, http.MethodPatch, path, queryParams, body, headers)
}

func (h *httpService) Put(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return h.PutWithHeaders(ctx, path, queryParams, body, nil)
}

func (h *httpService) PutWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, http.MethodPut, path, queryParams, body, headers)
}

func (h *httpService) Delete(ctx context.Context, path string, body []byte) (*http.Response, error) {
	return h.DeleteWithHeaders(ctx, path, body, nil)
}

func (h *httpService) DeleteWithHeaders(ctx context.Context, path string, body []byte, headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, http.MethodDelete, path, nil, body, headers)
}

func (h *httpService) Query(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return h.QueryWithHeaders(ctx, path, queryParams, body, nil)
}

func (h *httpService) QueryWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	return h.createAndSendRequest(ctx, methodQuery, path, queryParams, body, headers)
}

// joinServiceURL joins a service address and a request path with exactly one slash, whether or not either side
// carries one. A trailing slash on the path is dropped, unless the path has a query, where it belongs to a value.
func joinServiceURL(base, path string) string {
	base = strings.TrimRight(base, "/")
	path = strings.TrimLeft(path, "/")

	if !strings.Contains(path, "?") {
		path = strings.TrimRight(path, "/")
	}

	if path == "" {
		return base
	}

	return base + "/" + path
}

func (h *httpService) createAndSendRequest(ctx context.Context, method string, path string,
	queryParams map[string]any, body []byte, headers map[string]string) (*http.Response, error) {
	uri := joinServiceURL(h.url, path)

	// The request is sent to uri; logURI is the same address without its credentials.
	logURI := uri
	if h.redactedURL != "" {
		logURI = joinServiceURL(h.redactedURL, path)
	}

	ctx, span := h.Tracer.Start(ctx, logURI)
	defer span.End()

	// Attach client-side trace handling for HTTP request, but only when
	// the span is actually recording. otelhttptrace.NewClientTrace builds
	// a httptrace.ClientTrace with many event callbacks (DNS, connect,
	// TLS, etc.) — under a noop tracer (post PR-1, the default when no
	// exporter is configured) those events are discarded, so the
	// allocation is pure waste.
	clientTraceCtx := ctx
	if span.IsRecording() {
		clientTraceCtx = httptrace.WithClientTrace(ctx, otelhttptrace.NewClientTrace(ctx))
	}

	// Create the HTTP request with the tracing context.
	req, err := http.NewRequestWithContext(clientTraceCtx, method, uri, bytes.NewBuffer(body))
	if err != nil {
		return nil, h.redactError(err)
	}

	var isContentTypeSet bool

	for k, v := range headers {
		if strings.EqualFold(k, "content-type") {
			isContentTypeSet = true
		}

		req.Header.Set(k, v)
	}

	if !isContentTypeSet {
		req.Header.Set("Content-Type", "application/json")
	}

	// Inject tracing information into the request headers.
	otel.GetTextMapPropagator().Inject(clientTraceCtx, propagation.HeaderCarrier(req.Header))

	// encode the query parameters on the request.
	encodeQueryParameters(req, queryParams)

	log := &Log{
		Timestamp:     time.Now(),
		LatencyUnit:   latencyUnit,
		CorrelationID: trace.SpanFromContext(clientTraceCtx).SpanContext().TraceID().String(),
		HTTPMethod:    method,
		URI:           logURI,
	}

	requestStart := time.Now()

	resp, err := h.Do(req)

	respTime := time.Since(requestStart)

	log.ResponseTime = respTime.Microseconds()

	if err != nil {
		err = h.redactError(err)

		log.ResponseCode = http.StatusServiceUnavailable
		h.Log(&ErrorLog{Log: log, ErrorMessage: err.Error()})

		h.updateMetrics(clientTraceCtx, method, respTime.Seconds(), http.StatusServiceUnavailable)

		return resp, err
	}

	h.updateMetrics(clientTraceCtx, method, respTime.Seconds(), resp.StatusCode)
	log.ResponseCode = resp.StatusCode

	h.Log(log)

	return resp, nil
}

func (h *httpService) updateMetrics(ctx context.Context, method string, timeTaken float64, statusCode int) {
	if h.Metrics != nil {
		labels := []string{
			metricLabelPath, h.logAddress(),
			metricLabelMethod, method,
			metricLabelStatus, fmt.Sprintf("%v", statusCode),
		}

		if h.name != "" {
			labels = append(labels, metricLabelService, h.name)
		}

		h.RecordHistogram(ctx, "app_http_service_response", timeTaken, labels...)
	}
}

func encodeQueryParameters(req *http.Request, queryParams map[string]any) {
	q := req.URL.Query()

	for k, v := range queryParams {
		switch vt := v.(type) {
		case []string:
			for _, val := range vt {
				q.Add(k, val)
			}
		default:
			q.Set(k, fmt.Sprintf("%v", v))
		}
	}

	req.URL.RawQuery = q.Encode()
}

type attributesOption map[string]string

func (a attributesOption) AddOption(h HTTP) HTTP {
	if svc := extractHTTPService(h); svc != nil {
		if name, ok := a["name"]; ok {
			svc.name = name
		}
	}

	return h
}

// WithAttributes returns an Option that sets the attributes of the HTTP service.
func WithAttributes(attributes map[string]string) Options {
	return attributesOption(attributes)
}

// logAddress returns the service address as logs, the metric label and span names show it.
func (h *httpService) logAddress() string {
	if h.redactedURL != "" {
		return h.redactedURL
	}

	return h.url
}

// redactError replaces the address inside a *url.Error, which net/http returns for a failed
// request and net/url for an address it cannot parse. net/http masks only a password
// (user:***@), so a token used as the user name would otherwise reach the logs and the caller.
// A service whose address has no credentials gets its errors back unchanged.
func (h *httpService) redactError(err error) error {
	if h.redactedURL == "" {
		return err
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		// The URL starts with the service address unless net/http has already masked its password
		// (user:***@), so swap in the known redacted address and parse only in that case. Parsing a
		// URL whose path has a bad escape would fail and lose the host.
		if rest, ok := strings.CutPrefix(urlErr.URL, h.url); ok {
			urlErr.URL = h.redactedURL + rest
		} else {
			urlErr.URL = redactAddress(urlErr.URL)
		}
	}

	return err
}

// redactAddress returns address with its userinfo (https://user:pass@host) replaced, so it can be
// logged, used as a metric label or used as a span name. An address without userinfo is returned
// unchanged.
func redactAddress(address string) string {
	if !strings.Contains(address, "@") {
		return address
	}

	u, err := url.Parse(address)
	if err != nil {
		// A bad escape in a password fails the parse; drop everything up to the last '@'.
		return redactedUserInfo + address[strings.LastIndex(address, "@"):]
	}

	if u.User == nil {
		return address
	}

	u.User = url.User(redactedUserInfo)

	return u.String()
}
