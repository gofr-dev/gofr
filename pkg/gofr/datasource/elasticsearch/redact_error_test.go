package elasticsearch

import (
	"errors"
	"fmt"
	"net/url"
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
	}{
		{"unescaped slash in password", []string{"http://app:p/ss@es:9200"}, []string{"p/ss", ":p"}},
		{"bad percent escape", []string{"http://a:p%zz@h:9200"}, []string{"p%zz", "%zz"}},
		{"password in list", []string{"http://ok:9200", "http://a:p%zz@h:9200"}, []string{"p%zz", "%zz"}},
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

			assert.Contains(t, got, "REDACTED")

			for _, leak := range tc.leaks {
				assert.NotContains(t, got, leak)
			}
		})
	}
}

var errNoCredentials = errors.New("no credentials in this error")

func Test_redactAddressesError_NoCredentialsUnchanged(t *testing.T) {
	err := errNoCredentials

	assert.Equal(t, err.Error(), redactAddressesError(err, []string{"http://localhost:9200"}))
}
