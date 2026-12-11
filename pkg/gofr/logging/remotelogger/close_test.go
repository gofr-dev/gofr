package remotelogger

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gofr.dev/pkg/gofr/logging"
	"gofr.dev/pkg/gofr/testutil"
)

// Old code: remoteLogger had no Close, so the io.Closer assertion in App shutdown never matched
// and the polling goroutine ran forever. Close must abort an in-flight fetch and return.
func TestRemoteLogger_CloseStopsPoller(t *testing.T) {
	inflight := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case inflight <- struct{}{}:
		default:
		}

		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	l := New(logging.INFO, srv.URL, time.Hour)

	c, ok := l.(io.Closer)
	require.True(t, ok, "remote logger must implement io.Closer so app shutdown can stop it")

	<-inflight // the first fetch is blocked in the handler

	require.NoError(t, c.Close()) // returns only after the poller goroutine exited

	rl, ok := l.(*remoteLogger)
	require.True(t, ok)
	require.Error(t, rl.ctx.Err(), "poller context must be canceled")
}

func TestRemoteLogger_CloseIdempotent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	c, ok := New(logging.INFO, srv.URL, time.Hour).(io.Closer)
	require.True(t, ok)

	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
}

func TestRemoteLogger_CloseWithoutPoller(t *testing.T) {
	c, ok := New(logging.INFO, "", time.Hour).(io.Closer)
	require.True(t, ok)

	require.NoError(t, c.Close())
}

// Old code logged r.remoteURL raw, leaking the password in the init line.
func TestRemoteLogger_InitLogRedactsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	out := testutil.StdoutOutputForFunc(func() {
		l := New(logging.INFO, "http://user:secret@"+strings.TrimPrefix(srv.URL, "http://"), time.Hour)

		// Close waits for the poller goroutine, which writes the init line before it polls.
		assert.NoError(t, l.(io.Closer).Close())
	})

	assert.NotContains(t, out, "secret")
	assert.Contains(t, out, "REDACTED")
}

func TestRedactURL(t *testing.T) {
	assert.Equal(t, "http://host/x", redactURL("http://host/x"))
	assert.Equal(t, "http://REDACTED@host/x", redactURL("http://user:pw@host/x"))
	assert.NotContains(t, redactURL("http://user:p%zzw@host/x"), "p%zzw")
}
