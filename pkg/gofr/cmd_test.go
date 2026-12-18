package gofr

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"gofr.dev/pkg/gofr/cmd/terminal"
	"gofr.dev/pkg/gofr/config"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

func Test_Run_SuccessCallRegisteredArgument(t *testing.T) {
	os.Args = []string{"", "log"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
		AddHelp("Custom helper documentation for log command"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile(".env", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "handler called")
}

func Test_Run_SuccessSkipEmptySpaceAndMatchCommandWithSpace(t *testing.T) {
	os.Args = []string{"", "", " ", "log"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "handler called")
}

func Test_Run_SuccessCommandWithMultipleParameters(t *testing.T) {
	os.Args = []string{"", "log", "-param=value", "-b", "-c"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			assert.Equal(t, "value", c.Request.Param("param"))
			assert.Equal(t, "true", c.Request.Param("b"))
			c.Logger.Info("handler called")

			return nil, nil
		},
		AddDescription("Logs a message with parameters"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "handler called")
}

func Test_Run_SuccessRouteWithSpecialCharacters(t *testing.T) {
	testCases := []struct {
		desc string
		args []string
	}{
		{"special character !", []string{"", "command-with-special-characters!"}},
		{"special character @", []string{"", "command-with-special-characters@"}},
		{"special character #", []string{"", "command-with-special-characters#"}},
		{"special character %", []string{"", "command-with-special-characters%"}},
		{"special character &", []string{"", "command-with-special-characters&"}},
		{"special character *", []string{"", "command-with-special-characters*"}},
	}

	for i, tc := range testCases {
		os.Args = tc.args
		c := cmd{}

		c.addRoute(tc.args[1],
			func(c *Context) (any, error) {
				c.Logger.Info("handler called")
				return nil, nil
			},
			AddDescription("Handles special character commands"),
		)

		logs := testutil.StdoutOutputForFunc(func() {
			c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
		})

		assert.Contains(t, logs, "handler called", "TEST[%d] Failed.\n %s", i, tc.desc)
		assert.NotContains(t, logs, fmt.Sprintf("'%s' is not a valid command.", tc.args[1]), "TEST[%d] Failed.\n %s", i, tc.desc)
	}
}

func Test_Run_ErrorRouteWithSpecialCharacters(t *testing.T) {
	testCases := []struct {
		desc string
		args []string
	}{
		{"special character $", []string{"", "command-with-special-characters$"}},
		{"special character ^", []string{"", "command-with-special-characters^"}},
	}

	for i, tc := range testCases {
		os.Args = tc.args
		c := cmd{}

		c.addRoute(tc.args[1],
			func(c *Context) (any, error) {
				c.Logger.Info("handler called")
				return nil, nil
			},
			AddDescription("Handles special character commands"),
		)

		logs := testutil.StderrOutputForFunc(func() {
			c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
		})

		assert.NotContains(t, logs, "handler called", "TEST[%d] Failed.\n %s", i, tc.desc)
		assert.Contains(t, logs, fmt.Sprintf("'%s' is not a valid command.", tc.args[1]), "TEST[%d] Failed.\n %s", i, tc.desc)
	}
}

func Test_Run_ErrorParamNotReadWithoutHyphen(t *testing.T) {
	os.Args = []string{"", "log", "hello=world"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			assert.Empty(t, c.Request.Param("hello"))
			c.Logger.Info("handler called")

			return nil, nil
		},
		AddDescription("Logs a message"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "handler called")
}

func Test_Run_ErrorNotARegisteredCommand(t *testing.T) {
	os.Args = []string{"", "log"}

	c := cmd{}

	logs := testutil.StderrOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "'log' is not a valid command.")
}

func Test_Run_ErrorWhenOnlyParamAreGiven(t *testing.T) {
	os.Args = []string{"", "-route"}

	c := cmd{}

	c.addRoute("-route",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called of route -route")
			return nil, nil
		},
		AddDescription("Route with hyphen"),
	)

	logs := testutil.StderrOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "'-route' is not a valid command.")
	assert.NotContains(t, logs, "handler called of route -route")
}

