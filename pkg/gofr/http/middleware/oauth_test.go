package middleware

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"gofr.dev/pkg/gofr/service"
)

func TestOAuthProvider_extractAuthHeader(t *testing.T) {
	regex := regexp.MustCompile(jwtRegexPattern)

	validHeader := `Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.` +
		`eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIiwiYWRtaW4iOnRydWUsImlhdCI6MTUxNjIzOTAyMn0.` +
		`KMUFsIDTnFmyG3nMiGM6H9FNFUROf3wh7SmqJp-QV30`

	testCases := []struct {
		publicKeyFunc func(token *jwt.Token) (any, error) // public key matching, not matching
		options       []jwt.ParserOption
		header        string // missing, malformed, valid
		response      any
		err           ErrorHTTP
	}{
		{
			err: ErrorMissingAuthHeader{key: headerAuthorization},
		},
		{
			header: "Bearer some-value",
			err:    ErrorInvalidAuthorizationHeaderFormat{key: headerAuthorization, errMessage: "jwt expected"},
		},
		{
			header: "Bearer a.b.c",
			err:    ErrorInvalidAuthorizationHeaderFormat{key: headerAuthorization, errMessage: "token is malformed"},
		},
		{
			publicKeyFunc: notFoundPublicKeyFunc(),
			header:        validHeader,
			err:           ErrorInvalidAuthorizationHeader{key: headerAuthorization},
		},
		{
			publicKeyFunc: emptyProviderPublicKeyFunc(),
			header:        validHeader,
			err:           ErrorInvalidConfiguration{message: "jwks configuration issue"},
		},
		{
			publicKeyFunc: validPublicKeyFunc(),
			header:        validHeader,
			response:      jwt.MapClaims{"admin": true, "iat": 1.516239022e+09, "name": "John Doe", "sub": "1234567890"},
		},
		{
			publicKeyFunc: validPublicKeyFunc(),
			header:        validHeader,
			options:       []jwt.ParserOption{jwt.WithExpirationRequired()},
			err:           ErrorInvalidAuthorizationHeader{key: headerAuthorization},
		},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			req.Header.Set(headerAuthorization, tc.header)
			provider := &OAuthProvider{
				publicKeyFunc: tc.publicKeyFunc,
				options:       tc.options,
				regex:         regex,
			}
			response, err := provider.ExtractAuthHeader(req)
			assert.Equal(t, tc.response, response)
			assert.Equal(t, tc.err, err)
		})
	}
}

func Test_NewOAuthProvider(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	testCases := []struct {
		jwks            JWKSProvider
		interval        time.Duration
		options         []jwt.ParserOption
		expectedOptions int
		err             error
	}{
		{err: errEmptyProvider},
		{interval: 10 * time.Second, err: errEmptyProvider},
		{jwks: service.NewMockHTTP(ctrl), interval: 0 * time.Second, err: errInvalidInterval},
		{jwks: service.NewMockHTTP(ctrl), interval: -2 * time.Second, err: errInvalidInterval},
		{jwks: service.NewMockHTTP(ctrl), interval: 10, err: errInvalidInterval},
		{jwks: service.NewMockHTTP(ctrl), interval: 10 * time.Second, expectedOptions: 1},
	}

	for i, testCase := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			config := OauthConfigs{
				Provider:        testCase.jwks,
				RefreshInterval: testCase.interval,
				Path:            "/.well-known/jwks.json", // Set a default path
			}

			// Set up mock expectations for successful cases
			if testCase.err == nil && testCase.jwks != nil {
				mockHTTP := testCase.jwks.(*service.MockHTTP)
				mockHTTP.EXPECT().GetWithHeaders(gomock.Any(), "/.well-known/jwks.json", nil, nil).
					Return(&http.Response{
						StatusCode: http.StatusOK,
						Body:       http.NoBody,
					}, nil).AnyTimes()
			}

			response, err := NewOAuthProvider(config, testCase.options...)
			assert.Equal(t, testCase.err, err)

			if testCase.err != nil {
				return
			}

			oAuthProvider, ok := response.(*OAuthProvider)

			require.True(t, ok)
			assert.NotNil(t, oAuthProvider.publicKeyFunc)
			assert.Len(t, oAuthProvider.options, testCase.expectedOptions)
		})
	}
}

func TestOAuthProvider_getAuthMethod(t *testing.T) {
	assert.Equal(t, JWTClaim, (&OAuthProvider{}).GetAuthMethod())
}

