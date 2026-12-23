---
description: "Build standalone command-line tools in GoFr with gofr.NewCMD(). Reuse the framework's logger, configs, and datasources without starting an HTTP server."
nextjs:
  metadata:
    title: "Building CLI Applications in GoFr — gofr.NewCMD()"
    description: "Build standalone command-line tools in GoFr with gofr.NewCMD(). Reuse the framework's logger, configs, and datasources without starting an HTTP server."
---

# Building CLI Applications

GoFr provides a simple way to build command-line applications using `gofr.NewCMD()`. This creates standalone CLI tools without starting an HTTP server.

## Configuration
To configure logging for CLI applications, set the following environment variable:
- `CMD_LOGS_FILE`: The file path where CLI logs will be written. If not set, logs are discarded.


## Getting Started

Create a basic CLI application with subcommands:

```go
package main

import (
	"fmt"
	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.NewCMD()

	// Simple hello command
	app.SubCommand("hello", func(c *gofr.Context) (any, error) {
		return "Hello World!", nil
	}, gofr.AddDescription("Print hello message"))

	// Command with parameters
	app.SubCommand("greet", func(c *gofr.Context) (any, error) {
		name := c.Param("name")
		if name == "" {
			name = "World"
		}
		return fmt.Sprintf("Hello, %s!", name), nil
	})

	app.Run()
}
```

## Key GoFr CLI Methods

- **`gofr.NewCMD()`**: Initialize a CLI application
- **`app.SubCommand(name, handler, options...)`**: Add a subcommand
- **`gofr.AddDescription(desc)`**: Add help description
- **`gofr.AddHelp(help)`**: Add detailed help text
- **`ctx.Param(name)`**: Get command parameters
- **`ctx.Out.Println()`**: Print to stdout
- **`ctx.Logger`**: Access logging

## Running CLI Applications

Build and run your CLI:

```bash
go build -o mycli
./mycli hello
./mycli greet --name John
./mycli --help
```

## Example Commands

```bash
# Basic command
./mycli hello
# Output: Hello World!

# Command with parameter
./mycli greet --name Alice  
# Output: Hello, Alice!

# Help
./mycli --help
```

## Exit Codes

Scripts and CI read the exit status of a CLI application to tell whether it succeeded:

| Outcome | Exit code |
|---|---|
| The handler returns a `nil` error | `0` |
| The handler returns a non-nil error (its data, if any, is still printed) | `1`, or the code the error chooses (see [Choosing the Exit Code](#choosing-the-exit-code)) |
| The subcommand is missing or not registered | `1` |
| `help` as a bare word (it is not a help flag; only `-h` / `--help` are) | `1` |
| The subcommand is registered with a `nil` handler | `1` |
| `-h` / `--help` on its own or after a registered subcommand that has a handler | `0` |

The error is written to stderr before the process exits. A missing or unregistered subcommand
(including a bare `help`) also prints the list of available commands to stdout; a subcommand
registered with a `nil` handler prints only the error. When a command fails, GoFr flushes
telemetry and closes the logger, then calls `os.Exit` with the exit code. Because of that, functions deferred in
your `main()` (for example `defer db.Close()`) do not run when a command fails. Put cleanup that
must always happen inside the handler rather than in a `defer` in `main()`.

### Choosing the Exit Code

To exit with a code other than `1`, return an error that has an `ExitCode() int` method. For example, a
command can use `1` for "a problem was found" and `2` for "the check could not run":

```go
type checkError struct{ error }

func (checkError) ExitCode() int { return 2 }

app.SubCommand("check", func(c *gofr.Context) (any, error) {
	data, err := os.ReadFile(c.Param("file"))
	if err != nil {
		return nil, checkError{err} // exits with 2
	}

	if len(data) == 0 {
		return nil, errors.New("the file is empty") // exits with 1
	}

	return "ok", nil
})
```

- The code is also used when the error is wrapped with `%w`.
- The code must be from `1` to `255`. For any other value, including `0`, the process exits with `1`.
- The error of a failed subprocess (`*exec.ExitError`) has this method, so a command that returns it exits
  with the subprocess's code, or with `1` if a signal killed the subprocess. To exit with `1` in every case,
  return a plain error instead, for example one made with `%v` rather than `%w`.

For more details, see the [sample-cmd example](https://github.com/gofr-dev/gofr/tree/main/examples/sample-cmd).
