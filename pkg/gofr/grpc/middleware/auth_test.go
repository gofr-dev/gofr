package middleware

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"gofr.dev/pkg/gofr/container"
	auth "gofr.dev/pkg/gofr/http/middleware"
)

var errUnauthenticated = errors.New("unauthenticated")

type mockKeyProvider struct {
	key *rsa.PublicKey
}

func (m *mockKeyProvider) Get(kid string) *rsa.PublicKey {
	if kid == "valid-kid" {
		return m.key
	}

	return nil
}

func TestBasicAuthUnaryInterceptor(t *testing.T) {
	users := map[string]string{"user": "pass"}
	interceptor := BasicAuthUnaryInterceptor(BasicAuthProvider{Users: users})

	t.Run("No Metadata", func(t *testing.T) {
		ctx := context.Background()
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing metadata"), err)
	})

	t.Run("No Authorization Header", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing authorization header"), err)
	})

	t.Run("Invalid Format", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Bearer token"},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid authorization header format"), err)
	})

	t.Run("Invalid Base64", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic invalid-base64"},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid base64 credentials"), err)
	})

	t.Run("Invalid Credentials Format", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("user"))},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid credentials format"), err)
	})

	t.Run("Wrong Password", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("user:wrong"))},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid credentials"), err)
	})

	t.Run("Wrong User", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("wrong:pass"))},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid credentials"), err)
	})

	t.Run("Success", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("user:pass"))},
		})
		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			username := ctx.Value(auth.Username)
			assert.Equal(t, "user", username)

			return nil, nil
		})

		assert.NoError(t, err)
	})
}

func TestBasicAuthInterceptors_EmptyCredentials(t *testing.T) {
	tests := []struct {
		desc   string
		users  map[string]string
		header string
	}{
		// "Og==" is base64 of ":", an empty username and password.
		{desc: "empty username and password", users: map[string]string{"": ""}, header: "Basic Og=="},
		{desc: "empty stored password", users: map[string]string{"admin": ""},
			header: "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"))},
		// The stored password is set, so only the empty username check rejects ":pass".
		{desc: "empty username", users: map[string]string{"": "pass"},
			header: "Basic " + base64.StdEncoding.EncodeToString([]byte(":pass"))},
	}

	for _, tc := range tests {
		provider := BasicAuthProvider{Users: tc.users}
		unary := BasicAuthUnaryInterceptor(provider)
		stream := BasicAuthStreamInterceptor(provider)
		ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": []string{tc.header}})

		t.Run("unary "+tc.desc, func(t *testing.T) {
			var called bool

			_, err := unary(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
				called = true

				return nil, nil
			})

			assert.Equal(t, status.Error(codes.Unauthenticated, "invalid credentials"), err)
			assert.False(t, called)
		})

		t.Run("stream "+tc.desc, func(t *testing.T) {
			var called bool

			err := stream(nil, &mockServerStream{ctx: ctx}, &grpc.StreamServerInfo{}, func(_ any, _ grpc.ServerStream) error {
				called = true

				return nil
			})

			assert.Equal(t, status.Error(codes.Unauthenticated, "invalid credentials"), err)
			assert.False(t, called)
		})
	}
}

func TestBasicAuthUnaryInterceptor_Validator(t *testing.T) {
	t.Run("Custom Validation Function Success", func(t *testing.T) {
		validateFunc := func(username, password string) bool {
			return username == "custom" && password == "pass"
		}
		interceptor := BasicAuthUnaryInterceptor(BasicAuthProvider{ValidateFunc: validateFunc})
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("custom:pass"))},
		})

		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			username := ctx.Value(auth.Username)
			assert.Equal(t, "custom", username)

			return nil, nil
		})

		assert.NoError(t, err)
	})

	t.Run("Validator with Datasources Success", func(t *testing.T) {
		validateFunc := func(_ *container.Container, username, password string) bool {
			return username == "validator" && password == "pass"
		}
		interceptor := BasicAuthUnaryInterceptor(BasicAuthProvider{ValidateFuncWithDatasources: validateFunc})
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("validator:pass"))},
		})

		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			username := ctx.Value(auth.Username)
			assert.Equal(t, "validator", username)

			return nil, nil
		})

		assert.NoError(t, err)
	})
}

func TestAPIKeyAuthUnaryInterceptor(t *testing.T) {
	keys := []string{"valid-key"}
	interceptor := APIKeyAuthUnaryInterceptor(APIKeyAuthProvider{APIKeys: keys})

	t.Run("No Metadata", func(t *testing.T) {
		ctx := context.Background()
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing metadata"), err)
	})

	t.Run("No API Key Header", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing x-api-key header"), err)
	})

	t.Run("Invalid Key", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"x-api-key": []string{"invalid-key"},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid api key"), err)
	})

	t.Run("Success", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"x-api-key": []string{"valid-key"},
		})
		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			apiKey := ctx.Value(auth.APIKey)
			assert.Equal(t, "valid-key", apiKey)

			return nil, nil
		})

		assert.NoError(t, err)
	})
}

