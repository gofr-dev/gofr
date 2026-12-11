package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// countHeader returns how many keys of h match name regardless of letter case.
func countHeader(h map[string]string, name string) int {
	n := 0

	for k := range h {
		if strings.EqualFold(k, name) {
			n++
		}
	}

	return n
}

func newTestFileTokenDecorator(t *testing.T) *fileTokenDecorator {
	t.Helper()

	cfg, err := NewFileTokenAuthConfig(WithTokenFilePath(writeTokenFile(t, "tok")), WithRefreshInterval(time.Hour))
	require.NoError(t, err)

	t.Cleanup(func() { _ = cfg.Close() })

	return &fileTokenDecorator{source: cfg}
}

func newTestOAuthProvider() *oauthTokenProvider {
	return &oauthTokenProvider{tokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t", TokenType: "Bearer"})}
}

// TestAuthOptions_DetectExistingHeaderInAnyCase tests that an auth option sees a caller-supplied header
// whatever its letter case. The old code looked the key up by its exact canonical spelling
// (apikey_auth.go, basic_auth.go, oauth.go, file_token_auth.go), so "authorization" was missed, the
// option added its own key, and the winner at send time was left to Go's random map order.
func TestAuthOptions_DetectExistingHeaderInAnyCase(t *testing.T) {
	fileDecorator := newTestFileTokenDecorator(t)

	tests := []struct {
		desc    string
		headers map[string]string
		add     func(context.Context, map[string]string) (map[string]string, error)
	}{
		{"basic", map[string]string{"authorization": "Bearer x"},
			(&BasicAuthConfig{UserName: "u", Password: "p"}).addAuthorizationHeader},
		{"oauth", map[string]string{"AUTHORIZATION": "Bearer x"}, newTestOAuthProvider().addAuthorizationHeader},
		{"file token", map[string]string{"authorization": "Bearer x"},
			func(_ context.Context, h map[string]string) (map[string]string, error) {
				return fileDecorator.inject(h)
			}},
		{"api key", map[string]string{"x-api-key": "k"}, (&APIKeyConfig{APIKey: "key"}).addAuthorizationHeader},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			_, err := tc.add(t.Context(), tc.headers)

			var authErr AuthErr

			require.ErrorAs(t, err, &authErr)
		})
	}
}

// TestOAuthAndFileToken_EmptyHeaderVariantIsReplaced tests that an empty-valued header of another case does
// not ride along: the old code kept both keys, so the request carried an empty and a real Authorization.
func TestOAuthAndFileToken_EmptyHeaderVariantIsReplaced(t *testing.T) {
	fileDecorator := newTestFileTokenDecorator(t)

	tests := []struct {
		desc string
		add  func(map[string]string) (map[string]string, error)
	}{
		{"oauth", func(h map[string]string) (map[string]string, error) {
			return newTestOAuthProvider().addAuthorizationHeader(context.Background(), h)
		}},
		{"file token", fileDecorator.inject},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			got, err := tc.add(map[string]string{"authorization": ""})

			require.NoError(t, err)
			assert.Equal(t, 1, countHeader(got, AuthHeader))
			assert.Equal(t, "Bearer", strings.Fields(got[AuthHeader])[0])
		})
	}
}

// TestSetCustomHeader_OverridesCallHeaderInAnyCase tests that a default header replaces a call header of the
// same name in any case. The old maps.Copy kept both keys, so which value was sent depended on map order.
func TestSetCustomHeader_OverridesCallHeaderInAnyCase(t *testing.T) {
	call := map[string]string{"x-tenant": "call"}

	got := setCustomHeader(call, map[string]string{"X-Tenant": "def"})

	assert.Equal(t, 1, countHeader(got, "X-Tenant"))
	assert.Equal(t, "def", got["X-Tenant"])
	assert.Equal(t, map[string]string{"x-tenant": "call"}, call, "the caller's map must not change")
}
