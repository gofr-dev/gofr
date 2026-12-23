// Package ownmw marks the middleware GoFr builds, which the router may compose once per route. It is
// internal, so an application cannot mark its own middleware as GoFr's.
package ownmw

import (
	"net/http"
	"reflect"
	"sync"
)

// marked holds the code pointers of the marked middlewares.
//
//nolint:gochecknoglobals // a func value can carry no mark, and the constructors and router share no object.
var marked sync.Map

// Mark records mw as GoFr's and returns it. Only mark a middleware whose outer function keeps no
// per-request state: the record is of mw's code, so it covers every closure of the same function
// literal. A function wrapping a marked middleware has its own code, so it is not marked.
func Mark(mw func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	marked.Store(reflect.ValueOf(mw).Pointer(), struct{}{})

	return mw
}

// Marked reports whether mw is one of GoFr's.
func Marked(mw func(http.Handler) http.Handler) bool {
	_, ok := marked.Load(reflect.ValueOf(mw).Pointer())

	return ok
}