func TestAPIKeyAuthUnaryInterceptor_Validator(t *testing.T) {
	t.Run("Custom Validation Function Success", func(t *testing.T) {
		validateFunc := func(apiKey string) bool {
			return apiKey == "custom-key"
		}
		interceptor := APIKeyAuthUnaryInterceptor(APIKeyAuthProvider{ValidateFunc: validateFunc})
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"x-api-key": []string{"custom-key"},
		})

		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			apiKey := ctx.Value(auth.APIKey)
			assert.Equal(t, "custom-key", apiKey)

			return nil, nil
		})

		assert.NoError(t, err)
	})

	t.Run("Validator with Datasources Success", func(t *testing.T) {
		validateFunc := func(_ *container.Container, apiKey string) bool {
			return apiKey == "validator-key"
		}
		interceptor := APIKeyAuthUnaryInterceptor(APIKeyAuthProvider{ValidateFuncWithDatasources: validateFunc})
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"x-api-key": []string{"validator-key"},
		})

		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			apiKey := ctx.Value(auth.APIKey)
			assert.Equal(t, "validator-key", apiKey)

			return nil, nil
		})

		assert.NoError(t, err)
	})
}

func TestOAuthUnaryInterceptor(t *testing.T) {
	// Generate RSA key
	privateKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	publicKey := &privateKey.PublicKey

	provider := &mockKeyProvider{key: publicKey}
	interceptor := OAuthUnaryInterceptor(provider)

	// Create valid token
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"sub": "user",
	})
	token.Header["kid"] = "valid-kid"
	validToken, _ := token.SignedString(privateKey)

	t.Run("No Metadata", func(t *testing.T) {
		ctx := context.Background()
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing metadata"), err)
	})

	t.Run("No Authorization Header", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "missing authorization header"), err)
	})

	t.Run("Invalid Format", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Token " + validToken},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "invalid authorization header format"), err)
	})

	t.Run("Invalid Token", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Bearer invalid-token"},
		})
		_, err := interceptor(ctx, nil, nil, func(_ context.Context, _ any) (any, error) {
			return nil, nil
		})

		assert.Equal(t, status.Error(codes.Unauthenticated, "jwt expected"), err)
	})

	t.Run("Success", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.MD{
			"authorization": []string{"Bearer " + validToken},
		})
		_, err := interceptor(ctx, nil, nil, func(ctx context.Context, _ any) (any, error) {
			claims := ctx.Value(auth.JWTClaim)
			assert.NotNil(t, claims)

			return nil, nil
		})

		assert.NoError(t, err)
	})
}

type mockServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (m *mockServerStream) Context() context.Context {
	return m.ctx
}

func TestWrappedStream(t *testing.T) {
	ctx := context.Background()
	m := &mockServerStream{ctx: ctx}
	newCtx := context.WithValue(ctx, auth.Username, "user")
	w := &wrappedStream{ServerStream: m, ctx: newCtx}

	assert.Equal(t, newCtx, w.Context())
}

func withIncomingMD(md metadata.MD) func(ctx context.Context) context.Context {
	return func(ctx context.Context) context.Context { return metadata.NewIncomingContext(ctx, md) }
}

func TestAuthStreamInterceptors(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	signToken := func(kid string) string {
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"sub": "user"})
		token.Header["kid"] = kid

		signed, signErr := token.SignedString(privateKey)
		require.NoError(t, signErr)

		return signed
	}

	basic := BasicAuthStreamInterceptor(BasicAuthProvider{Users: map[string]string{"user": "pass"}})
	apiKey := APIKeyAuthStreamInterceptor(APIKeyAuthProvider{APIKeys: []string{"valid-key"}})
	oauth := OAuthStreamInterceptor(&mockKeyProvider{key: &privateKey.PublicKey})

	basicHeader := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pass"))

	tests := []struct {
		desc        string
		interceptor grpc.StreamServerInterceptor
		incoming    func(ctx context.Context) context.Context
		method      any
		expCode     codes.Code
		expCalled   bool
		expValue    any
	}{
		{desc: "basic auth without metadata", interceptor: basic, method: auth.Username,
			incoming: func(ctx context.Context) context.Context { return ctx }, expCode: codes.Unauthenticated},
		{desc: "basic auth success", interceptor: basic, method: auth.Username,
			incoming: withIncomingMD(metadata.MD{"authorization": []string{basicHeader}}),
			expCode:  codes.OK, expCalled: true, expValue: "user"},
		{desc: "api key invalid", interceptor: apiKey, method: auth.APIKey,
			incoming: withIncomingMD(metadata.MD{"x-api-key": []string{"bad-key"}}), expCode: codes.Unauthenticated},
		{desc: "api key success", interceptor: apiKey, method: auth.APIKey,
			incoming: withIncomingMD(metadata.MD{"x-api-key": []string{"valid-key"}}),
			expCode:  codes.OK, expCalled: true, expValue: "valid-key"},
		{desc: "oauth token signed with unknown key id", interceptor: oauth, method: auth.JWTClaim,
			incoming: withIncomingMD(metadata.MD{"authorization": []string{"Bearer " + signToken("unknown-kid")}}),
			expCode:  codes.Unauthenticated},
		{desc: "oauth success", interceptor: oauth, method: auth.JWTClaim,
			incoming: withIncomingMD(metadata.MD{"authorization": []string{"Bearer " + signToken("valid-kid")}}),
			expCode:  codes.OK, expCalled: true, expValue: jwt.MapClaims{"sub": "user"}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var (
				called   bool
				gotValue any
			)

			stream := &mockServerStream{ctx: tc.incoming(t.Context())}

			err := tc.interceptor(nil, stream, &grpc.StreamServerInfo{}, func(_ any, ss grpc.ServerStream) error {
				called = true
				gotValue = ss.Context().Value(tc.method)

				return nil
			})

			assert.Equal(t, tc.expCode, status.Code(err))
			assert.Equal(t, tc.expCalled, called)
			assert.Equal(t, tc.expValue, gotValue)
		})
	}
}

