package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gofrHttp "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/internal/errhide"
	"gofr.dev/pkg/gofr/internal/ownmw"
)

// AuthMethod represents a custom type to define the different authentication methods supported.
type AuthMethod int

const (
	JWTClaim AuthMethod = iota // JWTClaim represents the key used to store JWT claims within the request context.
	Username
	APIKey

	// #nosec G101
	headerXAPIKey       = "X-Api-Key"
	headerAuthorization = "Authorization"

	dummyValue = "dummy"
)

var (
	errContainerNil      = errors.New("container is nil")
	errValidateFuncEmpty = errors.New("validate func is empty")
)

// AuthHeaders returns the request header names GoFr's authentication middleware reads. It is the
// single source of truth for callers that must forward a request's identity — e.g. the MCP server
// re-dispatching a tool call through the router.
func AuthHeaders() []string {
	return []string{headerAuthorization, headerXAPIKey}
}

type AuthProvider interface {
	GetAuthMethod() AuthMethod
	ExtractAuthHeader(r *http.Request) (any, ErrorHTTP)
}

// AuthMiddleware creates a middleware function that enforces authentication based on the method provided.
func AuthMiddleware(a AuthProvider) func(handler http.Handler) http.Handler {
	return ownmw.Mark(func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isWellKnown(r.URL.Path) {
				handler.ServeHTTP(w, r)
				return
			}

			authHeader, err := a.ExtractAuthHeader(r)
			if err != nil {
				if errhide.Enabled() && errhide.Hides(err) {
					errhide.Reportf("auth provider failed, error hidden from the client: %v", err)
				}

				responder := gofrHttp.NewResponder(w, r.Method)
				responder.Respond(nil, err)

				return
			}

			ctx := context.WithValue(r.Context(), a.GetAuthMethod(), authHeader)
			*r = *r.Clone(ctx)

			handler.ServeHTTP(w, r)
		})
	})
}

// getAuthHeaderFromRequest returns the auth value from header.
func getAuthHeaderFromRequest(r *http.Request, key, prefix string) (string, ErrorHTTP) {
	header := r.Header.Get(key)

	if header == "" {
		return header, NewMissingAuthHeaderError(key)
	}

	if prefix == "" {
		return header, nil
	}

	parts := strings.Split(header, " ")
	if len(parts) != 2 || parts[0] != prefix || parts[1] == "" {
		return "", NewInvalidAuthorizationHeaderFormatError(key, fmt.Sprintf("header should be `%s <value>`", prefix))
	}

	return parts[1], nil
}
