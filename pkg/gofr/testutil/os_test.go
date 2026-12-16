package testutil

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureTimeout bounds each capture in these tests, so a capture that blocks fails the test
// instead of hanging the package until the go test timeout.
const captureTimeout = 10 * time.Second

func TestStdoutOutputForFunc(t *testing.T) {
	msg := "Hello Stdout!"

	out := StdoutOutputForFunc(func() {
		fmt.Fprint(os.Stdout, msg)
	})

	if out != msg {
		t.Errorf("Expected: %s got: %s", msg, out)
	}
}

func TestStderrOutputForFunc(t *testing.T) {
	msg := "Hello Stderr!"

	out := StderrOutputForFunc(func() {
		fmt.Fprint(os.Stderr, msg)
	})

	if out != msg {
		t.Errorf("Expected: %s got: %s", msg, out)
	}
}

type captureCase struct {
	name    string
	capture func(func()) string
	stream  func() *os.File
	setTo   func(*os.File)
}

func captureCases() []captureCase {
	return []captureCase{
		{"stdout", StdoutOutputForFunc, func() *os.File { return os.Stdout }, func(f *os.File) { os.Stdout = f }},
		{"stderr", StderrOutputForFunc, func() *os.File { return os.Stderr }, func(f *os.File) { os.Stderr = f }},
	}
}

// A function that writes more than an OS pipe holds (64 KiB on Linux) must not block: the capture
// has to read while the function runs, not only after it returns.
func TestOutputForFunc_OutputLargerThanPipeBuffer(t *testing.T) {
	msg := strings.Repeat("x", 1<<20)

	for _, tc := range captureCases() {
		t.Run(tc.name, func(t *testing.T) {
			original := tc.stream()
			defer tc.setTo(original)

			done := make(chan string, 1)

			go func() {
				done <- tc.capture(func() {
					fmt.Fprint(tc.stream(), msg)
				})
			}()

			select {
			case out := <-done:
				assert.Len(t, out, len(msg), "captured output is incomplete")
			case <-time.After(captureTimeout):
				t.Fatalf("%s capture blocked on output larger than the pipe buffer", tc.name)
			}

			assert.Same(t, original, tc.stream(), "%s was not restored", tc.name)
		})
	}
}

// A function that never returns normally, as when t.FailNow or require fails inside it, must still
// leave the stream as it was. Otherwise every later write in the test binary goes into a pipe that
// nobody reads, and the binary hangs once that pipe is full.
func TestOutputForFunc_RestoresStreamWhenFuncExitsEarly(t *testing.T) {
	for _, tc := range captureCases() {
		t.Run(tc.name, func(t *testing.T) {
			original := tc.stream()
			defer tc.setTo(original)

			done := make(chan struct{})

			go func() {
				defer close(done)

				tc.capture(func() {
					fmt.Fprint(tc.stream(), "written before the early exit")
					runtime.Goexit()
				})
			}()

			select {
			case <-done:
			case <-time.After(captureTimeout):
				t.Fatalf("%s capture did not return after the function exited early", tc.name)
			}

			require.Same(t, original, tc.stream(), "%s still points at the capture pipe", tc.name)
		})
	}
}
