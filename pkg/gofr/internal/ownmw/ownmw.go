// Package ownmw lets GoFr mark the middleware it registers itself, which the router may compose once
// per route. It is internal, so an application cannot mark its own middleware.
package ownmw

// Token is what Router.UseOwn asks for. Its field is unexported so that no other package can write a
// value assignable to it.
type Token struct {
	// own only makes the type impossible to spell outside this package.
	own bool //nolint:unused // never read.
}
