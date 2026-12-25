package cmd

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Setenv("GOFR_TELEMETRY", "false")
	m.Run()
}

func TestRequest_Bind(t *testing.T) {
	// TODO: Only fields starting with Capital letter can be 'bind' right now.
	r := NewRequest([]string{"command", "-Name=gofr", "-Valid=true", "-Value=12", "-test", "--name=Gofr", ""})

	assert.Equal(t, "gofr", r.Param("Name"), "TEST Failed.\n Unable to read param from request")

	assert.Equal(t, "true", r.Param("test"), "TEST Failed.\n Unable to read param from request")

	assert.Equal(t, "12", r.PathParam("Value"), "TEST Failed.\n Unable to read param from request")

	assert.Equal(t, "Gofr", r.PathParam("name"), "TEST Failed.\n Unable to read param from request")

	// Testing string, bool, int
	a := struct {
		Name  string
		Valid bool
		Value int
	}{}

	_ = r.Bind(&a)

	if a.Name != "gofr" || !a.Valid || a.Value != 12 {
		t.Errorf("TEST Failed.\nGot: %v\n%s", a, "Request Bind error")
	}

	hostName := r.HostName()

	ctx := r.Context()

	osHostName, _ := os.Hostname()

	assert.NotNil(t, ctx, "TEST Failed.\n context should not be nil.")

	assert.Equal(t, osHostName, hostName, "TEST Failed.\n Hostname did not match.")
}

func TestRequest_WithOneArg(t *testing.T) {
	r := NewRequest([]string{"-"})

	req := &Request{
		flags:  make(map[string]bool),
		params: make(map[string]string),
	}

	assert.Equal(t, req, r, "TEST Failed.\n Hostname did not match.")
}

func TestHostName(t *testing.T) {
	r := &Request{}

	// Get the hostname using os.Hostname()
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("Error getting hostname: %v", err)
	}

	// Get the hostname from the mock request
	result := r.HostName()

	assert.Equal(t, hostname, result, "TestHostName Failed!")
}

func Test_Params(t *testing.T) {
	args := []string{"--category=books,electronics", "--tag=tech,science"}
	r := NewRequest(args)

	expectedCategories := []string{"books", "electronics"}
	expectedTags := []string{"tech", "science"}

	assert.ElementsMatch(t, expectedCategories, r.Params("category"), "expected all values of 'category' to match")
	assert.ElementsMatch(t, expectedTags, r.Params("tag"), "expected all values of 'tag' to match")
	assert.Empty(t, r.Params("nonexistent"), "expected empty slice for none-existent query param")
}

func Test_Params_ValuesWithEquals(t *testing.T) {
	r := NewRequest([]string{"--q=x=y,z=w"})

	assert.Equal(t, []string{"x=y", "z=w"}, r.Params("q"))
}

func TestNewRequest_OptionParsing(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		expectedParams map[string]string
	}{
		{
			name: "long option preserves additional equals",
			args: []string{"--token=abc=="},
			expectedParams: map[string]string{
				"token": "abc==",
			},
		},
		{
			name: "short option preserves additional equals",
			args: []string{"-query=a=b"},
			expectedParams: map[string]string{
				"query": "a=b",
			},
		},
		{
			name: "single dash option preserves trailing equals",
			args: []string{"-a=="},
			expectedParams: map[string]string{
				"a": "=",
			},
		},
		{
			name: "unicode option value preserves additional equals",
			args: []string{"--name=héllo=wörld"},
			expectedParams: map[string]string{
				"name": "héllo=wörld",
			},
		},
		{
			name: "empty values are supported",
			args: []string{"--empty=", "-blank="},
			expectedParams: map[string]string{
				"empty": "",
				"blank": "",
			},
		},
		{
			name: "flags are supported",
			args: []string{"--verbose", "-v"},
			expectedParams: map[string]string{
				"verbose": trueString,
				"v":       trueString,
			},
		},
		{
			name:           "non-option arguments are ignored",
			args:           []string{"command", "not-an-option", ""},
			expectedParams: map[string]string{},
		},
		{
			name: "option after command argument is parsed",
			args: []string{"command", "--env=prod"},
			expectedParams: map[string]string{
				"env": "prod",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRequest(tt.args)
			assert.Equal(t, tt.expectedParams, r.params)
		})
	}
}

// Old code: ps.Elem() on a struct value panics (request.go Bind).
func TestRequest_Bind_NonPointer(t *testing.T) {
	r := NewRequest([]string{"-Name=x"})

	type s struct{ Name string }

	var np *s

	var n int

	require.NotPanics(t, func() {
		require.ErrorIs(t, r.Bind(s{}), errBindTarget)
		require.ErrorIs(t, r.Bind(np), errBindTarget)
		require.ErrorIs(t, r.Bind(nil), errBindTarget)
		require.ErrorIs(t, r.Bind(&n), errBindTarget)
	})
}

// Old code: strconv.Atoi error was dropped, so -Count=abc silently set 0; -Valid=yes silently stayed false.
func TestRequest_Bind_ParseError(t *testing.T) {
	var a struct {
		Count int
		Valid bool
	}

	err := NewRequest([]string{"-Count=abc", "-Valid=yes"}).Bind(&a)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Count")
	assert.Contains(t, err.Error(), "Valid")
}

// Old code only handled string, bool and int.
func TestRequest_Bind_MoreKinds(t *testing.T) {
	var a struct {
		Big   int64
		U     uint
		F     float64
		D     time.Duration
		Small int8
	}

	r := NewRequest([]string{"-Big=9000000000", "-U=7", "-F=1.5", "-D=2s", "-Small=-3"})

	require.NoError(t, r.Bind(&a))
	assert.Equal(t, int64(9000000000), a.Big)
	assert.Equal(t, uint(7), a.U)
	assert.InDelta(t, 1.5, a.F, 0)
	assert.Equal(t, 2*time.Second, a.D)
	assert.Equal(t, int8(-3), a.Small)

	var overflow struct{ Small int8 }

	require.Error(t, NewRequest([]string{"-Small=300"}).Bind(&overflow))
}

// Old code ignored a flag naming a field of an unsupported kind.
func TestRequest_Bind_UnsupportedKind(t *testing.T) {
	var a struct{ Tags []string }

	err := NewRequest([]string{"-Tags=a,b"}).Bind(&a)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Tags")
}

func TestRequest_Bind_IgnoresUnknownAndUnexported(t *testing.T) {
	var a struct {
		Name string
		note string
	}

	require.NoError(t, NewRequest([]string{"-Name=x", "-Missing=1", "-note=y"}).Bind(&a))
	assert.Equal(t, "x", a.Name)
	assert.Empty(t, a.note)
}
