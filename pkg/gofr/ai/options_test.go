package ai

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyOptions(t *testing.T) {
	spec := []ToolSpec{{Name: "a"}}

	got := ApplyOptions(
		WithTools(spec),
		WithTemperature(0.5),
		WithMaxTokens(256),
		nil, // a nil option is skipped, not a panic
	)

	assert.Equal(t, spec, got.Tools)
	require.NotNil(t, got.Temperature)
	assert.InEpsilon(t, 0.5, *got.Temperature, 1e-9)
	require.NotNil(t, got.MaxTokens)
	assert.Equal(t, 256, *got.MaxTokens)
}

func TestApplyOptions_Empty(t *testing.T) {
	got := ApplyOptions()

	assert.Nil(t, got.Tools)
	assert.Nil(t, got.Temperature)
	assert.Nil(t, got.MaxTokens)
	assert.Nil(t, got.ResponseSchema)
}

func TestWithResponseSchema(t *testing.T) {
	schema := json.RawMessage(`{"type":"object"}`)

	got := ApplyOptions(WithResponseSchema("invoice", schema))

	assert.Equal(t, &ResponseSchema{Name: "invoice", Schema: schema}, got.ResponseSchema)
}

// A handler may return a Response as its HTTP body, so the optional fields are left out when empty.
func TestResponse_JSONOmitsEmptyOptionalFields(t *testing.T) {
	b, err := json.Marshal(Response{Content: "hi"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "FinishReason")
	assert.NotContains(t, string(b), "Refusal")

	b, err = json.Marshal(Response{FinishReason: "stop", Refusal: "no"})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"FinishReason":"stop"`)
	assert.Contains(t, string(b), `"Refusal":"no"`)
}

func TestAccess_String(t *testing.T) {
	assert.Equal(t, "read", ReadOnly.String())
	assert.Equal(t, "write", Write.String())
}

func TestResult_JSON(t *testing.T) {
	r := NewResult(map[string]int{"n": 1})
	assert.Equal(t, map[string]int{"n": 1}, r.Value())

	b, err := r.JSON()
	require.NoError(t, err)
	assert.JSONEq(t, `{"n":1}`, string(b))
}
