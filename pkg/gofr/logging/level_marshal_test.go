package logging

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyMarshalJSON is the implementation MarshalJSON replaced.
func legacyMarshalJSON(l Level) []byte {
	buffer := bytes.NewBufferString(`"`)
	buffer.WriteString(l.String())
	buffer.WriteString(`"`)

	return buffer.Bytes()
}

func TestLevel_MarshalJSON_MatchesLegacyOutput(t *testing.T) {
	for _, l := range []Level{DEBUG, INFO, NOTICE, WARN, ERROR, FATAL, Level(0), Level(99)} {
		got, err := l.MarshalJSON()

		require.NoError(t, err)
		assert.Equal(t, legacyMarshalJSON(l), got, "level %d", int(l))
	}
}

func TestLevel_MarshalJSON_InsideEncoder(t *testing.T) {
	type entry struct {
		Level Level `json:"level"`
	}

	for _, l := range []Level{DEBUG, INFO, NOTICE, WARN, ERROR, FATAL} {
		var buf bytes.Buffer

		require.NoError(t, json.NewEncoder(&buf).Encode(entry{Level: l}))
		assert.JSONEq(t, `{"level":"`+l.String()+`"}`, buf.String())
	}
}

func TestLevel_MarshalJSON_SharedBytesSurviveAppend(t *testing.T) {
	for _, l := range []Level{DEBUG, INFO, NOTICE, WARN, ERROR, FATAL} {
		b, err := l.MarshalJSON()
		require.NoError(t, err)

		// The returned bytes are shared by every caller. Capacity equal to length makes any
		// append reallocate instead of writing into that shared array.
		assert.Equal(t, len(b), cap(b), "level %s: shared bytes must have no spare capacity", l)
	}
}
