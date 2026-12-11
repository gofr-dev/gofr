package service

import (
	"context"
	"maps"
	"net/http"
	"strings"
)

const AuthHeader = "Authorization"

// cloneHeaders returns a copy of headers for an option to write its own headers into. An option must never write
// to the caller's map: retry hands that same map to every attempt, and callers reuse or share one across calls.
func cloneHeaders(headers map[string]string) map[string]string {
	cloned := make(map[string]string, len(headers)+1)
	maps.Copy(cloned, headers)

	return cloned
}

// lookupHeader finds name in h without regard to letter case, as HTTP header names are case-insensitive.
// Keys stay as the caller wrote them. If h holds several spellings of one name, which one is returned is undefined.
func lookupHeader(h map[string]string, name string) (string, bool) {
	if v, ok := h[name]; ok {
		return v, true
	}

	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}

	return "", false
}

// setHeader sets name to value after removing every spelling of name already in h, so one request
// never carries two keys for the same header. h must be a copy the caller owns.
func setHeader(h map[string]string, name, value string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}

	h[name] = value
}

// headerExistsMessage names the header but not its value, which is usually a credential.
func headerExistsMessage(header string) string {
	return "a value already exists for header " + header
}

type authProvider struct {
	auth func(context.Context, map[string]string) (map[string]string, error)
	HTTP
}

func (a *authProvider) Get(ctx context.Context, path string, queryParams map[string]any) (*http.Response, error) {
	return a.GetWithHeaders(ctx, path, queryParams, nil)
}

func (a *authProvider) GetWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.GetWithHeaders(ctx, path, queryParams, headers)
}

func (a *authProvider) Post(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return a.PostWithHeaders(ctx, path, queryParams, body, nil)
}

func (a *authProvider) PostWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.PostWithHeaders(ctx, path, queryParams, body, headers)
}

func (a *authProvider) Patch(ctx context.Context, path string, queryParams map[string]any, body []byte) (*http.Response, error) {
	return a.PatchWithHeaders(ctx, path, queryParams, body, nil)
}

func (a *authProvider) PatchWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.PatchWithHeaders(ctx, path, queryParams, body, headers)
}

func (a *authProvider) Put(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return a.PutWithHeaders(ctx, path, queryParams, body, nil)
}

func (a *authProvider) PutWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.PutWithHeaders(ctx, path, queryParams, body, headers)
}

func (a *authProvider) Delete(ctx context.Context, path string, body []byte) (*http.Response, error) {
	return a.DeleteWithHeaders(ctx, path, body, nil)
}

func (a *authProvider) DeleteWithHeaders(ctx context.Context, path string, body []byte, headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.DeleteWithHeaders(ctx, path, body, headers)
}

func (a *authProvider) Query(ctx context.Context, path string, queryParams map[string]any,
	body []byte) (*http.Response, error) {
	return a.QueryWithHeaders(ctx, path, queryParams, body, nil)
}

func (a *authProvider) QueryWithHeaders(ctx context.Context, path string, queryParams map[string]any,
	body []byte, headers map[string]string) (*http.Response, error) {
	headers, err := a.auth(ctx, headers)
	if err != nil {
		return nil, err
	}

	return a.HTTP.QueryWithHeaders(ctx, path, queryParams, body, headers)
}
