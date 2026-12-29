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

func TestRequest_Bind_Target(t *testing.T) {
	r := NewRequest([]string{"-Name=x"})

	type s struct{ Name string }

	var (
		nilStruct *s
		text      string
		values    map[string]string
	)

	// These panicked before Bind checked its argument.
	require.ErrorIs(t, r.Bind(s{}), errBindTarget)
	require.ErrorIs(t, r.Bind(nil), errBindTarget)

	// A pointer to anything but a struct has nothing to bind.
	require.NoError(t, r.Bind(nilStruct))
	require.NoError(t, r.Bind(&text))
	require.NoError(t, r.Bind(&values))
}

func TestRequest_Bind_ValueThatDoesNotFit(t *testing.T) {
	type target struct {
		Count   int
		Verbose bool
		Tags    []string
		Port    uint16
		Small   int8
		Ratio   float32
		Wait    time.Duration
	}

	// Count becomes 0, as before; every other field keeps the value it had.
	want := target{Verbose: true, Tags: []string{"x"}, Port: 80, Small: 1, Ratio: 0.5, Wait: time.Second}

	testCases := []struct {
		desc string
		args []string
	}{
		{"values that do not parse", []string{"-Count=abc", "-Verbose=yes", "-Tags=a,b", "-Port=abc", "-Small=abc",
			"-Ratio=abc", "-Wait=abc"}},
		{"flags without a value", []string{"-Count", "-Tags", "-Port", "-Small", "-Ratio", "-Wait"}},
		{"values out of range", []string{"-Count=0", "-Port=70000", "-Small=300", "-Ratio=1e99", "-Wait=1"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			got := want
			got.Count = 5

			require.NoError(t, NewRequest(tc.args).Bind(&got))
			assert.Equal(t, want, got)
		})
	}
}

func TestRequest_Bind_MoreKinds(t *testing.T) {
	var a struct {
		Big   int64
		U     uint
		Port  uint16
		F     float64
		D     time.Duration
		Small int8
	}

	r := NewRequest([]string{"-Big=9000000000", "-U=7", "-Port=8080", "-F=1.5", "-D=2s", "-Small=-3"})

	require.NoError(t, r.Bind(&a))
	assert.Equal(t, int64(9000000000), a.Big)
	assert.Equal(t, uint(7), a.U)
	assert.Equal(t, uint16(8080), a.Port)
	assert.InDelta(t, 1.5, a.F, 0)
	assert.Equal(t, 2*time.Second, a.D)
	assert.Equal(t, int8(-3), a.Small)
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