func TestJSONWebKey_rsaPublicKey(t *testing.T) {
	testCases := []struct {
		modulus        string
		publicExponent string
		response       *rsa.PublicKey
		err            error
	}{
		{err: errEmptyModulus},
		{modulus: `AQAB`, err: errEmptyPublicExponent},
		{modulus: `jw=`, publicExponent: `lorem-ipsum`, err: base64.CorruptInputError(2)},
		{modulus: `AQAB`, publicExponent: `jw====`, err: base64.CorruptInputError(2)},
		{modulus: `AQAB`, publicExponent: `AQAB`, response: &rsa.PublicKey{N: big.NewInt(65537), E: 65537}},
	}

	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			key := &JSONWebKey{Modulus: tc.modulus, PublicExponent: tc.publicExponent}
			response, err := key.rsaPublicKey()
			assert.Equal(t, tc.response, response)
			assert.Equal(t, tc.err, err)
		})
	}
}

func Test_publicKeyFromJWKS(t *testing.T) {
	validJWKS := JWKS{Keys: []JSONWebKey{
		{ID: "id-1", Modulus: `AQAB`, PublicExponent: `AQAB`},
		{ID: "id-2", Modulus: `AQAB`, PublicExponent: `AQAB`},
	}}
	emptyJWKS := JWKS{}
	partialValidJWKS := JWKS{Keys: []JSONWebKey{
		{ID: "id-1", Modulus: `AQAB`, PublicExponent: `AQAB`},
		{ID: "id-2", Modulus: `AQAB`, PublicExponent: `AQAB`},
		{ID: "id-2", Modulus: ``, PublicExponent: `AQAB`},
	}}
	response := map[string]*rsa.PublicKey{
		"id-1": {N: big.NewInt(65537), E: 65537},
		"id-2": {N: big.NewInt(65537), E: 65537},
	}

	testCases := []struct {
		jwks     JWKS
		response map[string]*rsa.PublicKey
	}{
		{jwks: emptyJWKS},
		{jwks: validJWKS, response: response},
		{jwks: partialValidJWKS, response: response},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			result := publicKeyFromJWKS(tc.jwks)
			assert.Equal(t, tc.response, result)
		})
	}
}

func TestJWKNotFound_Error(t *testing.T) {
	assert.Equal(t, "JWKS Not Found", JWKNotFound{}.Error())
}

func TestPublicKeys_Get(t *testing.T) {
	keySet := map[string]*rsa.PublicKey{
		"id-1": {N: nil, E: 0},
		"id-2": {N: nil, E: 1},
		"id-3": {N: nil, E: 2},
	}

	testCases := []struct {
		keys     map[string]*rsa.PublicKey
		keyID    string
		response *rsa.PublicKey
	}{
		{keys: keySet, keyID: "id-1", response: &rsa.PublicKey{E: 0}},
		{keys: keySet, keyID: "id-2", response: &rsa.PublicKey{E: 1}},
		{keyID: "id-1"},
		{keys: keySet, keyID: "id-0"},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			publicKeys := PublicKeys{keys: tc.keys}
			response := publicKeys.Get(tc.keyID)
			assert.Equal(t, tc.response, response)
		})
	}
}

func Test_getPublicKeys(t *testing.T) {
	testCases := []struct {
		path           string
		responseLength int
		err            error // sentinel expected error, checked with ErrorIs
		errAs          any   // pointer-to-typed-error target, checked with ErrorAs
	}{
		{path: "/empty-body", err: errEmptyResponseBody},
		{path: "/dns-error", errAs: new(*net.DNSError)},
		{path: "/wrong-path", err: errInvalidURL},
		{path: "/.well-known/unparseable-json", errAs: new(*json.SyntaxError)},
		{path: "/.well-known/format-error", errAs: new(*json.UnmarshalTypeError)},
		{path: "/empty-list"},
		{path: "", responseLength: 2},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			response, err := getPublicKeys(t.Context(), MockJWKSProvider{}, tc.path)
			assert.Len(t, response.Keys, tc.responseLength)

			switch {
			case tc.errAs != nil:
				require.ErrorAs(t, err, tc.errAs)
			case tc.err != nil:
				require.ErrorIs(t, err, tc.err)
			default:
				require.NoError(t, err)
			}
		})
	}
}

type failingBody struct {
	closed bool
}

func (*failingBody) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}

func (b *failingBody) Close() error {
	b.closed = true
	return nil
}

type failingJWKSProvider struct {
	statusCode int
	body       *failingBody
}

