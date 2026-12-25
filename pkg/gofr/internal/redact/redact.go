// Package redact keeps credentials out of log lines that name an operator-supplied
// endpoint (TRACER_URL, METRICS_URL). The tracer and metrics exporters share it so
// both apply one rule.
package redact

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Placeholder stands in for credentials when an endpoint is logged.
const Placeholder = "REDACTED"

// URL returns an endpoint that is safe to write to a log.
//
// A scheme-bearing endpoint is a real URL, so it can carry credentials in its
// userinfo (https://user:token@collector:4317) or its query
// (https://collector/api/v2/spans?api-key=...). Both are replaced rather than
// dropped, so the log still shows that something was configured there.
//
// Secrets placed in path segments (https://host/v1/TOKEN/spans) are not
// redacted: no backend GoFr supports takes credentials there, and hiding the
// path would hide the part of the endpoint an operator debugs.
//
// Control characters are escaped on the unparsed path only: url.Parse rejects
// them, so such a value always lands there, and a raw newline would otherwise
// forge a second log line in the terminal's pretty output.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return escapeControlChars(redactUnparsedURL(raw))
	}

	if u.User != nil {
		u.User = url.User(Placeholder)
	}

	if u.RawQuery != "" {
		u.RawQuery = Placeholder
	}

	u.Fragment = ""

	return u.String()
}

// escapeControlChars replaces every control character with its \x or \u
// escape, so a logged value always stays on one line.
func escapeControlChars(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) < 0 {
		return s
	}

	var b strings.Builder

	for _, r := range s {
		switch {
		case !unicode.IsControl(r):
			b.WriteRune(r)
		case r <= unicode.MaxLatin1:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}

	return b.String()
}

// redactUnparsedURL redacts an endpoint that url.Parse cannot split into a host
// and the rest: a schemeless host:port, host/path or user:pass@host, or input
// that does not parse at all. It works on the raw string and over-redacts
// rather than risk a leak.
//
// Userinfo is handled first, up to the last '@'. A '?' in a password, or an
// '@' in a query value, then falls inside the replaced prefix instead of
// splitting the credential. The query and fragment are handled after that.
func redactUnparsedURL(raw string) string {
	redacted := raw

	if i := strings.LastIndex(redacted, "@"); i >= 0 {
		redacted = Placeholder + redacted[i:]
	}

	if i := strings.IndexByte(redacted, '#'); i >= 0 {
		redacted = redacted[:i]
	}

	if i := strings.IndexByte(redacted, '?'); i >= 0 {
		redacted = redacted[:i+1] + Placeholder
	}

	return redacted
}

// Message returns msg with every occurrence of endpoint replaced by its
// URL form. Use it on text that was produced elsewhere and may quote the
// configured endpoint back — an exporter's own error, an SDK diagnostic — where
// redacting at the point the endpoint is logged is not enough.
//
// This is not hypothetical on either count: an endpoint url.Parse rejects reaches
// zipkin.New, whose error is `invalid collector URL "<the raw URL>": parse
// "<the raw URL>"…`, and the OTel SDK reports a failed export as `request to
// <the raw URL> failed: …` long after startup.
//
// Both spellings are replaced. A URL reaches a message either verbatim or through
// %q — url.Error uses %q — and %q escapes exactly the characters (control, quote,
// backslash) that put a value on URL's unparsed path to begin with, so
// matching the raw string alone would miss the case that produced the error. The
// whole endpoint is replaced rather than its credential alone: an endpoint that
// failed to parse is one URL could not split, so there is no credential
// boundary to preserve inside it.
func Message(msg, endpoint string) string {
	if endpoint == "" {
		return msg
	}

	redacted := URL(endpoint)

	// strconv.Quote wraps its result in quotes that the message supplies itself.
	quoted := strconv.Quote(endpoint)
	quoted = quoted[1 : len(quoted)-1]

	for _, form := range []string{endpoint, quoted} {
		msg = strings.ReplaceAll(msg, form, redacted)
	}

	// A cause can also quote one part of the endpoint on its own: a schemeless
	// user:pass@host parses with "user" as the scheme, and net/http reports
	// `unsupported protocol scheme "user"`; url.Parse lowercases a scheme, so the
	// lower-case form is replaced too. Only the quoted form is replaced, so a short
	// credential such as "a" or "1" never masks part of an address or a word.
	for _, credential := range endpointCredentials(endpoint) {
		for _, form := range []string{credential, strings.ToLower(credential)} {
			msg = strings.ReplaceAll(msg, strconv.Quote(form), strconv.Quote(Placeholder))
		}
	}

	return msg
}

// endpointCredentials returns the parts of an endpoint that can hold a credential:
// each userinfo part, the query and each query value (raw and unescaped). Like
// URL, an endpoint that does not parse with a host is split on its raw text.
func endpointCredentials(endpoint string) []string {
	var userinfo, query string

	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		password, _ := u.User.Password()
		userinfo = u.User.Username() + ":" + password
		query = u.RawQuery
	} else {
		raw, _, _ := strings.Cut(endpoint, "#")
		raw, query, _ = strings.Cut(raw, "?")

		if i := strings.LastIndex(raw, "@"); i >= 0 {
			userinfo = raw[:i]
			if _, rest, found := strings.Cut(userinfo, "://"); found {
				userinfo = rest
			}
		}
	}

	credentials := strings.Split(userinfo, ":")

	if query != "" {
		credentials = append(credentials, query)

		for pair := range strings.SplitSeq(query, "&") {
			_, value, _ := strings.Cut(pair, "=")
			unescaped, _ := url.QueryUnescape(value)
			credentials = append(credentials, value, unescaped)
		}
	}

	return slices.DeleteFunc(credentials, func(s string) bool { return s == "" })
}

// EndpointInError applies Message to an error, so a failure cannot carry the
// credential the log line just hid. A caller that logs the error has no way to
// know an endpoint is inside it.
func EndpointInError(err error, endpoint string) error {
	if err == nil || endpoint == "" {
		return err
	}

	msg := Message(err.Error(), endpoint)
	if msg == err.Error() {
		return err
	}

	//nolint:err113 // a third-party constructor's message is being rewritten, not
	// wrapped: %w would re-expose the endpoint through Error().
	return errors.New(msg)
}
