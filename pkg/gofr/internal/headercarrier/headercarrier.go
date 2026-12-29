// Package headercarrier lets the OTel propagators read trace headers from an http.Header without
// allocating. The Tracer middleware and the router span both read them on every traced request. It
// is internal so none of this becomes public API.
package headercarrier

import (
	"net/http"
	"net/textproto"
)

// The lowercase header names the W3C propagators look up. They are the keys the
// propagators pass to the carrier, not the spellings that go on the wire.
const (
	headerTraceparent = "traceparent"
	headerTracestate  = "tracestate"
	headerBaggage     = "baggage"
)

// canonicalPropagationKeys maps the lowercase header names the W3C propagators
// look up to their canonical spellings.
//
// http.Header.Get canonicalizes whatever key it is handed, and none of these
// names is already canonical, so each lookup allocated the canonical string --
// on every request, whether or not the header was even present. The spellings
// are constants, so they are resolved once here.
//
//nolint:gochecknoglobals // immutable, process-wide header constants.
var canonicalPropagationKeys = map[string]string{
	headerTraceparent: textproto.CanonicalMIMEHeaderKey(headerTraceparent),
	headerTracestate:  textproto.CanonicalMIMEHeaderKey(headerTracestate),
	headerBaggage:     textproto.CanonicalMIMEHeaderKey(headerBaggage),
}

// Carrier adapts http.Header for the OTel propagators without paying to
// canonicalize the lookup key on every request.
//
// A key it does not recognize falls through to the ordinary lookup, so a custom
// propagator using its own header names keeps working unchanged.
type Carrier http.Header

func (c Carrier) Get(key string) string {
	canonical, ok := canonicalPropagationKeys[key]
	if !ok {
		return http.Header(c).Get(key)
	}

	if v := c[canonical]; len(v) > 0 {
		return v[0]
	}

	return ""
}

func (c Carrier) Set(key, value string) { http.Header(c).Set(key, value) }

// Values returns every value for key, satisfying propagation.ValuesGetter.
//
// Not optional. propagation.Baggage.Extract type-asserts the carrier to
// ValuesGetter and, when it matches, combines ALL values of the Baggage header;
// the stdlib propagation.HeaderCarrier this type replaces satisfies it. Without
// this method the assertion fails and Extract silently falls back to the
// single-value Get, dropping every baggage member after the first whenever a
// request carries more than one Baggage header -- which is legal per W3C and is
// what proxies and service meshes commonly emit.
//
// Measured against the stdlib carrier with three Baggage headers: stdlib
// extracted 3 members, this carrier extracted 1 before the method existed.
//
// It uses the same canonical-key table Get does. http.Header.Values
// canonicalizes whatever key it is handed, and "baggage" is not already
// canonical, so going through it allocated the canonical string on every
// request -- for the one header the propagators always ask about.
func (c Carrier) Values(key string) []string {
	if canonical, ok := canonicalPropagationKeys[key]; ok {
		return c[canonical]
	}

	return http.Header(c).Values(key)
}

func (c Carrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}

	return keys
}
