package cmd

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Request is an abstraction over the actual command with flags. This abstraction is useful because it allows us
// to create cmd applications in same way we would create a HTTP server application.
// Gofr's http.Request is another such abstraction.
type Request struct {
	flags  map[string]bool
	params map[string]string
}

const (
	trueString    = "true"
	helpFlagShort = "-h"
	helpFlagLong  = "--help"
)

// TODO - use statement to parse the request to populate the flags and params.

// NewRequest creates a Request from a list of arguments. This way we can simulate running a command without actually
// doing it. It makes the code more testable this way.
func NewRequest(args []string) *Request {
	return NewRequestWithOptions(args)
}

// NewRequestWithOptions creates a Request like NewRequest, except that options named in valueOptions take the
// next argument as their value, so "--name Alice" sets name to "Alice". A value that starts with "-" must use
// the "--name=-5" form, because "--name -5" reads "-5" as another option.
func NewRequestWithOptions(args []string, valueOptions ...string) *Request {
	r := Request{
		flags:  make(map[string]bool),
		params: make(map[string]string),
	}

	const (
		argsLen1 = 1
		argsLen2 = 2
	)

	pending := ""

	for _, arg := range args {
		if arg == "" {
			continue // This takes cares of cases where command has multiple space in between.
		}

		if arg[0] != '-' {
			if pending != "" {
				r.params[pending] = arg
			}

			pending = ""

			continue
		}

		pending = ""

		if len(arg) == 1 {
			continue
		}

		a := ""
		if arg[1] == '-' {
			a = arg[2:]
		} else {
			a = arg[1:]
		}

		switch values := strings.SplitN(a, "=", argsLen2); len(values) {
		case argsLen1:
			// Support -t -a etc.
			r.params[values[0]] = trueString
			pending = valueOption(arg, values[0], valueOptions)
		case argsLen2:
			// Support -a=b
			r.params[values[0]] = values[1]
		}
	}

	return &r
}

func valueOption(arg, name string, valueOptions []string) string {
	if arg == helpFlagShort || arg == helpFlagLong || !slices.Contains(valueOptions, name) {
		return ""
	}

	return name
}

// Param returns the value of the parameter for key.
func (r *Request) Param(key string) string {
	return r.params[key]
}

// PathParam returns the value of the parameter for key. This is equivalent to Param.
func (r *Request) PathParam(key string) string {
	return r.params[key]
}

func (*Request) Context() context.Context {
	return context.Background()
}

func (*Request) HostName() (hostname string) {
	hostname, _ = os.Hostname()

	return hostname
}

// Params retrieves all values for a given query parameter key, including comma-separated values.
func (r *Request) Params(key string) []string {
	value, exists := r.params[key]
	if !exists {
		return []string{}
	}

	return strings.Split(value, ",")
}

func (r *Request) Bind(i any) error {
	// pointer to struct - addressable
	ps := reflect.ValueOf(i)
	// struct
	s := ps.Elem()

	if s.Kind() != reflect.Struct {
		return nil
	}

	for k, v := range r.params {
		f := s.FieldByName(k)
		// A Value can be changed only if it is addressable and not unexported struct field
		if !f.IsValid() || !f.CanSet() {
			continue
		}
		//nolint:exhaustive // Bind supports only basic field kinds.
		switch f.Kind() {
		case reflect.String:
			f.SetString(v)
		case reflect.Bool:
			if v == trueString {
				f.SetBool(true)
			}
		case reflect.Int:
			n, _ := strconv.Atoi(v)
			f.SetInt(int64(n))
		}
	}

	return nil
}
