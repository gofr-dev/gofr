package ftp

import (
	"errors"
	"net"
	"os"
	"time"
)

// deadlineConn bounds every Read and Write with an idle limit: the deadline is renewed before
// each call, so a transfer that keeps moving data is never cut off, while a peer that goes
// silent fails the call. After a timeout the connection is closed, because a half-read reply
// would leave the stream out of step and a late reply would answer the next command.
// Embedding net.Conn keeps RemoteAddr a *net.TCPAddr, which the FTP client relies on.
type deadlineConn struct {
	net.Conn
	idle time.Duration
	// onTimeout, when set, runs after a timeout has closed the connection.
	onTimeout func()
}

func (c *deadlineConn) Read(p []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}

	n, err := c.Conn.Read(p)
	c.closeOnTimeout(err)

	return n, err
}

func (c *deadlineConn) Write(p []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}

	n, err := c.Conn.Write(p)
	c.closeOnTimeout(err)

	return n, err
}

func (c *deadlineConn) closeOnTimeout(err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		_ = c.Conn.Close()

		if c.onTimeout != nil {
			c.onTimeout()
		}
	}
}
