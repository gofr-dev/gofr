package testutil

import (
	"bytes"
	"io"
	"os"
)

// StdoutOutputForFunc runs f with os.Stdout redirected to a pipe and returns what f wrote to it.
func StdoutOutputForFunc(f func()) string {
	return outputForFunc(&os.Stdout, f)
}

// StderrOutputForFunc runs f with os.Stderr redirected to a pipe and returns what f wrote to it.
func StderrOutputForFunc(f func()) string {
	return outputForFunc(&os.Stderr, f)
}

// outputForFunc runs f with *stream redirected to a pipe and returns what f wrote to it.
//
// The pipe is read while f runs, because an OS pipe holds only a limited amount (64 KiB on Linux):
// reading it only after f returns would block f's writes once that much is buffered. The stream is
// restored and the pipe closed in a defer, so a function that does not return normally, as when
// t.FailNow or a failed require exits the goroutine, does not leave later writes in the test binary
// going to a pipe that nobody reads.
//
// If the pipe cannot be created, f still runs, its output goes to the stream, and "" is returned.
func outputForFunc(stream **os.File, f func()) (out string) {
	r, w, err := os.Pipe()
	if err != nil {
		f()

		return ""
	}

	var buf bytes.Buffer

	copied := make(chan struct{})

	go func() {
		defer close(copied)

		_, _ = io.Copy(&buf, r)
	}()

	old := *stream
	*stream = w

	// Close the write end before restoring the stream. A goroutine that f started may have written
	// to *stream; its write and Close both go through the file's internal lock, so closing first
	// orders that earlier read of *stream before the restore below, as the race detector requires.
	defer func() {
		_ = w.Close()

		<-copied

		*stream = old

		_ = r.Close()

		out = buf.String()
	}()

	f()

	return ""
}
