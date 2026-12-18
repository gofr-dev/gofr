package jsonenc

import (
	"bytes"
	"encoding/json"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stdString is what encoding/json's Encoder writes for s, minus the trailing newline.
func stdString(tb testing.TB, s string) string {
	tb.Helper()

	var buf bytes.Buffer

	require.NoError(tb, json.NewEncoder(&buf).Encode(s))

	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

func TestAppendString_MatchesEncodingJSON(t *testing.T) {
	tests := []string{
		"", "plain", `quo"te`, `back\slash`, "<script>&</script>", "tab\tnl\ncr\rbs\bff\f",
		"\x00\x01\x1f\x7f", "\u2028\u2029", "café 日本 \U0001F600", "\ufffd",
	}

	for _, s := range tests {
		assert.Equal(t, stdString(t, s), string(AppendString(nil, s)), "input %q", s)
	}
}

func TestAppendInt_MatchesEncodingJSON(t *testing.T) {
	for _, v := range []int64{0, 1, -1, 200, 1234567890123, -9223372036854775808, 9223372036854775807} {
		want, err := json.Marshal(v)
		require.NoError(t, err)

		assert.Equal(t, string(want), string(AppendInt(nil, v)))
	}
}

func FuzzAppendString(f *testing.F) {
	for _, s := range []string{"", "<>&", "\u2028", "a\"b\\c", "\x00\n"} {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			t.Skip("invalid UTF-8 stays on the reflective path")
		}

		assert.Equal(t, stdString(t, s), string(AppendString(nil, s)))
	})
}
