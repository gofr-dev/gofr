package exporters

import (
	"context"
	"errors"
	"net/url"
	"strings"

	metricSdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"gofr.dev/pkg/gofr/internal/redact"
)

// errEmptyOTLPEndpoint is returned when METRICS_EXPORTER=otlp is selected but
// METRICS_URL is empty. Unlike gcp (which legitimately defaults its endpoint
// to the Google Cloud telemetry API), otlp has no sane default target: an
// empty endpoint would otherwise dial lazily and fail silently on every
// export interval. Returning an error here lets pushReader's degrade-to-
// prometheus path log it visibly instead.
var errEmptyOTLPEndpoint = errors.New("METRICS_URL is required for METRICS_EXPORTER=otlp")

// errHTTPEndpointShape is returned for a schemeless METRICS_URL that carries userinfo, a query or a
// fragment under METRICS_PROTOCOL=http. otlpmetrichttp then fails to parse the host and quotes a
// host-escaped copy of the value in its error, which cannot be redacted reliably, so the value is
// rejected up front and never echoed.
var errHTTPEndpointShape = errors.New("METRICS_URL must be host:port or an http(s):// URL when METRICS_PROTOCOL=http; " +
	"userinfo, query and fragment are not supported (the value is not shown)")

//nolint:gochecknoinits // self-registration of the built-in OTLP exporter is the intended pattern.
func init() {
	Register("otlp", buildOTLPReader)
}

// buildOTLPReader builds a periodic push reader that exports metrics over OTLP
// gRPC (default) or HTTP, honoring the endpoint, headers, insecure flag,
// temporality preference and interval from cfg.
func buildOTLPReader(ctx context.Context, cfg *Config, logger Logger) (metricSdk.Reader, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errEmptyOTLPEndpoint
	}

	warnUnrecognizedSettings(cfg, logger)

	if err := checkHTTPEndpointShape(cfg); err != nil {
		return nil, err
	}

	exporter, err := buildOTLPExporter(ctx, cfg)
	if err != nil {
		// The exporter's constructor can quote the endpoint back in its error.
		return nil, redact.EndpointInError(err, cfg.Endpoint)
	}

	warnIfURLCredentials(cfg.Endpoint, logger)

	logger.Infof("exporting metrics via OTLP %s to %s every %s (temporality=%s)",
		protocol(cfg.Protocol), redact.URL(cfg.Endpoint), cfg.Interval, temporalityName(cfg.Temporality))

	return metricSdk.NewPeriodicReader(exporter, metricSdk.WithInterval(cfg.Interval)), nil
}

// warnUnrecognizedSettings warns about a METRICS_PROTOCOL or METRICS_TEMPORALITY value that is
// not recognized and falls back to the default.
func warnUnrecognizedSettings(cfg *Config, logger Logger) {
	if p := strings.TrimSpace(cfg.Protocol); p != "" && !strings.EqualFold(p, protocolGRPC) && !strings.EqualFold(p, protocolHTTP) {
		logger.Warnf("unrecognized METRICS_PROTOCOL %q; defaulting to %q", cfg.Protocol, protocolGRPC)
	}

	if t := strings.TrimSpace(cfg.Temporality); t != "" && !strings.EqualFold(t, temporalityCumulative) &&
		!strings.EqualFold(t, temporalityDelta) && !strings.EqualFold(t, temporalityLowMemory) {
		logger.Warnf("unrecognized METRICS_TEMPORALITY %q; defaulting to %q", cfg.Temporality, temporalityCumulative)
	}
}

// checkHTTPEndpointShape returns errHTTPEndpointShape for the case described there. It matches
// buildOTLPExporter's own test for the HTTP transport.
func checkHTTPEndpointShape(cfg *Config) error {
	if strings.EqualFold(cfg.Protocol, protocolHTTP) && schemelessWithURLParts(cfg.Endpoint) {
		return errHTTPEndpointShape
	}

	return nil
}

// schemelessWithURLParts reports whether endpoint has no http(s) scheme yet contains '@', '?' or '#'.
func schemelessWithURLParts(endpoint string) bool {
	e := strings.TrimSpace(endpoint)
	if strings.HasPrefix(e, "http://") || strings.HasPrefix(e, "https://") {
		return false
	}

	return strings.ContainsAny(e, "@?#")
}

// warnIfURLCredentials tells the operator that credentials placed in METRICS_URL
// are ignored. The value is not echoed.
func warnIfURLCredentials(endpoint string, logger Logger) {
	if carriesURLCredentials(endpoint) {
		logger.Warnf("METRICS_URL has userinfo or a query, which the OTLP exporter does not send; " +
			"set METRICS_HEADERS or METRICS_AUTH_KEY instead")
	}
}

// carriesURLCredentials reports whether a scheme-bearing endpoint has userinfo
// or a query. The OTLP exporter keeps only the host and path of such a URL, so
// anything there authenticates nothing. A schemeless host:port is not a URL.
func carriesURLCredentials(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}

	return u.User != nil || u.RawQuery != ""
}

// temporalitySelector maps the METRICS_TEMPORALITY preference to an OTLP
// TemporalitySelector, following the OpenTelemetry standard preferences:
// delta -> counters/histograms/observable-counters are delta, rest cumulative;
// lowmemory -> only sync counters/histograms are delta; default cumulative.
func temporalitySelector(pref string) metricSdk.TemporalitySelector {
	switch strings.ToLower(pref) {
	case temporalityDelta:
		return func(k metricSdk.InstrumentKind) metricdata.Temporality {
			switch k { //nolint:exhaustive // default returns cumulative for all remaining instrument kinds
			case metricSdk.InstrumentKindCounter,
				metricSdk.InstrumentKindHistogram,
				metricSdk.InstrumentKindObservableCounter:
				return metricdata.DeltaTemporality
			default:
				return metricdata.CumulativeTemporality
			}
		}
	case temporalityLowMemory:
		return func(k metricSdk.InstrumentKind) metricdata.Temporality {
			switch k { //nolint:exhaustive // default returns cumulative for all remaining instrument kinds
			case metricSdk.InstrumentKindCounter, metricSdk.InstrumentKindHistogram:
				return metricdata.DeltaTemporality
			default:
				return metricdata.CumulativeTemporality
			}
		}
	default:
		return metricSdk.DefaultTemporalitySelector
	}
}

func protocol(p string) string {
	if strings.EqualFold(p, protocolHTTP) {
		return protocolHTTP
	}

	return protocolGRPC
}

func temporalityName(t string) string {
	switch strings.ToLower(t) {
	case temporalityDelta:
		return temporalityDelta
	case temporalityLowMemory:
		return temporalityLowMemory
	default:
		return temporalityCumulative
	}
}
