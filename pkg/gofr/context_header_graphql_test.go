//go:build !gofr_nographql

package gofr

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContext_HeaderAndCookie_GraphQL(t *testing.T) {
	ctx := &Context{Request: &graphQLRequest{}}

	assert.Empty(t, ctx.Header("X-Tenant-Id"))

	c, err := ctx.Cookie("session")
	require.ErrorIs(t, err, http.ErrNoCookie)
	assert.Nil(t, c)
}
