package nats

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
func Test_redactServerError(t *testing.T) {
	tests := []struct {
		desc    string
		servers string
		leaks   []string
		visible string
	}{
		{"unescaped slash in password", "nats://app:pa/ss@nats:4222", []string{"pa/ss", ":pa"}, "app:REDACTED"},
		{"bad percent escape", "nats://app:pa%zz@h:4222", []string{"pa%zz", "%zz"}, "app:REDACTED"},
		{"unescaped hash in password", "nats://app:pa#ss@h:4222", []string{"pa#ss", ":pa"}, "app:REDACTED"},
		{"password in list", "nats://ok:4222, nats://a:pa%zz@h:4222", []string{"pa%zz", "%zz"}, "a:REDACTED"},
		{
			"several unparsable URLs", "nats://a:pa/ss@h1:4222, nats://b:pa#ss@h2:4222",
			[]string{"pa/ss", "pa#ss", ":pa"}, "b:REDACTED",
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var perr error

			for _, s := range strings.Split(tc.servers, ",") {
				if _, err := url.Parse(strings.TrimSpace(s)); err != nil {
					perr = err
				}
			}

			require.Error(t, perr)

			got := redactServerError(fmt.Errorf("nats: %w", perr), tc.servers)

			assert.Contains(t, got, tc.visible)

			for _, leak := range tc.leaks {
				assert.NotContains(t, got, leak)
			}
		})
	}
}

var errNoCredentials = errors.New("no credentials in this error")
var errDial = errors.New("dial failed")

func Test_redactServerError_NoCredentialsUnchanged(t *testing.T) {
	err := errNoCredentials

	assert.Equal(t, err.Error(), redactServerError(err, "nats://localhost:4222"))
}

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
func Test_redactServerURL_CutShortPassword(t *testing.T) {
	for _, pw := range []string{"pa@s/s", "12?ss", "12#ss", "12/ss", "pa/ss", "pa%zz"} {
		t.Run(pw, func(t *testing.T) {
			got := redactServerURL("nats://app:" + pw + "@nats:4222")

			assert.Equal(t, "nats://app:REDACTED@nats:4222", got)
			assertNoFragment(t, got, pw)

			list := redactServerURL("nats://ok:4223/jobs, nats://app:" + pw + "@nats:4222")

			assert.Equal(t, "nats://ok:4223/jobs,nats://app:REDACTED@nats:4222", list)
			assertNoFragment(t, list, pw)
		})
	}
}

func Test_redactServerURL_NoCredentialsWithPathUnchanged(t *testing.T) {
	assert.Equal(t, "nats://localhost:4222/jobs", redactServerURL("nats://localhost:4222/jobs"))
	assert.Equal(t, "nats://n1:4222/a,nats://n2:4222/b", redactServerURL("nats://n1:4222/a,nats://n2:4222/b"))
}

// The library echoes what it read as the host (the first part of a cut-short password) in its own errors.
func Test_redactServerError_CutShortPassword(t *testing.T) {
	for _, pw := range []string{"pa@s/s", "12?ss", "12#ss", "12/ss"} {
		t.Run(pw, func(t *testing.T) {
			server := "nats://ok:4222, nats://app:" + pw + "@nats:4222"
			entry := strings.TrimSpace(strings.Split(server, ",")[1])

			u, err := url.Parse(entry)
			require.NoError(t, err)

			got := redactServerError(fmt.Errorf("%w: %s (host %s)", errDial, entry, u.Host), server)

			assert.Contains(t, got, "app:REDACTED")
			assertNoFragment(t, got, pw)
		})
	}
}
