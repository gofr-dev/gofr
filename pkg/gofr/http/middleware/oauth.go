package middleware

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"gofr.dev/pkg/gofr/logging"
)

var (
	errEmptyProvider       = errors.New("require non-empty provider")
	errInvalidInterval     = errors.New("invalid interval, require a value greater than 1 second")
	errEmptyModulus        = errors.New("modulus is empty")
	errEmptyPublicExponent = errors.New("public exponent is empty")
	errEmptyResponseBody   = errors.New("response body is empty")
	errInvalidURL          = errors.New("invalid URL")
)

const jwtRegexPattern = "^[A-Za-z0-9-_]+\\.[A-Za-z0-9-_]+\\.[A-Za-z0-9-_]+$"

// discardedBodyLimit bounds how much of an unread JWKS response body is drained before close, so a
// hostile body cannot force an unbounded read. A JWKS error body is small, so 4 KB is enough.
const discardedBodyLimit = 4 << 10

// PublicKeys stores a map of public keys identified by their key ID (kid).
type PublicKeys struct {
	mu   sync.RWMutex
	keys map[string]*rsa.PublicKey
}

// JWKNotFound is an error type indicating a missing JSON Web Key Set (JWKS).
type JWKNotFound struct {
}

func (JWKNotFound) Error() string {
	return "JWKS Not Found"
}

// Get retrieves a public key from the PublicKeys map by its key ID.
// If kid is empty and exactly one public key is available, that key is returned.
func (p *PublicKeys) Get(kid string) *rsa.PublicKey {
	p.mu.RLock()
	defer p.mu.RUnlock()

	trimmed := strings.TrimSpace(kid)
	if key, ok := p.keys[trimmed]; ok {
		return key
	}

	if trimmed == "" && len(p.keys) == 1 {
		for _, key := range p.keys {
			return key
		}
	}

	return nil
}

type JWKSProvider interface {
	GetWithHeaders(ctx context.Context, path string, queryParams map[string]any,
		headers map[string]string) (*http.Response, error)
}

// OauthConfigs holds configuration for OAuth middleware.
type OauthConfigs struct {
	Provider        JWKSProvider
	RefreshInterval time.Duration
	Path            string

	// Logger reports a JWKS response that cannot be parsed or holds no usable key. Optional: when
	// nil, those failures are logged to stderr by a GoFr logger. EnableOAuth sets it to the app logger.
	Logger jwksLogger
}

// jwksLogger is the logging contract NewOAuth needs; app.Logger() satisfies it.
type jwksLogger interface {
	Errorf(format string, args ...any)
}

// errorLogger returns the configured logger, falling back to a GoFr stderr logger so a bad
// JWKS is never silent.
func (c OauthConfigs) errorLogger() jwksLogger {
	if c.Logger == nil {
		return logging.NewLogger(logging.ERROR)
	}

	return c.Logger
}

// jwksPathForLog returns the JWKS path without its query string, which may hold secrets.
func jwksPathForLog(path string) string {
	path, _, _ = strings.Cut(path, "?")

	return path
}

// isJWKSContentError reports whether err means the response was received but its content is
// unusable. Fetch failures are already logged by the HTTP service client.
func isJWKSContentError(err error) bool {
	var syntaxErr *json.SyntaxError

	var typeErr *json.UnmarshalTypeError

	return errors.As(err, &syntaxErr) || errors.As(err, &typeErr) || errors.Is(err, errEmptyResponseBody)
}

// NewOAuth creates a PublicKeyProvider that periodically fetches and updates public keys from a JWKS endpoint.
// If config.RefreshInterval is not positive, the keys are fetched once and never refreshed.
func NewOAuth(config OauthConfigs) PublicKeyProvider {
	var publicKeys PublicKeys

	go func() {
		publicKeys.updateKeys(config)

		if config.RefreshInterval <= 0 {
			return
		}

		ticker := time.NewTicker(config.RefreshInterval)
		defer ticker.Stop()

		for range ticker.C {
			publicKeys.updateKeys(config)
		}
	}()

	return &publicKeys
}

// updateKeys updates keys using PublicKeyProvider.
func (p *PublicKeys) updateKeys(config OauthConfigs) {
	jwks, err := getPublicKeys(context.Background(), config.Provider, config.Path)
	if err != nil {
		if isJWKSContentError(err) {
			config.errorLogger().Errorf("cannot parse JWKS from %q: %v; keeping the previous keys",
				jwksPathForLog(config.Path), err)
		}

		return
	}

	keys := publicKeyFromJWKS(jwks)
	if len(keys) == 0 {
		config.errorLogger().Errorf("JWKS from %q has no usable key; keeping the previous keys",
			jwksPathForLog(config.Path))

		return
	}

	p.mu.Lock()
	p.keys = keys
	p.mu.Unlock()
}

// getPublicKeys fetches the public keys from JWKSProvider and returns JWKS.
func getPublicKeys(ctx context.Context, provider JWKSProvider, path string) (JWKS, error) {
	var keys JWKS

	resp, err := provider.GetWithHeaders(ctx, path, nil, nil)
	if err != nil || resp == nil {
		return keys, err
	}

	if resp.Body != nil {
		// Drain a bounded amount before closing so net/http can reuse the keep-alive connection:
		// it only reuses a connection whose body reached EOF, so a Close on an unread body
		// (for example the non-200 path) makes the transport abandon the connection instead.
		defer func() {
			_, _ = io.CopyN(io.Discard, resp.Body, discardedBodyLimit)
			_ = resp.Body.Close()
		}()
	}

	if resp.StatusCode != http.StatusOK {
		return keys, errInvalidURL
	}

	if resp.Body == nil {
		return keys, errEmptyResponseBody
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return keys, err
	}

	err = json.Unmarshal(body, &keys)

	return keys, err
}