// kidRecordingProvider returns key only for the kid it is asked with, so a test sees which kid the interceptor used.
type kidRecordingProvider struct {
	kid string
	key *rsa.PublicKey
}

func (p kidRecordingProvider) Get(kid string) *rsa.PublicKey {
	if kid != p.kid {
		return nil
	}

	return p.key
}

func TestOAuthUnaryInterceptor_TokenWithoutKid(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	signToken := func(kid any) string {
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
		desc      string
		token     string
		provider  auth.PublicKeyProvider
		expStatus codes.Code
	}{
		{
			desc:      "missing kid finds single-key provider registered for empty kid",
			token:     signToken(nil),
			provider:  kidRecordingProvider{kid: "", key: &key.PublicKey},
			expStatus: codes.OK,
		},
		{
			desc:      "integer kid 123 is formatted as string and finds key",
			token:     signToken(123),
			provider:  kidRecordingProvider{kid: "123", key: &key.PublicKey},
			expStatus: codes.OK,
		},
		{
			desc:      "array kid is formatted as string representation and rejected when not found",
			token:     signToken([]string{"kA"}),
			provider:  kidRecordingProvider{kid: "", key: &key.PublicKey},
			expStatus: codes.Unauthenticated,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": []string{"Bearer " + tc.token}})
			interceptor := OAuthUnaryInterceptor(tc.provider)

			resp, err := interceptor(ctx, nil, nil, func(context.Context, any) (any, error) { return "ok", nil })
			if tc.expStatus == codes.OK {
				require.NoError(t, err)
				require.Equal(t, "ok", resp)
			} else {
				require.Error(t, err)
				assert.Equal(t, tc.expStatus, status.Code(err))
			}
		})
	}
}

type fakeStream struct {
	grpc.ServerStream
}

func (*fakeStream) Context() context.Context { return context.Background() }

// Health Check and Watch skip auth so probes work without credentials. Reflection,
// SetServingStatus and normal methods still require it.
func TestAuthInterceptors_HealthExempt(t *testing.T) {
	validator := func(_ context.Context) (any, error) {
		return nil, errUnauthenticated
	}

	type ctxKey string

	unary := NewAuthUnaryInterceptor(validator, ctxKey("identity"))
	handler := func(_ context.Context, _ any) (any, error) { return "ok", nil }

	for _, method := range []string{
		"/grpc.health.v1.Health/Check",
		"/grpc.health.v1.Health/Watch",
	} {
		resp, err := unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
		require.NoError(t, err, method)
		assert.Equal(t, "ok", resp, method)
	}

	for _, method := range []string{
		"/grpc.health.v1.Health/SetServingStatus",
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo",
		"/test.Service/Method",
	} {
		_, err := unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
		require.ErrorIs(t, err, errUnauthenticated, method)
	}

	// A nil info must not panic; it just goes through auth.
	_, err := unary(context.Background(), nil, nil, handler)
	require.ErrorIs(t, err, errUnauthenticated)
}

func TestAuthStreamInterceptor_HealthWatchExempt(t *testing.T) {
	validator := func(_ context.Context) (any, error) {
		return nil, errUnauthenticated
	}

	type ctxKey string

	stream := NewAuthStreamInterceptor(validator, ctxKey("identity"))
	handler := func(_ any, _ grpc.ServerStream) error { return nil }

	err := stream(nil, &fakeStream{}, &grpc.StreamServerInfo{FullMethod: "/grpc.health.v1.Health/Watch"}, handler)
	require.NoError(t, err)

	for _, method := range []string{
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
		"/test.Service/Stream",
	} {
		err = stream(nil, &fakeStream{}, &grpc.StreamServerInfo{FullMethod: method}, handler)
		require.ErrorIs(t, err, errUnauthenticated, method)
	}

	err = stream(nil, &fakeStream{}, nil, handler)
	require.ErrorIs(t, err, errUnauthenticated)
}
