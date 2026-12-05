package cmd

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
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

func TestIsOptionValue(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		index    int
		expected bool
	}{
		{"value after long option", []string{"greet", "--name", "Alice"}, 2, true},
		{"value after short option", []string{"greet", "-n", "Alice"}, 2, true},
		{"command word", []string{"greet", "--name", "Alice"}, 0, false},
		{"option itself", []string{"greet", "--name", "Alice"}, 1, false},
		{"empty argument", []string{"greet", "--name", ""}, 2, false},
		{"word after option before command", []string{"-v", "greet"}, 1, false},
		{"word after option with equals", []string{"greet", "--env=prod", "extra"}, 2, false},
		{"word after short help flag", []string{"greet", "-h", "extra"}, 2, false},
		{"word after long help flag", []string{"greet", "--help", "extra"}, 2, false},
		{"word after lone dash", []string{"greet", "-", "extra"}, 2, false},
		{"word after double dash", []string{"greet", "--", "extra"}, 2, false},
		{"word after another command word", []string{"user", "add"}, 1, false},
		{"command word after option value", []string{"user", "--name", "Alice", "add"}, 3, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, IsOptionValue(tt.args, tt.index))
		})
	}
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
		{
			name: "long option takes space separated value",
			args: []string{"greet", "--name", "Alice"},
			expectedParams: map[string]string{
				"name": "Alice",
			},
		},
		{
			name: "short option takes space separated value",
			args: []string{"greet", "-n", "Alice"},
			expectedParams: map[string]string{
				"n": "Alice",
			},
		},
		{
			name: "space separated value skips empty arguments",
			args: []string{"greet", "--name", "", "Alice"},
			expectedParams: map[string]string{
				"name": "Alice",
			},
		},
		{
			name: "option before command stays a flag",
			args: []string{"-v", "greet"},
			expectedParams: map[string]string{
				"v": trueString,
			},
		},
		{
			name: "flag followed by option with value",
			args: []string{"greet", "--verbose", "--name", "Alice"},
			expectedParams: map[string]string{
				"verbose": trueString,
				"name":    "Alice",
			},
		},
		{
			name: "option with equals does not take next argument",
			args: []string{"greet", "--env=prod", "extra"},
			expectedParams: map[string]string{
				"env": "prod",
			},
		},
		{
			name: "help flag does not take next argument",
			args: []string{"greet", "--help", "extra"},
			expectedParams: map[string]string{
				"help": trueString,
			},
		},
		{
			name: "values containing equals from the issue",
			args: []string{"fetch", "--url=http://x/?a=1&b=2", "--token=YWJjZA=="},
			expectedParams: map[string]string{
				"url":   "http://x/?a=1&b=2",
				"token": "YWJjZA==",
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
