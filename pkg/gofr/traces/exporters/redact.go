package exporters

import (
	"gofr.dev/pkg/gofr/internal/redact"
)

// RedactURL returns a tracer or metrics endpoint that is safe to write to a log.
//
// Every log line in this package that names an endpoint goes through it, and a
// Builder registered from outside should do the same: TRACER_URL and METRICS_URL
// are operator input and routinely carry a credential.
//
// A scheme-bearing endpoint can carry credentials in its userinfo
// (https://user:token@collector:4317) or its query
// (https://collector/api/v2/spans?api-key=...). Both are replaced rather than
// dropped, so the log still shows that something was configured there. Secrets
// in path segments are not redacted. The rules live in
// gofr.dev/pkg/gofr/internal/redact, which the metrics exporters share.
func RedactURL(raw string) string { return redact.URL(raw) }

// RedactMessage returns msg with every occurrence of endpoint replaced by its
// RedactURL form. Use it on text that was produced elsewhere and may quote the
// configured endpoint back — an exporter's own error, an SDK diagnostic — where
// redacting at the point the endpoint is logged is not enough.
func RedactMessage(msg, endpoint string) string { return redact.Message(msg, endpoint) }

// redactEndpointInError applies RedactMessage to a builder's error, so a failure
// cannot carry the credential the log line just hid. spanExporter logs that error
// and has no way to know an endpoint is inside it.
func redactEndpointInError(err error, endpoint string) error {
	return redact.EndpointInError(err, endpoint)
}

// maxEchoedExporterNameLen bounds how much of an unsupported TRACE_EXPORTER is
// echoed back; every supported name is at most 6 characters.
const maxEchoedExporterNameLen = 16

// redactExporterName returns an unsupported TRACE_EXPORTER value in a form safe
// to log. A typo of a real exporter name -- short, letters and '-' or '_' only
// -- is echoed so it can be spotted; anything else, which is more likely a
// value pasted into the wrong variable, is replaced.
func redactExporterName(name string) string {
	if name == "" || len(name) > maxEchoedExporterNameLen {
		return redact.Placeholder
	}

	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' && r != '_' {
			return redact.Placeholder
		}
	}

	return name
}
