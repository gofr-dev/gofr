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

func Test_redactAddressesError_NoCredentialsUnchanged(t *testing.T) {
	err := errNoCredentials

	assert.Equal(t, err.Error(), redactAddressesError(err, []string{"http://localhost:9200"}))
}
