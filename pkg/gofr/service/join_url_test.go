package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJoinServiceURL(t *testing.T) {
	tests := []struct {
		desc string
		base string
		path string
		want string
	}{
		{"no slashes", "http://h", "users", "http://h/users"},
		{"leading slash on path", "http://h", "/users", "http://h/users"},
		{"trailing slash on base", "http://h/", "users", "http://h/users"},
		{"both slashes", "http://h/", "/users", "http://h/users"},
		{"trailing slash on path is dropped", "http://h", "users/", "http://h/users"},
		{"slash inside a query is kept", "http://h", "a?x=b/", "http://h/a?x=b/"},
		{"empty path", "http://h", "", "http://h"},
		{"empty path with trailing slash on base", "http://h/", "", "http://h"},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, joinServiceURL(tc.base, tc.path))
		})
	}
}

// TestHTTPService_JoinsAddressAndPathWithOneSlash tests that a path with or without a leading slash reaches
// the server as the same request. The old code built url + "/" + path, so "/users" went out as "//users", and
// it trimmed a trailing slash inside the query ("a?x=b/" went out as "a?x=b").
func TestHTTPService_JoinsAddressAndPathWithOneSlash(t *testing.T) {
	type seen struct{ path, x string }

	uris := make(chan seen, 3)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris <- seen{r.URL.Path, r.URL.Query().Get("x")}

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	svc := NewHTTPService(srv.URL, testLogger(), nil)

	for _, path := range []string{"/users", "users", "a?x=b/"} {
		resp, err := svc.Get(t.Context(), path, nil)
		require.NoError(t, err)

		resp.Body.Close()
	}

	close(uris)

	var got []seen

	for u := range uris {
		got = append(got, u)
	}

	// The client re-encodes the query, so the slash reaches the server as %2F; compare the decoded value.
	assert.Equal(t, []seen{{"/users", ""}, {"/users", ""}, {"/a", "b/"}}, got)
}
