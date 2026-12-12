package middleware

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stdJSON is what encoding/json writes for rl.
func stdJSON(tb testing.TB, rl *RequestLog) string {
	tb.Helper()

	b, err := json.Marshal(rl)
	require.NoError(tb, err)

	return string(b)
}

func TestRequestLog_AppendJSON_MatchesEncodingJSON(t *testing.T) {
	tests := []struct {
		name string
		rl   RequestLog
	}{
		{"zero value", RequestLog{}},
		{"typical", RequestLog{
			TraceID: "e1f2d3c4b5a6978877665544332211ff", SpanID: "0011223344556677",
			StartTime: "2024-03-01T12:34:56.789-05:00", ResponseTime: 1234, Method: "GET",
			UserAgent: "curl/8.4.0", IP: "192.0.2.10", URI: "/api/v1/users?q=1", Response: 200,
		}},
		{"html characters", RequestLog{URI: "/a?x=<script>&y=>", UserAgent: "<b>&</b>"}},
		{"quotes and backslashes", RequestLog{URI: `/a"b\c`, Method: `"`}},
		{"control characters", RequestLog{URI: "/a\x00\x01\b\f\n\r\t\x1f\x7f"}},
		{"line and paragraph separators", RequestLog{UserAgent: "a\u2028b\u2029c"}},
		{"invalid UTF-8", RequestLog{URI: "/\xff\xfe", UserAgent: "a\xc3", IP: "\xe2\x80"}},
		{"multi-byte", RequestLog{URI: "/café/日本/\U0001F600", UserAgent: "\ufffd"}},
		{"extreme numbers", RequestLog{ResponseTime: 9223372036854775807, Response: -1}},
		{"negative response time", RequestLog{ResponseTime: -5}},
		{"only the last field", RequestLog{Response: 500}},
		{"only a middle field", RequestLog{IP: "::1"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, stdJSON(t, &tc.rl), string(tc.rl.AppendJSON(nil)))
		})
	}
}

// TestRequestLog_AppendJSON_HandlesEveryField fails when a field is added to RequestLog and AppendJSON
// does not write it: each field is set alone to a non-zero value and the output compared with
// encoding/json, which writes every exported field.
func TestRequestLog_AppendJSON_HandlesEveryField(t *testing.T) {
	typ := reflect.TypeOf(RequestLog{})

	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)

		t.Run(f.Name, func(t *testing.T) {
			var rl RequestLog

			fv := reflect.ValueOf(&rl).Elem().Field(i)

			switch fv.Kind() { //nolint:exhaustive // a new kind should fail loudly below
			case reflect.String:
				fv.SetString("v<&>\u2028\xff")
			case reflect.Int, reflect.Int64:
				fv.SetInt(42)
			default:
				t.Fatalf("field %s has kind %s: teach AppendJSON and this test about it", f.Name, fv.Kind())
			}

			got := string(rl.AppendJSON(nil))

			assert.NotEqual(t, "{}", got, "AppendJSON dropped field %s", f.Name)
			assert.Equal(t, stdJSON(t, &rl), got, "field %s", f.Name)
		})
	}
}

func FuzzRequestLogEncoding(f *testing.F) {
	f.Add("e1f2", "0011", "2024-03-01T12:34:56.789-05:00", int64(1234), "GET", "curl/8", "192.0.2.10", "/a?q=1", 200)
	f.Add("<>&", `"\`, "\u2028\u2029", int64(0), "\xff\xfe", "a\xc3", "\x00\x1f\x7f", "\ufffd", 0)
	f.Add("", "", "", int64(-1), "", "", "", "", -1)

	f.Fuzz(func(t *testing.T, traceID, spanID, start string, respTime int64, method, ua, ip, uri string, status int) {
		rl := &RequestLog{
			TraceID: traceID, SpanID: spanID, StartTime: start, ResponseTime: respTime,
			Method: method, UserAgent: ua, IP: ip, URI: uri, Response: status,
		}

		assert.Equal(t, stdJSON(t, rl), string(rl.AppendJSON(nil)))
	})
}
