package redact

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		expected string
	}{
		{name: "schemeless host:port is unchanged", raw: "collector:4317", expected: "collector:4317"},
		{name: "plain https URL is unchanged", raw: "https://collector:4317", expected: "https://collector:4317"},
		{name: "path is kept", raw: "http://localhost:2005/api/v2/spans", expected: "http://localhost:2005/api/v2/spans"},
		{name: "empty is unchanged", raw: "", expected: ""},
		{name: "userinfo with password", raw: "https://user:s3cret@collector:4317", expected: "https://REDACTED@collector:4317"},
		{name: "userinfo token only", raw: "https://t0ken@collector:4317", expected: "https://REDACTED@collector:4317"},
		{name: "query credentials", raw: "https://zipkin/api/v2/spans?api-key=s3cret", expected: "https://zipkin/api/v2/spans?REDACTED"},
		{name: "fragment is dropped", raw: "https://collector:4317#s3cret", expected: "https://collector:4317"},
		{name: "schemeless userinfo", raw: "user:s3cret@collector:4317", expected: "REDACTED@collector:4317"},
		{name: "unparsable with userinfo", raw: "https://user:s3cret@collector:43%17", expected: "REDACTED@collector:43%17"},
		{name: "schemeless query credentials", raw: "localhost:9411/api/v2/spans?api-key=s3cret",
			expected: "localhost:9411/api/v2/spans?REDACTED"},
		{name: "schemeless userinfo and query", raw: "user:s3cret@collector:4317/p?k=s3cret", expected: "REDACTED@collector:4317/p?REDACTED"},
		{name: "schemeless password containing '?'", raw: "user:s3?cret@collector:4317", expected: "REDACTED@collector:4317"},
		{name: "schemeless '@' inside query value", raw: "collector:4317/p?k=s3cret@x", expected: "REDACTED@x"},
		{name: "schemeless fragment is dropped", raw: "collector:4317#s3cret", expected: "collector:4317"},
		{name: "newline cannot forge a log line", raw: "collector:4317\n{\"level\":\"INFO\"}",
			expected: `collector:4317\x0a{"level":"INFO"}`},
		{name: "carriage return and tab are escaped", raw: "host\r:4317\t", expected: `host\x0d:4317\x09`},
		{name: "C1 control is escaped", raw: "host" + string(rune(0x85)) + ":4317", expected: `host\x85:4317`},
		{name: "control char with userinfo is escaped after redaction", raw: "https://user:s3cret@collector\n:4317",
			expected: `REDACTED@collector\x0a:4317`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, URL(tt.raw))
		})
	}
}

// errProbe stands in for the third-party constructor error whose message
// EndpointInError rewrites.
var errProbe = errors.New("dial failed")

func Test_EndpointInError(t *testing.T) {
	const endpoint = "https://user:s3cret@collector:4317"

	tests := []struct {
		name     string
		err      error
		endpoint string
		expected string
	}{
		{name: "nil error stays nil", err: nil, endpoint: endpoint, expected: ""},
		{name: "endpoint quoted verbatim is redacted", err: fmt.Errorf("%q: %w", endpoint, errProbe),
			endpoint: endpoint, expected: `"https://REDACTED@collector:4317": dial failed`},
		{name: "endpoint unquoted is redacted", err: fmt.Errorf("%s: %w", endpoint, errProbe), endpoint: endpoint,
			expected: "https://REDACTED@collector:4317: dial failed"},
		{name: "an error not naming the endpoint is untouched", err: errProbe,
			endpoint: endpoint, expected: "dial failed"},
		{name: "no endpoint to match", err: errProbe, endpoint: "", expected: "dial failed"},
		// url.Error renders the URL with %q, so a control character reaches the
		// message as the two bytes `\n` and never matches the raw endpoint.
		{name: "percent-quoted control character is redacted", err: fmt.Errorf("parse %q: %w", "h://user:s3cret@c\n:4317", errProbe),
			endpoint: "h://user:s3cret@c\n:4317", expected: `parse "REDACTED@c\x0a:4317": dial failed`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EndpointInError(tt.err, tt.endpoint)

			if tt.expected == "" {
				require.NoError(t, got)
				return
			}

			require.EqualError(t, got, tt.expected)
			require.NotContains(t, got.Error(), "s3cret")
		})
	}
}

// A message can quote one part of the endpoint on its own; only that quoted form is redacted, so short
// credentials never mask an address or a word.
func TestMessage_QuotedCredentials(t *testing.T) {
	tests := []struct {
		name     string
		msg      string
		endpoint string
		expected string
	}{
		{name: "schemeless username quoted as the scheme", msg: `unsupported protocol scheme "bob"`,
			endpoint: "bob:s3cret@collector:4318/x", expected: `unsupported protocol scheme "REDACTED"`},
		{name: "mixed-case schemeless username quoted lower-cased", msg: `unsupported protocol scheme "bob"`,
			endpoint: "Bob:s3cret@collector:4318/x", expected: `unsupported protocol scheme "REDACTED"`},
		{name: "quoted password", msg: `bad "s3cret"`, endpoint: "https://user:s3cret@collector:4317",
			expected: `bad "REDACTED"`},
		{name: "quoted query value, raw and unescaped", msg: `"a%2Bb" "a+b"`, endpoint: "https://collector/x?key=a%2Bb",
			expected: `"REDACTED" "REDACTED"`},
		{name: "quoted credential in an unparsable endpoint", msg: `user "user"`,
			endpoint: "https://user:s3cret@collector:abc", expected: `user "REDACTED"`},
		{name: "unquoted short credentials are untouched", msg: "dial tcp 127.0.0.1:1830: connect: connection refused",
			endpoint: "http://a:b@127.0.0.1:1830/x?v=1", expected: "dial tcp 127.0.0.1:1830: connect: connection refused"},
		{name: "no credentials", msg: `scheme "https"`, endpoint: "https://collector:4317", expected: `scheme "https"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, Message(tt.msg, tt.endpoint))
		})
	}
}