func (p failingJWKSProvider) GetWithHeaders(_ context.Context, _ string, _ map[string]any,
	_ map[string]string) (*http.Response, error) {
	return &http.Response{StatusCode: p.statusCode, Body: p.body}, nil
}

func Test_getPublicKeys_ClosesBodyOnReadError(t *testing.T) {
	body := &failingBody{}

	_, err := getPublicKeys(t.Context(), failingJWKSProvider{statusCode: http.StatusOK, body: body}, "/jwks")

	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.True(t, body.closed, "the response body must be closed when reading it fails")
}

func Test_getPublicKeys_ClosesBodyOnNonOKStatus(t *testing.T) {
	body := &failingBody{}

	_, err := getPublicKeys(t.Context(), failingJWKSProvider{
		statusCode: http.StatusInternalServerError,
		body:       body,
	}, "/jwks")

	require.ErrorIs(t, err, errInvalidURL)
	assert.True(t, body.closed, "the response body must be closed when status is not 200 OK")
}

// Test_getPublicKeys_ReusesConnection pins that getPublicKeys drains the body so the keep-alive
// connection is reused across refreshes, on the success path and on the non-200 path. Without the
// drain, net/http abandons the connection on Close and opens a new one for every fetch.
func Test_getPublicKeys_ReusesConnection(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var conns int32

			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"keys":[]}`))
			}))
			srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					atomic.AddInt32(&conns, 1)
				}
			}

			srv.Start()
			defer srv.Close()

			transport := &http.Transport{MaxIdleConns: 10, MaxIdleConnsPerHost: 10}
			defer transport.CloseIdleConnections()

			client := &http.Client{Transport: transport}
			provider := reusableJWKSProvider{client: client, url: srv.URL}

			const fetches = 10
			for range fetches {
				_, _ = getPublicKeys(t.Context(), provider, "/jwks")
			}

			assert.LessOrEqualf(t, atomic.LoadInt32(&conns), int32(2),
				"status %d: %d fetches opened %d connections; the body must be drained so the connection is reused",
				status, fetches, atomic.LoadInt32(&conns))
		})
	}
}

// reusableJWKSProvider is a real-client provider, like gofr's httpService: the response Body is a
// real net/http body over a real keep-alive connection.
type reusableJWKSProvider struct {
	client *http.Client
	url    string
}

func (p reusableJWKSProvider) GetWithHeaders(ctx context.Context, path string, _ map[string]any,
	_ map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url+path, http.NoBody)
	if err != nil {
		return nil, err
	}

	return p.client.Do(req)
}

func TestPublicKeys_updateKeys(t *testing.T) {
	testCases := []struct {
		keys          map[string]*rsa.PublicKey
		path          string
		updatedLength int
	}{
		{keys: nil, path: "/empty-response"},
		{keys: nil, path: "/empty-list", updatedLength: 0},
		{keys: nil, path: "", updatedLength: 2},
		{keys: map[string]*rsa.PublicKey{"11": {}}, path: "/empty-response", updatedLength: 1},
		{keys: map[string]*rsa.PublicKey{"11": {}}, path: "/empty-list", updatedLength: 1},
		{keys: map[string]*rsa.PublicKey{"11": {}}, path: "", updatedLength: 2},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			config := OauthConfigs{Provider: MockJWKSProvider{}, Path: tc.path}
			publicKeys := PublicKeys{keys: tc.keys}
			publicKeys.updateKeys(config)
			assert.Len(t, publicKeys.keys, tc.updatedLength)
		})
	}
}

// staticJWKSProvider answers every fetch with the same body.
type staticJWKSProvider struct {
	body string
}

func (s staticJWKSProvider) GetWithHeaders(_ context.Context, _ string, _ map[string]any,
	_ map[string]string) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewBufferString(s.body))}, nil
}

func TestUpdateKeys_InvalidJSONIsLogged(t *testing.T) {
	logger := &errorfRecorder{}
	previous := map[string]*rsa.PublicKey{"11": {}}
	publicKeys := PublicKeys{keys: previous}

	publicKeys.updateKeys(OauthConfigs{Provider: staticJWKSProvider{body: "not json"}, Path: "jwks", Logger: logger})

	logs := logger.entries()
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "keeping the previous keys")
	assert.Equal(t, previous, publicKeys.keys)
}

func TestUpdateKeys_EmptyKeySetIsLogged(t *testing.T) {
	logger := &errorfRecorder{}
	previous := map[string]*rsa.PublicKey{"11": {}}
	publicKeys := PublicKeys{keys: previous}

	publicKeys.updateKeys(OauthConfigs{Provider: staticJWKSProvider{body: `{"keys":[]}`}, Path: "jwks", Logger: logger})

	logs := logger.entries()
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "no usable key")
	assert.Contains(t, logs[0], "keeping the previous keys")
	assert.Equal(t, previous, publicKeys.keys)
}

func TestUpdateKeys_LogOmitsQuery(t *testing.T) {
	logger := &errorfRecorder{}
	publicKeys := PublicKeys{}

	publicKeys.updateKeys(OauthConfigs{Provider: staticJWKSProvider{body: "not json"}, Path: "jwks?token=s3cret", Logger: logger})

	logs := logger.entries()
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "jwks")
	assert.NotContains(t, logs[0], "s3cret")
}

func TestUpdateKeys_ValidKeySetIsNotLogged(t *testing.T) {
	logger := &errorfRecorder{}
	publicKeys := PublicKeys{}

	publicKeys.updateKeys(OauthConfigs{Provider: MockJWKSProvider{}, Path: "", Logger: logger})

	assert.Empty(t, logger.entries())
	assert.Len(t, publicKeys.keys, 2)
}

func TestNewOAuth_NonPositiveRefreshInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		provider := NewOAuth(OauthConfigs{Provider: MockJWKSProvider{}, RefreshInterval: interval})

		require.Eventually(t, func() bool { return provider.Get("111") != nil }, time.Second, 10*time.Millisecond,
			"keys not loaded for interval %v", interval)
	}
}

func Test_getPublicKeyFunc(t *testing.T) {
	testCases := []struct {
		provider PublicKeyProvider
		response any
		err      error
		funcErr  error
		token    *jwt.Token
	}{
		{err: errEmptyProvider},
		{provider: validPublicKeyProvider{}, response: &rsa.PublicKey{N: big.NewInt(65537), E: 65537}, token: &jwt.Token{}},
		{
			provider: emptyPublicKeyProvider{},
			response: nil,
			funcErr:  JWKNotFound{},
			token:    &jwt.Token{Header: map[string]any{"kid": "test-key-id"}},
		},
	}
	for i, tc := range testCases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			function, err := getPublicKeyFunc(tc.provider)
			assert.Equal(t, tc.err, err)

			if function == nil {
				return
			}

			response, err := function(tc.token)
			assert.Equal(t, tc.response, response)

			if tc.funcErr != nil {
				assert.Equal(t, tc.funcErr, err)
			} else {
				assert.Equal(t, tc.err, err)
			}
		})
	}
}

func notFoundPublicKeyFunc() func(token *jwt.Token) (any, error) {
	return func(_ *jwt.Token) (any, error) {
		return nil, JWKNotFound{}
	}
}

func validPublicKeyFunc() func(token *jwt.Token) (any, error) {
	return func(_ *jwt.Token) (any, error) {
		return []byte("a-string-secret-at-least-256-bits-long"), nil
	}
}

func emptyProviderPublicKeyFunc() func(token *jwt.Token) (any, error) {
	return func(_ *jwt.Token) (any, error) {
		return nil, errEmptyProvider
	}
}

type validPublicKeyProvider struct {
}

func (validPublicKeyProvider) Get(_ string) *rsa.PublicKey {
	return &rsa.PublicKey{N: big.NewInt(65537), E: 65537}
}

type emptyPublicKeyProvider struct{}

func (emptyPublicKeyProvider) Get(_ string) *rsa.PublicKey {
	return nil
}

func Test_PublicKeys_Get_MissingOrEmptyKid(t *testing.T) {
	singleKey := &rsa.PublicKey{N: big.NewInt(65537), E: 65537}
	anotherKey := &rsa.PublicKey{N: big.NewInt(12345), E: 3}

	tests := []struct {
		desc     string
		keys     map[string]*rsa.PublicKey
		kid      string
		expected *rsa.PublicKey
	}{
		{
			desc:     "single key in JWKS with empty ID matches empty kid",
			keys:     map[string]*rsa.PublicKey{"": singleKey},
			kid:      "",
			expected: singleKey,
		},
		{
			desc:     "single key in JWKS with named ID fallback for missing kid in token",
			keys:     map[string]*rsa.PublicKey{"key-1": singleKey},
			kid:      "",
			expected: singleKey,
		},
		{
			desc:     "multiple keys in JWKS does not match empty kid",
			keys:     map[string]*rsa.PublicKey{"key-1": singleKey, "key-2": anotherKey},
			kid:      "",
			expected: nil,
		},
		{
			desc:     "explicit kid lookup matches corresponding key",
			keys:     map[string]*rsa.PublicKey{"key-1": singleKey, "key-2": anotherKey},
			kid:      "key-2",
			expected: anotherKey,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			p := &PublicKeys{keys: tc.keys}
			res := p.Get(tc.kid)
			assert.Equal(t, tc.expected, res)
		})
	}
}

type MockJWKSProvider struct {
}

func (MockJWKSProvider) GetWithHeaders(_ context.Context, path string, _ map[string]any,
	_ map[string]string) (*http.Response, error) {
	keys := []JSONWebKey{{ID: "111", Type: "RSA", Modulus: "someBase64UrlEncodedModulus", PublicExponent: "AQAB"},
		{ID: "212", Type: "RSA", Modulus: "AnotherModulus", PublicExponent: "AQAB"}}

	switch path {
	case "":
		jwks := JWKS{
			Keys: keys,
		}
		jwksJSON, _ := json.Marshal(jwks)

		return &http.Response{
			Body:       io.NopCloser(bytes.NewBuffer(jwksJSON)),
			StatusCode: http.StatusOK,
		}, nil
	case "/empty-list":
		jwks := JWKS{}
		jwksJSON, _ := json.Marshal(jwks)

		return &http.Response{
			Body:       io.NopCloser(bytes.NewBuffer(jwksJSON)),
			StatusCode: http.StatusOK,
		}, nil

	case "/.well-known/format-error":
		jwksJSON, _ := json.Marshal(keys)

		return &http.Response{
			Body:       io.NopCloser(bytes.NewBuffer(jwksJSON)),
			StatusCode: http.StatusOK,
		}, nil
	case "/.well-known/unparseable-json":
		return &http.Response{
			Body:       io.NopCloser(bytes.NewBufferString(`{ "key": "value", invalid }`)),
			StatusCode: http.StatusOK,
		}, nil
	case "/wrong-path":
		return &http.Response{StatusCode: http.StatusNotFound}, nil
	case "/dns-error":
		return nil, &net.DNSError{}
	default:
		return &http.Response{StatusCode: http.StatusOK}, nil
	}
}

// A token without a kid header is verified with the only key of a JWKS, whether that key has a kid or not.
func TestOAuth_TokenWithoutKid(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	jwk := func(kid string) JSONWebKey {
		return JSONWebKey{
			ID:             kid,
			Type:           "RSA",
			Modulus:        base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			PublicExponent: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}
	}

	signTokenWithKid := func(kid any) string {
		tkn := jwt.NewWithClaims(jwt.SigningMethodRS256,
			jwt.MapClaims{"sub": "user", "exp": time.Now().Add(time.Hour).Unix()})
		if kid != nil {
			tkn.Header["kid"] = kid
		}

		str, sErr := tkn.SignedString(key)
		require.NoError(t, sErr)

		return str
	}

	tests := []struct {
		desc    string
		token   string
		jwks    []JSONWebKey
		expCode int
	}{
		{
			desc:    "single key without kid",
			token:   signTokenWithKid(nil),
			jwks:    []JSONWebKey{jwk("")},
			expCode: http.StatusOK,
		},
		{
			desc:    "single key with kid",
			token:   signTokenWithKid(nil),
			jwks:    []JSONWebKey{jwk("k1")},
			expCode: http.StatusOK,
		},
		{
			desc:    "two keys with kids",
			token:   signTokenWithKid(nil),
			jwks:    []JSONWebKey{jwk("k1"), jwk("k2")},
			expCode: http.StatusUnauthorized,
		},
		{
			desc:    "non-string integer kid matches string key",
			token:   signTokenWithKid(123),
			jwks:    []JSONWebKey{jwk("123"), jwk("other")},
			expCode: http.StatusOK,
		},
		{
			desc:    "array kid fails against single-key JWKS",
			token:   signTokenWithKid([]string{"k1"}),
			jwks:    []JSONWebKey{jwk("k1")},
			expCode: http.StatusUnauthorized,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			provider := &PublicKeys{keys: publicKeyFromJWKS(JWKS{Keys: tc.jwks})}
			handler := OAuth(provider)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			req.Header.Set("Authorization", "Bearer "+tc.token)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			assert.Equal(t, tc.expCode, rec.Code)
		})
	}
}
