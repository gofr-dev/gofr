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
	}{
		{"unescaped slash in password", "nats://app:p/ss@nats:4222", []string{"p/ss", ":p"}},
		{"bad percent escape", "nats://a:p%zz@h:4222", []string{"p%zz", "%zz"}},
		{"password in list", "nats://ok:4222, nats://a:p%zz@h:4222", []string{"p%zz", "%zz"}},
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

			assert.Contains(t, got, "REDACTED")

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