func Test_Run_ErrorRouteRegisteredButNilHandler(t *testing.T) {
	os.Args = []string{"", "route"}

	c := cmd{}

	c.addRoute("route",
		nil,
		AddDescription("Nil handler route"),
	)

	logs := testutil.StderrOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "'route' is not a valid command.")
}

func Test_Run_ErrorNoArgumentGiven(t *testing.T) {
	errlog := ""
	os.Args = []string{""}

	c := cmd{}

	out := testutil.StdoutOutputForFunc(func() {
		errlog = testutil.StderrOutputForFunc(func() {
			c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
		})
	})

	assert.Contains(t, errlog, "'' is not a valid command.")
	assert.Contains(t, out, "Available commands:")
}

func Test_Run_SuccessCallInvalidHyphens(t *testing.T) {
	os.Args = []string{"", "log", "-param=value", "-b", "-"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "handler called")
}

func Test_Run_HelpCommand(t *testing.T) {
	os.Args = []string{"", "-h"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
		AddHelp("logging messages to the terminal"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "Available commands:")
	assert.Contains(t, logs, "  log")
	assert.Contains(t, logs, "Logs a message")
	assert.Contains(t, logs, "Help: logging messages to the terminal")
}

func Test_Run_HelpCommandLong(t *testing.T) {
	os.Args = []string{"", "--help"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
		AddHelp("logging messages to the terminal"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.Contains(t, logs, "Available commands:")
	assert.Contains(t, logs, "  log")
	assert.Contains(t, logs, "Logs a message")
	assert.Contains(t, logs, "Help: logging messages to the terminal")
}

func Test_Run_UnknownCommandShowsHelp(t *testing.T) {
	errLogs := ""
	os.Args = []string{"", "unknown"}

	c := cmd{}

	c.addRoute("log",
		func(c *Context) (any, error) {
			c.Logger.Info("handler called")
			return nil, nil
		},
		AddDescription("Logs a message"),
		AddHelp("logging messages to the terminal"),
	)

	logs := testutil.StdoutOutputForFunc(func() {
		errLogs = testutil.StderrOutputForFunc(func() {
			c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
		})
	})

	assert.Contains(t, errLogs, "'unknown' is not a valid command.")
	assert.Contains(t, logs, "Available commands:")
	assert.Contains(t, logs, "  log")
	assert.Contains(t, logs, "Logs a message")
	assert.Contains(t, logs, "Help: logging messages to the terminal")
}

func Test_Run_handler_help(t *testing.T) {
	var old []string

	args := []string{"", "hello", "--help"}
	old, os.Args = os.Args, args

	t.Cleanup(func() {
		os.Args = old
	})

	out := testutil.StdoutOutputForFunc(func() {
		c := cmd{
			out: terminal.New(),
		}

		c.addRoute("hello", func(_ *Context) (any, error) {
			return "Hello", nil
		}, AddHelp("this a helper string for hello sub command"))

		c.Run(container.NewContainer(config.NewMockConfig(map[string]string{})))
	})

	// check that only help for the hello subcommand is printed
	assert.Equal(t, "this a helper string for hello sub command\n", out)
}

// Test_Run_ReturnsErroredTrueOnHandlerError asserts cmd.Run reports failure when the
// handler returns an error, which is what App.runCMD uses to set a non-zero exit code.
func Test_Run_ReturnsErroredTrueOnHandlerError(t *testing.T) {
	os.Args = []string{"", "fail"}

	c := cmd{}
	c.addRoute("fail", func(*Context) (any, error) {
		return nil, errTest
	})

	var failed bool

	_ = testutil.StderrOutputForFunc(func() {
		failed = c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.True(t, failed, "cmd.Run should report failure when the handler returns an error")
}

// Test_Run_ReturnsErroredFalseOnSuccess asserts cmd.Run reports success when the
// handler returns no error.
func Test_Run_ReturnsErroredFalseOnSuccess(t *testing.T) {
	os.Args = []string{"", "ok"}

	c := cmd{}
	c.addRoute("ok", func(*Context) (any, error) {
		return "done", nil
	})

	var failed bool

	_ = testutil.StdoutOutputForFunc(func() {
		failed = c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.False(t, failed, "cmd.Run should report success when the handler returns no error")
}

// Test_Run_ReturnsErroredTrueOnUnknownCommand asserts cmd.Run reports failure when the
// requested subcommand does not exist.
func Test_Run_ReturnsErroredTrueOnUnknownCommand(t *testing.T) {
	os.Args = []string{"", "does-not-exist"}

	c := cmd{}
	c.addRoute("ok", func(*Context) (any, error) {
		return "done", nil
	})

	var failed bool

	_ = testutil.StderrOutputForFunc(func() {
		failed = c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))
	})

	assert.True(t, failed, "cmd.Run should report failure for an unknown command")
}

func Test_Run_OptionValues(t *testing.T) {
	testCases := []struct {
		desc    string
		args    []string
		pattern string
		options []Options
		params  map[string]string
	}{
		{"declared value option reads the next word", []string{"greet", "--name", "Alice"},
			"greet", []Options{AddValueOptions("name")}, map[string]string{"name": "Alice"}},
		{"declared value option before the command", []string{"--name", "Alice", "greet"},
			"greet", []Options{AddValueOptions("name")}, map[string]string{"name": "Alice"}},
		{"declared value option given with equals", []string{"greet", "--name=Alice"},
			"greet", []Options{AddValueOptions("name")}, map[string]string{"name": "Alice"}},
		{"declared value option inside a multi-word command", []string{"user", "--name", "Alice", "add"},
			"user add", []Options{AddValueOptions("name")}, map[string]string{"name": "Alice"}},
		{"undeclared flag before a subcommand word", []string{"migrate", "--dry-run", "up"},
			"migrate up", nil, map[string]string{"dry-run": "true"}},
		{"undeclared flag before an argument", []string{"add", "--verbose", "file.txt"},
			"add", nil, map[string]string{"verbose": "true"}},
		{"undeclared short flag inside the command", []string{"user", "-v", "add"},
			"user add", nil, map[string]string{"v": "true"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			os.Args = append([]string{""}, tc.args...)

			called := false
			c := cmd{}

			c.addRoute(tc.pattern, func(c *Context) (any, error) {
				called = true

				for k, v := range tc.params {
					assert.Equal(t, v, c.Request.Param(k))
				}

				return nil, nil
			}, tc.options...)

			c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))

			assert.True(t, called)
		})
	}
}

func Test_Run_ValueOptionsAreScopedToTheirRoute(t *testing.T) {
	os.Args = []string{"", "add", "--name", "file.txt"}

	c := cmd{}
	called := ""

	c.addRoute("greet", func(*Context) (any, error) {
		called = "greet"
		return nil, nil
	}, AddValueOptions("name"))

	c.addRoute("add", func(c *Context) (any, error) {
		called = "add"

		assert.Equal(t, "true", c.Request.Param("name"))

		return nil, nil
	})

	c.Run(container.NewContainer(config.NewEnvFile("", logging.NewMockLogger(logging.DEBUG))))

	assert.Equal(t, "add", called)
}

func Test_joinOptionValues(t *testing.T) {
	testCases := []struct {
		desc string
		args []string
		want []string
	}{
		{"value after the subcommand", []string{"greet", "--name", "Alice"}, []string{"greet", "--name=Alice"}},
		{"value before the subcommand", []string{"--name", "Alice", "greet"}, []string{"--name=Alice", "greet"}},
		{"short option", []string{"greet", "-name", "Alice"}, []string{"greet", "-name=Alice"}},
		{"value given with equals", []string{"greet", "--name=Alice"}, []string{"greet", "--name=Alice"}},
		{"undeclared option", []string{"add", "--verbose", "file.txt"}, []string{"add", "--verbose", "file.txt"}},
		{"next argument is an option", []string{"greet", "--name", "-v"}, []string{"greet", "--name", "-v"}},
		{"value starting with a dash", []string{"greet", "--name", "-5"}, []string{"greet", "--name", "-5"}},
		{"option at the end", []string{"greet", "--name"}, []string{"greet", "--name"}},
		{"empty arguments in between", []string{"greet", "--name", "", "Alice"}, []string{"greet", "--name=Alice"}},
		{"help flag", []string{"greet", "-h", "Alice"}, []string{"greet", "-h", "Alice"}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			assert.Equal(t, tc.want, joinOptionValues(tc.args, []string{"name", "h"}))
		})
	}
}
