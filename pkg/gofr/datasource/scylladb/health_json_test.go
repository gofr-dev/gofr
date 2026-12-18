package scylladb

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A stray space in the json tag once made the key marshal as " status", which no consumer of the
// health body would find.
func Test_Health_MarshalsStatusKey(t *testing.T) {
	body, err := json.Marshal(Health{Status: "UP"})
	require.NoError(t, err)

	var decoded map[string]any

	require.NoError(t, json.Unmarshal(body, &decoded))

	assert.Equal(t, map[string]any{"status": "UP"}, decoded)
}