// PublicKeyProvider defines an interface for retrieving a public key by its key ID.
type PublicKeyProvider interface {
	Get(kid string) *rsa.PublicKey
}

// OAuth is a middleware function that validates JWT access tokens using a provided PublicKeyProvider.
func OAuth(key PublicKeyProvider, options ...jwt.ParserOption) func(http.Handler) http.Handler {
	// error being ignored is not the right behavior, this function should be deprecated and use NewOAuthProvider() instead.
	function, _ := getPublicKeyFunc(key)
	provider := OAuthProvider{
		publicKeyFunc: function,
		options:       append(options, jwt.WithIssuedAt()),
		regex:         regexp.MustCompile(jwtRegexPattern),
	}

	return AuthMiddleware(&provider)
}

// JWKS represents a JSON Web Key Set.
type JWKS struct {
	Keys []JSONWebKey `json:"keys"`
}

// JSONWebKey represents a JSON Web Key.
type JSONWebKey struct {
	ID   string `json:"kid"`
	Type string `json:"kty"`

	Modulus         string `json:"n"`
	PublicExponent  string `json:"e"`
	PrivateExponent string `json:"d"`
}

// publicKeyFromJWKS creates a public key from a JWKS and returns it in string .
func publicKeyFromJWKS(jwks JWKS) map[string]*rsa.PublicKey {
	if len(jwks.Keys) == 0 {
		return nil
	}

	keys := make(map[string]*rsa.PublicKey)

	for _, jwk := range jwks.Keys {
		if key, err := jwk.rsaPublicKey(); err == nil {
			keys[jwk.ID] = key
		}
	}

	return keys
}

// rsaPublicKey returns the rsa.PublicKey value for JSONWebKey.
func (jwk *JSONWebKey) rsaPublicKey() (*rsa.PublicKey, error) {
	if jwk.Modulus == "" {
		return nil, errEmptyModulus
	}

	if jwk.PublicExponent == "" {
		return nil, errEmptyPublicExponent
	}

	n, err := base64.RawURLEncoding.DecodeString(jwk.Modulus)
	if err != nil {
		return nil, err
	}

	e, err := base64.RawURLEncoding.DecodeString(jwk.PublicExponent)
	if err != nil {
		return nil, err
	}

	nInt := new(big.Int).SetBytes(n)
	eInt := new(big.Int).SetBytes(e)

	rsaPublicKey := &rsa.PublicKey{
		N: nInt,
		E: int(eInt.Int64()),
	}

	return rsaPublicKey, nil
}

type OAuthProvider struct {
	publicKeyFunc func(token *jwt.Token) (any, error)
	// keyProvider PublicKeyProvider
	options []jwt.ParserOption
	regex   *regexp.Regexp
}

// NewOAuthProvider generates a OAuthProvider for the given OauthConfigs and jwt.ParserOption.
func NewOAuthProvider(config OauthConfigs, options ...jwt.ParserOption) (AuthProvider, error) {
	// Validate configuration before proceeding
	if config.Provider == nil {
		return nil, errEmptyProvider
	}

	if config.RefreshInterval <= time.Second {
		return nil, errInvalidInterval
	}

	function, err := getPublicKeyFunc(NewOAuth(config))
	if err != nil {
		return nil, err
	}

	return &OAuthProvider{
		publicKeyFunc: function,
		regex:         regexp.MustCompile(jwtRegexPattern),
		options:       append(options, jwt.WithIssuedAt()),
	}, nil
}

func (p *OAuthProvider) ExtractAuthHeader(r *http.Request) (any, ErrorHTTP) {
	header, err := getAuthHeaderFromRequest(r, headerAuthorization, "Bearer")
	if err != nil {
		return nil, err
	}

	if !p.regex.MatchString(header) {
		return nil, NewInvalidAuthorizationHeaderFormatError(headerAuthorization, "jwt expected")
	}

	token, parseErr := jwt.Parse(header, p.publicKeyFunc, p.options...)
	if parseErr != nil {
		if strings.Contains(parseErr.Error(), "token is malformed") {
			return nil, NewInvalidAuthorizationHeaderFormatError(headerAuthorization, "token is malformed")
		}

		if errors.Is(parseErr, errEmptyProvider) {
			return nil, NewInvalidConfigurationError("jwks configuration issue")
		}

		return nil, NewInvalidAuthorizationHeaderError(headerAuthorization)
	}

	// Verify if this typecasting is really required, it may be unnecessary
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, NewInvalidAuthorizationHeaderFormatError(headerAuthorization, jwt.ErrTokenInvalidClaims.Error())
	}

	return claims, nil
}

// GetAuthMethod returns JWTClaim authMethod.
func (*OAuthProvider) GetAuthMethod() AuthMethod {
	return JWTClaim
}

// getPublicKeyFunc returns keyFunc to be used in jwt.Parse().
// In case given PublicKeyProvider is nil, nil keyFunc is returned along with errEmptyProvider error.
func getPublicKeyFunc(provider PublicKeyProvider) (func(token *jwt.Token) (any, error), error) {
	if provider == nil {
		return nil, errEmptyProvider
	}

	return func(token *jwt.Token) (any, error) {
		var kid string
		if v := token.Header["kid"]; v != nil {
			kid = fmt.Sprint(v)
		}

		jwks := provider.Get(kid)

		if jwks == nil {
			return nil, JWKNotFound{}
		}

		return jwks, nil
	}, nil
}
