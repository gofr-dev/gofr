package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Request is an abstraction over the actual command with flags. This abstraction is useful because it allows us
// to create cmd applications in same way we would create a HTTP server application.
// Gofr's http.Request is another such abstraction.
type Request struct {
	flags  map[string]bool
	params map[string]string
}

const trueString = "true"

// TODO - use statement to parse the request to populate the flags and params.

// NewRequest creates a Request from a list of arguments. This way we can simulate running a command without actually
// doing it. It makes the code more testable this way.
func NewRequest(args []string) *Request {
	r := Request{
		flags:  make(map[string]bool),
		params: make(map[string]string),
	}

	const (
		argsLen1 = 1
		argsLen2 = 2
	)

	for _, arg := range args {
		if arg == "" {
			continue // This takes cares of cases where command has multiple space in between.
		}

		if arg[0] != '-' {
			continue
		}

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
		case argsLen2:
			// Support -a=b
			r.params[values[0]] = values[1]
		}
	}

	return &r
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

// errBindTarget is returned by Bind when its argument is not a non-nil pointer to a struct.
var errBindTarget = errors.New("bind target must be a non-nil pointer to a struct")

// errBindKind is returned by Bind when a flag names a field of a kind Bind cannot set.
var errBindKind = errors.New("unsupported field kind")

// Bind copies the flags onto the exported fields of the struct i points to, matching the flag name to
// the field name exactly. It supports string, bool, signed and unsigned integers, floats and
// time.Duration. It returns an error if i is not a non-nil pointer to a struct, if a value cannot be
// parsed into its field, or if a flag names a field of an unsupported kind; every such error is reported.
func (r *Request) Bind(i any) error {
	// pointer to struct - addressable
	ps := reflect.ValueOf(i)
	if ps.Kind() != reflect.Pointer || ps.IsNil() || ps.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("%w, got %T", errBindTarget, i)
	}

	s := ps.Elem()

	keys := make([]string, 0, len(r.params))
	for k := range r.params {
		keys = append(keys, k)
	}

	sort.Strings(keys) // deterministic order for the joined error

	var errs []error

	for _, k := range keys {
		f := s.FieldByName(k)
		// A Value can be changed only if it is addressable and not unexported struct field
		if !f.IsValid() || !f.CanSet() {
			continue
		}

		if err := setField(f, r.params[k]); err != nil {
			errs = append(errs, fmt.Errorf("flag %q: %w", k, err))
		}
	}

	return errors.Join(errs...)
}

// setField parses v into f according to the field's kind.
func setField(f reflect.Value, v string) error {
	if f.Type() == reflect.TypeOf(time.Duration(0)) {
		d, err := time.ParseDuration(v)
		if err != nil {
			return err
		}

		f.SetInt(int64(d))

		return nil
	}

	//nolint:exhaustive // Bind supports only basic field kinds.
	switch f.Kind() {
	case reflect.String:
		f.SetString(v)
	case reflect.Bool:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return err
		}

		f.SetBool(b)
	default:
		return setNumber(f, v)
	}

	return nil
}

// setNumber parses v into a numeric field and rejects every other kind.
func setNumber(f reflect.Value, v string) error {
	//nolint:exhaustive // Bind supports only basic field kinds.
	switch f.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(v, 10, f.Type().Bits())
		if err != nil {
			return err
		}

		f.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(v, 10, f.Type().Bits())
		if err != nil {
			return err
		}

		f.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(v, f.Type().Bits())
		if err != nil {
			return err
		}

		f.SetFloat(n)
	default:
		return fmt.Errorf("%w %s", errBindKind, f.Kind())
	}

	return nil
}
