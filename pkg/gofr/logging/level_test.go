package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Setenv("GOFR_TELEMETRY", "false")
	m.Run()
}

func TestLevelString(t *testing.T) {
	tests := []struct {
		level          Level
		expectedString string
	}{
		{DEBUG, levelDEBUG},
		{INFO, levelINFO},
		{NOTICE, levelNOTICE},
		{WARN, levelWARN},
		{ERROR, levelERROR},
		{FATAL, levelFATAL},
		{Level(99), ""}, // Test default case
	}

	for i, tc := range tests {
		assert.Equal(t, tc.expectedString, tc.level.String(), "TEST[%d], Failed.\n", i)
	}
}

func TestLevelColor(t *testing.T) {
	tests := []struct {
		level         Level
		expectedColor uint
	}{
		{ERROR, 160},
		{FATAL, 160},
		{WARN, 220},
		{NOTICE, 220},
		{INFO, 6},
		{DEBUG, 8},
		{Level(99), 37}, // Test default case
	}

	for i, tc := range tests {
		assert.Equal(t, tc.expectedColor, tc.level.color(), "TEST[%d], Failed.", i)
	}
}

func TestGetLevelFromString(t *testing.T) {
	tests := []struct {
		desc     string
		input    string
		expected Level
	}{
		{
			desc:     "DebugLevel",
			input:    "DEBUG",
			expected: DEBUG,
		},
		{
			desc:     "InfoLevel",
			input:    "INFO",
			expected: INFO,
		},
		{
			desc:     "NoticeLevel",
			input:    "NOTICE",
			expected: NOTICE,
		},
		{
			desc:     "WarnLevel",
			input:    "WARN",
			expected: WARN,
		},
		{
			desc:     "ErrorLevel",
			input:    "ERROR",
			expected: ERROR,
		},
		{
			desc:     "FatalLevel",
			input:    "FATAL",
			expected: FATAL,
		},
		{
			desc:     "DefaultLevel",
			input:    "UNKNOWN",
			expected: INFO,
		},
	}

	for i, tc := range tests {
		actual := GetLevelFromString(tc.input)

		assert.Equal(t, tc.expected, actual, "TEST[%d], Failed.\n%s", i, tc.desc)
	}
}

func Test_changeLevel(t *testing.T) {
	l := newLoggerAt(INFO, os.Stdout, os.Stderr)

	l.ChangeLevel(ERROR)

	assert.Equal(t, ERROR, Level(l.level.Load()), "Test_changeLevel failed! expected level to be error ")
}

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
