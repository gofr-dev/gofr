package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequest_Header(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.Header.Set("X-Tenant-Id", "acme")
	r.Header.Add("X-Repeated", "first")
	r.Header.Add("X-Repeated", "second")

	req := NewRequest(r)

	tests := []struct {
		desc string
		key  string
		want string
	}{
		{desc: "set header", key: "X-Tenant-Id", want: "acme"},
		{desc: "lookup is case-insensitive", key: "x-tenant-id", want: "acme"},
		{desc: "absent header", key: "X-Missing", want: ""},
		{desc: "repeated header returns the first value", key: "X-Repeated", want: "first"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, req.Header(tc.key))
		})
	}
}

func TestRequest_Cookie(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.AddCookie(&http.Cookie{Name: "session", Value: "abc123", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})

	req := NewRequest(r)

	t.Run("present cookie", func(t *testing.T) {
		c, err := req.Cookie("session")

		require.NoError(t, err)
		require.NotNil(t, c)
		assert.Equal(t, "session", c.Name)
		assert.Equal(t, "abc123", c.Value)
	})

	t.Run("absent cookie", func(t *testing.T) {
		c, err := req.Cookie("other")

		require.ErrorIs(t, err, http.ErrNoCookie)
		assert.Nil(t, c)
	})
}
