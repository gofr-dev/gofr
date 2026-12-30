package ftp

import (
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The limit is an idle limit: a peer that keeps sending, however slowly, is never cut off.
func TestDeadlineConn_IdleNotTotal(t *testing.T) {
	client, server := net.Pipe()

	defer client.Close()
	defer server.Close()

	conn := &deadlineConn{Conn: client, idle: 500 * time.Millisecond}

	go func() {
		for range 10 {
			time.Sleep(50 * time.Millisecond)

			if _, err := server.Write([]byte{'x'}); err != nil {
				return
			}
		}
	}()

	buf := make([]byte, 1)

	for range 10 {
		n, err := conn.Read(buf)

		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
}

// After a read times out the stream may be half-read, so the connection must not be reused.
func TestDeadlineConn_ClosedAfterTimeout(t *testing.T) {
	client, server := net.Pipe()

	defer server.Close()

	conn := &deadlineConn{Conn: client, idle: 50 * time.Millisecond}

	_, err := conn.Read(make([]byte, 1))
	require.Error(t, err)

	_, err = conn.Write([]byte("x"))
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

// A peer that never reads must fail Write after the idle limit, and the connection is then closed.
func TestDeadlineConn_WriteTimesOutAndCloses(t *testing.T) {
	client, server := net.Pipe()

	defer client.Close()
	defer server.Close()

	conn := &deadlineConn{Conn: client, idle: 50 * time.Millisecond}

	errs := make(chan error, 2)

	// Without a write deadline the first Write blocks forever, so bound the wait.
	go func() {
		_, err := conn.Write([]byte("x"))
		errs <- err

		_, err = conn.Write([]byte("x"))
		errs <- err
	}()

	for _, want := range []error{os.ErrDeadlineExceeded, io.ErrClosedPipe} {
		select {
		case err := <-errs:
			require.ErrorIs(t, err, want)
		case <-time.After(2 * time.Second):
			t.Fatal("Write did not return: no write deadline was applied")
		}
	}
}

// A timeout on one connection of an FTP session tells the session, so the control connection
// can be closed with it.
func TestDeadlineConn_OnTimeout(t *testing.T) {
	client, server := net.Pipe()

	defer client.Close()
	defer server.Close()

	timedOut := make(chan struct{}, 1)
	conn := &deadlineConn{Conn: client, idle: 50 * time.Millisecond, onTimeout: func() { timedOut <- struct{}{} }}

	_, err := conn.Read(make([]byte, 1))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)

	select {
	case <-timedOut:
	default:
		t.Fatal("onTimeout was not called")
	}
}
