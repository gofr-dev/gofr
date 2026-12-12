package logging

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// appendedMsg is a message that offers AppendJSON, standing in for the middleware's RequestLog (the
// logging package cannot import it). AppendJSON delegates to encoding/json, so any difference between
// the two lines below is the envelope's doing.
type appendedMsg struct {
	URI    string `json:"uri,omitempty"`
	Status int    `json:"response,omitempty"`
}

func (m *appendedMsg) AppendJSON(dst []byte) []byte {
	b, _ := json.Marshal(m)

	return append(dst, b...)
}

// Test_WriteAppended_MatchesEncodeJSON pins the hand-assembled envelope to the line encodeJSON writes
// for the same entry: level names, time zones and fractional seconds, the version, the newline.
func Test_WriteAppended_MatchesEncodeJSON(t *testing.T) {
	zones := []*time.Location{time.UTC, time.FixedZone("UTC+5:30", 5*3600+30*60), time.FixedZone("UTC-3:30", -(3*3600 + 30*60))}
	times := []time.Time{
		time.Date(2024, 3, 1, 12, 34, 56, 0, time.UTC),
		time.Date(2024, 3, 1, 12, 34, 56, 123456789, time.UTC),
		time.Date(2024, 3, 1, 12, 34, 56, 120000000, time.UTC),
		time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(9999, 12, 30, 23, 59, 59, 999999999, time.UTC),
	}

	for _, level := range []Level{DEBUG, INFO, NOTICE, WARN, ERROR, FATAL, Level(0), Level(99)} {
		for _, tm := range times {
			for _, z := range zones {
				entry := &logEntry{Level: level, Time: tm.In(z), GofrVersion: "v1.2.3-<&>"}
				msg := &appendedMsg{URI: "/a?<&>\u2028\xff", Status: 200}
				entry.Message = msg

				var want, got bytes.Buffer

				(&logger{}).encodeJSON(entry, &want)

				assert.True(t, appendableTime(entry.Time))

				writeAppended(&got, entry, msg)

				assert.Equal(t, want.String(), got.String(), "level %d time %s", level, entry.Time)
			}
		}
	}
}

func Test_AppendableTime_RejectsWhatMarshalJSONRejects(t *testing.T) {
	for _, tm := range []time.Time{
		time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.FixedZone("far", 24*3600)),
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.FixedZone("far-west", -24*3600)),
	} {
		_, err := tm.MarshalJSON()

		require.Error(t, err)
		assert.False(t, appendableTime(tm), "%s", tm)
	}
}

// Test_LogEntry_UsesAppenderAndFallsBack checks LogEntry routes an appender message through the
// hand-written path and everything else through encoding/json, with identical shapes.
func Test_LogEntry_UsesAppenderAndFallsBack(t *testing.T) {
	buf := &bytes.Buffer{}
	l := newBufLogger(buf)

	l.LogEntry(&appendedMsg{URI: "/x", Status: 201})

	var viaAppender wireLog

	require.NoError(t, json.Unmarshal(buf.Bytes(), &viaAppender))
	assert.Equal(t, "INFO", viaAppender.Level)
	assert.Equal(t, map[string]any{"uri": "/x", "response": float64(201)}, viaAppender.Message)
	assert.Equal(t, byte('\n'), buf.Bytes()[buf.Len()-1])

	buf.Reset()
	l.LogEntry(map[string]any{"k": "v"})

	var generic wireLog

	require.NoError(t, json.Unmarshal(buf.Bytes(), &generic))
	assert.Equal(t, map[string]any{"k": "v"}, generic.Message)
}
