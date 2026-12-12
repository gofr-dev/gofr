package http

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyMediaType is mediaType as it was before the no-parameter shortcut.
func legacyMediaType(header string) string {
	parsed, _, err := mime.ParseMediaType(header)
	if err != nil && parsed == "" {
		return strings.ToLower(strings.TrimSpace(strings.Split(header, ";")[0]))
	}

	return parsed
}

func TestMediaType_MatchesParseMediaType(t *testing.T) {
	headers := []string{
		"", " ", "application/json", "Application/JSON", "  application/json  ", "\tapplication/json\t",
		"application/json;charset=utf-8", "application/json ; charset=utf-8", "APPLICATION/JSON; charset=\"utf-8\"",
		"application/json;", "application/json; bad", "multipart/form-data; boundary=xyz",
		"application", "application/", "/json", "a/b/c", "text/plain, text/html", "application/json garbage",
		"application/*", "application/vnd.api+json", "x y/z", "é/json", "application/json\x00", ";", ";a=b",
	}

	for _, h := range headers {
		assert.Equal(t, legacyMediaType(h), mediaType(h), "header %q", h)
	}
}

func TestBind_ContentTypeVariants(t *testing.T) {
	type body struct {
		A int `json:"a"`
	}

	tests := []struct {
		contentType string
		want        int
	}{
		{"application/json", 7},
		{"Application/JSON", 7},
		{"application/json; charset=utf-8", 7},
		{"application/json ; charset=utf-8", 7},
		{"  application/json  ", 7},
		{"", 0},
		{"text/plain", 0},
		{"application/jsonx", 0},
		{"not a media type", 0},
	}

	for _, tc := range tests {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"a":7}`))
		req.Header.Set("Content-Type", tc.contentType)

		var b body

		require.NoError(t, NewRequest(req).Bind(&b), "content type %q", tc.contentType)
		assert.Equal(t, tc.want, b.A, "content type %q", tc.contentType)
	}
}

func TestBind_ContentLengthVariants(t *testing.T) {
	const payload = `{"a":7}`

	for _, cl := range []int64{-1, 0, 1, int64(len(payload)), int64(len(payload)) + 100, 1 << 40} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = cl

		var b struct {
			A int `json:"a"`
		}

		require.NoError(t, NewRequest(req).Bind(&b), "content length %d", cl)
		assert.Equal(t, 7, b.A, "content length %d", cl)

		// The body stays readable, in full, after Bind.
		again, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		assert.Equal(t, payload, string(again), "content length %d", cl)
		require.NoError(t, req.Body.Close())
	}
}

func TestBind_BodyBeyondDeclaredLength(t *testing.T) {
	payload := `{"a":7,"pad":"` + strings.Repeat("x", 4096) + `"}`

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 10

	var b struct {
		A int `json:"a"`
	}

	require.NoError(t, NewRequest(req).Bind(&b))
	assert.Equal(t, 7, b.A)
}

func TestBind_BodyCanBeBoundTwice(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"a":7}`))
	req.Header.Set("Content-Type", "application/json")

	r := NewRequest(req)

	for range 2 {
		var b struct {
			A int `json:"a"`
		}

		require.NoError(t, r.Bind(&b))
		assert.Equal(t, 7, b.A)
	}
}

func TestBind_ReadErrorIsReturned(t *testing.T) {
	errBoom := errors.New("boom")

	for _, cl := range []int64{-1, 5} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)
		req.Body = io.NopCloser(iotest.ErrReader(errBoom))
		req.ContentLength = cl
		req.Header.Set("Content-Type", "application/json")

		var b struct{}

		require.ErrorIs(t, NewRequest(req).Bind(&b), errBoom, "content length %d", cl)
	}
}

func TestReadBody_OneByteAtATime(t *testing.T) {
	got, err := readBody(iotest.OneByteReader(strings.NewReader("hello world")), 11)

	require.NoError(t, err)
	assert.Equal(t, "hello world", string(got))
}

func TestReadBody_EmptyBodyIsNonNilEmpty(t *testing.T) {
	for _, cl := range []int64{-1, 0, 3} {
		got, err := readBody(strings.NewReader(""), cl)

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	}
}
