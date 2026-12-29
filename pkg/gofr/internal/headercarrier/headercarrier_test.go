package headercarrier

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/propagation"
)

func testHeader() http.Header {
	h := http.Header{}
	h.Add("Traceparent", "parent")
	h.Add("Tracestate", "state")
	h.Add("Baggage", "a=1")
	h.Add("Baggage", "b=2")
	h.Add("X-Custom-Trace", "custom")

	return h
}

func TestCarrier_Get(t *testing.T) {
	tests := []struct {
		desc string
		key  string
		want string
	}{
		{"traceparent", "traceparent", "parent"},
		{"tracestate", "tracestate", "state"},
		{"first of several baggage values", "baggage", "a=1"},
		{"custom propagator header", "x-custom-trace", "custom"},
		{"missing header", "x-absent", ""},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, Carrier(testHeader()).Get(tc.key))
		})
	}

	t.Run("known key absent", func(t *testing.T) {
		assert.Empty(t, Carrier(http.Header{}).Get("traceparent"))
	})
}

func TestCarrier_Values(t *testing.T) {
	tests := []struct {
		desc string
		key  string
		want []string
	}{
		{"every baggage header", "baggage", []string{"a=1", "b=2"}},
		{"custom propagator header", "x-custom-trace", []string{"custom"}},
		{"missing header", "x-absent", nil},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, Carrier(testHeader()).Values(tc.key))
		})
	}
}

func TestCarrier_SetAndKeys(t *testing.T) {
	h := http.Header{}
	c := Carrier(h)

	c.Set("traceparent", "first")
	c.Set("traceparent", "second")

	assert.Equal(t, []string{"second"}, h.Values("Traceparent"))
	assert.Equal(t, []string{"Traceparent"}, c.Keys())
}

func TestCarrier_SatisfiesValuesGetter(t *testing.T) {
	assert.Implements(t, (*propagation.ValuesGetter)(nil), Carrier{})
}
