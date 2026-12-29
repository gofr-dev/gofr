package middleware

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

func TestAuthInterceptors_HealthAndReflectionExempt(t *testing.T) {
	validator := func(_ context.Context) (any, error) {
		return nil, errors.New("unauthenticated")
	}

	type ctxKey string

	unary := NewAuthUnaryInterceptor(validator, ctxKey("identity"))
	handler := func(_ context.Context, _ any) (any, error) { return "ok", nil }

	for _, method := range []string{
		"/grpc.health.v1.Health/Check",
		"/grpc.health.v1.Health/Watch",
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo",
	} {
		resp, err := unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
		require.NoError(t, err, method)
		assert.Equal(t, "ok", resp, method)
	}

	_, err := unary(context.Background(), nil,
		&grpc.UnaryServerInfo{FullMethod: "/grpc.health.v1.Health/SetServingStatus"}, handler)
	require.Error(t, err)

	_, err = unary(context.Background(), nil,
		&grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"}, handler)
	require.Error(t, err)
}

type fakeStream struct {
	grpc.ServerStream
}

func (*fakeStream) Context() context.Context { return context.Background() }

func TestAuthStreamInterceptor_HealthWatchExempt(t *testing.T) {
	validator := func(_ context.Context) (any, error) {
		return nil, errors.New("unauthenticated")
	}

	type ctxKey string

	stream := NewAuthStreamInterceptor(validator, ctxKey("identity"))
	handler := func(_ any, _ grpc.ServerStream) error { return nil }

	err := stream(nil, &fakeStream{},
		&grpc.StreamServerInfo{FullMethod: "/grpc.health.v1.Health/Watch"}, handler)
	require.NoError(t, err)

	err = stream(nil, &fakeStream{},
		&grpc.StreamServerInfo{FullMethod: "/test.Service/Stream"}, handler)
	require.Error(t, err)
}
