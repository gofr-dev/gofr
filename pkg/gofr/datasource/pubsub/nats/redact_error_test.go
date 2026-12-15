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

func Test_redactServerError_NoCredentialsUnchanged(t *testing.T) {
	err := errNoCredentials

	assert.Equal(t, err.Error(), redactServerError(err, "nats://localhost:4222"))
}
