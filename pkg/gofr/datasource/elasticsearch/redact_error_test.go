package elasticsearch

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Without the error redaction, the url.Parse error is returned verbatim and quotes the whole raw URL, password included.
func Test_redactAddressesError(t *testing.T) {
	tests := []struct {
		desc      string
		addresses []string
		leaks     []string
		visible   string
	}{
		{"unescaped slash in password", []string{"http://app:pa/ss@es:9200"}, []string{"pa/ss", ":pa"}, "app:REDACTED"},
		{"bad percent escape", []string{"http://app:pa%zz@h:9200"}, []string{"pa%zz", "%zz"}, "app:REDACTED"},
		{"unescaped hash in password", []string{"http://app:pa#ss@h:9200"}, []string{"pa#ss", ":pa"}, "app:REDACTED"},
		{
			"password in list", []string{"http://ok:9200", "http://a:pa%zz@h:9200"},
			[]string{"pa%zz", "%zz"}, "a:REDACTED",
		},
		{
			"several unparsable URLs", []string{"http://a:pa/ss@h1:9200", "http://b:pa#ss@h2:9200"},
			[]string{"pa/ss", "pa#ss", ":pa"}, "b:REDACTED",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var perr error

			for _, a := range tc.addresses {
				if _, err := url.Parse(a); err != nil {
					perr = err
				}
			}

			require.Error(t, perr)

			got := redactAddressesError(fmt.Errorf("elasticsearch: %w", perr), tc.addresses)

			assert.Contains(t, got, tc.visible)

			for _, leak := range tc.leaks {
				assert.NotContains(t, got, leak)
			}
		})
	}
}

var errNoCredentials = errors.New("no credentials in this error")
var errDial = errors.New("dial failed")

// assertNoFragment fails when any run of two or more characters of secret is in got.
func assertNoFragment(t *testing.T, got, secret string) {
	t.Helper()

	for i := 0; i+2 <= len(secret); i++ {
		for j := i + 2; j <= len(secret); j++ {
			assert.NotContains(t, got, secret[i:j])
		}
	}
}

// A '/', '?', '#' or '@' in the password ends the userinfo early; url.Parse may still succeed with the rest of the
// password in the host, path, query or fragment.
func Test_redactAddresses_CutShortPassword(t *testing.T) {
	for _, pw := range []string{"pa@s/s", "12?ss", "12#ss", "12/ss", "pa/ss", "pa%zz"} {
		t.Run(pw, func(t *testing.T) {
			got := redactAddresses([]string{"http://ok:9200/idx", "http://app:" + pw + "@es:9200"})

			assert.Equal(t, []string{"http://ok:9200/idx", "http://app:REDACTED@es:9200"}, got)
			assertNoFragment(t, strings.Join(got, " "), pw)
		})
	}
}

func Test_redactAddresses_NoCredentialsWithPathUnchanged(t *testing.T) {
	in := []string{"http://localhost:9200/idx", "https://es:9200/a/b"}

	assert.Equal(t, in, redactAddresses(in))
}

// The client echoes what it read as the host (the first part of a cut-short password) in its own errors.
func Test_redactAddressesError_CutShortPassword(t *testing.T) {
	for _, pw := range []string{"pa@s/s", "12?ss", "12#ss", "12/ss"} {
		t.Run(pw, func(t *testing.T) {
			addr := "http://app:" + pw + "@es:9200"

			u, err := url.Parse(addr)
			require.NoError(t, err)

			got := redactAddressesError(fmt.Errorf("%w: %s (host %s)", errDial, addr, u.Host), []string{"http://ok:9200", addr})

			assert.Contains(t, got, "app:REDACTED")
			assertNoFragment(t, got, pw)
		})
	}
}

func Test_redactAddressesError_NoCredentialsUnchanged(t *testing.T) {
	err := errNoCredentials

	assert.Equal(t, err.Error(), redactAddressesError(err, []string{"http://localhost:9200"}))
}
